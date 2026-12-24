package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/lounge"
	"github.com/bjerre-io/sxsw-mcp/internal/lounge/loungetest"
	"github.com/golang-jwt/jwt/v5"
)

var theTV = map[string]*loungetest.TV{} // by test

// testTV is the TV client with a pretend TV.
func testTV(t *testing.T, ctx context.Context, log *slog.Logger) *lounge.Service {
	tv := &loungetest.TV{}
	theTV[t.Name()] = tv
	srv := httptest.NewServer(tv)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	s := lounge.New(ctx, &http.Client{}, log)
	s.Base, s.Wait = srv.URL, 500*time.Millisecond
	return s
}

// TVs (docver sxsw-web, changes/first-version.md "Playing on the TV").
func TestTVs(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	tv := theTV[t.Name()]
	who := func(sub string) string { return webToken(t, jwt.MapClaims{"sub": sub}) }
	ann, ben := who("u1"), who("u2")
	want := func(code int, tok, method, path string, body any) map[string]any {
		t.Helper()
		got, m := send(t, srv, method, path, tok, body)
		if got != code {
			t.Fatalf("%s %s %v: %d %v, want %d", method, path, body, got, m, code)
		}
		if strings.Contains(mustJSON(m), "SECRET") {
			t.Fatalf("%s %s gives away a secret: %v", method, path, m)
		}
		return m
	}
	var ada, bram int64
	if err := pool.QueryRow(context.Background(), `SELECT (SELECT id FROM artists WHERE name = 'Ada Post' AND year = 2027), (SELECT id FROM artists WHERE name = 'Bram Punk' AND year = 2027)`).Scan(&ada, &bram); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DELETE FROM artist_videos`,
		fmt.Sprintf(`INSERT INTO artist_videos (artist_id, video_id, kind, rank, how, hidden) VALUES
			(%d, 'liveliveliv', 'live', 1, 'search', false), (%[1]d, 'firstfirstf', 'popular', 1, 'search', false), (%[1]d, 'hiddenhidde', 'popular', 2, 'search', true)`, ada)} {
		if _, err := pool.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}

	want(400, ann, "POST", "/me/tvs", j{"code": "111111111111", "name": "Living room"})
	want(400, ann, "POST", "/me/tvs", j{"code": loungetest.Code, "name": " "})
	path := fmt.Sprintf("/me/tvs/%v", want(201, ann, "POST", "/me/tvs", j{"code": loungetest.Code, "name": "Living room"})["id"])
	want(201, ann, "POST", "/me/tvs", j{"code": loungetest.Code, "name": "Den"}) // the same TV: renamed
	if got := mustJSON(want(200, ann, "GET", "/me/tvs", nil)); strings.Count(got, `"id"`) != 1 || !strings.Contains(got, `"mine":true,"name":"Den"`) {
		t.Fatalf("tvs: %s", got)
	}

	play := func(tok string, artist int64, video string) map[string]any {
		return j{"artist_id": artist, "video_id": video}
	}
	if got := want(200, ann, "GET", path, nil)["now"]; got != nil {
		t.Fatalf("now: %v", got)
	}
	want(200, ann, "POST", path+"/play", play(ann, ada, ""))
	if v, _ := tv.On(); v != "firstfirstf" {
		t.Fatalf("on the TV: %s", v)
	}
	want(200, ann, "POST", path+"/play", play(ann, ada, "liveliveliv"))
	want(204, ann, "POST", path+"/pause", nil)
	if v, st := tv.On(); v != "liveliveliv" || st != "2" {
		t.Fatalf("on the TV: %s %s", v, st)
	}
	want(204, ann, "POST", path+"/resume", nil)
	// Only an act's stored videos that are not hidden.
	want(404, ann, "POST", path+"/play", play(ann, ada, "hiddenhidde"))
	want(404, ann, "POST", path+"/play", play(ann, bram, "liveliveliv"))
	want(404, ann, "POST", path+"/play", play(ann, bram, ""))

	// Somebody else can't, until they are in the crew; and only the owner forgets it.
	for _, x := range [][2]string{{"GET", ""}, {"POST", "/play"}, {"POST", "/pause"}, {"DELETE", ""}} {
		want(404, ben, x[0], path+x[1], play(ben, ada, ""))
	}
	want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
	want(204, ben, "POST", "/me/crew/join", j{"token": want(201, ann, "POST", "/me/crew/invites", nil)["token"], "as": "Ben"})
	if got := mustJSON(want(200, ben, "GET", "/me/tvs", nil)); !strings.Contains(got, `"mine":false,"name":"Den"`) {
		t.Fatalf("tvs: %s", got)
	}
	want(200, ben, "POST", path+"/play", play(ben, ada, ""))
	want(404, ben, "DELETE", path, nil)

	// YouTube closed on the TV.
	tv.Off(true)
	if m := want(409, ben, "POST", path+"/play", play(ben, ada, "")); m["error"] != "tv_silent" {
		t.Fatalf("silent: %v", m)
	}
	tv.Off(false)
	want(204, ben, "DELETE", "/me/crew", nil)
	want(404, ben, "POST", path+"/play", play(ben, ada, ""))
	want(204, ann, "DELETE", path, nil)
	want(404, ann, "GET", path, nil)
}
