package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// Listening deeper (docver sxsw-web, changes/listen-deeper.md): an act's links, and
// dropping a wrong clip.
func TestClipsAndLinks(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	ctx := context.Background()
	reader := webToken(t, nil)
	writer := webToken(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}})
	var ada int64
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = 'Ada Post'`).Scan(&ada)
	for _, q := range []string{
		`INSERT INTO artist_links (artist_id, site, url) VALUES ($1, 'site', 'https://ada.example/'), ($1, 'spotify', 'https://open.spotify.com/artist/ada')`,
		`INSERT INTO artist_ids (artist_id, source, external_id, match) VALUES ($1, 'youtube', 'UCada', 'match'), ($1, 'deezer', '42', 'uncertain')`,
	} {
		if _, err := pool.Exec(ctx, q, ada); err != nil {
			t.Fatal(err)
		}
	}
	card := func() map[string]any {
		t.Helper()
		code, _, m := get(t, srv, fmt.Sprintf("%s/artists/%d", apiV1, ada), reader)
		if code != 200 {
			t.Fatalf("card: %d %v", code, m)
		}
		return m
	}
	// Places to listen first; an uncertain identity gives no link.
	want := `[{"site":"spotify","url":"https://open.spotify.com/artist/ada"},{"site":"youtube","url":"https://www.youtube.com/channel/UCada"},{"site":"site","url":"https://ada.example/"}]`
	if got := mustJSON(card()["links"]); got != want {
		t.Errorf("links: %s", got)
	}

	clip := fmt.Sprintf("/artists/%d/videos/", ada)
	for _, c := range []struct {
		what, tok, id string
		code          int
	}{
		{"a reader", reader, "bbbbbbbbbbb", 403},
		{"a clip the act doesn't have", writer, "ccccccccccc", 404},
		{"a writer", writer, "bbbbbbbbbbb", 204},
	} {
		if code, m := send(t, srv, "DELETE", clip+c.id, c.tok, nil); code != c.code {
			t.Errorf("%s: %d %v, want %d", c.what, code, m, c.code)
		}
	}
	if v := card()["videos"].([]any); len(v) != 0 {
		t.Errorf("clips after hiding: %v", v)
	}
	var hidden bool
	pool.QueryRow(ctx, `SELECT hidden FROM artist_videos WHERE artist_id = $1 AND video_id = 'bbbbbbbbbbb'`, ada).Scan(&hidden)
	if !hidden {
		t.Error("the clip is not remembered as hidden, so it could come back")
	}
}
