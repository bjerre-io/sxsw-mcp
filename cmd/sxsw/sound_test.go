package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const modelSet = "effnet-bsdynamic-1 / heads-1 / essentia 2.1b6"

func soundToken(t *testing.T) string {
	return webToken(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}})
}

// doJSON sends a request with an optional JSON body through client (nil: default)
// and decodes the JSON answer.
func doJSON(t *testing.T, client *http.Client, method, url, tok string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var m map[string]any
	json.NewDecoder(res.Body).Decode(&m)
	return res.StatusCode, m
}

// seedSound: S1-S5 with a Deezer match, S6 with Last.fm top tracks only, S7 with
// nothing (like the two fixture artists). Returns name -> id.
func seedSound(t *testing.T, pool *pgxpool.Pool) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	ids := map[string]int64{}
	for i := 1; i <= 7; i++ {
		name := "S" + strconv.Itoa(i)
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO artists (year, name, country) VALUES (2027, $1, 'UK') RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[name] = id
		if i <= 5 {
			if _, err := pool.Exec(ctx, `INSERT INTO artist_ids (artist_id, source, external_id, match) VALUES ($1, 'deezer', $2, 'match')`,
				id, strconv.Itoa(1000+i)); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO artist_top_tracks (artist_id, source, rank, title) VALUES ($1, 'deezer', 1, 'Song A'), ($1, 'deezer', 2, 'Song B')`, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO artist_top_tracks (artist_id, source, rank, title) VALUES ($1, 'lastfm', 1, 'Only Song')`, ids["S6"]); err != nil {
		t.Fatal(err)
	}
	// An uncertain Deezer identity is no identity.
	if _, err := pool.Exec(ctx, `INSERT INTO artist_ids (artist_id, source, external_id, match) VALUES ($1, 'deezer', '99', 'uncertain')`, ids["S7"]); err != nil {
		t.Fatal(err)
	}
	return ids
}

// emb: a 1280-float embedding pointing along (x, y) in the first two dimensions.
func emb(x, y float32) []float32 {
	e := make([]float32, 1280)
	e[0], e[1] = x, y
	return e
}

func okResult(e []float32) map[string]any {
	return map[string]any{
		"model_set": modelSet, "status": "ok", "clips": 2,
		"tempo_feel": "fast", "tempo_min": 128.5, "tempo_max": 141, "lufs": -8.2, "lra": 5.1,
		"danceability": 0.9, "voice": 0.8, "approachability": 0.4, "engagement": 0.6,
		"moods":       []map[string]any{{"name": "energetic", "score": 0.3}},
		"instruments": []map[string]any{{"name": "guitar", "score": 0.5}},
		"styles":      []map[string]any{{"genre": "Rock", "style": "Post-Punk", "score": 0.31}},
		"embedding":   e, "spread": 0.12,
		"tracks": []map[string]any{
			{"source": "deezer", "track_id": "1", "title": "Song A", "bpm": 128.5, "bpm_conf": 3.2, "key": "A", "mode": "minor", "lufs": -8, "top_style": "Rock---Post-Punk"},
			{"source": "deezer", "track_id": "2", "title": "Song B", "bpm": 141},
		},
	}
}

func oneClip() map[string]any {
	return map[string]any{"model_set": modelSet, "status": "too_few_clips", "clips": 1, "embedding": emb(1, 0),
		"tracks": []map[string]any{{"source": "itunes", "track_id": "77", "title": "Song A"}}}
}

func todoNames(t *testing.T, m map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	arts, _ := m["artists"].([]any)
	for _, a := range arts {
		a := a.(map[string]any)
		out[a["name"].(string)] = a["reason"].(string)
	}
	return out
}

func TestSoundTodo(t *testing.T) {
	srv, pool := setup(t)
	ids := seedSound(t, pool)
	ctx := context.Background()
	tok := soundToken(t)
	base := srv.URL + "/sxsw/api/v1/sound/"

	code, m := doJSON(t, nil, "GET", base+"todo?year=2027", tok, nil)
	if code != 200 {
		t.Fatalf("todo: %d %v", code, m)
	}
	got := todoNames(t, m)
	if len(got) != 6 || got["S1"] != "never" || got["S6"] != "never" {
		t.Fatalf("todo: %s", mustJSON(m))
	}
	// S7 (an uncertain identity only) and the two fixture artists have nothing to analyse.
	if m["due"].(float64) != 6 || m["without_source"].(float64) != 3 || m["rule"] == "" {
		t.Fatalf("counts: %s", mustJSON(m))
	}
	for _, a := range m["artists"].([]any) {
		a := a.(map[string]any)
		switch a["name"] {
		case "S1":
			if a["deezer_id"] != "1001" || a["top_tracks_source"] != "deezer" || mustJSON(a["top_tracks"]) != `["Song A","Song B"]` || a["country"] != "UK" {
				t.Errorf("S1: %v", a)
			}
		case "S6":
			if a["deezer_id"] != nil || a["top_tracks_source"] != "lastfm" || mustJSON(a["top_tracks"]) != `["Only Song"]` {
				t.Errorf("S6: %v", a)
			}
		}
	}
	// Latest year by default, and limit.
	if _, m := doJSON(t, nil, "GET", base+"todo?limit=2", tok, nil); m["year"].(float64) != 2027 || len(m["artists"].([]any)) != 2 || m["due"].(float64) != 6 {
		t.Fatalf("default year, limit: %s", mustJSON(m))
	}

	// Posting a result makes it not due.
	post := func(name string, body map[string]any) (int, map[string]any) {
		return doJSON(t, nil, "POST", base+strconv.FormatInt(ids[name], 10), tok, body)
	}
	if code, m := post("S1", okResult(emb(1, 0))); code != 200 {
		t.Fatalf("post S1: %d %v", code, m)
	}
	if code, m := post("S5", oneClip()); code != 200 {
		t.Fatalf("post S5: %d %v", code, m)
	}
	_, m = doJSON(t, nil, "GET", base+"todo?year=2027", tok, nil)
	if got := todoNames(t, m); len(got) != 4 || got["S1"] != "" || got["S5"] != "" {
		t.Fatalf("after posting: %s", mustJSON(m))
	}
	var tracks int
	pool.QueryRow(ctx, `SELECT count(*) FROM artist_sound_tracks WHERE artist_id = $1`, ids["S1"]).Scan(&tracks)
	if tracks != 2 {
		t.Fatalf("tracks stored: %d", tracks)
	}

	due := func() map[string]string {
		_, m := doJSON(t, nil, "GET", base+"todo?year=2027", tok, nil)
		return todoNames(t, m)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Top tracks retaken (the weekly enrichment) with the same titles: not due.
	exec(`UPDATE artist_sound SET analysed = now() - interval '2 days' WHERE artist_id = $1`, ids["S1"])
	exec(`UPDATE artist_top_tracks SET taken = current_date WHERE artist_id = $1`, ids["S1"])
	if r := due()["S1"]; r != "" {
		t.Fatalf("same titles retaken: %q", r)
	}
	// A skipped title (live) in the top five: not due. A new title: due.
	exec(`INSERT INTO artist_top_tracks (artist_id, source, rank, title) VALUES ($1, 'deezer', 3, 'Song A (Live)')`, ids["S1"])
	if r := due()["S1"]; r != "" {
		t.Fatalf("live track: %q", r)
	}
	exec(`INSERT INTO artist_top_tracks (artist_id, source, rank, title) VALUES ($1, 'deezer', 4, 'Brand New')`, ids["S1"])
	if r := due()["S1"]; r != "tracks_changed" {
		t.Fatalf("new top track: %q", r)
	}
	// ... unless taken the day it was analysed (or before).
	exec(`UPDATE artist_sound SET analysed = now() WHERE artist_id = $1`, ids["S1"])
	if r := due()["S1"]; r != "" {
		t.Fatalf("analysed after the tracks: %q", r)
	}
	// Stale after 90 days.
	exec(`UPDATE artist_sound SET analysed = now() - interval '91 days' WHERE artist_id = $1`, ids["S1"])
	if r := due()["S1"]; r != "stale" {
		t.Fatalf("91 days: %q", r)
	}
	// too_few_clips: retried after 30 days, not before.
	exec(`UPDATE artist_sound SET analysed = now() - interval '10 days' WHERE artist_id = $1`, ids["S5"])
	if r := due()["S5"]; r != "" {
		t.Fatalf("too_few_clips 10 days: %q", r)
	}
	exec(`UPDATE artist_sound SET analysed = now() - interval '31 days' WHERE artist_id = $1`, ids["S5"])
	if r := due()["S5"]; r != "retry" {
		t.Fatalf("too_few_clips 31 days: %q", r)
	}
	// no_identity, and then a Deezer identity appears.
	if code, m := post("S6", map[string]any{"model_set": modelSet, "status": "no_identity", "clips": 0}); code != 200 {
		t.Fatalf("no_identity: %d %v", code, m)
	}
	if r := due()["S6"]; r != "" {
		t.Fatalf("no_identity just posted: %q", r)
	}
	exec(`INSERT INTO artist_ids (artist_id, source, external_id, match, how) VALUES ($1, 'deezer', '6006', 'uncertain', 'person')`, ids["S6"])
	if r := due()["S6"]; r != "identity_found" {
		t.Fatalf("identity settled by a person: %q", r)
	}
}

func TestSoundValidation(t *testing.T) {
	srv, pool := setup(t)
	ids := seedSound(t, pool)
	ctx := context.Background()
	tok := soundToken(t)
	url := func(name string) string { return srv.URL + "/sxsw/api/v1/sound/" + strconv.FormatInt(ids[name], 10) }

	with := func(k string, v any) map[string]any {
		b := okResult(emb(1, 0))
		if v == nil {
			delete(b, k)
		} else {
			b[k] = v
		}
		return b
	}
	for name, body := range map[string]map[string]any{
		"short embedding":     with("embedding", emb(1, 0)[:1279]),
		"zero embedding":      with("embedding", make([]float32, 1280)),
		"no embedding for ok": with("embedding", nil),
		"ok with one clip":    with("clips", 1),
		"clips vs tracks":     with("clips", 3),
		"no model_set":        with("model_set", " "),
		"bad status":          with("status", "great"),
		"score above 1":       with("danceability", 1.5),
		"mood score":          with("moods", []map[string]any{{"name": "dark", "score": -0.1}}),
		"style without genre": with("styles", []map[string]any{{"style": "Post-Punk", "score": 0.2}}),
		"unknown field":       with("bpm", 120),
		"bad tempo_feel":      with("tempo_feel", "brisk"),
		"bad track source":    with("tracks", []map[string]any{{"source": "spotify", "track_id": "1", "title": "x"}, {"source": "deezer", "track_id": "2", "title": "y"}}),
		"no_identity clips":   {"model_set": modelSet, "status": "no_identity", "clips": 1, "tracks": []map[string]any{{"source": "deezer", "track_id": "1", "title": "x"}}},
		"too_few with two":    {"model_set": modelSet, "status": "too_few_clips", "clips": 2},
	} {
		if code, m := doJSON(t, nil, "POST", url("S1"), tok, body); code != 400 || m["error"] != "invalid_request" {
			t.Errorf("%s: %d %v", name, code, m)
		}
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM artist_sound`).Scan(&n)
	if n != 0 {
		t.Fatalf("a refused result was stored: %d rows", n)
	}
	if code, _ := doJSON(t, nil, "POST", srv.URL+"/sxsw/api/v1/sound/999999", tok, okResult(emb(1, 0))); code != 404 {
		t.Errorf("unknown artist: %d", code)
	}
	if code, _ := doJSON(t, nil, "POST", srv.URL+"/sxsw/api/v1/sound/abc", tok, okResult(emb(1, 0))); code != 400 {
		t.Errorf("bad id: %d", code)
	}

	// A different model_set: 409 while the year has ok rows of another; the replace
	// flag drops them (they become due again).
	for _, name := range []string{"S1", "S2"} {
		if code, m := doJSON(t, nil, "POST", url(name), tok, okResult(emb(1, 0.1))); code != 200 {
			t.Fatalf("%s: %d %v", name, code, m)
		}
	}
	other := okResult(emb(0, 1))
	other["model_set"] = "effnet-bsdynamic-2 / heads-2 / essentia 2.1b7"
	code, m := doJSON(t, nil, "POST", url("S3"), tok, other)
	if code != 409 || m["error"] != "model_set_conflict" || mustJSON(m["model_sets"]) != `["`+modelSet+`"]` {
		t.Fatalf("other model_set: %d %v", code, m)
	}
	// Re-posting the only artist of a model set is no conflict with itself: S1 alone
	// with the new set still conflicts with S2.
	if code, _ := doJSON(t, nil, "POST", url("S1"), tok, other); code != 409 {
		t.Fatalf("S1 with the new set while S2 has the old: %d", code)
	}
	other["replace_model_set"] = true
	code, m = doJSON(t, nil, "POST", url("S3"), tok, other)
	if code != 200 || m["replaced"].(float64) != 2 {
		t.Fatalf("replace: %d %v", code, m)
	}
	var sets []string
	pool.QueryRow(ctx, `SELECT array_agg(DISTINCT model_set) FROM artist_sound`).Scan(&sets)
	if len(sets) != 1 || sets[0] != other["model_set"] {
		t.Fatalf("model sets after replace: %v", sets)
	}
	pool.QueryRow(ctx, `SELECT count(*) FROM artist_sound_tracks WHERE artist_id = ANY($1)`, []int64{ids["S1"], ids["S2"]}).Scan(&n)
	if n != 0 {
		t.Fatalf("replaced artists kept their tracks: %d", n)
	}
	_, m = doJSON(t, nil, "GET", srv.URL+"/sxsw/api/v1/sound/todo?year=2027", tok, nil)
	if got := todoNames(t, m); got["S1"] != "never" || got["S2"] != "never" || got["S3"] != "" {
		t.Fatalf("after replace: %v", got)
	}
}

func TestSoundNeighbours(t *testing.T) {
	srv, pool := setup(t)
	ids := seedSound(t, pool)
	ctx := context.Background()
	tok := soundToken(t)
	vecs := map[string][]float32{"S1": emb(1, 0), "S2": emb(0.9, 0.2), "S3": emb(0.5, 0.5), "S4": emb(0, 1), "S6": emb(0.7, 0.6)}
	post := func(name string, body map[string]any) {
		t.Helper()
		if code, m := doJSON(t, nil, "POST", srv.URL+"/sxsw/api/v1/sound/"+strconv.FormatInt(ids[name], 10), tok, body); code != 200 {
			t.Fatalf("post %s: %d %v", name, code, m)
		}
	}
	for _, n := range []string{"S1", "S2", "S3", "S4"} {
		post(n, okResult(vecs[n]))
	}
	post("S5", oneClip()) // points the same way as S1, but one clip: no neighbours

	cos := func(a, b []float32) float64 {
		var d, na, nb float64
		for i := range a {
			d += float64(a[i]) * float64(b[i])
			na += float64(a[i]) * float64(a[i])
			nb += float64(b[i]) * float64(b[i])
		}
		return d / math.Sqrt(na*nb)
	}
	check := func(names []string) {
		t.Helper()
		for _, me := range names {
			rows, err := pool.Query(ctx, `SELECT other_name, weight, rank FROM artist_similar
				WHERE artist_id = $1 AND source = 'sound' ORDER BY rank`, ids[me])
			if err != nil {
				t.Fatal(err)
			}
			var others []string
			var ranks []int
			for rows.Next() {
				var o string
				var w float32
				var r int
				rows.Scan(&o, &w, &r)
				others, ranks = append(others, o), append(ranks, r)
				if want := math.Max(0, cos(vecs[me], vecs[o])); math.Abs(float64(w)-want) > 1e-4 {
					t.Errorf("%s -> %s: weight %v, want %v", me, o, w, want)
				}
			}
			rows.Close()
			// The others, nearest first.
			var want []string
			for _, o := range names {
				if o != me {
					want = append(want, o)
				}
			}
			slices.SortStableFunc(want, func(a, b string) int {
				ca, cb := cos(vecs[me], vecs[a]), cos(vecs[me], vecs[b])
				switch {
				case ca > cb:
					return -1
				case ca < cb:
					return 1
				}
				return 0
			})
			if strings.Join(others, ",") != strings.Join(want, ",") {
				t.Errorf("%s: neighbours %v, want %v", me, others, want)
			}
			for i, r := range ranks {
				if r != i+1 {
					t.Errorf("%s: ranks %v", me, ranks)
					break
				}
			}
		}
		var n int
		pool.QueryRow(ctx, `SELECT count(*) FROM artist_similar WHERE source = 'sound' AND (artist_id = $1 OR other_name = 'S5')`, ids["S5"]).Scan(&n)
		if n != 0 {
			t.Errorf("the one-clip artist has %d sound edges", n)
		}
		pool.QueryRow(ctx, `SELECT count(*) FROM artist_similar s JOIN artists a ON a.id = s.artist_id WHERE s.source = 'sound' AND s.other_name = a.name`).Scan(&n)
		if n != 0 {
			t.Errorf("%d edges to the artist itself", n)
		}
		pool.QueryRow(ctx, `SELECT count(*) FROM artist_similar WHERE source = 'sound'`).Scan(&n)
		if n != len(names)*(len(names)-1) {
			t.Errorf("edges: %d, want %d", n, len(names)*(len(names)-1))
		}
	}
	check([]string{"S1", "S2", "S3", "S4"})

	// A new artist: recomputed for everyone.
	post("S6", okResult(vecs["S6"]))
	check([]string{"S1", "S2", "S3", "S4", "S6"})

	// An artist that drops to too_few_clips loses its edges, and nobody points to it.
	post("S4", oneClip())
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM artist_similar WHERE source = 'sound' AND (artist_id = $1 OR other_name = 'S4')`, ids["S4"]).Scan(&n)
	if n != 0 {
		t.Fatalf("S4 after too_few_clips: %d edges", n)
	}
	// Listener edges are left alone.
	if _, err := pool.Exec(ctx, `INSERT INTO artist_similar (artist_id, source, other_name, weight) VALUES ($1, 'lastfm', 'S2', 0.5)`, ids["S1"]); err != nil {
		t.Fatal(err)
	}
	post("S4", okResult(vecs["S4"]))
	pool.QueryRow(ctx, `SELECT count(*) FROM artist_similar WHERE source = 'lastfm'`).Scan(&n)
	if n != 1 {
		t.Fatalf("lastfm edges: %d", n)
	}
}

func TestSoundAuthAndSocket(t *testing.T) {
	srv, pool, snd := setupSound(t)
	seedSound(t, pool)
	path := srv.URL + "/sxsw/api/v1/sound/todo?year=2027"

	// Token API: the write group, todo included.
	if code, _ := doJSON(t, nil, "GET", path, "", nil); code != 401 {
		t.Errorf("no token: %d", code)
	}
	if code, m := doJSON(t, nil, "GET", path, webToken(t, nil), nil); code != 403 || m["error"] != "insufficient_scope" {
		t.Errorf("read-only token: %d %v", code, m)
	}
	if code, _ := doJSON(t, nil, "GET", path, soundToken(t), nil); code != 200 {
		t.Errorf("write token: %d", code)
	}
	// The read API is unchanged for a read token.
	if code, _, _ := get(t, srv, "/sxsw/api/v1/years", webToken(t, nil)); code != 200 {
		t.Errorf("years: %d", code)
	}

	dir, err := os.MkdirTemp("", "snd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "sound.sock")
	// A stale socket file is replaced; any other file is refused.
	if l, err := net.Listen("unix", sockPath); err == nil {
		l.(*net.UnixListener).SetUnlinkOnClose(false)
		l.Close()
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	open := func(uids string) *http.Client {
		t.Helper()
		sock, err := soundSocket(snd, sockPath, uids, "", log)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { sock.Close(context.Background()) })
		return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
		}}}
	}
	c := open("")
	if fi, err := os.Stat(sockPath); err != nil || fi.Mode().Perm() != 0o660 || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket mode: %v %v", fi.Mode(), err)
	}
	code, m := doJSON(t, c, "GET", "http://sound/v1/sound/todo?year=2027", "", nil)
	if code != 200 || m["due"].(float64) != 6 {
		t.Fatalf("socket without token: %d %v", code, m)
	}
	if code, _ := doJSON(t, c, "GET", "http://sound/v1/years", "", nil); code != 404 {
		t.Errorf("socket serves the read API: %d", code)
	}
	c.CloseIdleConnections()

	// Restart with an allowed uid that isn't ours: refused. With ours: served.
	other := strconv.Itoa(os.Getuid() + 1)
	c = open(other + ", 0")
	if code, m := doJSON(t, c, "GET", "http://sound/v1/sound/todo?year=2027", "", nil); code != 403 {
		t.Fatalf("other user: %d %v", code, m)
	}
	c.CloseIdleConnections()
	c = open(other + "," + strconv.Itoa(os.Getuid()))
	if code, _ := doJSON(t, c, "GET", "http://sound/v1/sound/todo?year=2027", "", nil); code != 200 {
		t.Fatalf("our uid allowed: %d", code)
	}
	c.CloseIdleConnections()

	if _, err := soundSocket(snd, sockPath, "abc", "", log); err == nil {
		t.Error("bad uid accepted")
	}
	plain := filepath.Join(dir, "plain")
	os.WriteFile(plain, nil, 0o600)
	if _, err := soundSocket(snd, plain, "", "", log); err == nil {
		t.Error("replaced a plain file")
	}
}

func TestSoundWaitAndRuns(t *testing.T) {
	srv, pool, snd := setupSound(t)
	seedSound(t, pool)
	tok := soundToken(t)
	base := srv.URL + "/sxsw/api/v1/sound/"

	start := time.Now()
	if code, m := doJSON(t, nil, "GET", base+"wait?timeout=0.2", tok, nil); code != 200 || m["run"] != false {
		t.Fatalf("wait, nothing asked: %d %v", code, m)
	}
	if time.Since(start) < 150*time.Millisecond {
		t.Fatal("wait returned before the timeout")
	}

	w, err := connect(t, srv, token(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}}, key))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, isErr := call(t, r, "start_enrichment", map[string]any{"year": 2027, "what": "sound"}); !isErr {
		t.Fatal("start_enrichment sound without the write group")
	}
	out, isErr := call(t, w, "start_enrichment", map[string]any{"what": "sound"})
	if isErr || out["requested"] != true || out["year"].(float64) != 2027 {
		t.Fatalf("start_enrichment sound: %v", out)
	}
	st, _ := call(t, r, "enrichment_status", map[string]any{})
	sb := st["sound"].(map[string]any)
	if sb["run_request"].(map[string]any)["pending"] != true || sb["due"].(float64) != 6 || sb["without_source"].(float64) != 3 || sb["analysed"].(float64) != 0 {
		t.Fatalf("status before the worker: %s", mustJSON(sb))
	}
	if st["status"].(map[string]any)["running"] == true {
		t.Fatal("what=sound started Go enrichment")
	}
	if code, m := doJSON(t, nil, "GET", base+"wait?timeout=5", tok, nil); code != 200 || m["run"] != true || m["year"].(float64) != 2027 {
		t.Fatalf("wait after the request: %d %v", code, m)
	}
	// Handed out once.
	if _, m := doJSON(t, nil, "GET", base+"wait?timeout=0.1", tok, nil); m["run"] != false {
		t.Fatalf("second wait: %v", m)
	}
	// A waiting worker is woken.
	done := make(chan map[string]any)
	go func() {
		_, m := doJSON(t, nil, "GET", base+"wait?timeout=10", tok, nil)
		done <- m
	}()
	time.Sleep(100 * time.Millisecond)
	snd.Request(2026)
	select {
	case m := <-done:
		if m["run"] != true || m["year"].(float64) != 2026 {
			t.Fatalf("woken: %v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a waiting worker wasn't woken")
	}
	if code, _ := doJSON(t, nil, "GET", base+"wait?timeout=x", tok, nil); code != 400 {
		t.Errorf("bad timeout: %d", code)
	}

	// The run report.
	if code, m := doJSON(t, nil, "POST", base+"runs", tok, map[string]any{"year": 2027, "analysed": 5, "errors": 1, "notes": "one preview 403"}); code != 200 || m["id"] == nil {
		t.Fatalf("runs: %d %v", code, m)
	}
	if code, _ := doJSON(t, nil, "POST", base+"runs", tok, map[string]any{"year": 2027, "analysed": -1}); code != 400 {
		t.Errorf("negative analysed: %d", code)
	}
	st, _ = call(t, r, "enrichment_status", map[string]any{})
	sb = st["sound"].(map[string]any)
	ll := sb["last_logged"].(map[string]any)
	if ll["analysed"].(float64) != 5 || ll["errors"].(float64) != 1 || !strings.Contains(ll["notes"].(string), "one preview 403") ||
		sb["run_request"].(map[string]any)["pending"] != false {
		t.Fatalf("status after the run: %s", mustJSON(sb))
	}
	if out, isErr := call(t, w, "start_enrichment", map[string]any{"what": "everything"}); !isErr {
		t.Fatalf("bad what: %v", out)
	}
}
