package store

import (
	"context"
	"strings"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// TestListsMigration: 00008 applies over 00007, holds the rules of lists and ratings,
// keeps them from the query tool's role, and its Down removes only its own tables.
func TestListsMigration(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	gooseTo(t, db, true, 7)
	gooseTo(t, db, true, 8)

	must := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	must(`INSERT INTO lists (sub, year, mode, name) VALUES ('u1', 2027, 'music', 'Music 2027')`)
	must(`INSERT INTO list_items (list_id, item_id, rank) VALUES (1, 10, 1), (1, 11, 2)`)
	// Ranks can be swapped in one statement: the check waits for the commit.
	must(`UPDATE list_items SET rank = 3 - rank WHERE list_id = 1`)
	must(`INSERT INTO list_positions (list_id, sub, item_id) VALUES (1, 'u1', 10), (1, 'u2', 11)`)
	must(`INSERT INTO ratings (sub, kind, item_id, triage) VALUES ('u1', 'artist', 10, 'must'), ('u2', 'artist', 10, 'skip'), ('u1', 'film', 10, 'maybe')`)

	for name, q := range map[string]string{
		"no person":          `INSERT INTO lists (sub, year, mode, name) VALUES ('', 2027, 'music', 'x')`,
		"unknown mode":       `INSERT INTO lists (sub, year, mode, name) VALUES ('u1', 2027, 'parties', 'x')`,
		"blank name":         `INSERT INTO lists (sub, year, mode, name) VALUES ('u1', 2027, 'music', ' ')`,
		"filter not object":  `INSERT INTO lists (sub, year, mode, name, filter) VALUES ('u1', 2027, 'music', 'x', '[]')`,
		"item twice":         `INSERT INTO list_items (list_id, item_id, rank) VALUES (1, 10, 9)`,
		"rank twice":         `INSERT INTO list_items (list_id, item_id, rank) VALUES (1, 12, 1)`,
		"unknown triage":     `INSERT INTO ratings (sub, kind, item_id, triage) VALUES ('u3', 'artist', 10, 'love')`,
		"no triage":          `INSERT INTO ratings (sub, kind, item_id, stars) VALUES ('u3', 'artist', 10, 4)`,
		"six stars":          `INSERT INTO ratings (sub, kind, item_id, triage, stars) VALUES ('u3', 'artist', 10, 'must', 6)`,
		"second rating":      `INSERT INTO ratings (sub, kind, item_id, triage) VALUES ('u1', 'artist', 10, 'skip')`,
		"mode as kind":       `INSERT INTO ratings (sub, kind, item_id, triage) VALUES ('u3', 'music', 10, 'must')`,
		"item of no list":    `INSERT INTO list_items (list_id, item_id, rank) VALUES (99, 10, 1)`,
		"position of nobody": `INSERT INTO list_positions (list_id, sub, item_id) VALUES (1, '', 10)`,
	} {
		if _, err := pool.Exec(ctx, q); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	// The query tool's role reads the tracker, but nobody's lists or ratings.
	for _, table := range []string{"lists", "list_items", "list_positions", "ratings", "artists"} {
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL ROLE sxsw_read"); err != nil {
				t.Fatal(err)
			}
			_, err := tx.Exec(ctx, "SELECT count(*) FROM "+table)
			return err
		})
		if table == "artists" {
			if err != nil {
				t.Errorf("sxsw_read lost artists: %v", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("sxsw_read can read %s: %v", table, err)
		}
	}

	// A deleted list takes its items and positions along, not the ratings.
	must(`DELETE FROM lists WHERE id = 1`)
	var items, positions, ratings int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM list_items), (SELECT count(*) FROM list_positions), (SELECT count(*) FROM ratings)`).
		Scan(&items, &positions, &ratings); err != nil || items != 0 || positions != 0 || ratings != 3 {
		t.Fatalf("after the delete: %d items, %d positions, %d ratings, %v", items, positions, ratings, err)
	}

	gooseTo(t, db, false, 7)
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname IN ('lists', 'list_items', 'list_positions', 'ratings')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after down: %d left, %v", left, err)
	}
	must(`SELECT count(*) FROM artists`)
}
