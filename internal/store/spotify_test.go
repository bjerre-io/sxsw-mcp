package store

import (
	"context"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// TestSpotifyMigration: 00020 takes who the acts are in Spotify from the links that are
// there, holds what a playlist's address looks like, and its Down leaves the links.
func TestSpotifyMigration(t *testing.T) {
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
	gooseTo(t, db, true, 19)
	must(`INSERT INTO artists (year, name) VALUES (2027, 'A'), (2027, 'B'), (2027, 'C'), (2027, 'D')`)
	must(`INSERT INTO artist_links (artist_id, site, url) SELECT id, 'spotify', 'https://open.spotify.com/' ||
		CASE name WHEN 'A' THEN 'artist/' || repeat('a', 22) WHEN 'B' THEN 'intl-de/artist/' || repeat('b', 22) || '?si=1' ELSE 'user/somebody' END FROM artists WHERE name <> 'D'`)
	gooseTo(t, db, true, 20)

	var ids string
	pool.QueryRow(ctx, `SELECT string_agg(concat_ws(' ', a.name, left(external_id, 2), length(external_id), match, how), ', ' ORDER BY a.name) FROM artist_ids JOIN artists a ON a.id = artist_id`).Scan(&ids)
	if ids != "A aa 22 match mb-link, B bb 22 match mb-link" {
		t.Errorf("ids: %q", ids)
	}
	must(`INSERT INTO artist_playlists (artist_id, url, spotify_artist) SELECT id, 'https://open.spotify.com/playlist/' || repeat('p', 22), 'x' FROM artists WHERE name = 'A'`)
	must(`INSERT INTO artist_playlists (artist_id) SELECT id FROM artists WHERE name = 'B'`)
	for name, q := range map[string]string{
		"another address":  `UPDATE artist_playlists SET url = 'https://example.org/playlist/' || repeat('p', 22) WHERE url IS NOT NULL`,
		"nobody's":         `UPDATE artist_playlists SET spotify_artist = NULL WHERE url IS NOT NULL`,
		"a second look-up": `INSERT INTO artist_playlists (artist_id) SELECT id FROM artists WHERE name = 'A'`,
	} {
		if _, err := pool.Exec(ctx, q); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	gooseTo(t, db, false, 19)
	var left string
	pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM artist_links) || ' ' || (SELECT count(*) FROM artist_ids)`).Scan(&left)
	if left != "3 0" {
		t.Errorf("after down: %q", left)
	}
	gooseTo(t, db, true, 20)
}
