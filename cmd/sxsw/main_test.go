package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/accounts"
	"github.com/bjerre-io/sxsw-mcp/internal/enrich"
	"github.com/bjerre-io/sxsw-mcp/internal/fixtures"
	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/bjerre-io/sxsw-mcp/internal/sound"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

const (
	issuer = "https://auth.bjerre.io/auth/v1/"
	public = "https://api.bjerre.io/mcp/sxsw"
)

var key, _ = rsa.GenerateKey(rand.Reader, 2048)
var otherKey, _ = rsa.GenerateKey(rand.Reader, 2048)

func token(t *testing.T, claims jwt.MapClaims, signer *rsa.PrivateKey) string {
	now := time.Now().Unix()
	base := jwt.MapClaims{"iss": issuer, "aud": []string{"claude-client", public}, "sub": "u1",
		"typ": "Bearer", "azp": "claude-client", "email": "a@example.com", "groups": []string{"sxsw", "sxsw-together"},
		"iat": now, "exp": now + 900}
	for k, v := range claims {
		if v == nil {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, base)
	tok.Header["kid"] = "k1"
	s, err := tok.SignedString(signer)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// setup: Postgres with the fixture data imported through SQL (same rows as the D1
// fixture), and the server on an httptest listener.
func setup(t *testing.T) (*httptest.Server, *pgxpool.Pool) {
	srv, pool, _ := setupSound(t)
	return srv, pool
}

// setupSound is setup that also returns the sound service (its wake flag, its routes).
func setupSound(t *testing.T) (*httptest.Server, *pgxpool.Pool, *sound.Service) {
	return setupCtx(t, context.Background())
}

// logTo gets what a test's server logs.
var logTo io.Writer = io.Discard

// testAccounts is what a test's server asks about accounts.
var testAccounts *accounts.Service

// setupCtx is setupSound for a server told to stop when ctx ends.
func setupCtx(t *testing.T, ctx context.Context) (*httptest.Server, *pgxpool.Pool, *sound.Service) {
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	dsn := pgtest.Start(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	read, err := store.OpenRead(ctx, pgtest.Read(dsn), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(read.Close)
	seed(t, pool)
	keys := func(tok *jwt.Token) (any, error) { return &key.PublicKey, nil }
	// MusicBrainz and Deezer stand-ins that know nobody: enrichment finds nothing.
	nobody := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"artists": [], "data": [], "relations": [], "recordings": []}`)
	}))
	t.Cleanup(nobody.Close)
	log := slog.New(slog.NewTextHandler(logTo, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ecfg := enrich.Defaults("test", "", log)
	ecfg.MusicBrainz, ecfg.Deezer, ecfg.MBInterval = nobody.URL, nobody.URL, 0
	snd := &sound.Service{DB: pool, Log: log, Ctx: ctx}
	mux, err := newMux(ctx, log, pool, config{
		public: public, issuer: issuer, readGroups: []string{"sxsw"}, writeGroups: []string{"sxsw-write"}, togetherGroups: []string{"sxsw-together"},
		apiPrefix: "/sxsw/api", apiAudience: "sxsw-web",
		enrich: &enrich.Background{Pool: pool, Cfg: ecfg}, sound: snd, tv: testTV(t, ctx, log), read: read, accounts: testAccounts,
	}, keys)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, pool, snd
}

func seed(t *testing.T, pool *pgxpool.Pool) {
	_ = fixtures.D1 // the import test covers the D1 path; here plain inserts
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO artists (year, name, hometown, genre, austin_local, notes) VALUES
		 (2027, 'The Velvet Comets', 'Austin, TX', 'Indie Rock', true, 'loud guitars'),
		 (2027, 'Marigold Static', 'Leeds', 'Shoegaze', false, NULL)`,
		`INSERT INTO parties (year, name, event_date, start_time, end_time, venue, badge_required, free, source, source_key) VALUES
		 (2027, 'Comet Day Party', '2027-03-14', '14:00', '18:00', 'The Example Bar', 'no', 'yes', 'listing', 'comet-day'),
		 (2027, 'Static Night', '2027-03-14', '17:00', '22:00', 'Hall B', 'unknown', NULL, 'listing', 'static-night'),
		 (2027, 'Late Lanterns', '2027-03-15', '18:00', NULL, 'Rooftop', 'no (not stated)', 'yes', 'listing', 'late-lanterns')`,
		`INSERT INTO prompts (year, name, target, purpose, prompt) VALUES
		 (2027, 'lineup-scrape', 'routine', 'Find newly announced artists', 'Check the lineup page.')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
}

type bearer struct{ tok string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.tok)
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, srv *httptest.Server, tok string) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	return c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: srv.URL + "/mcp/sxsw", HTTPClient: &http.Client{Transport: bearer{tok}}, MaxRetries: -1,
	}, nil)
}

func call(t *testing.T, s *mcp.ClientSession, name string, args any) (map[string]any, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		return map[string]any{"error": text}, true
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, text)
	}
	return out, false
}

func post(t *testing.T, srv *httptest.Server, tok string) *http.Response {
	req, _ := http.NewRequest("POST", srv.URL+"/mcp/sxsw", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res
}

func TestAuth(t *testing.T) {
	srv, _ := setup(t)
	meta := `resource_metadata="https://api.bjerre.io/.well-known/oauth-protected-resource/mcp/sxsw"`

	r := post(t, srv, "")
	if r.StatusCode != 401 || !strings.Contains(r.Header.Get("WWW-Authenticate"), meta) {
		t.Fatalf("no token: %d %q", r.StatusCode, r.Header.Get("WWW-Authenticate"))
	}
	now := time.Now().Unix()
	for name, tok := range map[string]string{
		"wrong key":         token(t, nil, otherKey),
		"wrong issuer":      token(t, jwt.MapClaims{"iss": "https://evil.example/"}, key),
		"no audience":       token(t, jwt.MapClaims{"aud": "claude-client"}, key),
		"other resource":    token(t, jwt.MapClaims{"aud": "https://api.bjerre.io/mcp/notes"}, key),
		"expired":           token(t, jwt.MapClaims{"exp": now - 120, "iat": now - 1000}, key),
		"id token":          token(t, jwt.MapClaims{"typ": "Id"}, key),
		"client credential": token(t, jwt.MapClaims{"sub": nil, "groups": nil}, key),
	} {
		if r := post(t, srv, tok); r.StatusCode != 401 {
			t.Errorf("%s: %d, want 401", name, r.StatusCode)
		}
	}
	if r := post(t, srv, token(t, jwt.MapClaims{"groups": []string{"other"}}, key)); r.StatusCode != 403 {
		t.Errorf("outside the group: %d, want 403", r.StatusCode)
	}
	if r := post(t, srv, token(t, jwt.MapClaims{"exp": now - 30, "iat": now - 900}, key)); r.StatusCode == 401 {
		t.Errorf("30 s past expiry is within the leeway")
	}

	res, err := http.Get(srv.URL + "/.well-known/oauth-protected-resource/mcp/sxsw")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.NewDecoder(res.Body).Decode(&m)
	res.Body.Close()
	if m["resource"] != public || m["authorization_servers"].([]any)[0] != issuer {
		t.Fatalf("metadata: %v", m)
	}
	if res, _ := http.Get(srv.URL + "/mcp/sxsw/health"); res.StatusCode != 200 {
		t.Fatalf("health: %d", res.StatusCode)
	}
}

func TestTools(t *testing.T) {
	srv, _ := setup(t)
	s, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	lt, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, x := range lt.Tools {
		names = append(names, x.Name)
	}
	if strings.Join(names, ",") != "add_video,artist_research,artist_sound,artist_sources,artist_videos,enrichment_status,hide_video,identity_review,lastfm_todo,list,list_parties,log_refresh,my_lists,my_ratings,outlets,query,record_lastfm,record_research,record_spotify,record_summary,research_todo,schema,search,set_artist_genre,set_artist_id,set_lineup,sounds_like,spotify_todo,start_enrichment,upsert_ai_resource,upsert_artist,upsert_film,upsert_outlet,upsert_party,upsert_speaker,upsert_venue" {
		t.Fatalf("tools: %v", names)
	}

	out, _ := call(t, s, "schema", map[string]any{})
	if !strings.Contains(mustJSON(out), "Lineup announcement wave") {
		t.Fatalf("schema lacks column comments: %s", mustJSON(out))
	}
	for _, s := range []string{`"artist_sound"`, `"artist_sound_tracks"`, `"artist_genre"`, `"tag_style_map"`, "1280 floats"} {
		if !strings.Contains(mustJSON(out), s) {
			t.Fatalf("schema lacks %s", s)
		}
	}

	out, _ = call(t, s, "search", map[string]any{"text": "guitars", "year": 2027})
	if rows := out["rows"].([]any); len(rows) != 1 || rows[0].(map[string]any)["name"] != "The Velvet Comets" {
		t.Fatalf("search: %s", mustJSON(out))
	}
	out, _ = call(t, s, "search", map[string]any{"text": "Marigld Static"}) // typo: trigram
	if rows := out["rows"].([]any); len(rows) == 0 || rows[0].(map[string]any)["name"] != "Marigold Static" {
		t.Fatalf("fuzzy search: %s", mustJSON(out))
	}
	if strings.Contains(mustJSON(out), `"search"`) {
		t.Fatalf("the tsvector column leaked: %s", mustJSON(out))
	}

	out, _ = call(t, s, "list", map[string]any{"table": "artists", "year": 2027, "filters": map[string]string{"austin_local": "true"}})
	if rows := out["rows"].([]any); len(rows) != 1 {
		t.Fatalf("list: %s", mustJSON(out))
	}
	if _, isErr := call(t, s, "list", map[string]any{"table": "pg_authid"}); !isErr {
		t.Fatal("list accepted an unknown table")
	}
	if _, isErr := call(t, s, "list", map[string]any{"table": "artists", "filters": map[string]string{"1=1; --": "x"}}); !isErr {
		t.Fatal("list accepted an unknown column")
	}

	out, _ = call(t, s, "list_parties", map[string]any{"year": 2027, "date": "2027-03-14"})
	rows := out["rows"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["name"] != "Comet Day Party" ||
		mustJSON(rows[0].(map[string]any)["overlaps"]) != `["Static Night"]` {
		t.Fatalf("list_parties: %s", mustJSON(out))
	}
	out, _ = call(t, s, "list_parties", map[string]any{"year": 2027, "free": true, "no_badge": true})
	if rows := out["rows"].([]any); len(rows) != 2 {
		t.Fatalf("list_parties free+no badge: %s", mustJSON(out))
	}

	out, _ = call(t, s, "query", map[string]any{"sql": "SELECT name, genre FROM artists WHERE austin_local ORDER BY name;"})
	if mustJSON(out["rows"]) != `[{"genre":"Indie Rock","name":"The Velvet Comets"}]` {
		t.Fatalf("query: %s", mustJSON(out))
	}
	for _, bad := range []string{
		"INSERT INTO artists (year, name) VALUES (2027, 'x') RETURNING id",
		"WITH d AS (DELETE FROM artists RETURNING *) SELECT * FROM d",
		"SELECT 1; DROP TABLE artists",
		"SELECT pg_sleep(10)",
	} {
		if out, isErr := call(t, s, "query", map[string]any{"sql": bad}); !isErr {
			t.Errorf("query allowed %q: %s", bad, mustJSON(out))
		}
	}
	out, _ = call(t, s, "query", map[string]any{"sql": "SELECT g FROM generate_series(1, 1000) g"})
	if len(out["rows"].([]any)) != 500 || out["truncated"] != true {
		t.Fatalf("row cap: %d rows", len(out["rows"].([]any)))
	}

	var ps *mcp.ListPromptsResult
	for i := 0; i < 50; i++ {
		if ps, err = s.ListPrompts(context.Background(), nil); err == nil && len(ps.Prompts) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ps == nil || len(ps.Prompts) != 3 || ps.Prompts[2].Name != "lineup-scrape" {
		t.Fatalf("prompts: %+v %v", ps, err)
	}
	gp, err := s.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "lineup-scrape"})
	if err != nil || gp.Messages[0].Content.(*mcp.TextContent).Text != "Check the lineup page." {
		t.Fatalf("get prompt: %+v %v", gp, err)
	}
}

func TestWrite(t *testing.T) {
	srv, pool := setup(t)
	ctx := context.Background()
	reader, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if out, isErr := call(t, reader, "upsert_artist", map[string]any{"year": 2027, "name": "X"}); !isErr || !strings.Contains(out["error"].(string), "sxsw-write") {
		t.Fatalf("a reader wrote: %v", out)
	}

	w, err := connect(t, srv, token(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}}, key))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	res := func(out map[string]any, isErr bool) string {
		if isErr {
			t.Fatalf("error: %v", out["error"])
		}
		return out["result"].(string)
	}
	// new row, then a partial update, then the same again
	if r := res(call(t, w, "upsert_artist", map[string]any{"year": 2027, "name": "New Band", "genre": "Jazz", "announced": "2026-12-20"})); r != "inserted" {
		t.Fatalf("insert: %s", r)
	}
	if r := res(call(t, w, "upsert_artist", map[string]any{"year": 2027, "name": "New Band", "hometown": "Austin, TX"})); r != "changed" {
		t.Fatalf("update: %s", r)
	}
	if r := res(call(t, w, "upsert_artist", map[string]any{"year": 2027, "name": "New Band", "hometown": "Austin, TX"})); r != "unchanged" {
		t.Fatalf("same again: %s", r)
	}
	var genre, home string
	var announced time.Time
	pool.QueryRow(ctx, `SELECT genre, hometown, announced FROM artists WHERE name = 'New Band'`).Scan(&genre, &home, &announced)
	if genre != "Jazz" || home != "Austin, TX" || announced.Format("2006-01-02") != "2026-12-20" {
		t.Fatalf("row: %q %q %v", genre, home, announced)
	}
	// cancel a party by status; times as HH:MM
	if r := res(call(t, w, "upsert_party", map[string]any{"year": 2027, "source_key": "comet-day", "status": "cancelled", "start_time": "15:00"})); r != "changed" {
		t.Fatalf("cancel: %s", r)
	}
	out, _ := call(t, w, "list_parties", map[string]any{"year": 2027, "date": "2027-03-14"})
	if rows := out["rows"].([]any); len(rows) != 1 {
		t.Fatalf("a cancelled party is still listed: %s", mustJSON(out))
	}
	// a speaker without a session title is one row, however often it's written
	for i := 0; i < 2; i++ {
		call(t, w, "upsert_speaker", map[string]any{"year": 2027, "name": "Solo Speaker", "role": "Host"})
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM speakers WHERE name = 'Solo Speaker'`).Scan(&n)
	if n != 1 {
		t.Fatalf("speaker rows: %d", n)
	}
	// bad values are refused by Postgres, not stored
	if out, isErr := call(t, w, "upsert_artist", map[string]any{"year": 2027, "name": "Vague", "announced": "spring"}); !isErr {
		t.Fatalf("bad date stored: %v", out)
	}
	// Last.fm fields: stored, and the match value is one of the four
	if r := res(call(t, w, "upsert_artist", map[string]any{"year": 2027, "name": "New Band", "lastfm_name": "New Band", "lastfm_listeners": 1234, "lastfm_plays": 5678901234, "lastfm_match": "match", "lastfm_checked": "2026-12-22"})); r != "changed" {
		t.Fatalf("lastfm: %s", r)
	}
	var listeners int
	var plays int64
	pool.QueryRow(ctx, `SELECT lastfm_listeners, lastfm_plays FROM artists WHERE name = 'New Band'`).Scan(&listeners, &plays)
	if listeners != 1234 || plays != 5678901234 {
		t.Fatalf("lastfm row: %d %d", listeners, plays)
	}
	if out, isErr := call(t, w, "upsert_artist", map[string]any{"year": 2027, "name": "New Band", "lastfm_match": "probably"}); !isErr {
		t.Fatalf("bad lastfm_match stored: %v", out)
	}
	if out, isErr := call(t, w, "upsert_party", map[string]any{"year": 2027, "source_key": "new-one"}); !isErr {
		t.Fatalf("party without name and source stored: %v", out)
	}
	out, isErr := call(t, w, "log_refresh", map[string]any{"category": "artists", "added": 1, "changed": 2})
	if isErr {
		t.Fatal(out)
	}
	// updated_at moves on update (trigger)
	var touched bool
	pool.QueryRow(ctx, `SELECT updated_at > now() - interval '1 minute' FROM parties WHERE source_key = 'comet-day'`).Scan(&touched)
	if !touched {
		t.Fatal("updated_at not set on update")
	}
}

func TestSources(t *testing.T) {
	srv, pool := setup(t)
	ctx := context.Background()
	w, err := connect(t, srv, token(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}}, key))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ok := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out, isErr := call(t, w, name, args)
		if isErr {
			t.Fatalf("%s: %v", name, out["error"])
		}
		return out
	}
	for _, n := range []string{"Band A", "Band B", "Band C"} {
		ok("upsert_artist", map[string]any{"year": 2027, "name": n})
	}
	// a match stores figures, tags (by rank) and edges; Band B is a showcase act, so a link
	out := ok("record_lastfm", map[string]any{"year": 2027, "name": "Band A", "match": "match", "page": "Band A",
		"listeners": 1200, "plays": 34000, "tags": []map[string]any{{"tag": "Post-Punk"}, {"tag": "leeds"}, {"tag": "post-punk"}},
		"similar": []map[string]any{{"name": "band b", "match": 0.8}, {"name": "Someone Else", "match": 1}}})
	if out["tags"].(float64) != 2 || out["similar"].(float64) != 2 {
		t.Fatalf("record: %v", out)
	}
	var w0, w1 float64
	pool.QueryRow(ctx, `SELECT max(weight) FILTER (WHERE tag = 'post-punk'), max(weight) FILTER (WHERE tag = 'leeds') FROM artist_tags`).Scan(&w0, &w1)
	if w0 != 1 || w1 < 0.89 || w1 > 0.91 {
		t.Fatalf("tag weights %v %v", w0, w1)
	}
	var links int
	pool.QueryRow(ctx, `SELECT count(*) FROM showcase_links WHERE artist = 'Band A' AND other = 'Band B'`).Scan(&links)
	if links != 1 {
		t.Fatalf("showcase_links: %d", links)
	}
	var listeners int
	pool.QueryRow(ctx, `SELECT lastfm_listeners FROM artists WHERE name = 'Band A'`).Scan(&listeners)
	if listeners != 1200 {
		t.Fatalf("summary: %d", listeners)
	}
	// a shared page keeps the identity but no figures, tags or edges
	ok("record_lastfm", map[string]any{"year": 2027, "name": "Band C", "match": "shared_name", "page": "Band C",
		"listeners": 99999, "tags": []map[string]any{{"tag": "metal"}}, "note": "three acts"})
	var stats, tags int
	pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM artist_stats s JOIN artists a ON a.id = s.artist_id WHERE a.name = 'Band C'),
		(SELECT count(*) FROM artist_tags s JOIN artists a ON a.id = s.artist_id WHERE a.name = 'Band C')`).Scan(&stats, &tags)
	if stats != 0 || tags != 0 {
		t.Fatalf("shared page stored figures: %d stats, %d tags", stats, tags)
	}
	// an id that no source could be asked by is refused; a page's address is as good as its id
	mbid := "0383dadf-2a4e-4d10-a46a-e9e041da8eb3"
	for _, bad := range [][2]string{{"musicbrainz", "Band C"}, {"deezer", "https://www.deezer.com/album/12"}, {"youtube", "@bandc"}} {
		if out, isErr := call(t, w, "set_artist_id", map[string]any{"year": 2027, "name": "Band C", "source": bad[0], "match": "match", "external_id": bad[1]}); !isErr {
			t.Errorf("%s id %q: %v", bad[0], bad[1], out)
		}
	}
	ok("set_artist_id", map[string]any{"year": 2027, "name": "Band C", "source": "musicbrainz", "match": "match", "external_id": "https://musicbrainz.org/artist/" + mbid + "/releases"})
	ok("set_artist_id", map[string]any{"year": 2027, "name": "Band C", "source": "deezer", "match": "match", "external_id": "https://www.deezer.com/en/artist/4242?x=1"})
	var ids string
	pool.QueryRow(ctx, `SELECT string_agg(i.external_id, ' ' ORDER BY i.source) FROM artist_ids i JOIN artists a ON a.id = i.artist_id WHERE a.name = 'Band C' AND i.source IN ('deezer', 'musicbrainz')`).Scan(&ids)
	if ids != "4242 "+mbid {
		t.Errorf("ids: %q", ids)
	}
	// a person's identity survives the routine
	ok("set_artist_id", map[string]any{"year": 2027, "name": "Band C", "source": "lastfm", "match": "match", "external_id": "Band C (UK)"})
	out = ok("record_lastfm", map[string]any{"year": 2027, "name": "Band C", "match": "shared_name", "page": "Band C"})
	var page, how string
	pool.QueryRow(ctx, `SELECT external_id, how FROM artist_ids i JOIN artists a ON a.id = i.artist_id WHERE a.name = 'Band C' AND i.source = 'lastfm'`).Scan(&page, &how)
	if page != "Band C (UK)" || how != "person" || !strings.Contains(out["identity"].(string), "kept") {
		t.Fatalf("person's identity overwritten: %q %q %v", page, how, out)
	}
	// and what was read from another page is not stored with it
	out = ok("record_lastfm", map[string]any{"year": 2027, "name": "Band C", "match": "match", "page": "Band C", "listeners": 99999, "tags": []map[string]any{{"tag": "metal"}}})
	figures := func() (n int) {
		pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM artist_stats WHERE artist_id = a.id) + (SELECT count(*) FROM artist_tags WHERE artist_id = a.id) FROM artists a WHERE name = 'Band C'`).Scan(&n)
		return n
	}
	if figures() != 0 || !strings.Contains(mustJSON(out), "Band C (UK)") {
		t.Errorf("figures of another page: %d, %v", figures(), out)
	}
	ok("record_lastfm", map[string]any{"year": 2027, "name": "Band C", "match": "match", "page": "band c (uk)", "listeners": 300})
	if figures() != 1 {
		t.Errorf("figures of the settled page: %d", figures())
	}
	// refusals
	for _, bad := range []map[string]any{
		{"year": 2027, "name": "Nobody", "match": "match", "page": "x"},
		{"year": 2027, "name": "Band A", "match": "probably", "page": "x"},
		{"year": 2027, "name": "Band A", "match": "match"},
		{"year": 2027, "name": "Band A", "match": "match", "page": "x", "similar": []map[string]any{{"name": "y", "match": 80}}},
	} {
		if out, isErr := call(t, w, "record_lastfm", bad); !isErr {
			t.Fatalf("accepted %v: %v", bad, out)
		}
	}

	// a page that turns out to be another act's takes its figures, tags and edges along, with
	// the vote they gave; the same page in other letters doesn't
	kept := func(name string) (s string) {
		pool.QueryRow(ctx, `SELECT concat_ws(' ', (SELECT count(*) FROM artist_stats WHERE artist_id = a.id), (SELECT count(*) FROM artist_tags WHERE artist_id = a.id),
			(SELECT count(*) FROM artist_similar WHERE artist_id = a.id), (SELECT count(*) FROM artist_top_tracks WHERE artist_id = a.id),
			(SELECT genre FROM artist_genre WHERE artist_id = a.id), lastfm_listeners) FROM artists a WHERE name = $1`, name).Scan(&s)
		return s
	}
	ok("record_lastfm", map[string]any{"year": 2027, "name": "Band A", "match": "match", "page": "BAND A", "top_tracks": []string{"One"}})
	if s := kept("Band A"); s != "1 2 2 1 Rock" {
		t.Errorf("same page: %q", s)
	}
	ok("record_lastfm", map[string]any{"year": 2027, "name": "Band A", "match": "match", "page": "Band A (US)", "listeners": 7})
	if s := kept("Band A"); s != "1 0 0 0 7" {
		t.Errorf("another page: %q", s)
	}
	ok("set_artist_id", map[string]any{"year": 2027, "name": "Band A", "source": "lastfm", "match": "shared_name", "external_id": "Band A (US)"})
	if s := kept("Band A"); s != "0 0 0 0" {
		t.Errorf("a person says it is not theirs: %q", s)
	}
}

// TestInsights: what a client like Claude Duet does, all over MCP: the Last.fm work list,
// recording, one artist's sources, the review list, and a background enrichment run.
func TestInsights(t *testing.T) {
	srv, pool := setup(t)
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
	todo := ok(r, "lastfm_todo", map[string]any{"year": 2027})
	before := int(todo["due"].(float64))
	if before == 0 || len(todo["artists"].([]any)) == 0 {
		t.Fatalf("nothing to do: %v", todo)
	}
	ok(w, "record_lastfm", map[string]any{"year": 2027, "name": "The Velvet Comets", "match": "uncertain", "page": "Velvet Comets", "note": "two acts"})
	if after := int(ok(r, "lastfm_todo", map[string]any{"year": 2027})["due"].(float64)); after != before-1 {
		t.Fatalf("due %d -> %d", before, after)
	}
	// The number due is that of the whole list, also when a match without figures is on it.
	lookedUp := func(match string, days int) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), `WITH i AS (UPDATE artist_ids SET match = $1 WHERE source = 'lastfm')
			UPDATE artists SET lastfm_match = $1, lastfm_checked = current_date - $2::int WHERE year = 2027 AND name = 'The Velvet Comets'`, match, days); err != nil {
			t.Fatal(err)
		}
	}
	lookedUp("match", 1)
	if todo := ok(r, "lastfm_todo", map[string]any{"year": 2027, "limit": 200}); int(todo["due"].(float64)) != before || len(todo["artists"].([]any)) != before {
		t.Fatalf("due %v of %d listed, want %d", todo["due"], len(todo["artists"].([]any)), before)
	}
	lookedUp("uncertain", 0)
	src := ok(r, "artist_sources", map[string]any{"year": 2027, "name": "The Velvet Comets"})
	if ids := src["identities"].([]any); len(ids) != 1 {
		t.Fatalf("identities: %v", src)
	}
	review := ok(r, "identity_review", map[string]any{"year": 2027})
	if len(review["to_settle"].([]any)) != 1 {
		t.Fatalf("review: %v", review)
	}
	// YouTube links: a person adds one and drops it again; readers see the result
	ok(w, "add_video", map[string]any{"year": 2027, "name": "The Velvet Comets", "video_id": "https://youtu.be/dQw4w9WgXcQ?t=3", "kind": "live"})
	if v := ok(r, "artist_videos", map[string]any{"year": 2027, "name": "The Velvet Comets"}); len(v["videos"].([]any)) != 1 ||
		!strings.Contains(mustJSON(v), "watch?v=dQw4w9WgXcQ") {
		t.Fatalf("videos after add: %v", v)
	}
	if out, isErr := call(t, r, "hide_video", map[string]any{"year": 2027, "name": "The Velvet Comets", "video_id": "dQw4w9WgXcQ"}); !isErr {
		t.Fatalf("a reader hid a video: %v", out)
	}
	if out, isErr := call(t, w, "add_video", map[string]any{"year": 2027, "name": "The Velvet Comets", "video_id": "not a video", "kind": "live"}); !isErr {
		t.Fatalf("accepted a bad id: %v", out)
	}
	ok(w, "hide_video", map[string]any{"year": 2027, "name": "The Velvet Comets", "video_id": "dQw4w9WgXcQ"})
	if v := ok(r, "artist_videos", map[string]any{"year": 2027, "name": "The Velvet Comets"}); len(v["videos"].([]any)) != 0 || v["hidden"] != float64(1) {
		t.Fatalf("videos after hide: %v", v)
	}
	if yt := ok(r, "enrichment_status", map[string]any{})["youtube"].(map[string]any); yt["key_set"] != false {
		t.Fatalf("youtube status: %v", yt)
	}
	// starting a run needs the write group; a reader can watch it
	if out, isErr := call(t, r, "start_enrichment", map[string]any{"year": 2027}); !isErr {
		t.Fatalf("a reader started a run: %v", out)
	}
	if out := ok(w, "start_enrichment", map[string]any{"year": 2027}); out["started"] != true {
		t.Fatalf("start: %v", out)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := ok(r, "enrichment_status", map[string]any{})
		if s := st["status"].(map[string]any); s["running"] == false && s["last"] != nil {
			if st["last_logged"] == nil {
				t.Fatalf("not logged: %v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run didn't finish")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
