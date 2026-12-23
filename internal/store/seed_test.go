package store

import (
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

const (
	seedCSV       = "seed/tag_style_map.csv"
	seedStyles    = "seed/discogs_styles.txt"
	seedMigration = "migrations/00007_tag_style_map_seed.sql"
)

type seedRow struct{ tag, genre, style, note string }

func readSeed(t *testing.T) []seedRow {
	t.Helper()
	f, err := os.Open(seedCSV)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) < 2 || !slices.Equal(recs[0], []string{"tag", "genre", "style", "note"}) {
		t.Fatalf("%s: bad header or empty", seedCSV)
	}
	var rows []seedRow
	for _, r := range recs[1:] {
		rows = append(rows, seedRow{r[0], r[1], r[2], r[3]})
	}
	return rows
}

func sqlLit(s string) string {
	if s == "" {
		return "NULL"
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// renderSeedMigration is the migration generated from the CSV.
func renderSeedMigration(rows []seedRow) string {
	var vals []string
	for _, r := range rows {
		vals = append(vals, fmt.Sprintf("  (%s, %s, %s, %s)", sqlLit(r.tag), sqlLit(r.genre), sqlLit(r.style), sqlLit(r.note)))
	}
	v := strings.Join(vals, ",\n")
	return `-- +goose Up
-- Seed tag_style_map from the 2027 lineup's SXSW genre texts (split on "/" and ",")
-- and MusicBrainz tags, plus a few tags expected from Last.fm.
-- Generated from internal/store/seed/tag_style_map.csv (see seed/README.md); edit the CSV
-- and regenerate. Rows already in the table are kept (hand edits survive).
INSERT INTO tag_style_map (tag, genre, style, note) VALUES
` + v + `
ON CONFLICT (tag) DO NOTHING;

-- +goose Down
-- Remove only seed rows still equal to the seed.
DELETE FROM tag_style_map m USING (VALUES
` + v + `
) AS s (tag, genre, style, note)
WHERE m.tag = s.tag AND m.genre IS NOT DISTINCT FROM s.genre AND m.style IS NOT DISTINCT FROM s.style
  AND m.note IS NOT DISTINCT FROM s.note;
`
}

// TestTagStyleMapSeed: the CSV is well formed, every style is one of the sound model's
// classes, and migration 00007 is the CSV (UPDATE_SEED=1 rewrites the migration).
func TestTagStyleMapSeed(t *testing.T) {
	rows := readSeed(t)
	b, err := os.ReadFile(seedStyles)
	if err != nil {
		t.Fatal(err)
	}
	pairs, genres := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		g, _, ok := strings.Cut(l, "---")
		if !ok {
			t.Fatalf("%s: bad class %q", seedStyles, l)
		}
		pairs[l], genres[g] = true, true
	}
	if len(pairs) != 400 || len(genres) != 15 {
		t.Fatalf("%s: %d classes, %d genres; want 400, 15", seedStyles, len(pairs), len(genres))
	}
	for i, r := range rows {
		switch {
		case r.tag == "" || r.tag != strings.ToLower(strings.TrimSpace(r.tag)):
			t.Errorf("tag %q: not lower case and trimmed", r.tag)
		case i > 0 && rows[i-1].tag >= r.tag:
			t.Errorf("tag %q: not sorted or duplicate", r.tag)
		case r.genre == "" && r.style != "":
			t.Errorf("tag %q: style without genre", r.tag)
		case r.genre != "" && !genres[r.genre]:
			t.Errorf("tag %q: genre %q is not a Discogs genre", r.tag, r.genre)
		case r.style != "" && !pairs[r.genre+"---"+r.style]:
			t.Errorf("tag %q: %s---%s is not one of the model's styles", r.tag, r.genre, r.style)
		}
	}
	want := renderSeedMigration(rows)
	if os.Getenv("UPDATE_SEED") != "" {
		if err := os.WriteFile(seedMigration, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(seedMigration)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s differs from %s; regenerate with UPDATE_SEED=1 go test ./internal/store -run TestTagStyleMapSeed", seedMigration, seedCSV)
	}
}

// TestTagStyleMapSeedMigration: 00007 loads every row, keeps rows edited by hand
// on the way up and down, and its Down removes only unchanged seed rows.
func TestTagStyleMapSeedMigration(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	rows := readSeed(t)
	count := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM tag_style_map`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	gooseTo(t, db, true, 6)
	if _, err := pool.Exec(ctx, `INSERT INTO tag_style_map (tag, genre, style, note) VALUES ('shoegaze', 'Rock', 'Dream Pop', 'mine')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != len(rows) {
		t.Fatalf("%d rows after up, want %d", n, len(rows))
	}
	var style string
	pool.QueryRow(ctx, `SELECT style FROM tag_style_map WHERE tag = 'shoegaze'`).Scan(&style)
	if style != "Dream Pop" {
		t.Fatalf("hand-kept row overwritten: %q", style)
	}
	if _, err := pool.Exec(ctx, `UPDATE tag_style_map SET style = NULL WHERE tag = 'post-punk';
	  INSERT INTO tag_style_map (tag, genre) VALUES ('zz added', 'Pop')`); err != nil {
		t.Fatal(err)
	}

	gooseTo(t, db, false, 6)
	var tags []string
	r, err := pool.Query(ctx, `SELECT tag FROM tag_style_map ORDER BY tag`)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var s string
		r.Scan(&s)
		tags = append(tags, s)
	}
	if !slices.Equal(tags, []string{"post-punk", "shoegaze", "zz added"}) {
		t.Fatalf("after down: %v", tags)
	}
}
