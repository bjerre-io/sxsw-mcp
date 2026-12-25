package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
)

func TestNorm(t *testing.T) {
	for a, b := range map[string]string{"M¥SS KETA": "myss keta", "Máquina": "MAQUINA", "Joe & Bob": "joe and bob", "Black Nylon.": "black nylon",
		"Łona i Webber": "lona i webber", "Şebnem Ferah": "sebnem ferah", "Dvořák": "dvorak", "Bjo\u0308rk": "Björk", "MØ": "mo"} {
		if norm(a) != norm(b) {
			t.Errorf("norm(%q) = %q, norm(%q) = %q", a, norm(a), b, norm(b))
		}
	}
}

// fake MusicBrainz and Deezer, with the cases the 2026-12-22 trial met.
func fakes(t *testing.T) (*httptest.Server, *httptest.Server) {
	js := func(w http.ResponseWriter, v any) { json.NewEncoder(w).Encode(v) }
	var late, links atomic.Int32
	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		switch {
		case strings.Contains(q, "Flaky"):
			http.Error(w, "busy", http.StatusServiceUnavailable)
		case strings.Contains(q, "Shed"):
			js(w, map[string]any{"error": "busy"}) // 200 with no count: load shedding
		case r.URL.Path == "/artist" && strings.Contains(q, "Late Answer") && late.Add(1) <= 2: // busy for the first pass
			w.WriteHeader(503)
		case r.URL.Path == "/artist" && strings.Contains(q, "Black Nylon"):
			js(w, map[string]any{"count": 2, "artists": []any{
				map[string]any{"id": "mb-bn", "name": "Black Nylon", "country": "IE", "disambiguation": "Band from Dublin",
					"tags": []any{map[string]any{"name": "rock", "count": 2}, map[string]any{"name": "alt-rock", "count": 1}}},
				map[string]any{"id": "mb-bn2", "name": "Black Nylon", "country": "US"},
			}})
		case r.URL.Path == "/artist" && strings.Contains(q, "Chelsea Days"):
			js(w, map[string]any{"count": 1, "artists": []any{map[string]any{"id": "mb-cd", "name": "Chelsea Days", "area": map[string]any{"name": "Oklahoma City"}}}})
		case r.URL.Path == "/artist" && strings.Contains(q, "Elsewhere"):
			js(w, map[string]any{"count": 1, "artists": []any{map[string]any{"id": "mb-el", "name": "Elsewhere", "area": map[string]any{"name": "Leipzig"}}}})
		case r.URL.Path == "/artist" && strings.Contains(q, "gash"):
			js(w, map[string]any{"count": 1, "artists": []any{map[string]any{"id": "mb-gash", "name": "Gash", "country": "US", "disambiguation": "Oregon Death Metal"}}})
		case r.URL.Path == "/artist" && strings.Contains(q, "Two Tracks"):
			js(w, map[string]any{"count": 1, "artists": []any{map[string]any{"id": "mb-tt", "name": "Two Tracks", "country": "GB", "area": map[string]any{"name": "Leeds"}}}})
		case r.URL.Path == "/artist" && strings.Contains(q, "Doppel"): // two that agree
			js(w, map[string]any{"count": 2, "artists": []any{
				map[string]any{"id": "mb-d1", "name": "Doppel", "country": "US", "area": map[string]any{"name": "Austin"}},
				map[string]any{"id": "mb-d2", "name": "Doppel", "country": "US", "area": map[string]any{"name": "Austin"}}}})
		case r.URL.Path == "/artist" && strings.Contains(q, "Atoll"): // a country without a code: only the city says which
			js(w, map[string]any{"count": 2, "artists": []any{
				map[string]any{"id": "mb-a1", "name": "Atoll", "country": "FR", "area": map[string]any{"name": "Metz"}},
				map[string]any{"id": "mb-a2", "name": "Atoll", "country": "NR", "area": map[string]any{"name": "Yaren"}}}})
		case r.URL.Path == "/artist/x-musicbrainz": // settled by a person: only looked up
			js(w, map[string]any{"id": "x-musicbrainz", "name": "Settled", "relations": []any{}, "tags": []any{map[string]any{"name": "Dub", "count": 3}}})
		case r.URL.Path == "/artist":
			js(w, map[string]any{"count": 0, "artists": []any{}})
		case r.URL.Path == "/artist/mb-bn":
			js(w, map[string]any{"relations": []any{
				map[string]any{"type": "free streaming", "url": map[string]any{"resource": "https://www.deezer.com/artist/777"}},
				map[string]any{"type": "free streaming", "ended": true, "url": map[string]any{"resource": "https://open.spotify.com/artist/old"}},
				map[string]any{"type": "free streaming", "url": map[string]any{"resource": "https://open.spotify.com/artist/new4567890123456789012"}},
				map[string]any{"type": "free streaming", "url": map[string]any{"resource": "https://open.spotify.com/artist/second"}},
				map[string]any{"type": "bandcamp", "url": map[string]any{"resource": "http://blacknylon.bandcamp.com/"}},
				map[string]any{"type": "official homepage", "url": map[string]any{"resource": "javascript:alert(1)"}},
				map[string]any{"type": "discogs", "url": map[string]any{"resource": "https://www.discogs.com/artist/1"}}}})
		case r.URL.Path == "/artist/mb-tt" && links.Add(1) <= 2: // found, but its links only the second time
			w.WriteHeader(503)
		case strings.HasPrefix(r.URL.Path, "/artist/"):
			js(w, map[string]any{"relations": []any{}})
		case r.URL.Path == "/recording":
			js(w, map[string]any{"recordings": []any{map[string]any{"title": "Song One"}, map[string]any{"title": "Other"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	dz := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		switch {
		case r.URL.Path == "/artist/777":
			js(w, map[string]any{"id": 777, "name": "Black Nylon", "nb_fan": 40})
		case r.URL.Path == "/artist/x-deezer":
			js(w, map[string]any{"id": 9, "name": "Settled", "nb_fan": 5})
		case r.URL.Path == "/artist/x-deezer/top":
			js(w, map[string]any{"data": []any{map[string]any{"title": "Settled Song"}}})
		case r.URL.Path == "/artist/777/top":
			js(w, map[string]any{"data": []any{map[string]any{"title": "Nylon Song", "artist": map[string]any{"id": 777}},
				map[string]any{"title": "Guest Spot", "artist": map[string]any{"id": 2527}}}}) // another act's track
		case r.URL.Path == "/artist/55/top":
			js(w, map[string]any{"data": []any{map[string]any{"title": "Song One (Radio Edit)"}, map[string]any{"title": "song one"}}})
		case r.URL.Path == "/search/artist" && q == "Two Tracks":
			js(w, map[string]any{"data": []any{map[string]any{"id": 55, "name": "Two Tracks", "nb_fan": 12}}})
		case r.URL.Path == "/search/artist" && q == "gash":
			js(w, map[string]any{"data": []any{map[string]any{"id": 1, "name": "Gash"}, map[string]any{"id": 2, "name": "GASH"}}})
		case r.URL.Path == "/search/artist":
			js(w, map[string]any{"data": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mb.Close)
	t.Cleanup(dz.Close)
	return mb, dz
}

// A busy MusicBrainz is asked more often than the others: YouTube pays quota for each try.
func TestBusyMusicBrainz(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) <= 8 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `{"count": 1}`)
	}))
	defer srv.Close()
	cfg := Defaults("test", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	cfg.MBInterval = 0
	for _, list := range [][]time.Duration{cfg.Backoff, cfg.MBBackoff} {
		for i := range list {
			list[i] /= 10000
		}
	}
	r := &runner{cfg: cfg}
	var out struct{ Count int }
	if err := r.get(context.Background(), srv.URL, false, &out); !errors.Is(err, errTransient) || asked.Load() != 4 {
		t.Fatalf("others: %v after %d", err, asked.Load())
	}
	asked.Store(0)
	if err := r.get(context.Background(), srv.URL, true, &out); err != nil || out.Count != 1 || asked.Load() != 9 {
		t.Fatalf("MusicBrainz: %v after %d", err, asked.Load())
	}
}

func TestRun(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for _, a := range [][4]string{
		{"Black Nylon.", "Ireland", "Dublin, Ireland", "alt-rock"},
		{"gash", "USA", "Eau Claire, WI", "experimental"},
		{"Two Tracks", "UK", "Leeds, England", "indie"},
		{"Flaky", "USA", "Austin, TX", "rock"},
		{"Late Answer", "USA", "Austin, TX", "rock"},
		{"Shed", "USA", "Austin, TX", "rock"},
		{"Nobody", "USA", "Austin, TX", "rock"},
		{"Chelsea Days", "USA", "Oklahoma City, OK", "psychedelic indie"},
		{"Elsewhere", "USA", "Austin, TX", "rock"},
		{"Settled", "USA", "Austin, TX", "rock"},
		{"Doppel", "USA", "Austin, TX", "rock"},
		{"Broken", "USA", "Austin, TX", "rock"},
		{"Atoll", "Nauru", "Yaren, Nauru", "rock"},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO artists (year, name, country, hometown, genre) VALUES (2027, $1, $2, $3, $4)`, a[0], a[1], a[2], a[3]); err != nil {
			t.Fatal(err)
		}
	}
	// an earlier link of an act that is no match now, and one of an act MusicBrainz won't answer for
	pool.Exec(ctx, `INSERT INTO artist_links (artist_id, site, url) SELECT id, 'site', 'https://example.org/' FROM artists WHERE name = 'gash'`)
	pool.Exec(ctx, `INSERT INTO artist_ids (artist_id, source, external_id, match, how)
		SELECT id, s, 'x-' || s, 'match', 'person' FROM artists, unnest(array['musicbrainz', 'deezer']) s WHERE name = 'Settled'`)

	// Who the acts were in Spotify: Black Nylon. another artist, by a song; gash by a link; Settled by a person.
	for _, sql := range []string{
		`INSERT INTO artist_ids (artist_id, source, external_id, match, how) SELECT id, 'spotify', h, 'match', h FROM artists a
			JOIN (VALUES ('Black Nylon.', 'tracks'), ('gash', 'mb-link'), ('Settled', 'person')) v (n, h) ON n = name`,
		`INSERT INTO artist_playlists (artist_id, url, spotify_artist) SELECT artist_id, 'https://open.spotify.com/playlist/' || repeat('p', 22), external_id FROM artist_ids WHERE source = 'spotify'`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}

	// gash was taken for another act: what came from it goes, what others said stays
	for _, sql := range []string{
		`INSERT INTO artist_ids (artist_id, source, external_id, match, how) SELECT id, s, 'old', 'match', 'tracks' FROM g, unnest(array['musicbrainz', 'deezer']) s`,
		`INSERT INTO artist_tags (artist_id, source, tag, weight) SELECT id, s, 'death metal', 1 FROM g, unnest(array['musicbrainz', 'lastfm']) s`,
		`INSERT INTO artist_stats (artist_id, source, taken, fans) SELECT id, 'deezer', '2026-12-01', 666 FROM g`,
		`INSERT INTO artist_top_tracks (artist_id, source, rank, title) SELECT id, 'deezer', 1, 'Gore' FROM g`,
		`INSERT INTO artist_sound (artist_id, model_set, clips, status) SELECT id, 'm', 1, 'too_few_clips' FROM g`,
		`INSERT INTO artist_sound_tracks (artist_id, source, track_id, title) SELECT id, 'deezer', '1', 'Gore' FROM g`,
	} {
		if _, err := pool.Exec(ctx, strings.Replace(sql, "FROM g", "FROM (SELECT id FROM artists WHERE name = 'gash') g", 1)); err != nil {
			t.Fatal(err)
		}
	}

	// one whose answer can't be stored
	if _, err := pool.Exec(ctx, `CREATE FUNCTION no() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF (SELECT name FROM artists WHERE id = NEW.artist_id) = 'Broken' THEN RAISE 'no'; END IF; RETURN NEW; END $$;
		CREATE TRIGGER no BEFORE INSERT ON artist_ids FOR EACH ROW EXECUTE FUNCTION no()`); err != nil {
		t.Fatal(err)
	}

	mb, dz := fakes(t)
	cfg := Defaults("test", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	cfg.MusicBrainz, cfg.Deezer, cfg.MBInterval = mb.URL, dz.URL, 0
	cfg.Backoff, cfg.MBBackoff = []time.Duration{time.Millisecond}, []time.Duration{time.Millisecond}
	sum, err := Run(ctx, pool, 2027, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Artists != 13 || sum.MB["match"] != 4 || sum.MB["not_found"] != 2 || sum.Errors != 3 || sum.Kept != 2 || sum.Snapshots != 3 || sum.TopTracks != 3 {
		t.Fatalf("summary: %+v", sum)
	}
	var tops []string
	trows, _ := pool.Query(ctx, `SELECT t.title FROM artist_top_tracks t JOIN artists a ON a.id = t.artist_id
		WHERE a.name = 'Black Nylon.' AND t.source = 'deezer' ORDER BY t.rank`)
	for trows.Next() {
		var s string
		trows.Scan(&s)
		tops = append(tops, s)
	}
	if strings.Join(tops, "|") != "Nylon Song" {
		t.Errorf("Black Nylon. top tracks = %q, want only its own (a guest appearance left out)", tops)
	}
	got := map[string]string{}
	rows, _ := pool.Query(ctx, `SELECT a.name || '/' || i.source, i.match || ' ' || coalesce(i.how, '') || ' ' || coalesce(i.external_id, '')
		FROM artist_ids i JOIN artists a ON a.id = i.artist_id`)
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		got[k] = v
	}
	for k, want := range map[string]string{
		"Black Nylon./musicbrainz": "match country+city mb-bn",     // Dublin in the disambiguation
		"Black Nylon./deezer":      "match mb-link 777",            // from MusicBrainz's link
		"gash/musicbrainz":         "uncertain country mb-gash",    // country alone isn't enough
		"gash/deezer":              "shared_name name ",            // two Deezer artists of the name
		"Two Tracks/musicbrainz":   "match country+city mb-tt",     // Leeds as the area, GB for UK
		"Two Tracks/deezer":        "match tracks 55",              // a top track among the recordings
		"Doppel/musicbrainz":       "uncertain country+city mb-d1", // two of them: for a person
		"Settled/musicbrainz":      "match person x-musicbrainz",
		"Settled/deezer":           "match person x-deezer",
		"Nobody/musicbrainz":       "not_found  ",          // asked twice, empty both times
		"Late Answer/musicbrainz":  "not_found  ",          // refused at first, answered at the end
		"Chelsea Days/musicbrainz": "match city mb-cd",     // no country in MusicBrainz, the city agrees
		"Elsewhere/musicbrainz":    "uncertain name mb-el", // no country, another city
		"Atoll/musicbrainz":        "match city mb-a2",     // the city, of two countries
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	for _, n := range []string{"Flaky", "Shed"} {
		if _, ok := got[n+"/musicbrainz"]; ok {
			t.Errorf("%s: an outage was written as an answer", n)
		}
	}
	var fans, tags int
	pool.QueryRow(ctx, `SELECT coalesce(sum(fans), 0) FROM artist_stats WHERE source = 'deezer'`).Scan(&fans)
	pool.QueryRow(ctx, `SELECT count(*) FROM artist_tags WHERE source = 'musicbrainz'`).Scan(&tags)
	if fans != 57 || tags != 3 {
		t.Errorf("fans %d (want 40+12, and 5 of the settled one), musicbrainz tags %d (want 2+1)", fans, tags)
	}
	var left string
	pool.QueryRow(ctx, `SELECT concat_ws(' ', (SELECT count(*) FROM artist_top_tracks WHERE artist_id = a.id), (SELECT count(*) FROM artist_sound WHERE artist_id = a.id),
		(SELECT count(*) FROM artist_sound_tracks WHERE artist_id = a.id), (SELECT string_agg(source, ',') FROM artist_tags WHERE artist_id = a.id)) FROM artists a WHERE name = 'gash'`).Scan(&left)
	if left != "0 0 0 lastfm" {
		t.Errorf("left of the act gash was taken for: %q", left)
	}
	var links string
	pool.QueryRow(ctx, `SELECT string_agg(a.name || ' ' || l.site || ' ' || l.url, ', ' ORDER BY l.site) FROM artist_links l JOIN artists a ON a.id = l.artist_id`).Scan(&links)
	// A link says who an act is in Spotify; one that is gone takes that back; a person's answer stays.
	var spotify string
	pool.QueryRow(ctx, `SELECT string_agg(concat_ws(' ', a.name, i.external_id, i.how, p.spotify_artist), ', ' ORDER BY a.name) FROM artists a
		LEFT JOIN artist_ids i ON i.artist_id = a.id AND i.source = 'spotify' LEFT JOIN artist_playlists p ON p.artist_id = a.id
		WHERE i.artist_id IS NOT NULL OR p.artist_id IS NOT NULL`).Scan(&spotify)
	if spotify != "Black Nylon. new4567890123456789012 mb-link, Settled person person person" {
		t.Errorf("in Spotify: %s", spotify)
	}
	var toRead string
	pool.QueryRow(ctx, `SELECT coalesce(string_agg(url || ' ' || kind || ' ' || match || ' ' || found_via, ', ' ORDER BY url), '') FROM artist_docs`).Scan(&toRead)
	if toRead != "https://blacknylon.bandcamp.com/ bio pending mb-link, https://www.discogs.com/artist/1 reference pending mb-link" {
		t.Errorf("pages to read: %q", toRead)
	}
	if links != "Black Nylon. bandcamp https://blacknylon.bandcamp.com/, Black Nylon. spotify https://open.spotify.com/artist/new4567890123456789012" {
		t.Errorf("links: %s", links)
	}
	var logged int
	pool.QueryRow(ctx, `SELECT count(*) FROM refresh_log WHERE category = 'artist-sources'`).Scan(&logged)
	if logged != 1 {
		t.Errorf("refresh_log rows: %d", logged)
	}
}
