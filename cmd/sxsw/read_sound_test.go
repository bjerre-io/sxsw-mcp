package main

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// seedReadSound: S1-S4 ok (S1 and S2 close, S4 near both, S3 apart), S5 one clip,
// S6 ok under another model_set (written directly), S2 listener-similar to S1, and
// listening figures, tags and a video for S1.
func seedReadSound(t *testing.T, srv *httptest.Server, pool *pgxpool.Pool) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	ids := seedSound(t, pool)
	tok := soundToken(t)
	post := func(name string, body map[string]any) {
		t.Helper()
		if code, m := doJSON(t, nil, "POST", srv.URL+"/sxsw/api/v1/sound/"+strconv.FormatInt(ids[name], 10), tok, body); code != 200 {
			t.Fatalf("post %s: %d %v", name, code, m)
		}
	}
	s1 := okResult(emb(1, 0))
	s1["moods"] = []map[string]any{{"name": "dark", "score": 0.3}, {"name": "energetic", "score": 0.2}, {"name": "sad", "score": 0.1}}
	s1["instruments"] = []map[string]any{{"name": "voice", "score": 0.6}, {"name": "electricguitar", "score": 0.5}}
	post("S1", s1)
	post("S2", okResult(emb(1, 0.1)))
	post("S3", okResult(emb(0, 1)))
	post("S4", okResult(emb(0.9, 0.2)))
	post("S5", oneClip())
	for _, q := range []string{
		`INSERT INTO artist_sound (artist_id, model_set, clips, status, embedding) VALUES ($1, 'other-model', 2, 'ok', $2)`,
	} {
		if _, err := pool.Exec(ctx, q, ids["S6"], emb(1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO artist_similar (artist_id, source, other_name, weight) VALUES ($1, 'lastfm', 's2', 0.5), ($1, 'deezer', 'Nobody Here', 0.4)`,
		`INSERT INTO artist_stats (artist_id, source, taken, listeners, plays, fans) VALUES
		 ($1, 'lastfm', '2026-12-01', 900, 9000, NULL), ($1, 'lastfm', '2026-12-20', 1000, 12000, NULL),
		 ($1, 'deezer', '2026-12-20', NULL, NULL, 345)`,
		`INSERT INTO artist_tags (artist_id, source, tag, weight) VALUES ($1, 'lastfm', 'post-punk', 1), ($1, 'lastfm', 'british', 0.4), ($1, 'musicbrainz', 'rock', 1)`,
		`INSERT INTO artist_videos (artist_id, kind, rank, video_id, title, how) VALUES ($1, 'popular', 1, 'abcdefghijk', 'Song A', 'search')`,
		`UPDATE artists SET hometown = 'Leeds', showcase_venue = 'Hall B', latest_release = 'First EP', latest_release_date = '2026', notes = 'secret' WHERE id = $1`,
	} {
		if _, err := pool.Exec(ctx, q, ids["S1"]); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return ids
}

func TestArtistSoundTools(t *testing.T) {
	srv, pool := setup(t)
	ids := seedReadSound(t, srv, pool)
	s, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ok := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out, isErr := call(t, s, name, args)
		if isErr {
			t.Fatalf("%s: %v", name, out["error"])
		}
		return out
	}

	out := ok("artist_sound", map[string]any{"year": 2027, "name": "S1"})
	snd := out["sound"].(map[string]any)
	if snd["status"] != "ok" || snd["model_set"] != modelSet || snd["clips"].(float64) != 2 || snd["tempo_feel"] != "fast" ||
		snd["lufs"].(float64) != -8.2 || snd["voice"].(float64) != 0.8 || snd["embedding"] != nil {
		t.Fatalf("sound: %s", mustJSON(snd))
	}
	if line := snd["line"]; line != "mostly fast (129-141 BPM), loud, dark/energetic, guitar-driven, sung" {
		t.Fatalf("line: %q", line)
	}
	if st := snd["styles"].([]any); len(st) != 1 || st[0].(map[string]any)["style"] != "Post-Punk" {
		t.Fatalf("styles: %v", st)
	}
	tracks := out["tracks"].([]any)
	if len(tracks) != 2 {
		t.Fatalf("tracks: %v", tracks)
	}
	if tr := tracks[0].(map[string]any); tr["title"] != "Song A" || tr["bpm"].(float64) != 128.5 || tr["key"] != "A" ||
		tr["mode"] != "minor" || tr["top_style"] != "Rock---Post-Punk" || tr["source"] != "deezer" {
		t.Fatalf("track: %v", tr)
	}
	if g, _ := out["genre"].(map[string]any); g == nil || g["genre"] != "Rock" || g["style"] != "Post-Punk" {
		t.Fatalf("genre: %v", out["genre"])
	}
	nb := out["neighbours"].([]any)
	if len(nb) != 3 {
		t.Fatalf("neighbours (S6 is another model_set, S5 one clip): %s", mustJSON(nb))
	}
	first := nb[0].(map[string]any)
	if first["name"] != "S2" || first["rank"].(float64) != 1 || first["listener_similar"] != true ||
		first["artist_id"].(float64) != float64(ids["S2"]) || first["cosine"].(float64) < 0.99 {
		t.Fatalf("first neighbour: %v", first)
	}
	if n := nb[1].(map[string]any); n["name"] != "S4" || n["listener_similar"] != false {
		t.Fatalf("second neighbour: %v", n)
	}
	// S2 is listener-similar to S1 from S1's side; it shows from S2's side too
	out = ok("artist_sound", map[string]any{"artist_id": ids["S2"]})
	if n := out["neighbours"].([]any)[0].(map[string]any); n["name"] != "S1" || n["listener_similar"] != true {
		t.Fatalf("S2's first neighbour: %v", n)
	}

	src := ok("artist_sources", map[string]any{"year": 2027, "name": "S1"})
	if ss, _ := src["sound"].(map[string]any); ss == nil || ss["status"] != "ok" || !strings.HasPrefix(ss["line"].(string), "mostly fast") {
		t.Fatalf("artist_sources sound: %v", src["sound"])
	}
	out = ok("artist_sound", map[string]any{"artist_id": ids["S5"]})
	if snd := out["sound"].(map[string]any); snd["status"] != "too_few_clips" || snd["clips"].(float64) != 1 || snd["line"] != "" {
		t.Fatalf("S5 sound: %v", snd)
	}
	if nb := out["neighbours"].([]any); len(nb) != 0 {
		t.Fatalf("S5 neighbours: %v", nb)
	}
	out = ok("artist_sound", map[string]any{"artist_id": ids["S7"]})
	if out["sound"] != nil || out["note"] == nil {
		t.Fatalf("not analysed: %v", out)
	}

	// sounds_like: one artist gives its stored neighbours
	out = ok("sounds_like", map[string]any{"artist": "S1", "year": 2027, "limit": 2})
	like := out["like"].([]any)
	if len(like) != 2 || like[0].(map[string]any)["name"] != "S2" || like[1].(map[string]any)["name"] != "S4" {
		t.Fatalf("sounds_like S1: %s", mustJSON(out))
	}
	// two artists (and one of another model_set): the mean of S1 and S3, inputs left out
	out = ok("sounds_like", map[string]any{"artists": []string{"S1", "S3", "S6"}})
	like = out["like"].([]any)
	var names []string
	for _, l := range like {
		names = append(names, l.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "S4,S2" || out["model_set"] != modelSet || out["year"].(float64) != 2027 {
		t.Fatalf("sounds_like S1+S3: %s", mustJSON(out))
	}
	if c := like[0].(map[string]any)["cosine"].(float64); c < 0.84 || c > 0.85 {
		t.Fatalf("cosine S4: %v", c)
	}
	in := out["inputs"].([]any)
	if s6 := in[2].(map[string]any); s6["used"] != false || !strings.Contains(s6["why"].(string), "model_set") {
		t.Fatalf("S6 input: %v", s6)
	}
	if s1 := in[0].(map[string]any); s1["used"] != true {
		t.Fatalf("S1 input: %v", s1)
	}
	for args, want := range map[string]map[string]any{
		"at most 5":         {"artists": []string{"S1", "S2", "S3", "S4", "S5", "S6"}},
		"give artist":       {},
		"no such artist":    {"artists": []string{"S1", "Nobody"}},
		"not more than one": {"artists": []string{"S1"}, "artist": "S2"},
	} {
		out, isErr := call(t, s, "sounds_like", want)
		if !isErr || !strings.Contains(out["error"].(string), args) {
			t.Errorf("%v: %v", want, out)
		}
	}
}

func TestArtistCardAndFacets(t *testing.T) {
	srv, pool := setup(t)
	ids := seedReadSound(t, srv, pool)
	ctx := context.Background()
	tok := webToken(t, nil)
	path := "/sxsw/api/v1/artists/" + strconv.FormatInt(ids["S1"], 10)

	if code, _, _ := get(t, srv, path, ""); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _, m := get(t, srv, "/sxsw/api/v1/artists/999999", tok); code != 404 || m["error"] != "not_found" {
		t.Fatalf("unknown: %d %v", code, m)
	}
	if code, _, _ := get(t, srv, "/sxsw/api/v1/artists/x", tok); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
	code, h, m := get(t, srv, path, tok)
	if code != 200 || h.Get("Cache-Control") != "private, max-age=60" {
		t.Fatalf("card: %d %v", code, m)
	}
	for _, k := range []string{"notes", "source", "source_key"} {
		if _, ok := m[k]; ok {
			t.Errorf("card has %s", k)
		}
	}
	if m["name"] != "S1" || m["year"].(float64) != 2027 || m["country"] != "UK" || m["hometown"] != "Leeds" ||
		m["showcase"].(map[string]any)["venue"] != "Hall B" || m["latest_release"].(map[string]any)["title"] != "First EP" ||
		m["upcoming_release"] != nil {
		t.Fatalf("facts: %s", mustJSON(m))
	}
	lis := m["listening"].(map[string]any)
	lf, dz := lis["lastfm"].(map[string]any), lis["deezer"].(map[string]any)
	if lf["listeners"].(float64) != 1000 || lf["plays"].(float64) != 12000 || lf["fans"] != nil || dz["fans"].(float64) != 345 {
		t.Fatalf("listening: %s", mustJSON(lis))
	}
	if _, mixed := dz["listeners"]; mixed {
		t.Fatalf("deezer has listeners: %v", dz)
	}
	if _, mixed := lf["fans"]; mixed {
		t.Fatalf("lastfm has fans: %v", lf)
	}
	tags := m["tags"].(map[string]any)
	if lt := tags["lastfm"].([]any); len(lt) != 2 || lt[0].(map[string]any)["tag"] != "post-punk" || len(tags["musicbrainz"].([]any)) != 1 {
		t.Fatalf("tags: %v", tags)
	}
	sim := m["similar_in_lineup"].([]any)
	if len(sim) != 1 || sim[0].(map[string]any)["name"] != "S2" || sim[0].(map[string]any)["artist_id"].(float64) != float64(ids["S2"]) {
		t.Fatalf("similar in lineup (not Nobody Here): %v", sim)
	}
	if st, _ := m["style"].(map[string]any); st == nil || st["style"] != "Post-Punk" {
		t.Fatalf("style: %v", m["style"])
	}
	snd, _ := m["sound"].(map[string]any)
	if snd == nil || snd["line"] != "mostly fast (129-141 BPM), loud, dark/energetic, guitar-driven, sung" || snd["embedding"] != nil {
		t.Fatalf("sound: %v", m["sound"])
	}
	if nb := m["sound_neighbours"].([]any); len(nb) != 3 || nb[0].(map[string]any)["listener_similar"] != true {
		t.Fatalf("sound neighbours: %v", nb)
	}
	if v := m["videos"].([]any); len(v) != 1 || v[0].(map[string]any)["video_id"] != "abcdefghijk" ||
		m["thumbnail"] != "https://i.ytimg.com/vi/abcdefghijk/mqdefault.jpg" {
		t.Fatalf("videos: %v %v", m["videos"], m["thumbnail"])
	}
	// an artist with nothing: empty blocks, no errors
	_, _, m = get(t, srv, "/sxsw/api/v1/artists/"+strconv.FormatInt(ids["S7"], 10), tok)
	if m["sound"] != nil || m["style"] != nil || len(m["sound_neighbours"].([]any)) != 0 || m["thumbnail"] != nil ||
		m["listening"].(map[string]any)["lastfm"] != nil || len(m["tags"].(map[string]any)) != 0 {
		t.Fatalf("empty card: %s", mustJSON(m))
	}

	// facets: S1-S4 voted Rock / Post-Punk (S3 disputed, S4 genre only); the
	// fixture artists and S7 by their listed text; S5, S6 nothing.
	for q, id := range map[string]int64{
		`UPDATE artist_genre SET disputed = true WHERE artist_id = $1`:            ids["S3"],
		`UPDATE artist_genre SET style = NULL WHERE artist_id = $1`:               ids["S4"],
		`UPDATE artists SET genre = 'Punk, Post-Punk / indie rock' WHERE id = $1`: ids["S7"],
	} {
		if _, err := pool.Exec(ctx, q, id); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	code, _, m = get(t, srv, "/sxsw/api/v1/facets?year=2027&mode=music", tok)
	if code != 200 {
		t.Fatalf("facets: %d %v", code, m)
	}
	if m["artists"].(float64) != 9 || m["none"].(float64) != 2 || m["mode"] != "music" {
		t.Fatalf("facet counts: %s", mustJSON(m))
	}
	gs := m["genres"].([]any)
	if len(gs) != 1 {
		t.Fatalf("genres: %s", mustJSON(gs))
	}
	rock := gs[0].(map[string]any)
	styles := rock["styles"].([]any)
	if rock["genre"] != "Rock" || rock["count"].(float64) != 4 || rock["disputed"].(float64) != 1 || rock["no_style"].(float64) != 1 ||
		len(styles) != 1 || mustJSON(styles[0]) != `{"count":3,"disputed":1,"style":"Post-Punk"}` {
		t.Fatalf("rock: %s", mustJSON(rock))
	}
	if got := mustJSON(m["listed"]); got != `[{"count":2,"genre":"indie rock"},{"count":1,"genre":"post-punk"},{"count":1,"genre":"punk"},{"count":1,"genre":"shoegaze"}]` {
		t.Fatalf("listed: %s", got)
	}
	if code, _, m := get(t, srv, "/sxsw/api/v1/facets?year=2027&mode=parties", tok); code != 400 || !strings.Contains(m["error_description"].(string), "want music, films or speakers") {
		t.Fatalf("films: %d %v", code, m)
	}
	if code, _, _ := get(t, srv, "/sxsw/api/v1/facets?mode=music", tok); code != 400 {
		t.Fatalf("no year: %d", code)
	}
	if code, _, _ := get(t, srv, "/sxsw/api/v1/facets?year=2027", ""); code != 401 {
		t.Fatalf("facets without token: %d", code)
	}
}
