package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

func gooseTo(t *testing.T, db *sql.DB, up bool, version int64) {
	t.Helper()
	goose.SetBaseFS(migrations)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	var err error
	if up {
		err = goose.UpToContext(context.Background(), db, "migrations", version)
	} else {
		err = goose.DownToContext(context.Background(), db, "migrations", version)
	}
	if err != nil {
		t.Fatalf("goose to %d: %v", version, err)
	}
}

// TestSoundMigration: 00006 applies over data written under 00005, takes sound rows
// and refuses bad ones, and its Down leaves the 00005 schema (and data) as it was.
func TestSoundMigration(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()

	gooseTo(t, db, true, 5)
	exec := func(q string, args ...any) error {
		_, err := pool.Exec(ctx, q, args...)
		return err
	}
	must := func(q string, args ...any) {
		t.Helper()
		if err := exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	must(`INSERT INTO artists (year, name, hometown, genre) VALUES
	      (2027, 'The Velvet Comets', 'Austin, TX', 'Indie Rock'), (2027, 'Marigold Static', 'Leeds', 'Shoegaze')`)
	must(`INSERT INTO artist_similar (artist_id, source, other_name, weight)
	      SELECT id, 'lastfm', 'Marigold Static', 0.8 FROM artists WHERE name = 'The Velvet Comets'`)
	must(`INSERT INTO artist_tags (artist_id, source, tag, weight)
	      SELECT id, 'lastfm', 'shoegaze', 1 FROM artists WHERE name = 'Marigold Static'`)

	gooseTo(t, db, true, 6) // not 00007: its seed rows would clash with the rows below

	var a, b int64
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = 'The Velvet Comets'`).Scan(&a)
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = 'Marigold Static'`).Scan(&b)
	emb := make([]float32, 1280)
	for i := range emb {
		emb[i] = float32(i%7) / 7
	}

	// rows the worker and the vote will write
	must(`INSERT INTO artist_sound (artist_id, model_set, clips, status, tempo_feel, tempo_min, tempo_max, lufs, lra,
	        danceability, voice, approachability, engagement, moods, instruments, styles, styles_unsure, embedding, spread)
	      VALUES ($1, 'effnet-bsdynamic-1 / heads-1 / essentia 2.1b6', 3, 'ok', 'fast', 120, 172, -8.5, 6.1,
	        0.4, 0.9, 0.3, 0.6, '[{"name": "dark", "score": 0.2}]', '[{"name": "guitar", "score": 0.5}]',
	        '[{"genre": "Rock", "style": "Post-Punk", "score": 0.31}]', false, $2, 0.12)`, a, emb)
	must(`INSERT INTO artist_sound_tracks (artist_id, source, track_id, title, bpm, bpm_conf, key, mode, lufs, top_style)
	      VALUES ($1, 'deezer', '123', 'Comet Tail', 172, 3.1, 'A', 'minor', -8, 'Rock---Post-Punk'),
	             ($1, 'itunes', '987', 'Slow Burn', 120, 2.0, 'Bb', 'major', -9, 'Rock---Indie Rock')`, a)
	must(`INSERT INTO artist_sound (artist_id, model_set, clips, status) VALUES ($1, 'm', 0, 'no_identity')`, b)
	must(`INSERT INTO artist_similar (artist_id, source, other_name, weight, rank) VALUES ($1, 'sound', 'Marigold Static', 0.83, 1)`, a)
	must(`INSERT INTO artist_genre (artist_id, genre, style, source, confidence, disputed, candidates)
	      VALUES ($1, 'Rock', 'Post-Punk', 'vote', 0.52, true, '[{"genre": "Rock", "style": "Post-Punk", "score": 0.52}]')`, a)
	must(`INSERT INTO tag_style_map (tag, genre, style) VALUES ('post-punk', 'Rock', 'Post-Punk'),
	      ('neo soul', 'Funk / Soul', 'Neo Soul'), ('alternative', 'Rock', NULL), ('seen live', NULL, NULL)`)

	// a person's style survives a vote run: the upsert the vote uses keeps genre and style
	must(`UPDATE artist_genre SET genre = 'Electronic', style = 'Dream Pop', source = 'person', confidence = NULL WHERE artist_id = $1`, a)
	must(`INSERT INTO artist_genre (artist_id, genre, style, source, confidence, disputed, candidates)
	      VALUES ($1, 'Rock', 'Post-Punk', 'vote', 0.6, false, '[]')
	      ON CONFLICT (artist_id) DO UPDATE SET candidates = excluded.candidates, disputed = excluded.disputed,
	        genre = CASE WHEN artist_genre.source = 'person' THEN artist_genre.genre ELSE excluded.genre END,
	        style = CASE WHEN artist_genre.source = 'person' THEN artist_genre.style ELSE excluded.style END`, a)
	var style string
	pool.QueryRow(ctx, `SELECT style FROM artist_genre WHERE artist_id = $1`, a).Scan(&style)
	if style != "Dream Pop" {
		t.Fatalf("person's style overwritten: %q", style)
	}

	for _, bad := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO artist_sound (artist_id, model_set, clips, status, embedding) VALUES ($1, 'm', 1, 'too_few_clips', $2)
		  ON CONFLICT (artist_id) DO UPDATE SET embedding = excluded.embedding`, []any{b, emb[:1279]}},
		{`UPDATE artist_sound SET status = 'ok', clips = 1 WHERE artist_id = $1`, []any{a}},
		{`UPDATE artist_sound SET tempo_feel = 'brisk' WHERE artist_id = $1`, []any{a}},
		{`UPDATE artist_sound SET danceability = 1.5 WHERE artist_id = $1`, []any{a}},
		{`UPDATE artist_sound SET moods = '{"dark": 0.2}' WHERE artist_id = $1`, []any{a}},
		{`INSERT INTO artist_sound_tracks (artist_id, source, track_id, title) VALUES ($1, 'spotify', '1', 'x')`, []any{a}},
		{`INSERT INTO artist_similar (artist_id, source, other_name, weight) VALUES ($1, 'sound', 'Someone', 0.7)`, []any{b}},
		{`INSERT INTO artist_similar (artist_id, source, other_name, weight, rank) VALUES ($1, 'vibes', 'Someone', 0.7, 1)`, []any{b}},
		{`INSERT INTO artist_genre (artist_id, genre, source) VALUES ($1, 'Indie', 'vote')`, []any{b}},
		{`INSERT INTO artist_genre (artist_id, genre, source) VALUES ($1, 'Rock', 'routine')`, []any{b}},
		{`INSERT INTO tag_style_map (tag, genre) VALUES ('Post-Rock', 'Rock')`, nil},
		{`INSERT INTO tag_style_map (tag, genre, style) VALUES ('odd', NULL, 'Post-Punk')`, nil},
	} {
		if err := exec(bad.q, bad.args...); err == nil {
			t.Fatalf("accepted: %s", bad.q)
		}
	}

	// cascade
	must(`DELETE FROM artists WHERE id = $1`, b)
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM artist_sound WHERE artist_id = $1`, b).Scan(&n)
	if n != 0 {
		t.Fatal("artist_sound not deleted with its artist")
	}

	// the read role sees the new tables
	if err := pgxReadAs(ctx, pool, `SELECT count(*) FROM artist_sound, tag_style_map, artist_genre, artist_sound_tracks`); err != nil {
		t.Fatalf("sxsw_read: %v", err)
	}

	// Down: back to 00005, listener edges kept, sound gone
	gooseTo(t, db, false, 5)
	var sound, listener int
	pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE source = 'sound'), count(*) FILTER (WHERE source = 'lastfm') FROM artist_similar`).Scan(&sound, &listener)
	if sound != 0 || listener != 1 {
		t.Fatalf("after down: %d sound, %d lastfm edges", sound, listener)
	}
	if err := exec(`SELECT 1 FROM artist_sound`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("artist_sound after down: %v", err)
	}
	if err := exec(`INSERT INTO artist_similar (artist_id, source, other_name, weight) VALUES ($1, 'sound', 'x', 0.5)`, a); err == nil {
		t.Fatal("source sound accepted after down")
	}
	// and up again
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
}

func pgxReadAs(ctx context.Context, pool *pgxpool.Pool, q string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE sxsw_read"); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, q)
	return err
}
