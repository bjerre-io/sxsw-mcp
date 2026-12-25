package enrich

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestWordsAndTitles(t *testing.T) {
	if !hasPhrase(words("Little Grandad - Full Performance (Live on KEXP)"), words("little grandad")) {
		t.Error("phrase not found")
	}
	if !hasPhrase(words("Bjo\u0308rk - Song (Official Video)"), words("Björk")) { // the accent as a character of its own
		t.Error("a combining mark splits the word")
	}
	if hasPhrase(words("Bedroom Tapes"), words("bed")) {
		t.Error("bed matched inside bedroom")
	}
	if !channelIs("Toast Club - Topic", "TOAST CLUB") || !channelIs("ToastClubVEVO", "Toast Club") || channelIs("Toast Club Fans", "Toast Club") {
		t.Error("channelIs")
	}
	if trackCore("Song One (Radio Edit) - Remastered 2020") != "Song One" || trackCore("Rise feat. Someone") != "Rise" {
		t.Errorf("trackCore: %q", trackCore("Song One (Radio Edit) - Remastered 2020"))
	}
	for title, artist := range map[string]string{
		"Black Nylon - live at Left of the Dial 2026":     "Black Nylon.",
		"Studio C Sessions: Amelia’s Best Friend":         "Amelia's Best Friend",
		"CorMae (Local Live @ KVRX 91.7FM)":               "CorMae",
		"FAMILY STEREO Live at The Windmill":              "Family Stereo",
		"Jack Freeman - Slow Dance | Sofar Houston":       "Jack Freeman",
		"Children Of Zeus - No Love Song | A COLORS SHOW": "Children of Zeus",
		"Next Door Sessions: Toast Club":                  "Toast Club",
		"Shaking Hand (Live from Low Four Studio)":        "Shaking Hand",
	} {
		if !namesArtist(title, artist) {
			t.Errorf("namesArtist(%q, %q) = false", title, artist)
		}
	}
	for title, artist := range map[string]string{
		"Joel Corry x RAYE - Bed in the Live Lounge":                      "bed",
		"Sabrina Carpenter - Espresso/Bed Chem (Live at The BRIT Awards)": "bed",
		"GoGo Penguin - Bardo (The Biggest Weekend)":                      "BARDO",
		"Chris Smither – In The Bardo (live at The Current)":              "BARDO",
		"Live Beats Family / Stereo Sushi InsideMe / Mayo 2015":           "Family Stereo",
		"KILLA KYLEON - MAKE ME FEAT. JACK FREEMAN (LIVE) AT THE HOUSE":   "Jack Freeman",
		"Arlie - Water Damage | Sofar NYC":                                "Water Damage",
		"Shaking Hand by Women Live at The Crepe Place Santa Cruz":        "Shaking Hand",
	} {
		if namesArtist(title, artist) {
			t.Errorf("namesArtist(%q, %q) = true", title, artist)
		}
	}
	if parseDur("PT1H2M3S") != 3723 || parseDur("PT45S") != 45 {
		t.Error("parseDur")
	}
}

// channel ids: UC + 22 characters
func ch(s string) string { return "UC" + (s + strings.Repeat("x", 22))[:22] }

// video ids: 11 characters
func vid(s string) string { return (s + strings.Repeat("_", 11))[:11] }

type fakeVideo struct {
	id, title, channel, channelTitle string
	dur                              string
	views                            int
}

type fakeYT struct {
	mu       sync.Mutex
	videos   map[string]fakeVideo
	lists    map[string][]string // playlist id -> video ids
	owner    map[string]string   // playlist id -> the playlist's channel
	channels map[string]string   // id -> title
	search   map[string][]string // "type:q" -> ids (channel or video)
	calls    map[string]int
	busy     string // this playlist is not answered for now
}

func (f *fakeYT) handler(t *testing.T) http.Handler {
	js := func(w http.ResponseWriter, v any) { json.NewEncoder(w).Encode(v) }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("X-Goog-Api-Key") != "test-key" || r.URL.Query().Get("key") != "" {
			t.Errorf("key not in the header: %s", r.URL)
		}
		q := r.URL.Query()
		path := strings.TrimPrefix(r.URL.Path, "/")
		f.calls[path]++
		snippet := func(v fakeVideo) map[string]any {
			return map[string]any{"title": v.title, "description": "", "channelId": v.channel, "channelTitle": v.channelTitle,
				"publishedAt": "2026-01-02T03:04:05Z"}
		}
		switch path {
		case "videos":
			var items []any
			for _, id := range strings.Split(q.Get("id"), ",") {
				if v, ok := f.videos[id]; ok {
					items = append(items, map[string]any{"id": id, "snippet": snippet(v),
						"contentDetails": map[string]any{"duration": v.dur}, "statistics": map[string]any{"viewCount": itoa(v.views)}})
				}
			}
			js(w, map[string]any{"items": items})
		case "playlistItems":
			if q.Get("playlistId") == f.busy {
				w.WriteHeader(503)
				return
			}
			ids, ok := f.lists[q.Get("playlistId")]
			if !ok {
				http.Error(w, `{"error":{"errors":[{"reason":"playlistNotFound"}]}}`, 404)
				return
			}
			var items []any
			for _, id := range ids {
				v := f.videos[id]
				items = append(items, map[string]any{
					"snippet": map[string]any{"title": v.title, "description": "", "channelId": f.owner[q.Get("playlistId")],
						"videoOwnerChannelId": v.channel, "videoOwnerChannelTitle": v.channelTitle},
					"contentDetails": map[string]any{"videoId": id}})
			}
			js(w, map[string]any{"items": items})
		case "search":
			var items []any
			for _, id := range f.search[q.Get("type")+":"+q.Get("q")] {
				if q.Get("type") == "channel" {
					items = append(items, map[string]any{"id": map[string]any{"channelId": id}, "snippet": map[string]any{"title": html.EscapeString(f.channels[id])}})
				} else {
					items = append(items, map[string]any{"id": map[string]any{"videoId": id}, "snippet": map[string]any{"title": html.EscapeString(f.videos[id].title)}})
				}
			}
			js(w, map[string]any{"items": items})
		case "channels":
			var items []any
			ids := strings.Split(q.Get("id"), ",")
			if h := q.Get("forHandle"); h != "" {
				ids = []string{f.search["handle:"+h][0]}
			}
			for _, id := range ids {
				if title, ok := f.channels[id]; ok {
					items = append(items, map[string]any{"id": id, "snippet": map[string]any{"title": title}})
				}
			}
			js(w, map[string]any{"items": items})
		default:
			http.NotFound(w, r)
		}
	})
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func ytSetup(t *testing.T) (*pgxpool.Pool, *fakeYT, Config) {
	ctx := context.Background()
	pool, err := store.Open(ctx, pgtest.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, a := range [][2]string{{"Little Grandad", "Song C"}, {"Bed", ""}, {"Toast Club", ""}} {
		if _, err := pool.Exec(ctx, `INSERT INTO artists (year, name, country, latest_release) VALUES (2027, $1, 'UK', nullif($2, ''))`, a[0], a[1]); err != nil {
			t.Fatal(err)
		}
	}
	pool.Exec(ctx, `INSERT INTO artist_ids (artist_id, source, external_id, match, how) SELECT id, 'musicbrainz', 'mb-lg', 'match', 'country+city' FROM artists WHERE name = 'Little Grandad'`)
	var lg, tc int64
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = 'Little Grandad'`).Scan(&lg)
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = 'Toast Club'`).Scan(&tc)
	WriteTopTracks(ctx, pool, lg, "deezer", []string{"Song A", "Song B (Radio Edit)", "Song C"}, "2026-12-23")
	WriteTopTracks(ctx, pool, tc, "lastfm", []string{"Rise"}, "2026-12-23")

	LG, TC, BED1, BED2, FAN, KEXP, SOFAR, SXSW := ch("LG"), ch("TC"), ch("BED1"), ch("BED2"), ch("FAN"), ch("KEXP"), ch("SOFAR"), ch("SXSW")
	f := &fakeYT{calls: map[string]int{}, owner: map[string]string{"PLsxsw": SXSW},
		channels: map[string]string{LG: "Little Grandad", TC: "Toast Club", BED1: "Bed", BED2: "BED Official", FAN: "gig videos", KEXP: "KEXP", SOFAR: "Sofar Sounds", SXSW: "SXSW"},
		videos:   map[string]fakeVideo{}, lists: map[string][]string{}, search: map[string][]string{}}
	add := func(list, id, title, channel, dur string, views int) {
		f.videos[vid(id)] = fakeVideo{vid(id), title, channel, f.channels[channel], dur, views}
		if list != "" {
			f.lists[list] = append(f.lists[list], vid(id))
		}
	}
	// Little Grandad's uploads
	add(uploads(LG), "lgA", "Little Grandad - Song A (Official Video)", LG, "PT3M20S", 1000)
	add(uploads(LG), "lgAteaser", "Song A teaser", LG, "PT30S", 5000)
	add(uploads(LG), "lgBlyric", "Song B (Lyric Video)", LG, "PT3M20S", 500)
	add(uploads(LG), "lgB", "Song B", LG, "PT3M", 300)
	add(uploads(LG), "lgShort", "a short", LG, "PT40S", 9000)
	add(uploads(LG), "lgClive", "Song C (Live at KEXP)", LG, "PT4M", 800)
	add(uploads(LG), "lgOther", "Little Grandad - Other Tune", LG, "PT3M", 50)
	add(uploads(LG), "lgFourth", "Little Grandad - Fourth Tune", LG, "PT3M", 40)
	add(uploads(LG), "lgJam", "Jammin' in the shed", LG, "PT4M", 70)
	// live search for Little Grandad
	add("", "kexp1", "Little Grandad - Full Performance (Live on KEXP)", KEXP, "PT25M", 1500)
	add("", "kexp2", "Little Grandad - Song A (Live on KEXP)", KEXP, "PT4M", 900)
	add("", "react", "Little Grandad live REACTION", FAN, "PT10M", 99999)
	add("", "fanlive", "Little Grandad live at the Windmill", FAN, "PT5M", 200)
	add("", "clip", "Little Grandad live clip", FAN, "PT1M30S", 3000)
	f.search["video:Little Grandad live"] = []string{vid("kexp1"), vid("kexp2"), vid("react"), vid("fanlive"), vid("clip")}
	// Bed: two channels of the name, nothing to check them against
	f.search["channel:Bed"] = []string{BED1, BED2}
	add("", "bedgig", "Bed - live in Austin", FAN, "PT6M", 400)
	add("", "bedsofar", "Bed | Sofar Austin", SOFAR, "PT12M", 100)
	add("", "bedsong", "Joel Corry x RAYE - Bed in the Live Lounge", KEXP, "PT4M", 900000)
	f.search["video:Bed live"] = []string{vid("bedsong"), vid("bedgig"), vid("bedsofar")}
	// Toast Club: found through the SXSW playlist's uploader
	add(uploads(TC), "tcRise", "Toast Club - Rise (Official Video)", TC, "PT3M", 700)
	add("PLsxsw", "tcSxsw", "Toast Club - Rise | SXSW 2027 Showcase", TC, "PT3M30S", 40)
	add("PLsxsw", "bill", "Bed and Toast Club live together", SXSW, "PT30M", 10)
	f.search["video:Toast Club live"] = nil
	f.search["handle:@littlegrandadmusic"] = []string{LG}

	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"relations": []any{map[string]any{"url": map[string]any{"resource": "https://www.youtube.com/@littlegrandadmusic"}}}})
	}))
	t.Cleanup(mb.Close)
	cfg := Defaults("test", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	cfg.MusicBrainz, cfg.MBInterval = mb.URL, 0
	cfg.Backoff, cfg.MBBackoff = []time.Duration{time.Millisecond}, []time.Duration{time.Millisecond}
	cfg.YouTube, cfg.YouTubeKey = srv.URL, "test-key"
	cfg.SXSWPlaylists = map[int][]string{2027: {"PLsxsw"}}
	return pool, f, cfg
}

func links(t *testing.T, pool *pgxpool.Pool, name string) map[string][]string {
	rows, err := pool.Query(context.Background(), `SELECT v.kind, v.video_id FROM artist_videos v JOIN artists a ON a.id = v.artist_id
		WHERE a.name = $1 AND NOT v.hidden ORDER BY v.kind, v.rank`, name)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		out[k] = append(out[k], strings.TrimRight(v, "_"))
	}
	return out
}

func identityOf(pool *pgxpool.Pool, name, source string) string {
	var s string
	pool.QueryRow(context.Background(), `SELECT i.match || ' ' || coalesce(i.how, '') FROM artist_ids i JOIN artists a ON a.id = i.artist_id
		WHERE a.name = $1 AND i.source = $2`, name, source).Scan(&s)
	return s
}

func eq(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func TestYouTube(t *testing.T) {
	ctx := context.Background()
	pool, f, cfg := ytSetup(t)
	sum, err := RunYouTube(ctx, pool, 2027, cfg)
	if err != nil || sum.Stopped != "" {
		t.Fatalf("run: %v %+v", err, sum)
	}
	if got := identityOf(pool, "Little Grandad", "youtube"); got != "match mb-link" {
		t.Errorf("Little Grandad channel: %q", got)
	}
	if got := identityOf(pool, "Toast Club", "youtube"); got != "match tracks" {
		t.Errorf("Toast Club channel: %q", got)
	}
	if got := identityOf(pool, "Bed", "youtube"); got != "shared_name name" {
		t.Errorf("Bed channel: %q", got)
	}
	if f.calls["search"] != 4 { // Bed's channel search, three live searches; none for the other channels
		t.Errorf("searches: %d", f.calls["search"])
	}
	lg := links(t, pool, "Little Grandad")
	if !eq(lg["popular"], []string{"lgA", "lgB", "lgOther", "lgFourth"}) {
		t.Errorf("popular: %v (want Song A, Song B not its lyric video, then fill-ins naming the artist, more than the card shows; no teaser, short, live or jam)", lg["popular"])
	}
	if !eq(lg["live"], []string{"kexp1", "fanlive"}) {
		t.Errorf("live: %v (want the KEXP session, one per channel, then the gig; no reaction or clip)", lg["live"])
	}
	if bed := links(t, pool, "Bed"); !eq(bed["live"], []string{"bedsofar"}) || len(bed["popular"]) != 0 {
		t.Errorf("Bed: %v (want only the session: the name isn't settled, and the Live Lounge song isn't theirs)", bed)
	}
	// a live link stored under the old rule is checked again and its search redone
	var bedID int64
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = 'Bed'`).Scan(&bedID)
	pool.Exec(ctx, `INSERT INTO artist_videos (artist_id, video_id, kind, rank, title, how) VALUES ($1, $2, 'live', 2, 'Joel Corry x RAYE - Bed in the Live Lounge', 'search')`, bedID, vid("bedsong"))
	// and so is one that is talk, not music
	pool.Exec(ctx, `INSERT INTO artist_videos (artist_id, video_id, kind, rank, title, how) VALUES ($1, $2, 'live', 3, 'Bed unpacks the live shows that move them', 'search')`, bedID, vid("bedtalk"))
	tc := links(t, pool, "Toast Club")
	if !eq(tc["sxsw"], []string{"tcSxsw"}) || !eq(tc["popular"], []string{"tcRise"}) {
		t.Errorf("Toast Club: %v", tc)
	}
	if sum.PlaylistTied != 1 || len(sum.Unmatched) != 1 {
		t.Errorf("playlist: tied %d, unmatched %v", sum.PlaylistTied, sum.Unmatched)
	}
	var units int
	pool.QueryRow(ctx, `SELECT sum(units) FROM youtube_quota`).Scan(&units)
	if units != sum.Units || units == 0 {
		t.Errorf("quota booked %d, summary %d", units, sum.Units)
	}

	// A person drops Song A; a video disappears; the next run refills and drops.
	pool.Exec(ctx, `UPDATE artist_videos SET hidden = true WHERE video_id = $1`, vid("lgA"))
	pool.Exec(ctx, `UPDATE youtube_checks SET popular_checked = '2000-01-01'`)
	delete(f.videos, vid("fanlive"))
	f.lists[uploads(ch("LG"))] = f.lists[uploads(ch("LG"))][1:]
	if _, err := RunYouTube(ctx, pool, 2027, cfg); err != nil {
		t.Fatal(err)
	}
	lg = links(t, pool, "Little Grandad")
	if !eq(lg["popular"], []string{"lgB", "lgOther", "lgFourth"}) || !eq(lg["live"], []string{"kexp1"}) {
		t.Errorf("after hide and removal: %v", lg)
	}
	if bed := links(t, pool, "Bed"); !eq(bed["live"], []string{"bedsofar"}) {
		t.Errorf("Bed after the recheck: %v", bed)
	}
}

// A year can have more than one playlist: an act's picks come from all of them, what a
// person dropped takes no place, and while one of them doesn't answer nothing changes.
// A search answers with escaped titles, as YouTube's does.
func TestYouTubeSearchTitles(t *testing.T) {
	pool, f, cfg := ytSetup(t)
	const name = "Amelia's Best Friend & Co"
	f.channels[ch("ABF")] = name
	f.search["channel:"+name] = []string{ch("ABF")}
	y := &yt{runner: &runner{cfg: cfg}, pool: pool, sum: &YTSummary{}}
	found, _, err := y.search(context.Background(), "channel", name, 5)
	if err != nil || len(found) != 1 || !channelIs(found[0].Title, name) {
		t.Fatalf("%v %v", found, err)
	}
}

func TestYouTubePlaylists(t *testing.T) {
	ctx := context.Background()
	pool, f, cfg := ytSetup(t)
	cfg.SXSWPlaylists = map[int][]string{2027: {"PLsxsw", "PLmore"}}
	for _, id := range []string{"tcTwo", "tcThree"} {
		f.videos[vid(id)] = fakeVideo{vid(id), "Toast Club - " + id, ch("TC"), "Toast Club", "PT3M", 5}
	}
	f.lists["PLmore"] = []string{vid("tcSxsw"), vid("tcTwo"), vid("tcThree")}
	picks := func(want ...string) {
		t.Helper()
		if _, err := RunYouTube(ctx, pool, 2027, cfg); err != nil {
			t.Fatal(err)
		}
		if got := links(t, pool, "Toast Club")["sxsw"]; !eq(got, want) {
			t.Errorf("picks: %v, want %v", got, want)
		}
	}
	picks("tcSxsw", "tcTwo")
	pool.Exec(ctx, `UPDATE artist_videos SET hidden = true WHERE video_id = $1`, vid("tcSxsw"))
	picks("tcTwo", "tcThree")
	f.busy = "PLmore"
	picks("tcTwo", "tcThree")
}

func TestYouTubeQuotaAndKey(t *testing.T) {
	ctx := context.Background()
	pool, _, cfg := ytSetup(t)
	cfg.YouTubeDailyUnits = 150 // room for the cheap calls and one search
	sum, err := RunYouTube(ctx, pool, 2027, cfg)
	if err != nil || sum.Stopped != "quota" {
		t.Fatalf("want a stop at the quota: %v %+v", err, sum)
	}
	var checked int
	pool.QueryRow(ctx, `SELECT count(*) FROM youtube_checks WHERE live_checked IS NOT NULL`).Scan(&checked)
	cfg.YouTubeDailyUnits = 100000
	if _, err := RunYouTube(ctx, pool, 2027, cfg); err != nil {
		t.Fatal(err)
	}
	var after int
	pool.QueryRow(ctx, `SELECT count(*) FROM youtube_checks WHERE live_checked IS NOT NULL`).Scan(&after)
	if after != 3 || checked >= 3 {
		t.Errorf("live checked: %d after the stop, %d after the next run", checked, after)
	}
	cfg.YouTubeKey = ""
	if sum, _ := RunYouTube(ctx, pool, 2027, cfg); sum.Skipped == "" {
		t.Error("no key: want skipped")
	}
}

// One act with a bad MusicBrainz id costs only its links; a channel its band left is not
// theirs; and a key that is refused ends the run early.
func TestYouTubeOneFails(t *testing.T) {
	ctx := context.Background()
	pool, _, cfg := ytSetup(t)
	pool.Exec(ctx, `INSERT INTO artist_ids (artist_id, source, external_id, match, how) SELECT id, 'musicbrainz', 'https://gone', 'match', 'person' FROM artists WHERE name = 'Bed'`)
	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/artist/mb-lg") {
			http.NotFound(w, r)
			return
		}
		link := func(id string, ended bool) any {
			return map[string]any{"ended": ended, "url": map[string]any{"resource": "https://www.youtube.com/channel/" + id}}
		}
		json.NewEncoder(w).Encode(map[string]any{"relations": []any{link(ch("FAN"), true), link(ch("LG"), false)}})
	}))
	defer mb.Close()
	cfg.MusicBrainz = mb.URL
	sum, err := RunYouTube(ctx, pool, 2027, cfg)
	if err != nil || sum.Stopped != "" || sum.Errors != 0 {
		t.Fatalf("%+v %v", sum, err)
	}
	if got := identityOf(pool, "Bed", "youtube"); got != "shared_name name" {
		t.Errorf("Bed: %q", got)
	}
	var channel string
	pool.QueryRow(ctx, `SELECT i.external_id FROM artist_ids i JOIN artists a ON a.id = i.artist_id WHERE a.name = 'Little Grandad' AND i.source = 'youtube'`).Scan(&channel)
	if channel != ch("LG") {
		t.Errorf("Little Grandad's channel: %s", channel)
	}

	for i := range 6 {
		pool.Exec(ctx, `INSERT INTO artists (year, name) VALUES (2028, 'Act ' || $1::int)`, i)
	}
	asked := 0
	no := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		http.Error(w, "keyInvalid", http.StatusForbidden)
	}))
	defer no.Close()
	cfg.YouTube = no.URL
	if sum, err = RunYouTube(ctx, pool, 2028, cfg); err == nil || asked != 3 || sum.Errors != 2 {
		t.Errorf("a refused key: %d asked, %+v, %v", asked, sum, err)
	}
}

func TestPause(t *testing.T) {
	for _, c := range []struct {
		due    time.Duration
		failed bool
		want   time.Duration
	}{{-time.Hour, false, time.Minute}, {3 * time.Hour, false, 3 * time.Hour}, {-time.Hour, true, time.Hour}, {3 * time.Hour, true, 3 * time.Hour}} {
		if got := pause(c.due, c.failed); got != c.want {
			t.Errorf("due in %s, failed %v: %s", c.due, c.failed, got)
		}
	}
}
