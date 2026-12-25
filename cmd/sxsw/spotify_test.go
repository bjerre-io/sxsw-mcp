package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The "This Is" playlist of an act (docver sxsw-web, changes/spotify.md): looked up by the
// routine, judged by the server, linked in the app, and a person's answer above all.
func TestSpotifyPlaylists(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	ctx := context.Background()
	reader := webToken(t, nil)
	r, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	w, err := connect(t, srv, token(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}}, key))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ok := func(s *mcp.ClientSession, name string, args map[string]any) map[string]any {
		t.Helper()
		out, isErr := call(t, s, name, args)
		if isErr {
			t.Fatalf("%s: %v", name, out["error"])
		}
		return out
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := func(c string) string { return strings.Repeat(c, 22) }
	playlist := func(pl, artist, name string, titles ...string) map[string]any {
		songs := []map[string]any{}
		for _, x := range titles {
			songs = append(songs, map[string]any{"title": x, "artists": []map[string]any{{"name": name, "id": "spotify:artist:" + artist}}})
		}
		return map[string]any{"playlist": "https://open.spotify.com/playlist/" + pl + "?si=1", "name": "This Is " + name, "made_by": "Spotify", "songs": songs}
	}
	record := func(playlists ...map[string]any) string {
		t.Helper()
		if playlists == nil {
			playlists = []map[string]any{}
		}
		return ok(w, "record_spotify", map[string]any{"year": 2027, "name": "Ada Post", "playlists": playlists})["playlist"].(string)
	}
	settle := func(match string, artist any) {
		t.Helper()
		ok(w, "set_artist_id", map[string]any{"year": 2027, "name": "Ada Post", "source": "spotify", "match": match, "external_id": artist})
	}
	var ada int64
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = 'Ada Post'`).Scan(&ada)
	links := func() string {
		t.Helper()
		code, _, m := get(t, srv, fmt.Sprintf("%s/artists/%d", apiV1, ada), reader)
		if code != 200 {
			t.Fatalf("card: %d %v", code, m)
		}
		var out []string
		for _, l := range m["links"].([]any) {
			x := l.(map[string]any)
			if strings.HasPrefix(x["site"].(string), "spotify") {
				out = append(out, x["site"].(string)+" "+strings.TrimPrefix(x["url"].(string), "https://open.spotify.com/"))
			}
		}
		return strings.Join(out, ", ")
	}
	due := func() (there bool) {
		t.Helper()
		todo := ok(r, "spotify_todo", map[string]any{"year": 2027, "limit": 200})
		if int(todo["due"].(float64)) != len(todo["artists"].([]any)) {
			t.Fatalf("due %v, listed %d", todo["due"], len(todo["artists"].([]any)))
		}
		for _, x := range todo["artists"].([]any) {
			there = there || x.(map[string]any)["name"] == "Ada Post"
		}
		return there
	}
	review := func() string { return mustJSON(ok(r, "identity_review", map[string]any{"year": 2027})["to_settle"]) }
	check := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	exec(`DELETE FROM artist_videos WHERE artist_id = $1`, ada)
	exec(`INSERT INTO artist_videos (artist_id, video_id, kind, title, how) VALUES ($1, 'sssssssssss', 'sxsw', 'Ada Post - Paper Boat (Official Video)', 'sxsw-playlist'),
		($1, 'fffffffffff', 'popular', 'Ada Post - Found By Name', 'search')`, ada)

	// The work list has the songs we are sure of.
	if todo := mustJSON(ok(r, "spotify_todo", map[string]any{"year": 2027, "limit": 200})); !strings.Contains(todo, `"songs":["Paper Boat"]`) {
		t.Errorf("todo: %s", todo)
	}
	// The name alone: kept for a person, not linked.
	if out := record(playlist(id("a"), id("A"), "Ada Post", "Something", "Found By Name")); !strings.HasPrefix(out, "uncertain") {
		t.Errorf("the name alone: %s", out)
	}
	check("links, unsure", links(), "")
	if s := review(); !strings.Contains(s, id("A")) || !strings.Contains(s, id("a")) {
		t.Errorf("review: %s", s)
	}
	if due() {
		t.Error("looked up today, and due")
	}
	// A person says yes: linked at once, and no longer to settle.
	settle("match", "https://open.spotify.com/artist/"+id("A"))
	check("links, settled", links(), "spotify_playlist playlist/"+id("a")+", spotify artist/"+id("A"))
	if s := review(); strings.Contains(s, id("A")) {
		t.Errorf("review after settling: %s", s)
	}
	// Another one: that playlist is not theirs, so look again; the routine can't change the answer.
	settle("match", id("B"))
	check("links, another artist", links(), "spotify artist/"+id("B"))
	if !due() {
		t.Error("another artist: not due")
	}
	if out := record(playlist(id("a"), id("A"), "Ada Post", "Paper Boat")); out != "none" {
		t.Errorf("not the settled artist: %s", out)
	}
	check("links, still the person's", links(), "spotify artist/"+id("B"))
	record(playlist(id("a"), id("A"), "Ada Post", "Paper Boat"), playlist(id("b"), id("B"), "Ada Post", "Another"))
	check("links, theirs of two", links(), "spotify_playlist playlist/"+id("b")+", spotify artist/"+id("B"))
	// None of them: no link, also not MusicBrainz's, and no more looking.
	exec(`INSERT INTO artist_links (artist_id, site, url) VALUES ($1, 'spotify', 'https://open.spotify.com/artist/' || $2)`, ada, id("C"))
	settle("not_found", nil)
	check("links, none", links(), "")
	if due() {
		t.Error("a person said none, and it is due")
	}
	if out := record(playlist(id("a"), id("A"), "Ada Post", "Paper Boat")); out != "none" {
		t.Errorf("a person said none: %s", out)
	}
	check("links, still none", links(), "")

	// Without a person: the name and a song will do, and a playlist that is gone goes.
	exec(`DELETE FROM artist_ids WHERE artist_id = $1 AND source = 'spotify'`, ada)
	exec(`DELETE FROM artist_links WHERE artist_id = $1`, ada)
	record(playlist(id("a"), id("A"), "ADA POST", "paper boat - Remastered"))
	check("links, by a song", links(), "spotify_playlist playlist/"+id("a")+", spotify artist/"+id("A"))
	record()
	check("links, playlist gone", links(), "spotify artist/"+id("A"))
	exec(`UPDATE artist_playlists SET checked = current_date - 31 WHERE artist_id = $1`, ada)
	if !due() {
		t.Error("31 days old, and not due")
	}

	// Refused: readers, other addresses, songs that don't tell whose they are.
	good := playlist(id("a"), id("A"), "Ada Post", "Paper Boat")
	if out, isErr := call(t, r, "record_spotify", map[string]any{"year": 2027, "name": "Ada Post", "playlists": []map[string]any{good}}); !isErr {
		t.Errorf("a reader recorded: %v", out)
	}
	bad := func(change func(p map[string]any)) {
		t.Helper()
		p := playlist(id("a"), id("A"), "Ada Post", "Paper Boat")
		change(p)
		if out, isErr := call(t, w, "record_spotify", map[string]any{"year": 2027, "name": "Ada Post", "playlists": []map[string]any{p}}); !isErr {
			t.Errorf("accepted %v: %v", p, out)
		}
	}
	bad(func(p map[string]any) { p["playlist"] = "https://evil.example/playlist/" + id("a") })
	bad(func(p map[string]any) { p["songs"] = []map[string]any{} })
	bad(func(p map[string]any) { p["songs"] = []map[string]any{{"title": "x", "artists": []map[string]any{}}} })
	bad(func(p map[string]any) {
		p["songs"] = []map[string]any{{"title": "x", "artists": []map[string]any{{"name": "Ada Post", "id": "Ada"}}}}
	})
	for _, x := range []any{nil, "https://open.spotify.com/playlist/" + id("a")} {
		if out, isErr := call(t, w, "set_artist_id", map[string]any{"year": 2027, "name": "Ada Post", "source": "spotify", "match": "match", "external_id": x}); !isErr {
			t.Errorf("settled on %v: %v", x, out)
		}
	}
}
