package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestChange(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := DB{Pool: pool, Limit: 5 * time.Second}
	if _, err := pool.Exec(ctx, `CREATE TABLE l (id int PRIMARY KEY, version int NOT NULL); CREATE TABLE i (n int PRIMARY KEY);
		INSERT INTO l VALUES (1, 1)`); err != nil {
		t.Fatal(err)
	}
	items := func() (n int) {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM i`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	add := func(n int) Stmt { return Stmt{SQL: `INSERT INTO i VALUES ($1)`, Args: []any{n}} }
	at := func(v int) Stmt {
		return Stmt{SQL: `UPDATE l SET version = version + 1 WHERE id = 1 AND version = $1`, Args: []any{v}, Must: true}
	}

	// A Must without a row undoes what came before it as well.
	if err := db.Batch(ctx, add(100), at(7)); !errors.Is(err, ErrLost) || items() != 0 {
		t.Fatalf("lost: %v, %d items", err, items())
	}
	// Deciding can't write, and its own error comes back as it is.
	if err := db.Change(ctx, func(tx pgx.Tx) ([]Stmt, error) { _, err := tx.Exec(ctx, `DELETE FROM l`); return nil, err }); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("a write while deciding: %v", err)
	}
	if err := db.Change(ctx, func(pgx.Tx) ([]Stmt, error) { return nil, nil }); err != nil {
		t.Fatal("nothing to do:", err)
	}
	// Always too late: it gives up, and tells.
	runs := 0
	if err := db.Change(ctx, func(pgx.Tx) ([]Stmt, error) { runs++; return []Stmt{at(7)}, nil }); !errors.Is(err, ErrBusy) || runs != tries {
		t.Fatalf("always lost: %v after %d", err, runs)
	}

	// Several that have all read the same version before any of them writes: each gets
	// through in the end, and none is lost.
	const many = 6
	var first sync.WaitGroup
	first.Add(many)
	var again atomic.Int32
	var wg sync.WaitGroup
	for n := range many {
		wg.Go(func() {
			// Not while deciding, which takes a connection: there may be fewer than writers.
			var once sync.Once
			db := db
			db.Hold = func() { once.Do(func() { first.Done(); first.Wait() }) }
			if err := db.Change(ctx, func(tx pgx.Tx) ([]Stmt, error) {
				var v int
				if err := tx.QueryRow(ctx, `SELECT version FROM l`).Scan(&v); err != nil {
					return nil, err
				}
				again.Add(1)
				return []Stmt{at(v), add(n)}, nil
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var v int
	if pool.QueryRow(ctx, `SELECT version FROM l`).Scan(&v); v != 1+many || items() != many || again.Load() < 2*many-1 {
		t.Fatalf("version %d, %d items, %d runs", v, items(), again.Load())
	}
}

// 00025 names what the app made lists for, of two the newest, and goes back.
func TestVersionsMigration(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	gooseTo(t, db, true, 24)
	if _, err := pool.Exec(ctx, `INSERT INTO lists (sub, year, mode, name, filter) VALUES
		('u1', 2027, 'music', 'a', '{"fixed": true, "showcase": 17, "what": "rest"}'),
		('u1', 2027, 'music', 'b', '{"fixed": true, "showcase": 17, "what": "rest"}'),
		('u1', 2027, 'music', 'c', '{"fixed": true, "showcase": 17, "what": "again"}'),
		('u2', 2027, 'music', 'd', '{"fixed": true, "showcase": 17, "what": "rest"}'),
		('u1', 2027, 'films', 'e', '{"fixed": true}'), ('u1', 2026, 'films', 'f', '{"fixed": true}'),
		('u1', 2027, 'music', 'g', '{"picks": [{"genre": "Rock"}]}'), ('u1', 2027, 'music', 'h', '{}');
		INSERT INTO list_items (list_id, item_id, rank) VALUES (1, 10, 1), (1, 11, 2)`); err != nil {
		t.Fatal(err)
	}
	gooseTo(t, db, true, 25)
	rows, _ := pool.Query(ctx, `SELECT name || ' ' || coalesce(made_for, '-') FROM lists ORDER BY name`)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	want := []string{"a -", "b showcase:17:rest", "c showcase:17:again", "d showcase:17:rest", "e waiting:2027:films", "f waiting:2026:films", "g -", "h -"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%v %v, want %v", err, got, want)
	}
	gooseTo(t, db, false, 24)
	if _, err := pool.Exec(ctx, `UPDATE list_items SET rank = 3 - rank WHERE list_id = 1`); err != nil {
		t.Fatal("ranks after going back:", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO list_items (list_id, item_id, rank) VALUES (1, 12, 1)`); err == nil {
		t.Fatal("a rank twice after going back was accepted")
	}
	gooseTo(t, db, true, 25)
}
