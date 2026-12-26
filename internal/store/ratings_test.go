package store

import (
	"context"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// TestRatingWithoutTriage: 00024 takes stars or a note alone, and nothing empty; its Down
// keeps what has a triage.
func TestRatingWithoutTriage(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	do := func(q string) error { _, err := pool.Exec(ctx, q); return err }
	gooseTo(t, db, true, 24)
	for q, ok := range map[string]bool{
		`INSERT INTO ratings (sub, kind, item_id, triage) VALUES ('u', 'artist', 1, 'must')`:   true,
		`INSERT INTO ratings (sub, kind, item_id, stars) VALUES ('u', 'artist', 2, 4)`:         true,
		`INSERT INTO ratings (sub, kind, item_id, note) VALUES ('u', 'artist', 3, 'hm')`:       true,
		`INSERT INTO ratings (sub, kind, item_id) VALUES ('u', 'artist', 4)`:                   false,
		`INSERT INTO ratings (sub, kind, item_id, triage) VALUES ('u', 'artist', 5, 'maybe!')`: false,
	} {
		if err := do(q); (err == nil) != ok {
			t.Errorf("%s: %v", q, err)
		}
	}
	gooseTo(t, db, false, 23)
	var left string
	if err := pool.QueryRow(ctx, `SELECT string_agg(item_id || triage, ' ') FROM ratings`).Scan(&left); err != nil || left != "1must" {
		t.Errorf("left: %q %v", left, err)
	}
	gooseTo(t, db, true, 24)
}
