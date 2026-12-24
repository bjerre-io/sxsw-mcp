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

// TestCrewsMigration: 00009 and 00010 apply over lists and ratings that are there, hold the rules of crews,
// keep them from the query tool's role, and their Down leaves lists and ratings.
func TestCrewsMigration(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	must := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	gooseTo(t, db, true, 8)
	must(`INSERT INTO lists (sub, year, mode, name) VALUES ('u1', 2027, 'music', 'Music 2027')`)
	must(`INSERT INTO ratings (sub, kind, item_id, triage, note) VALUES ('u1', 'artist', 10, 'must', 'mine')`)
	gooseTo(t, db, true, 9)
	gooseTo(t, db, true, 10)

	must(`INSERT INTO crews (name, created_by) VALUES ('Us', 'u1'), ('Them', 'u3')`)
	must(`INSERT INTO crew_members (crew_id, sub, display_name) VALUES (1, 'u1', 'Ann'), (1, 'u2', 'Ben')`)
	must(`INSERT INTO crew_invites (token_hash, crew_id, created_by, expires) VALUES (sha256('a'), 1, 'u1', now())`)
	must(`UPDATE lists SET crew_id = 1`)
	must(`INSERT INTO crew_decisions (crew_id, kind, item_id, triage, decided_by, based_on) VALUES (1, 'artist', 10, 'maybe', 'u1', '{"u1": "must"}')`)
	for name, q := range map[string]string{
		"a second crew":    `INSERT INTO crew_members (crew_id, sub, display_name) VALUES (2, 'u1', 'Ann')`,
		"no name":          `INSERT INTO crew_members (crew_id, sub, display_name) VALUES (2, 'u3', ' ')`,
		"nobody":           `INSERT INTO crew_members (crew_id, sub, display_name) VALUES (2, '', 'x')`,
		"crew without one": `INSERT INTO crews (name, created_by) VALUES ('', 'u1')`,
		"token as text":    `INSERT INTO crew_invites (token_hash, crew_id, created_by, expires) VALUES ('abc', 1, 'u1', now())`,
		"two decisions":    `INSERT INTO crew_decisions (crew_id, kind, item_id, triage, decided_by, based_on) VALUES (1, 'artist', 10, 'skip', 'u2', '{}')`,
		"unknown triage":   `UPDATE crew_decisions SET triage = 'love'`,
		"unknown crew":     `UPDATE lists SET crew_id = 99`,
	} {
		if _, err := pool.Exec(ctx, q); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for _, table := range []string{"crews", "crew_members", "crew_invites", "crew_decisions", "lists", "ratings"} {
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL ROLE sxsw_read"); err != nil {
				t.Fatal(err)
			}
			_, err := tx.Exec(ctx, "SELECT count(*) FROM "+table)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("sxsw_read can read %s: %v", table, err)
		}
	}

	// A crew takes its members and invites along; the lists stay, private.
	must(`DELETE FROM crews WHERE id = 1`)
	count := func(q string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT (SELECT count(*) FROM crew_members) + (SELECT count(*) FROM crew_invites) + (SELECT count(*) FROM crew_decisions)`); n != 0 {
		t.Errorf("%d rows of a deleted crew", n)
	}
	if n := count(`SELECT count(*) FROM ratings WHERE NOT note_shared`); n != 1 {
		t.Errorf("a note from before is shared, or gone: %d", n)
	}
	gooseTo(t, db, false, 8)
	if n := count(`SELECT count(*) FROM ratings WHERE note = 'mine'`); n != 1 {
		t.Errorf("ratings after down: %d", n)
	}
	if n := count(`SELECT count(*) FROM lists`); n != 1 {
		t.Errorf("lists after down: %d", n)
	}
	gooseTo(t, db, true, 10)
	if n := count(`SELECT count(*) FROM lists WHERE crew_id IS NULL`); n != 1 {
		t.Errorf("lists after up again: %d", n)
	}
}
