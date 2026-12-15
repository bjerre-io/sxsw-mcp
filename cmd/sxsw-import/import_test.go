package main

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/fixtures"
	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
)

func lite(t *testing.T, extra string) *sql.DB {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "d1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(fixtures.D1 + extra); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestImport(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var out bytes.Buffer
	if err := Import(ctx, lite(t, ""), pool, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	t.Log("\n" + out.String())
	if strings.Contains(out.String(), "MISMATCH") {
		t.Fatal("mismatch")
	}
	var local bool
	var start string
	var at string
	pool.QueryRow(ctx, `SELECT austin_local FROM artists WHERE name = 'The Velvet Comets'`).Scan(&local)
	pool.QueryRow(ctx, `SELECT start_time::text FROM parties WHERE source_key = 'comet-day'`).Scan(&start)
	pool.QueryRow(ctx, `SELECT to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS') FROM artists LIMIT 1`).Scan(&at)
	if !local || start != "14:00:00" || at != "2026-12-12 03:39:27" {
		t.Fatalf("conversion: austin_local=%v start=%q updated_at=%q", local, start, at)
	}
	// A second import into the now non-empty database is refused.
	if err := Import(ctx, lite(t, ""), pool, &out); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("second import: %v", err)
	}
}

func TestImportRefusesBadValues(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	bad := `INSERT INTO artists (year, name, announced) VALUES (2027, 'Vague Band', 'spring');`
	err = Import(ctx, lite(t, bad), pool, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "announced") {
		t.Fatalf("want an error naming the column, got %v", err)
	}
	var n int
	pool.QueryRow(ctx, "SELECT count(*) FROM artists").Scan(&n)
	if n != 0 {
		t.Fatalf("partial import left %d rows", n)
	}
}
