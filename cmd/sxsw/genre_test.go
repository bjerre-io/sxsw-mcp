package main

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestGenre: a sound result updates the artist's style vote; set_artist_genre settles
// it, a vote run keeps it and refreshes its candidates, clear gives the vote back;
// bad genres and styles and read-only callers are refused.
func TestGenre(t *testing.T) {
	srv, pool := setup(t)
	ctx := context.Background()
	var static int64
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = 'Marigold Static'`).Scan(&static)
	// Marigold Static: listed Shoegaze; its sound says Darkwave
	res := okResult(emb(1, 0))
	res["styles"] = []map[string]any{{"genre": "Electronic", "style": "Darkwave", "score": 0.35}, {"genre": "Rock", "style": "Shoegaze", "score": 0.1}}
	code, m := doJSON(t, nil, "POST", srv.URL+"/sxsw/api/v1/sound/"+strconv.FormatInt(static, 10), soundToken(t), res)
	if code != 200 {
		t.Fatalf("post: %d %v", code, m)
	}
	g, _ := m["genre"].(map[string]any)
	if g == nil || g["genre"] != "Electronic" || g["disputed"] != true || g["source"] != "vote" {
		t.Fatalf("sound result's genre: %v", m)
	}
	var stored string
	pool.QueryRow(ctx, `SELECT style FROM artist_genre WHERE artist_id = $1`, static).Scan(&stored)
	if stored != "Darkwave" {
		t.Fatalf("artist_genre style %q", stored)
	}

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
	refused := func(s *mcp.ClientSession, args map[string]any, want string) {
		t.Helper()
		out, isErr := call(t, s, "set_artist_genre", args)
		if !isErr || !strings.Contains(out["error"].(string), want) {
			t.Fatalf("%v: %v", args, out)
		}
	}
	refused(r, map[string]any{"artist_id": static, "genre": "Jazz", "style": "Fusion"}, "sxsw-write")
	refused(w, map[string]any{"artist_id": static, "genre": "Jazz", "style": "Shoegaze Deluxe"}, "unknown Discogs style")
	refused(w, map[string]any{"artist_id": static, "genre": "Jazz", "style": "Shoegaze"}, "under Rock")
	refused(w, map[string]any{"artist_id": static, "genre": "Indie"}, "unknown Discogs genre")
	refused(w, map[string]any{"artist_id": static}, "genre is required")
	refused(w, map[string]any{"year": 2027, "name": "Nobody", "genre": "Rock"}, "no such artist")

	out := ok(w, "set_artist_genre", map[string]any{"year": 2027, "name": "Marigold Static", "genre": "jazz", "style": "fusion", "note": "by ear"})
	g = out["genre"].(map[string]any)
	if g["genre"] != "Jazz" || g["style"] != "Fusion" || g["source"] != "person" || g["confidence"] != nil || g["note"] != "by ear" {
		t.Fatalf("set: %v", out)
	}
	// a vote run keeps the person's style and refreshes the candidates
	pool.Exec(ctx, `UPDATE artist_genre SET candidates = '[]' WHERE artist_id = $1`, static)
	run := ok(w, "start_enrichment", map[string]any{"year": 2027, "what": "genres"})
	if run["done"] != true {
		t.Fatalf("genres run: %v", run)
	}
	src := ok(r, "artist_sources", map[string]any{"year": 2027, "name": "Marigold Static"})
	g = src["genre"].(map[string]any)
	if g["style"] != "Fusion" || g["source"] != "person" || len(g["top_candidates"].([]any)) != 2 || g["disputed"] != true {
		t.Fatalf("after vote run: %v", g)
	}
	if voted := g["voted"].([]any); len(voted) != 2 || voted[0] != "sound" || voted[1] != "sxsw" {
		t.Fatalf("voted: %v", g["voted"])
	}
	// clear: the vote takes over again
	out = ok(w, "set_artist_genre", map[string]any{"artist_id": static, "clear": true})
	if g = out["genre"].(map[string]any); out["cleared"] != true || g["source"] != "vote" || g["style"] != "Darkwave" {
		t.Fatalf("clear: %v", out)
	}
	// Indie Rock text alone: The Velvet Comets get Rock / Indie Rock from the run
	src = ok(r, "artist_sources", map[string]any{"year": 2027, "name": "The Velvet Comets"})
	if g, _ := src["genre"].(map[string]any); g == nil || g["style"] != "Indie Rock" || g["confidence"] != 1.0 {
		t.Fatalf("Velvet Comets: %v", src["genre"])
	}
}
