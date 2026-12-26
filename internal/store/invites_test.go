package store

import (
	"context"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// TestInvitesByAddress: 00023 keeps the links that are there, holds its rules, and its Down
// leaves the links and no address.
func TestInvitesByAddress(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	do := func(q string) error { _, err := pool.Exec(ctx, q); return err }
	must := func(q string) {
		t.Helper()
		if err := do(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	gooseTo(t, db, true, 22)
	must(`INSERT INTO crews (name, created_by) VALUES ('Us', 'u1')`)
	link := `INSERT INTO crew_invites (token_hash, crew_id, created_by, expires) VALUES (sha256('a'), 1, 'u1', now())`
	must(link)
	gooseTo(t, db, true, 23)
	must(`INSERT INTO crew_invites (email, crew_id, created_by, expires) VALUES ('ben@example.com', 1, 'u1', now())`)
	for name, q := range map[string]string{
		"the same link":    link,
		"the same address": `INSERT INTO crew_invites (email, crew_id, created_by, expires) VALUES ('ben@example.com', 1, 'u2', now())`,
		"capitals":         `INSERT INTO crew_invites (email, crew_id, created_by, expires) VALUES ('Cy@example.com', 1, 'u1', now())`,
		"neither":          `INSERT INTO crew_invites (crew_id, created_by, expires) VALUES (1, 'u1', now())`,
		"both":             `INSERT INTO crew_invites (token_hash, email, crew_id, created_by, expires) VALUES (sha256('b'), 'cy@example.com', 1, 'u1', now())`,
	} {
		if do(q) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	gooseTo(t, db, false, 22)
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM crew_invites WHERE token_hash = sha256('a')`).Scan(&n); err != nil || n != 1 {
		t.Errorf("links left: %d %v", n, err)
	}
	if do(link) == nil {
		t.Error("the same link was accepted after Down")
	}
	gooseTo(t, db, true, 23)
}
