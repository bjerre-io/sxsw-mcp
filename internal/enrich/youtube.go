package enrich

// YouTube links per artist (docver set sxsw-artist-insights, changes/youtube-links.md):
//
//  0. The SXSW playlist: its videos tied to artists by name (exactly one artist named),
//     kept as kind sxsw; the uploader is a channel candidate, never a match on its own.
//  1. The artist's channel: from MusicBrainz's URL relation (mb-link), else a channel
//     search; a same-name channel is a match only when one of its uploads carries a top
//     track's title (tracks). An auto-generated "- Topic" channel is kept beside it.
//  2. Popular: three distinct top tracks from the channel's uploads, most viewed first;
//     without a matched channel one search for the first top track.
//  3. Live: up to two performances from a "<name> live" search, session channels first.
//
// Quota: units are counted per Pacific day in youtube_quota and the run stops at
// YOUTUBE_DAILY_UNITS; the next run carries on (youtube_checks says what's due).
// YouTube's policies allow API data to be stored for 30 days unless refreshed, so every
// run first refreshes every stored video, and rows not refreshed for 30 days are dropped.
// The key travels in the X-Goog-Api-Key header, never in a URL, so errors can't leak it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // America/Los_Angeles on hosts without a zoneinfo database
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	errQuota   = errors.New("youtube: daily quota spent")
	errRefused = errors.New("youtube refused the request")
)

var pacific = func() *time.Location {
	l, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return time.UTC
	}
	return l
}()

// YTSummary: what a YouTube run did, also written to refresh_log (category youtube).
type YTSummary struct {
	Skipped      string         `json:"skipped,omitempty"`
	Stopped      string         `json:"stopped,omitempty"`
	Units        int            `json:"units"`
	Refreshed    int            `json:"videos_refreshed"`
	Dropped      int            `json:"videos_dropped"`
	Playlist     int            `json:"playlist_videos"`
	PlaylistTied int            `json:"playlist_tied"`
	Unmatched    []string       `json:"playlist_unmatched,omitempty"`
	Channels     map[string]int `json:"channels"`
	Popular      int            `json:"artists_with_popular"`
	Live         int            `json:"artists_with_live"`
	Errors       int            `json:"errors"`
}

// --- names and titles -------------------------------------------------------------

// words: a title as lowercase words, accents folded, & as "and", ¥ as y.
func words(s string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for _, c := range plain(s) {
		switch {
		case c == '&':
			flush()
			out = append(out, "and")
		case c == '\'' || c == '’' || c == '.':
			// "Amelia's", "Black Nylon." : part of the word
		case unicode.IsLetter(c) || unicode.IsDigit(c):
			b.WriteRune(c)
		default:
			flush()
		}
	}
	flush()
	return out
}

// hasPhrase: needle's words appear together, in order, in hay.
func hasPhrase(hay, needle []string) bool {
	if len(needle) == 0 || len(needle) > len(hay) {
		return false
	}
outer:
	for i := 0; i+len(needle) <= len(hay); i++ {
		for j, w := range needle {
			if hay[i+j] != w {
				continue outer
			}
		}
		return true
	}
	return false
}

func hasAny(hay []string, phrases [][]string) bool {
	for _, p := range phrases {
		if hasPhrase(hay, p) {
			return true
		}
	}
	return false
}

func phrases(ss ...string) [][]string {
	var out [][]string
	for _, s := range ss {
		out = append(out, words(s))
	}
	return out
}

var (
	paren       = regexp.MustCompile(`\s*[\(\[][^\)\]]*[\)\]]`)
	featuring   = regexp.MustCompile(`(?i)\s+(feat\.?|ft\.?|featuring|with)\s.*$`)
	performance = phrases("live", "session", "sessions", "en vivo", "ao vivo", "dal vivo", "full set", "concert",
		"concierto", "tiny desk", "in studio", "live at", "live from", "kexp", "audiotree", "colors show", "sofar")
	notMusic = phrases("reaction", "reacts", "reacting", "interview", "karaoke", "tutorial", "lesson", "how to play",
		"slowed", "sped up", "8d", "nightcore", "shorts", "teaser", "trailer", "snippet", "behind the scenes",
		"unboxing", "review", "podcast", "documentary", "episode", "unpacks", "talks about", "in conversation",
		"walkthrough")
	lyricWords  = phrases("lyric", "lyrics", "letra", "lyric video")
	coverWords  = phrases("cover")
	channelJunk = map[string]bool{"topic": true, "vevo": true, "official": true, "oficial": true, "music": true,
		"band": true, "tv": true, "channel": true, "musica": true, "musique": true}
)

// trackCore: a track title without "(Radio Edit)", "[Live]", "- Remastered", "feat. X".
func trackCore(t string) string {
	t = paren.ReplaceAllString(t, "")
	if i := strings.Index(t, " - "); i > 0 {
		t = t[:i]
	}
	return strings.TrimSpace(featuring.ReplaceAllString(t, ""))
}

// channelIs: the channel's title is the artist's name, give or take "Official", "VEVO",
// "- Topic", "Music", "Band".
func channelIs(channelTitle, artist string) bool {
	var core []string
	for _, w := range words(channelTitle) {
		if !channelJunk[w] {
			core = append(core, w)
		}
	}
	a := strings.Join(words(artist), "")
	c := strings.Join(core, "")
	return a != "" && (c == a || strings.TrimSuffix(c, "vevo") == a || strings.TrimSuffix(c, "official") == a)
}

var titleSep = regexp.MustCompile(`\s+[-–—|/]\s+|\s*\|\s*|:\s+`)

// namesArtist: the title is about the artist, not a song or a guest spot that shares
// their name: it starts with the name ("Black Nylon - live at …") that is not a song "by"
// another act ("Shaking Hand by Women Live at …"), or it starts with a session's name and
// a later part is exactly the artist's ("Studio C Sessions: Amelia's Best Friend"). "Joel
// Corry x RAYE - Bed in the Live Lounge", "GoGo Penguin - Bardo (The Biggest Weekend)" and
// "Arlie - Water Damage | Sofar NYC" are not.
func namesArtist(title, artist string) bool {
	name := words(artist)
	parts := titleSep.Split(title, -1)
	if first := words(parts[0]); len(first) >= len(name) && hasPhrase(first[:len(name)], name) {
		return len(first) == len(name) || first[len(name)] != "by"
	} else if !hasAny(first, performance) {
		return false
	}
	for _, p := range parts[1:] {
		if strings.Join(words(p), " ") == strings.Join(name, " ") {
			return true
		}
	}
	return false
}

func isTopic(channelTitle string) bool { return strings.HasSuffix(channelTitle, " - Topic") }

// --- API ---------------------------------------------------------------------------

type ytVideo struct {
	ID, Title, Desc, ChannelID, ChannelTitle string
	Published                                time.Time
	Dur                                      int
	Views                                    int64
}

var isoDur = regexp.MustCompile(`^P(?:(\d+)D)?T?(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?$`)

func parseDur(s string) int {
	m := isoDur.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n := func(x string) int { v, _ := strconv.Atoi(x); return v }
	return n(m[1])*86400 + n(m[2])*3600 + n(m[3])*60 + n(m[4])
}

type yt struct {
	*runner
	pool  *pgxpool.Pool
	sum   *YTSummary
	today string
}

// spend books units against today's quota (Pacific day), or says the quota is spent.
func (y *yt) spend(ctx context.Context, units int) error {
	day := time.Now().In(pacific).Format(time.DateOnly)
	var used int
	err := y.pool.QueryRow(ctx, `
		INSERT INTO youtube_quota (day, units) VALUES ($1, $2)
		ON CONFLICT (day) DO UPDATE SET units = youtube_quota.units + EXCLUDED.units
		WHERE youtube_quota.units + EXCLUDED.units <= $3
		RETURNING units`, day, units, y.cfg.YouTubeDailyUnits).Scan(&used)
	if errors.Is(err, pgx.ErrNoRows) {
		return errQuota
	}
	if err != nil {
		return err
	}
	y.sum.Units += units
	return nil
}

// call: one YouTube Data API request of the given quota cost. 404 is "none" (nil, with
// found false); 403 quotaExceeded spends the rest of the day; 5xx/429 back off.
func (y *yt) call(ctx context.Context, path string, q url.Values, cost int, out any) (found bool, err error) {
	u := y.cfg.YouTube + "/" + path + "?" + q.Encode()
	tries := append([]time.Duration{0}, y.cfg.Backoff...)
	var last error
	for _, wait := range tries {
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		if err := y.spend(ctx, cost); err != nil {
			return false, err
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
		req.Header.Set("X-Goog-Api-Key", y.cfg.YouTubeKey)
		req.Header.Set("Accept", "application/json")
		res, err := y.cfg.HTTP.Do(req)
		if err != nil {
			last = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		res.Body.Close()
		switch {
		case err != nil || res.StatusCode == 429 || res.StatusCode >= 500:
			last = fmt.Errorf("youtube %s: %s", path, res.Status)
			continue
		case res.StatusCode == 404:
			return false, nil
		case res.StatusCode == 403 && strings.Contains(string(body), "quotaExceeded"):
			y.pool.Exec(ctx, `UPDATE youtube_quota SET units = greatest(units, $2) WHERE day = $1`,
				time.Now().In(pacific).Format(time.DateOnly), y.cfg.YouTubeDailyUnits)
			return false, errQuota
		case res.StatusCode != 200:
			return false, fmt.Errorf("%w: %s: %s: %.300s", errRefused, path, res.Status, body)
		}
		return true, json.Unmarshal(body, out)
	}
	return false, fmt.Errorf("%w: %v", errTransient, last)
}

// videos: details for up to any number of ids, 50 a call (1 unit each).
func (y *yt) videos(ctx context.Context, ids []string) (map[string]ytVideo, error) {
	out := map[string]ytVideo{}
	for len(ids) > 0 {
		n := min(50, len(ids))
		var res struct {
			Items []struct {
				ID      string `json:"id"`
				Snippet struct {
					Title        string    `json:"title"`
					Description  string    `json:"description"`
					ChannelID    string    `json:"channelId"`
					ChannelTitle string    `json:"channelTitle"`
					PublishedAt  time.Time `json:"publishedAt"`
				} `json:"snippet"`
				ContentDetails struct {
					Duration string `json:"duration"`
				} `json:"contentDetails"`
				Statistics struct {
					ViewCount string `json:"viewCount"`
				} `json:"statistics"`
			} `json:"items"`
		}
		q := url.Values{"part": {"snippet,contentDetails,statistics"}, "id": {strings.Join(ids[:n], ",")}, "maxResults": {"50"}}
		if _, err := y.call(ctx, "videos", q, 1, &res); err != nil {
			return out, err
		}
		for _, it := range res.Items {
			views, _ := strconv.ParseInt(it.Statistics.ViewCount, 10, 64)
			out[it.ID] = ytVideo{ID: it.ID, Title: it.Snippet.Title, Desc: it.Snippet.Description,
				ChannelID: it.Snippet.ChannelID, ChannelTitle: it.Snippet.ChannelTitle,
				Published: it.Snippet.PublishedAt, Dur: parseDur(it.ContentDetails.Duration), Views: views}
		}
		ids = ids[n:]
	}
	return out, nil
}

type plItem struct {
	VideoID, Title, Desc, OwnerID, OwnerTitle, PlaylistOwner string
}

// playlist: up to pages×50 items of a playlist (1 unit a page); none if it doesn't exist.
func (y *yt) playlist(ctx context.Context, id string, pages int) ([]plItem, error) {
	var out []plItem
	token := ""
	for p := 0; p < pages; p++ {
		var res struct {
			NextPageToken string `json:"nextPageToken"`
			Items         []struct {
				Snippet struct {
					Title                  string `json:"title"`
					Description            string `json:"description"`
					ChannelID              string `json:"channelId"`
					VideoOwnerChannelID    string `json:"videoOwnerChannelId"`
					VideoOwnerChannelTitle string `json:"videoOwnerChannelTitle"`
				} `json:"snippet"`
				ContentDetails struct {
					VideoID string `json:"videoId"`
				} `json:"contentDetails"`
			} `json:"items"`
		}
		q := url.Values{"part": {"snippet,contentDetails"}, "playlistId": {id}, "maxResults": {"50"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		found, err := y.call(ctx, "playlistItems", q, 1, &res)
		if err != nil || !found {
			return out, err
		}
		for _, it := range res.Items {
			if it.ContentDetails.VideoID == "" {
				continue
			}
			out = append(out, plItem{it.ContentDetails.VideoID, it.Snippet.Title, it.Snippet.Description,
				it.Snippet.VideoOwnerChannelID, it.Snippet.VideoOwnerChannelTitle, it.Snippet.ChannelID})
		}
		if token = res.NextPageToken; token == "" {
			break
		}
	}
	return out, nil
}

// uploads: a channel's uploads playlist (UC… → UU…).
func uploads(channelID string) string {
	if strings.HasPrefix(channelID, "UC") {
		return "UU" + channelID[2:]
	}
	return ""
}

type ytChannel struct{ ID, Title string }

// search: 100 units a call.
func (y *yt) search(ctx context.Context, kind, q string, n int) ([]ytChannel, []string, error) {
	var res struct {
		Items []struct {
			ID struct {
				VideoID   string `json:"videoId"`
				ChannelID string `json:"channelId"`
			} `json:"id"`
			Snippet struct {
				Title        string `json:"title"`
				ChannelTitle string `json:"channelTitle"`
			} `json:"snippet"`
		} `json:"items"`
	}
	params := url.Values{"part": {"snippet"}, "type": {kind}, "q": {q}, "maxResults": {strconv.Itoa(n)}}
	if kind == "video" {
		params.Set("videoCategoryId", "10") // Music
	}
	if _, err := y.call(ctx, "search", params, 100, &res); err != nil {
		return nil, nil, err
	}
	var chans []ytChannel
	var vids []string
	for _, it := range res.Items {
		if it.ID.ChannelID != "" && kind == "channel" {
			// Titles come HTML-escaped from a search ("Amelia&#39;s"), and from nowhere else.
			chans = append(chans, ytChannel{it.ID.ChannelID, html.UnescapeString(it.Snippet.Title)})
		}
		if it.ID.VideoID != "" {
			vids = append(vids, it.ID.VideoID)
		}
	}
	return chans, vids, nil
}

// channels: titles for channel ids, or one channel by @handle (1 unit a call).
func (y *yt) channels(ctx context.Context, ids []string, handle string) ([]ytChannel, error) {
	var out []ytChannel
	for len(ids) > 0 || handle != "" {
		q := url.Values{"part": {"snippet"}, "maxResults": {"50"}}
		n := 0
		if handle != "" {
			q.Set("forHandle", handle)
			handle = ""
		} else {
			n = min(50, len(ids))
			q.Set("id", strings.Join(ids[:n], ","))
		}
		var res struct {
			Items []struct {
				ID      string `json:"id"`
				Snippet struct {
					Title string `json:"title"`
				} `json:"snippet"`
			} `json:"items"`
		}
		if _, err := y.call(ctx, "channels", q, 1, &res); err != nil {
			return out, err
		}
		for _, it := range res.Items {
			out = append(out, ytChannel{it.ID, it.Snippet.Title})
		}
		ids = ids[n:]
	}
	return out, nil
}

// --- the run -------------------------------------------------------------------------

type ytArtist struct {
	id                     int64
	name, mbid             string
	tracks                 []string // top tracks (Deezer, then Last.fm), then the latest release
	own, topic             identity
	ownPerson, topicPerson bool
	channelDue, popularDue bool
	liveDue                bool
	candidates             []ytChannel // from the SXSW playlist's uploaders
	exclude                map[string]bool
}

type pick struct {
	v     ytVideo
	kind  string
	rank  int
	track string
	how   string
}

// RunYouTube does the YouTube steps for a year's artists, as far as the day's quota goes.
func RunYouTube(ctx context.Context, pool *pgxpool.Pool, year int, cfg Config) (YTSummary, error) {
	sum := YTSummary{Channels: map[string]int{}}
	if cfg.YouTubeKey == "" {
		sum.Skipped = "YOUTUBE_API_KEY is not set"
		return sum, nil
	}
	y := &yt{runner: &runner{cfg: cfg}, pool: pool, sum: &sum, today: time.Now().UTC().Format(time.DateOnly)}
	err := y.run(ctx, year)
	if errors.Is(err, errQuota) {
		sum.Stopped, err = "quota", nil
	}
	if err != nil && ctx.Err() == nil {
		sum.Stopped = err.Error()
	}
	notes, _ := json.Marshal(sum)
	_, lerr := pool.Exec(ctx, `INSERT INTO refresh_log (category, added, changed, notes) VALUES ('youtube', $1, $2, $3)`,
		sum.Popular+sum.Live, sum.Refreshed, fmt.Sprintf("year %d: %s", year, notes))
	if err == nil {
		err = lerr
	}
	return sum, err
}

func (y *yt) run(ctx context.Context, year int) error {
	if err := y.refresh(ctx, year); err != nil {
		return err
	}
	artists, err := y.load(ctx, year)
	if err != nil {
		return err
	}
	if err := y.sxswPlaylists(ctx, y.cfg.SXSWPlaylists[year], artists); err != nil {
		return err
	}
	refused := 0 // in a row
	for _, a := range artists {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := y.artist(ctx, a); err != nil {
			if errors.Is(err, errQuota) || ctx.Err() != nil {
				return err
			}
			// Refused once is this act's (a private playlist); again and again, the key's.
			if !errors.Is(err, errRefused) {
				refused = 0
			} else if refused++; refused == 3 {
				return err
			}
			y.cfg.Log.Warn("youtube", "artist", a.name, "err", err)
			y.sum.Errors++
			continue
		}
		refused = 0
	}
	return nil
}

// refresh: every stored video and channel name of the year, refreshed in batches; videos
// gone from YouTube and rows not refreshed for 30 days are dropped (a person's links lose
// their YouTube fields instead).
func (y *yt) refresh(ctx context.Context, year int) error {
	rows, err := y.pool.Query(ctx, `SELECT DISTINCT v.video_id FROM artist_videos v JOIN artists a ON a.id = v.artist_id
		WHERE a.year = $1 AND NOT v.hidden`, year)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	got, err := y.videos(ctx, ids)
	if err != nil && !errors.Is(err, errTransient) {
		return err
	}
	for _, id := range ids {
		v, ok := got[id]
		if !ok {
			if err == nil { // the answer was complete: the video is gone or private
				y.pool.Exec(ctx, `DELETE FROM artist_videos WHERE video_id = $1 AND how <> 'person' AND NOT hidden`, id)
				y.sum.Dropped++
			}
			continue
		}
		if _, err := y.pool.Exec(ctx, `UPDATE artist_videos SET title = $2, channel_id = $3, channel_title = $4,
			published = $5, duration_s = $6, views = $7, taken = $8 WHERE video_id = $1 AND NOT hidden`,
			id, v.Title, v.ChannelID, v.ChannelTitle, v.Published, v.Dur, v.Views, y.today); err != nil {
			return err
		}
		y.sum.Refreshed++
	}
	// Live links picked under an older rule are checked again by title (no quota):
	// one that fails is dropped and the artist's live search is done again.
	lrows, err := y.pool.Query(ctx, `SELECT v.artist_id, v.video_id, coalesce(v.title, ''), a.name FROM artist_videos v
		JOIN artists a ON a.id = v.artist_id WHERE a.year = $1 AND v.kind = 'live' AND v.how <> 'person' AND NOT v.hidden`, year)
	if err != nil {
		return err
	}
	type liveRow struct {
		artist          int64
		id, title, name string
	}
	stored, err := pgx.CollectRows(lrows, func(r pgx.CollectableRow) (liveRow, error) {
		var l liveRow
		return l, r.Scan(&l.artist, &l.id, &l.title, &l.name)
	})
	if err != nil {
		return err
	}
	for _, l := range stored {
		if l.title == "" || namesArtist(l.title, l.name) && !hasAny(words(l.title), notMusic) {
			continue
		}
		if _, err := y.pool.Exec(ctx, `DELETE FROM artist_videos WHERE artist_id = $1 AND video_id = $2`, l.artist, l.id); err != nil {
			return err
		}
		if _, err := y.pool.Exec(ctx, `UPDATE youtube_checks SET live_checked = NULL WHERE artist_id = $1`, l.artist); err != nil {
			return err
		}
		y.sum.Dropped++
	}
	tag, derr := y.pool.Exec(ctx, `DELETE FROM artist_videos WHERE taken < $1::date - 30 AND how <> 'person' AND NOT hidden`, y.today)
	if derr != nil {
		return derr
	}
	y.sum.Dropped += int(tag.RowsAffected())
	if _, derr := y.pool.Exec(ctx, `UPDATE artist_videos SET title = NULL, channel_title = NULL, views = NULL, duration_s = NULL,
		published = NULL WHERE taken < $1::date - 30 AND (how = 'person' OR hidden)`, y.today); derr != nil {
		return derr
	}
	// channel titles of the year's YouTube identities
	rows, err = y.pool.Query(ctx, `SELECT DISTINCT i.external_id FROM artist_ids i JOIN artists a ON a.id = i.artist_id
		WHERE a.year = $1 AND i.source IN ('youtube', 'youtube_topic') AND i.external_id LIKE 'UC%'`, year)
	if err != nil {
		return err
	}
	chans, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	titles, err := y.channels(ctx, chans, "")
	for _, c := range titles {
		y.pool.Exec(ctx, `UPDATE artist_ids SET external_name = $2 WHERE external_id = $1 AND source IN ('youtube', 'youtube_topic')`, c.ID, c.Title)
	}
	if errors.Is(err, errTransient) {
		return nil
	}
	return err
}

func (y *yt) load(ctx context.Context, year int) ([]*ytArtist, error) {
	rows, err := y.pool.Query(ctx, `
		SELECT a.id, a.name, coalesce(mb.external_id, ''), coalesce(a.latest_release, ''),
		       coalesce(o.external_id, ''), coalesce(o.external_name, ''), coalesce(o.match, ''), coalesce(o.how, ''),
		       coalesce(t.external_id, ''), coalesce(t.external_name, ''), coalesce(t.match, ''), coalesce(t.how, ''),
		       o.artist_id IS NULL OR (o.how IS DISTINCT FROM 'person' AND o.match <> 'match'
		         AND coalesce(c.channel_checked, o.checked) < $2::date - 30),
		       c.popular_checked IS NULL OR c.popular_checked < $2::date - 30,
		       c.live_checked IS NULL OR c.live_checked < $2::date - CASE
		         WHEN a.showcase_date BETWEEN $2::date - 7 AND $2::date + 30 THEN 7 ELSE 30 END
		FROM artists a
		LEFT JOIN artist_ids mb ON mb.artist_id = a.id AND mb.source = 'musicbrainz' AND mb.match = 'match'
		LEFT JOIN artist_ids o ON o.artist_id = a.id AND o.source = 'youtube'
		LEFT JOIN artist_ids t ON t.artist_id = a.id AND t.source = 'youtube_topic'
		LEFT JOIN youtube_checks c ON c.artist_id = a.id
		WHERE a.year = $1
		ORDER BY least(c.channel_checked, c.popular_checked, c.live_checked) NULLS FIRST, a.name`, year, y.today)
	if err != nil {
		return nil, err
	}
	var out []*ytArtist
	for rows.Next() {
		a := &ytArtist{exclude: map[string]bool{}}
		var release, ownHow, topicHow string
		if err := rows.Scan(&a.id, &a.name, &a.mbid, &release,
			&a.own.externalID, &a.own.externalName, &a.own.match, &ownHow,
			&a.topic.externalID, &a.topic.externalName, &a.topic.match, &topicHow,
			&a.channelDue, &a.popularDue, &a.liveDue); err != nil {
			rows.Close()
			return nil, err
		}
		a.own.how, a.topic.how = ownHow, topicHow
		a.ownPerson, a.topicPerson = ownHow == "person", topicHow == "person"
		if release != "" {
			a.tracks = append(a.tracks, release)
		}
		out = append(out, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, a := range out {
		trows, err := y.pool.Query(ctx, `SELECT title FROM artist_top_tracks WHERE artist_id = $1
			ORDER BY CASE source WHEN 'deezer' THEN 0 ELSE 1 END, rank`, a.id)
		if err != nil {
			return nil, err
		}
		titles, err := pgx.CollectRows(trows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		var tracks []string
		for _, t := range append(titles, a.tracks...) { // the latest release last
			if k := strings.Join(words(trackCore(t)), " "); k != "" && !seen[k] {
				seen[k] = true
				tracks = append(tracks, t)
			}
		}
		a.tracks = tracks
		vrows, err := y.pool.Query(ctx, `SELECT video_id FROM artist_videos WHERE artist_id = $1 AND (hidden OR how = 'person')`, a.id)
		if err != nil {
			return nil, err
		}
		ids, err := pgx.CollectRows(vrows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			a.exclude[id] = true
		}
	}
	return out, nil
}

// tieToArtist: the one artist a playlist video names, by title, else by description.
func tieToArtist(it plItem, artists []*ytArtist) *ytArtist {
	for _, text := range []string{it.Title, it.Desc} {
		hay := words(text)
		var named []*ytArtist
		for _, a := range artists {
			if hasPhrase(hay, words(a.name)) {
				named = append(named, a)
			}
		}
		// "bed" inside "Bedroom Tapes" can't match (whole words), but a short name can
		// still be a plain word: prefer an artist named before " - " when several are.
		if len(named) > 1 {
			if i := strings.Index(text, " - "); i > 0 {
				head := words(text[:i])
				var lead []*ytArtist
				for _, a := range named {
					if strings.Join(head, " ") == strings.Join(words(a.name), " ") {
						lead = append(lead, a)
					}
				}
				named = lead
			}
		}
		if len(named) == 1 {
			return named[0]
		}
		if len(named) > 1 {
			return nil // a bill: listed, not guessed
		}
	}
	return nil
}

// sxswPlaylists ties the videos of all the year's playlists to their artists and replaces
// what an artist had from them. All or none: with one playlist missing, an artist would
// lose the picks that came from it, so a passing failure leaves everything as it was.
func (y *yt) sxswPlaylists(ctx context.Context, playlists []string, artists []*ytArtist) error {
	later := func(err error) error {
		if !errors.Is(err, errTransient) {
			return err
		}
		y.cfg.Log.Warn("youtube sxsw playlists", "err", err)
		y.sum.Errors++
		return nil
	}
	var items []plItem
	for _, id := range playlists {
		its, err := y.playlist(ctx, id, 10)
		if err != nil {
			return later(err)
		}
		for _, it := range its {
			if !slices.ContainsFunc(items, func(x plItem) bool { return x.VideoID == it.VideoID }) {
				items = append(items, it)
			}
		}
	}
	y.sum.Playlist = len(items)
	tied := map[*ytArtist][]plItem{}
	for _, it := range items {
		a := tieToArtist(it, artists)
		if a == nil {
			y.sum.Unmatched = append(y.sum.Unmatched, it.Title)
			continue
		}
		tied[a] = append(tied[a], it)
	}
	var ids []string
	for _, its := range tied {
		for _, it := range its {
			ids = append(ids, it.VideoID)
		}
	}
	details, err := y.videos(ctx, ids)
	if err != nil {
		return later(err)
	}
	for a, its := range tied {
		var picks []pick
		for _, it := range its {
			v, ok := details[it.VideoID]
			if !ok || a.exclude[it.VideoID] || len(picks) == 2 {
				continue
			}
			picks = append(picks, pick{v: v, kind: "sxsw", rank: len(picks) + 1, how: "sxsw-playlist"})
			if it.OwnerID != "" && it.OwnerID != it.PlaylistOwner {
				a.candidates = append(a.candidates, ytChannel{it.OwnerID, it.OwnerTitle})
			}
		}
		if err := y.write(ctx, a, "sxsw", picks); err != nil {
			return err
		}
		y.sum.PlaylistTied++
	}
	return nil
}

func (y *yt) artist(ctx context.Context, a *ytArtist) error {
	if a.channelDue && !a.ownPerson {
		if err := y.channel(ctx, a); err != nil {
			return err
		}
		a.popularDue = true // a new channel answer means new picks
	}
	if a.popularDue {
		if err := y.popular(ctx, a); err != nil {
			return err
		}
	}
	if a.liveDue {
		if err := y.live(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

var (
	ytChannelURL = regexp.MustCompile(`youtube\.com/channel/(UC[A-Za-z0-9_-]{22})`)
	ytHandleURL  = regexp.MustCompile(`youtube\.com/(@[A-Za-z0-9._-]+)`)
)

// carries: one of the channel's latest uploads has a top track's title.
func (y *yt) carries(ctx context.Context, channelID string, tracks []string) (bool, error) {
	items, err := y.playlist(ctx, uploads(channelID), 1)
	if err != nil {
		return false, err
	}
	for _, it := range items {
		title := words(it.Title)
		for _, t := range tracks {
			if hasPhrase(title, words(trackCore(t))) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (y *yt) channel(ctx context.Context, a *ytArtist) error {
	own, topic := identity{match: "not_found"}, identity{}
	settled := false
	// 1. MusicBrainz's URL relation
	if a.mbid != "" {
		entry, err := y.lookup(ctx, a.mbid)
		if errors.Is(err, errTransient) || ctx.Err() != nil {
			return err
		}
		if err != nil { // a wrong or deleted entry: the search below may still find the channel
			y.cfg.Log.Warn("youtube: musicbrainz links", "artist", a.name, "err", err)
		}
		for _, x := range entry.Relations {
			if x.Ended { // a channel they left
				continue
			}
			var found []ytChannel
			if m := ytChannelURL.FindStringSubmatch(x.URL.Resource); m != nil {
				cs, err := y.channels(ctx, []string{m[1]}, "")
				if err != nil {
					return err
				}
				found = cs
			} else if m := ytHandleURL.FindStringSubmatch(x.URL.Resource); m != nil {
				cs, err := y.channels(ctx, nil, m[1])
				if err != nil {
					return err
				}
				found = cs
			}
			if len(found) == 1 && !settled {
				own, settled = identity{"match", found[0].ID, found[0].Title, "mb-link", ""}, true
			}
		}
	}
	// 2. the SXSW playlist's uploader, then a channel search
	if !settled {
		cands := a.candidates
		var passed []ytChannel
		check := func(cs []ytChannel) error {
			for _, c := range cs {
				if !channelIs(c.Title, a.name) {
					continue
				}
				ok := false
				if len(a.tracks) > 0 {
					var err error
					if ok, err = y.carries(ctx, c.ID, a.tracks); err != nil {
						return err
					}
				}
				if ok {
					passed = append(passed, c)
				}
			}
			return nil
		}
		if err := check(cands); err != nil {
			return err
		}
		if len(passed) == 0 {
			found, _, err := y.search(ctx, "channel", a.name, 5)
			if err != nil {
				return err
			}
			cands = append(cands, found...)
			if err := check(found); err != nil {
				return err
			}
		}
		var ownPass, ownNamed []ytChannel
		seen := map[string]bool{}
		for _, c := range cands {
			if seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			passes := false
			for _, p := range passed {
				passes = passes || p.ID == c.ID
			}
			switch {
			case isTopic(c.Title) && passes && topic.match == "":
				topic = identity{"match", c.ID, c.Title, "tracks", ""}
			case isTopic(c.Title):
			case passes:
				ownPass = append(ownPass, c)
			case channelIs(c.Title, a.name):
				ownNamed = append(ownNamed, c)
			}
		}
		switch {
		case len(ownPass) == 1:
			own = identity{"match", ownPass[0].ID, ownPass[0].Title, "tracks", ""}
		case len(ownPass) > 1:
			own = identity{"shared_name", ownPass[0].ID, ownPass[0].Title, "tracks", fmt.Sprintf("%d channels of this name carry its songs", len(ownPass))}
		case len(ownNamed) == 1:
			note := "a channel of this name; none of its latest uploads is a known song"
			if len(a.tracks) == 0 {
				note = "a channel of this name; no top tracks to check it against"
			}
			own = identity{"uncertain", ownNamed[0].ID, ownNamed[0].Title, "name", note}
		case len(ownNamed) > 1:
			own = identity{"shared_name", ownNamed[0].ID, ownNamed[0].Title, "name", fmt.Sprintf("%d channels of this name", len(ownNamed))}
		}
	}
	y.sum.Channels[own.match]++
	if err := writeID(ctx, y.pool, a.id, "youtube", own, y.today); err != nil {
		return err
	}
	a.own = own
	if topic.match != "" && !a.topicPerson {
		if err := writeID(ctx, y.pool, a.id, "youtube_topic", topic, y.today); err != nil {
			return err
		}
		a.topic = topic
	}
	_, err := y.pool.Exec(ctx, `INSERT INTO youtube_checks (artist_id, channel_checked) VALUES ($1, $2)
		ON CONFLICT (artist_id) DO UPDATE SET channel_checked = EXCLUDED.channel_checked`, a.id, y.today)
	return err
}

// How many clips an artist keeps, best first. The card shows the first three songs and
// two live ones; the rest is for listening deeper (docver sxsw-web, changes/listen-deeper.md).
const (
	maxSongs = 8
	maxLive  = 5
)

// usable: a video worth linking as a song: 1-15 minutes, not a teaser, reaction, interview.
func usable(v ytVideo) bool {
	t := words(v.Title)
	return v.Dur >= 60 && v.Dur <= 900 && !hasAny(t, notMusic)
}

func (y *yt) popular(ctx context.Context, a *ytArtist) error {
	var chans []string
	if a.own.match == "match" {
		chans = append(chans, a.own.externalID)
	}
	if a.topic.match == "match" {
		chans = append(chans, a.topic.externalID)
	}
	var pool []ytVideo
	how := "channel"
	if len(chans) > 0 {
		var ids []string
		for i, c := range chans {
			items, err := y.playlist(ctx, uploads(c), map[bool]int{true: 3, false: 2}[i == 0])
			if err != nil {
				return err
			}
			for _, it := range items {
				ids = append(ids, it.VideoID)
			}
		}
		got, err := y.videos(ctx, ids)
		if err != nil {
			return err
		}
		for _, v := range got {
			pool = append(pool, v)
		}
	} else if len(a.tracks) > 0 {
		how = "search"
		_, ids, err := y.search(ctx, "video", a.name+" "+trackCore(a.tracks[0]), 5)
		if err != nil {
			return err
		}
		got, err := y.videos(ctx, ids)
		if err != nil {
			return err
		}
		for _, v := range got {
			if channelIs(v.ChannelTitle, a.name) {
				pool = append(pool, v)
			}
		}
	}
	var cands []ytVideo
	for _, v := range pool {
		if usable(v) && !hasAny(words(v.Title), performance) && !a.exclude[v.ID] {
			cands = append(cands, v)
		}
	}
	// lyric videos last, then most viewed
	sort.SliceStable(cands, func(i, j int) bool {
		li, lj := hasAny(words(cands[i].Title), lyricWords), hasAny(words(cands[j].Title), lyricWords)
		if li != lj {
			return !li
		}
		return cands[i].Views > cands[j].Views
	})
	var picks []pick
	used := map[string]bool{}
	for _, t := range a.tracks {
		if len(picks) == maxSongs {
			break
		}
		tw := words(trackCore(t))
		for _, v := range cands {
			if !used[v.ID] && hasPhrase(words(v.Title), tw) {
				used[v.ID] = true
				picks = append(picks, pick{v: v, kind: "popular", rank: len(picks) + 1, track: t, how: how})
				break
			}
		}
	}
	if how == "channel" {
		for _, v := range cands {
			if len(picks) == maxSongs {
				break
			}
			// a fill-in names the artist (or is on the Topic channel): not a jam or a vlog
			if !used[v.ID] && !hasAny(words(v.Title), lyricWords) &&
				(hasPhrase(words(v.Title), words(a.name)) || isTopic(v.ChannelTitle)) {
				used[v.ID] = true
				picks = append(picks, pick{v: v, kind: "popular", rank: len(picks) + 1, how: how})
			}
		}
	}
	if err := y.write(ctx, a, "popular", picks); err != nil {
		return err
	}
	if len(picks) > 0 {
		y.sum.Popular++
	}
	_, err := y.pool.Exec(ctx, `INSERT INTO youtube_checks (artist_id, popular_checked) VALUES ($1, $2)
		ON CONFLICT (artist_id) DO UPDATE SET popular_checked = EXCLUDED.popular_checked`, a.id, y.today)
	return err
}

func (y *yt) sessionChannel(ctx context.Context, v ytVideo) bool {
	var name string
	err := y.pool.QueryRow(ctx, `SELECT name FROM live_channels WHERE channel_id = $1`, v.ChannelID).Scan(&name)
	if err == nil {
		return true
	}
	rows, err := y.pool.Query(ctx, `SELECT name FROM live_channels WHERE channel_id IS NULL`)
	if err != nil {
		return false
	}
	names, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, n := range names {
		if norm(n) == norm(v.ChannelTitle) {
			y.pool.Exec(ctx, `UPDATE live_channels SET channel_id = $2 WHERE name = $1 AND channel_id IS NULL`, n, v.ChannelID)
			return true
		}
	}
	return false
}

func (y *yt) live(ctx context.Context, a *ytArtist) error {
	_, ids, err := y.search(ctx, "video", a.name+" live", 25)
	if err != nil {
		return err
	}
	got, err := y.videos(ctx, ids)
	if err != nil {
		return err
	}
	name := words(a.name)
	ownID := ""
	if a.own.match == "match" {
		ownID = a.own.externalID
	}
	type cand struct {
		v       ytVideo
		session bool
	}
	var cands []cand
	for _, id := range ids { // search order, for ties
		v, ok := got[id]
		if !ok || a.exclude[id] {
			continue
		}
		t := words(v.Title)
		own := ownID != "" && v.ChannelID == ownID
		session := y.sessionChannel(ctx, v)
		switch {
		case !hasPhrase(t, name), !namesArtist(v.Title, a.name), v.Dur < 120, hasAny(t, notMusic), hasAny(t, lyricWords):
			continue
		case !hasAny(t, performance) && !session:
			continue
		case hasAny(t, coverWords) && !own:
			continue
		case a.own.match != "match" && !session: // name not settled: only sessions vouch for it
			continue
		}
		cands = append(cands, cand{v, session})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].session != cands[j].session {
			return cands[i].session
		}
		return cands[i].v.Views > cands[j].v.Views
	})
	var picks []pick
	perChannel := map[string]bool{}
	for _, c := range cands {
		if len(picks) == maxLive {
			break
		}
		if c.v.ChannelID != ownID && perChannel[c.v.ChannelID] {
			continue
		}
		perChannel[c.v.ChannelID] = true
		picks = append(picks, pick{v: c.v, kind: "live", rank: len(picks) + 1, how: "search"})
	}
	if err := y.write(ctx, a, "live", picks); err != nil {
		return err
	}
	if len(picks) > 0 {
		y.sum.Live++
	}
	_, err = y.pool.Exec(ctx, `INSERT INTO youtube_checks (artist_id, live_checked) VALUES ($1, $2)
		ON CONFLICT (artist_id) DO UPDATE SET live_checked = EXCLUDED.live_checked`, a.id, y.today)
	return err
}

// write replaces an artist's links of one kind; hidden and a person's links stay, and a
// video already linked under another kind keeps that one.
func (y *yt) write(ctx context.Context, a *ytArtist, kind string, picks []pick) error {
	return pgx.BeginFunc(ctx, y.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM artist_videos WHERE artist_id = $1 AND kind = $2 AND NOT hidden AND how <> 'person'`, a.id, kind); err != nil {
			return err
		}
		for _, p := range picks {
			if _, err := tx.Exec(ctx, `
				INSERT INTO artist_videos (artist_id, video_id, kind, rank, title, channel_id, channel_title, published,
				  duration_s, views, track, how, taken)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
				ON CONFLICT (artist_id, video_id) DO NOTHING`,
				a.id, p.v.ID, kind, p.rank, p.v.Title, p.v.ChannelID, p.v.ChannelTitle, p.v.Published,
				p.v.Dur, p.v.Views, nullable(p.track), p.how, y.today); err != nil {
				return err
			}
			a.exclude[p.v.ID] = true
		}
		return nil
	})
}
