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

// TestCrewsMigration: 00009 applies over lists that are there, holds the rules of crews,
// keeps them from the query tool's role, and its Down leaves the lists.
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
	gooseTo(t, db, true, 9)

	must(`INSERT INTO crews (name, created_by) VALUES ('Us', 'u1'), ('Them', 'u3')`)
	must(`INSERT INTO crew_members (crew_id, sub, display_name) VALUES (1, 'u1', 'Ann'), (1, 'u2', 'Ben')`)
	must(`INSERT INTO crew_invites (token_hash, crew_id, created_by, expires) VALUES (sha256('a'), 1, 'u1', now())`)
	must(`UPDATE lists SET crew_id = 1`)
	for name, q := range map[string]string{
		"a second crew":    `INSERT INTO crew_members (crew_id, sub, display_name) VALUES (2, 'u1', 'Ann')`,
		"no name":          `INSERT INTO crew_members (crew_id, sub, display_name) VALUES (2, 'u3', ' ')`,
		"nobody":           `INSERT INTO crew_members (crew_id, sub, display_name) VALUES (2, '', 'x')`,
		"crew without one": `INSERT INTO crews (name, created_by) VALUES ('', 'u1')`,
		"token as text":    `INSERT INTO crew_invites (token_hash, crew_id, created_by, expires) VALUES ('abc', 1, 'u1', now())`,
		"unknown crew":     `UPDATE lists SET crew_id = 99`,
	} {
		if _, err := pool.Exec(ctx, q); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for _, table := range []string{"crews", "crew_members", "crew_invites", "lists"} {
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
	if n := count(`SELECT (SELECT count(*) FROM crew_members) + (SELECT count(*) FROM crew_invites)`); n != 0 {
		t.Errorf("%d rows of a deleted crew", n)
	}
	gooseTo(t, db, false, 8)
	if n := count(`SELECT count(*) FROM lists`); n != 1 {
		t.Errorf("lists after down: %d", n)
	}
	gooseTo(t, db, true, 9)
	if n := count(`SELECT count(*) FROM lists WHERE crew_id IS NULL`); n != 1 {
		t.Errorf("lists after up again: %d", n)
	}
}
