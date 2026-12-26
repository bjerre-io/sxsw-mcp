// Package enrich ties showcase artists to MusicBrainz and Deezer: which entry is theirs,
// how sure that is, MusicBrainz tags, and Deezer fan counts. Neither source needs a key.
// Last.fm is not here: it is written by a Claude routine through record_lastfm.
//
// Rules (docver set sxsw-artist-insights, design.md "Identity"):
//   - MusicBrainz: same name (or alias), same country, and a second thing agreeing (the
//     hometown city in the entry's area or disambiguation, or a tag matching the genre).
//     Country alone is uncertain.
//   - Deezer: the id from MusicBrainz's URL relations settles it. Otherwise a single
//     same-name Deezer artist whose top tracks share a title with the MusicBrainz
//     recordings, or have the song of the act's video in SXSW's playlist; of several, the
//     only one with that song. Else several are shared_name, one is uncertain. Where
//     Last.fm's page of the name is not clearly one act's, the song doesn't settle it:
//     Deezer's may be a heap of several acts too (Orca, gash), and is for a person.
//   - A lookup that fails (5xx, 429, network) is retried with backoff, then skipped:
//     nothing is written for it, never not_found.
//   - Rows a person settled (how = 'person') are not overwritten; tags, fans and top tracks
//     are fetched by their id.
//   - When an entry stops being the artist's, what came from it is deleted (Forget).
package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/bjerre-io/sxsw-mcp/internal/research"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	uninorm "golang.org/x/text/unicode/norm"
)

type Config struct {
	MusicBrainz string        // https://musicbrainz.org/ws/2
	Deezer      string        // https://api.deezer.com
	UserAgent   string        // MusicBrainz asks for a descriptive one
	MBInterval  time.Duration // at most one request per this (MusicBrainz: 1 s)
	Backoff     []time.Duration
	MBBackoff   []time.Duration // MusicBrainz's own: it refuses many requests when busy
	HTTP        *http.Client
	Log         *slog.Logger

	YouTube           string           // https://www.googleapis.com/youtube/v3
	YouTubeKey        string           // YOUTUBE_API_KEY; empty: the YouTube step is skipped
	YouTubeDailyUnits int              // stop at this many quota units a Pacific day
	SXSWPlaylists     map[int][]string // the festival's showcase playlists per year
}

// Defaults: the public services. network is "" (IPv6 or IPv4) or "tcp4": MusicBrainz
// answers 503 to some IPv6 ranges (apps-1's, 2026-12-22) and works over IPv4.
func Defaults(userAgent, network string, log *slog.Logger) Config {
	client := &http.Client{Timeout: 30 * time.Second}
	if network != "" {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		d := &net.Dialer{Timeout: 10 * time.Second}
		tr.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) { return d.DialContext(ctx, network, addr) }
		client.Transport = tr
	}
	return Config{
		MusicBrainz: "https://musicbrainz.org/ws/2",
		Deezer:      "https://api.deezer.com",
		UserAgent:   userAgent,
		MBInterval:  1100 * time.Millisecond,
		Backoff:     []time.Duration{3 * time.Second, 10 * time.Second, 30 * time.Second},
		// When busy it turns away two of three requests, whoever asks, with Retry-After: 1
		// (2026-12-24): many short waits get through where a few long ones don't.
		MBBackoff: []time.Duration{2 * time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second, 5 * time.Second,
			5 * time.Second, 8 * time.Second, 8 * time.Second, 13 * time.Second, 20 * time.Second},
		HTTP: client,
		Log:  log,

		YouTube:           "https://www.googleapis.com/youtube/v3",
		YouTubeDailyUnits: 9000,
	}
}

// Summary of a run, also written to refresh_log.
type Summary struct {
	Artists   int            `json:"artists"`
	MB        map[string]int `json:"musicbrainz"`
	Deezer    map[string]int `json:"deezer"`
	Kept      int            `json:"kept_person"`
	Errors    int            `json:"errors"` // artists a source did not answer for, or whose answer could not be kept
	Snapshots int            `json:"fan_snapshots"`
	TopTracks int            `json:"top_track_lists"`
	YouTube   *YTSummary     `json:"youtube,omitempty"`
	// Genres: the style vote rerun over the year after the tags may have changed.
	Genres *genre.Summary `json:"genres,omitempty"`
}

var errTransient = errors.New("source unavailable")

type runner struct {
	cfg    Config
	lastMB time.Time
}

func (r *runner) get(ctx context.Context, rawURL string, mb bool, out any) error {
	backoff := r.cfg.Backoff
	if mb {
		backoff = r.cfg.MBBackoff
	}
	tries := append([]time.Duration{0}, backoff...)
	var last error
	for _, wait := range tries {
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if mb {
			if d := r.cfg.MBInterval - time.Since(r.lastMB); d > 0 {
				time.Sleep(d)
			}
			r.lastMB = time.Now()
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
		req.Header.Set("User-Agent", r.cfg.UserAgent)
		req.Header.Set("Accept", "application/json")
		res, err := r.cfg.HTTP.Do(req)
		if err != nil {
			last = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		res.Body.Close()
		if res.StatusCode == 429 || res.StatusCode >= 500 || err != nil {
			last = fmt.Errorf("%s: %s", rawURL, res.Status)
			continue
		}
		if res.StatusCode != 200 {
			return fmt.Errorf("%s: %s", rawURL, res.Status)
		}
		// Deezer answers 200 with {"error": {...}} when it limits a client (quota code 4),
		// and MusicBrainz's busy page is {"error": "..."}: an outage, never an answer.
		var probe struct {
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(body, &probe) == nil && len(probe.Error) > 0 && string(probe.Error) != "null" {
			last = fmt.Errorf("%s: error in answer: %.200s", rawURL, probe.Error)
			continue
		}
		return json.Unmarshal(body, out)
	}
	return fmt.Errorf("%w: %v", errTransient, last)
}

// norm: what two spellings of a name have in common: case, accents, punctuation and
// spacing don't count; & is "and", ¥ is y (M¥SS KETA).
func norm(s string) string {
	var b strings.Builder
	for _, c := range plain(strings.ReplaceAll(s, "&", "and")) {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// letters that Unicode doesn't take apart into a plain one and an accent.
var letters = strings.NewReplacer("ø", "o", "ł", "l", "đ", "d", "ı", "i", "¥", "y")

// plain: lower case, without accents.
func plain(s string) string {
	return letters.Replace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, uninorm.NFD.String(s)))
}

// Countries as the tracker writes them, to ISO 3166-1. MusicBrainz files UK acts under
// GB or under England/Scotland/Wales/Northern Ireland (XE, XS, XW, XI).
var countryCode = map[string]string{
	"USA": "US", "UK": "GB", "Mexico": "MX", "Chile": "CL", "New Zealand": "NZ",
	"Netherlands": "NL", "Japan": "JP", "Ireland": "IE", "Sweden": "SE", "South Korea": "KR",
	"Italy": "IT", "Hungary": "HU", "Germany": "DE", "Canada": "CA", "Iceland": "IS",
	"Serbia": "RS", "Portugal": "PT", "Australia": "AU", "Denmark": "DK", "Indonesia": "ID",
	"France": "FR", "Spain": "ES", "Brazil": "BR", "Argentina": "AR", "Colombia": "CO",
	"Norway": "NO", "Finland": "FI", "Belgium": "BE", "Switzerland": "CH", "Austria": "AT",
	"Poland": "PL", "Taiwan": "TW", "China": "CN", "India": "IN", "South Africa": "ZA",
	"Nigeria": "NG", "Ghana": "GH", "Philippines": "PH", "Thailand": "TH", "Israel": "IL",
	"Estonia": "EE", "Ukraine": "UA", "Czech Republic": "CZ", "Greece": "GR", "Puerto Rico": "PR",
	"Jamaica": "JM", "Peru": "PE", "Cuba": "CU", "Turkey": "TR", "Kenya": "KE", "Uruguay": "UY",
	"Venezuela": "VE", "Ecuador": "EC", "Bolivia": "BO", "Paraguay": "PY", "Costa Rica": "CR",
	"Panama": "PA", "Guatemala": "GT", "Honduras": "HN", "El Salvador": "SV", "Nicaragua": "NI",
	"Dominican Republic": "DO", "Haiti": "HT", "Trinidad and Tobago": "TT", "Barbados": "BB",
	"Singapore": "SG", "Malaysia": "MY", "Vietnam": "VN", "Hong Kong": "HK", "Mongolia": "MN",
	"Pakistan": "PK", "Bangladesh": "BD", "Sri Lanka": "LK", "Nepal": "NP", "Iran": "IR", "Iraq": "IQ",
	"Lebanon": "LB", "Jordan": "JO", "Palestine": "PS", "United Arab Emirates": "AE", "Saudi Arabia": "SA",
	"Egypt": "EG", "Morocco": "MA", "Algeria": "DZ", "Tunisia": "TN", "Senegal": "SN", "Mali": "ML",
	"Ivory Coast": "CI", "Cameroon": "CM", "Uganda": "UG", "Tanzania": "TZ", "Rwanda": "RW",
	"Ethiopia": "ET", "Zimbabwe": "ZW", "Zambia": "ZM", "Mozambique": "MZ", "Angola": "AO",
	"Latvia": "LV", "Lithuania": "LT", "Slovakia": "SK", "Slovenia": "SI", "Croatia": "HR",
	"Bosnia and Herzegovina": "BA", "Montenegro": "ME", "North Macedonia": "MK", "Albania": "AL",
	"Romania": "RO", "Bulgaria": "BG", "Moldova": "MD", "Belarus": "BY", "Russia": "RU", "Georgia": "GE",
	"Armenia": "AM", "Azerbaijan": "AZ", "Kazakhstan": "KZ", "Luxembourg": "LU", "Malta": "MT", "Cyprus": "CY",
	"Greenland": "GL", "Faroe Islands": "FO",
}

func countryOK(tracker, mb string) bool {
	cc := countryCode[tracker]
	if cc == "" || mb == "" {
		return false
	}
	if cc == "GB" {
		return strings.Contains("GB XE XS XW XI", mb)
	}
	return mb == cc
}

type mbArtist struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Country        string `json:"country"`
	Disambiguation string `json:"disambiguation"`
	Area           *struct {
		Name string `json:"name"`
	} `json:"area"`
	BeginArea *struct {
		Name string `json:"name"`
	} `json:"begin-area"`
	Aliases []struct {
		Name string `json:"name"`
	} `json:"aliases"`
	Tags []struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	} `json:"tags"`
}

type artist struct {
	id                             int64
	name, country, hometown, genre string
	mbPerson, dzPerson             bool
	mbid, dzid                     string   // the entries a person said are theirs
	clips                          []string // titles of what SXSW's playlist has of them
	oneAct                         bool     // Last.fm knows nobody else of the name
}

// genreTokens: the tracker's free-text genre in pieces ("post-punk / darkwave").
func genreTokens(g string) []string {
	var out []string
	for _, p := range regexp.MustCompile(`[,/&;]| and `).Split(strings.ToLower(g), -1) {
		if p = strings.TrimSpace(p); len(p) >= 3 {
			out = append(out, p)
		}
	}
	return out
}

func tagAgrees(a mbArtist, genre string) bool {
	for _, tok := range genreTokens(genre) {
		for _, t := range a.Tags {
			tag := strings.ToLower(t.Name)
			if tag == tok || (len(tag) >= 4 && strings.Contains(tok, tag)) || (len(tok) >= 4 && strings.Contains(tag, tok)) {
				return true
			}
		}
	}
	return false
}

func cityAgrees(a mbArtist, hometown string) bool {
	city := strings.ToLower(strings.TrimSpace(strings.Split(hometown, ",")[0]))
	if len(city) < 3 {
		return false
	}
	for _, s := range []string{a.Disambiguation, name(a.Area), name(a.BeginArea)} {
		if strings.Contains(strings.ToLower(s), city) {
			return true
		}
	}
	return false
}

func name(x *struct {
	Name string `json:"name"`
}) string {
	if x == nil {
		return ""
	}
	return x.Name
}

type identity struct {
	match, externalID, externalName, how, note string
}

// mbSearch runs one MusicBrainz artist search. A search answer always carries count;
// one without it (a busy or load-shedding front end answering 200) is an outage, not
// an empty result (sx-ucn: 59 artists were written not_found while search shed load).
func (r *runner) mbSearch(ctx context.Context, query string) ([]mbArtist, error) {
	var res struct {
		Count   *int       `json:"count"`
		Artists []mbArtist `json:"artists"`
		Error   string     `json:"error"`
	}
	if err := r.get(ctx, fmt.Sprintf("%s/artist?query=%s&fmt=json&limit=10", r.cfg.MusicBrainz, url.QueryEscape(query)), true, &res); err != nil {
		return nil, err
	}
	if res.Count == nil || res.Error != "" {
		return nil, fmt.Errorf("%w: musicbrainz search answered without a count (%s)", errTransient, res.Error)
	}
	return res.Artists, nil
}

// musicbrainz finds the artist's MusicBrainz entry.
func (r *runner) musicbrainz(ctx context.Context, a artist) (identity, *mbArtist, error) {
	plain := strings.ReplaceAll(a.name, `"`, ``)
	found, err := r.mbSearch(ctx, fmt.Sprintf(`artist:"%s"`, plain))
	if err != nil {
		return identity{}, nil, err
	}
	if len(found) == 0 {
		// Nothing for the phrase: ask once more without the field and quotes before
		// saying not_found, so one odd answer doesn't become an identity.
		if found, err = r.mbSearch(ctx, plain); err != nil {
			return identity{}, nil, err
		}
	}
	// A country that isn't in the list can't be compared: then the city has to do.
	coded := countryCode[a.country] != ""
	if !coded && a.country != "" {
		r.cfg.Log.Warn("musicbrainz: no code for this country, only the city is compared", "artist", a.name, "country", a.country)
	}
	var same, sure, unplaced []mbArtist
	var hows []string
	for _, c := range found {
		named := norm(c.Name) == norm(a.name)
		for _, al := range c.Aliases {
			named = named || norm(al.Name) == norm(a.name)
		}
		switch {
		case !named:
		case countryOK(a.country, c.Country):
			same = append(same, c)
			switch {
			case cityAgrees(c, a.hometown):
				sure, hows = append(sure, c), append(hows, "country+city")
			case tagAgrees(c, a.genre):
				sure, hows = append(sure, c), append(hows, "country+tag")
			}
		case c.Country == "" || !coded:
			// An entry filed under a city ("Oklahoma City") has no country in search
			// results: the city is the place check (sx-ucn).
			if cityAgrees(c, a.hometown) {
				sure, hows = append(sure, c), append(hows, "city")
			} else {
				unplaced = append(unplaced, c)
			}
		}
	}
	switch {
	case len(sure) == 1:
		return identity{"match", sure[0].ID, sure[0].Name, hows[0], sure[0].Disambiguation}, &sure[0], nil
	case len(sure) > 1:
		return identity{"uncertain", sure[0].ID, sure[0].Name, hows[0], fmt.Sprintf("%d entries in %s agree", len(sure), a.country)}, nil, nil
	case len(same) > 0:
		return identity{"uncertain", same[0].ID, same[0].Name, "country", fmt.Sprintf("%d same-name in %s, nothing else agrees: %s", len(same), a.country, same[0].Disambiguation)}, nil, nil
	case len(unplaced) > 0:
		u := unplaced[0]
		return identity{"uncertain", u.ID, u.Name, "name", fmt.Sprintf("%d same-name, country not known to agree, area %q, not %s: %s", len(unplaced), name(u.Area), a.hometown, u.Disambiguation)}, nil, nil
	}
	return identity{match: "not_found"}, nil, nil
}

var deezerLink = regexp.MustCompile(`deezer\.com/(?:[a-z]{2}/)?artist/(\d+)`)

type dzArtist struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	NbFan int    `json:"nb_fan"`
}

// deezerByID: an entry that is known to be the artist's, how is why.
func (r *runner) deezerByID(ctx context.Context, id, how string) (identity, int, error) {
	var d dzArtist
	if err := r.get(ctx, fmt.Sprintf("%s/artist/%s", r.cfg.Deezer, url.PathEscape(id)), false, &d); err != nil {
		return identity{}, 0, err
	}
	return identity{"match", id, d.Name, how, ""}, d.NbFan, nil
}

// deezer finds the artist's Deezer entry; fans is set for a match.
func (r *runner) deezer(ctx context.Context, a artist, mbid string, rels []mbRel) (identity, int, error) {
	for _, x := range rels {
		if m := deezerLink.FindStringSubmatch(x.URL.Resource); m != nil {
			return r.deezerByID(ctx, m[1], "mb-link")
		}
	}
	var s struct {
		Data []dzArtist `json:"data"`
	}
	if err := r.get(ctx, fmt.Sprintf("%s/search/artist?q=%s&limit=10", r.cfg.Deezer, url.QueryEscape(a.name)), false, &s); err != nil {
		return identity{}, 0, err
	}
	var same []dzArtist
	for _, d := range s.Data {
		if norm(d.Name) == norm(a.name) {
			same = append(same, d)
		}
	}
	if len(same) == 0 {
		return identity{match: "not_found"}, 0, nil
	}
	if len(same) == 1 && mbid != "" {
		d := same[0]
		ok, err := r.sharedTrack(ctx, fmt.Sprint(d.ID), mbid)
		if err != nil {
			return identity{}, 0, err
		}
		if ok {
			return identity{"match", fmt.Sprint(d.ID), d.Name, "tracks", ""}, d.NbFan, nil
		}
	}
	if songs := songsOf(a.clips, a.name); len(songs) > 0 {
		var have []dzArtist
		var song string
		for _, d := range same {
			titles, err := r.deezerTop(ctx, fmt.Sprint(d.ID), 100)
			if err != nil {
				return identity{}, 0, err
			}
			if s := hasSong(titles, songs); s != "" {
				have, song = append(have, d), s
			}
		}
		if len(have) == 1 {
			d := have[0]
			if a.oneAct {
				return identity{"match", fmt.Sprint(d.ID), d.Name, "video", "has the song of SXSW's video: " + song}, d.NbFan, nil
			}
			return identity{"uncertain", fmt.Sprint(d.ID), d.Name, "video",
				fmt.Sprintf("has the song of SXSW's video (%s), but Last.fm doesn't say that the name is one act's: this page may mix several", song)}, 0, nil
		}
	}
	d := same[0]
	switch {
	case len(same) > 1:
		return identity{"shared_name", "", d.Name, "name", fmt.Sprintf("%d Deezer artists of this name", len(same))}, 0, nil
	case mbid == "":
		return identity{"uncertain", fmt.Sprint(d.ID), d.Name, "name", "one Deezer artist of this name; no MusicBrainz entry to check it against"}, 0, nil
	}
	return identity{"uncertain", fmt.Sprint(d.ID), d.Name, "name", "one Deezer artist of this name; no top track among the MusicBrainz recordings"}, 0, nil
}

// songsOf: the songs that the titles of an act's clips name (clipSongs), normalised, with
// how they are written. A song called like the act says nothing about who it is, and "Live
// at …" is none.
func songsOf(clips []string, act string) map[string]string {
	out := map[string]string{}
	for _, c := range clips {
		found := clipSongs(c, act)
		if i := strings.IndexAny(c, "(["); i > 0 { // "Name - Song (Official Video) by someone"
			found = append(found, clipSongs(c[:i], act)...)
		}
		for _, s := range found {
			s = trackCore(s)
			if k := norm(s); k != "" && k != norm(act) && !hasAny(words(s), performance) {
				out[k] = s
			}
		}
	}
	return out
}

// hasSong: which of the songs is among the tracks, as a whole title ("Song (Radio Edit)"
// is "Song"); empty: none.
func hasSong(titles []string, songs map[string]string) string {
	for _, t := range titles {
		for _, k := range []string{norm(t), norm(trackCore(t))} {
			if s := songs[k]; s != "" {
				return s
			}
		}
	}
	return ""
}

// sharedTrack: does one of the Deezer artist's top tracks appear among the MusicBrainz
// artist's recordings?
func (r *runner) sharedTrack(ctx context.Context, dzID, mbid string) (bool, error) {
	var top struct {
		Data []struct {
			Title string `json:"title"`
		} `json:"data"`
	}
	if err := r.get(ctx, fmt.Sprintf("%s/artist/%s/top?limit=10", r.cfg.Deezer, dzID), false, &top); err != nil {
		return false, err
	}
	var recs struct {
		Recordings []struct {
			Title string `json:"title"`
		} `json:"recordings"`
	}
	if err := r.get(ctx, fmt.Sprintf("%s/recording?artist=%s&limit=100&fmt=json", r.cfg.MusicBrainz, mbid), true, &recs); err != nil {
		return false, err
	}
	titles := map[string]bool{}
	for _, x := range recs.Recordings {
		titles[norm(x.Title)] = true
	}
	for _, x := range top.Data {
		if t := norm(x.Title); t != "" && titles[t] {
			return true, nil
		}
	}
	return false, nil
}

// deezerTop: up to so many of the Deezer artist's own top tracks, most played first. Deezer lists guest
// appearances too (Buddy Red on T.I.'s "BIG DOG"); a track whose main artist is
// someone else is left out, as the sound worker leaves it out of its clips, so the
// sound due rule (tracks_changed) and YouTube's track matching see the same list.
func (r *runner) deezerTop(ctx context.Context, dzID string, limit int) ([]string, error) {
	var top struct {
		Data []struct {
			Title  string `json:"title"`
			Artist *struct {
				ID json.Number `json:"id"`
			} `json:"artist"`
		} `json:"data"`
	}
	if err := r.get(ctx, fmt.Sprintf("%s/artist/%s/top?limit=%d", r.cfg.Deezer, dzID, limit), false, &top); err != nil {
		return nil, err
	}
	var out []string
	for _, x := range top.Data {
		if x.Artist != nil && x.Artist.ID != "" && x.Artist.ID.String() != dzID {
			continue
		}
		out = append(out, x.Title)
	}
	return out, nil
}

// WriteTopTracks replaces an artist's top tracks from one source (deezer, lastfm).
// Duplicates (the same song twice, as edits) keep their first rank.
func WriteTopTracks(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, artistID int64, source string, titles []string, today string) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `DELETE FROM artist_top_tracks WHERE artist_id = $1 AND source = $2`, artistID, source); err != nil {
		return err
	}
	seen, rank := map[string]bool{}, 0
	for _, title := range titles {
		title = strings.TrimSpace(title)
		k := norm(trackCore(title))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		rank++
		if _, err := tx.Exec(ctx, `INSERT INTO artist_top_tracks (artist_id, source, rank, title, taken) VALUES ($1, $2, $3, $4, $5)`,
			artistID, source, rank, title, today); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// act looks one artist up. again: a source did not answer, so it isn't done; sum
// is what was found until then.
func (r *runner) act(ctx context.Context, pool *pgxpool.Pool, a artist, today string) (sum Summary, again bool, err error) {
	sum = Summary{MB: map[string]int{}, Deezer: map[string]int{}}
	log := r.cfg.Log.With("artist", a.name)
	mbid := a.mbid
	if a.mbPerson { // the entry is settled; what it says is still fetched
		sum.Kept++
	} else {
		id, entry, err := r.musicbrainz(ctx, a)
		if err != nil {
			log.Warn("musicbrainz", "err", err)
			return sum, true, nil // without MusicBrainz the Deezer check can't be done either
		}
		if err := writeID(ctx, pool, a.id, "musicbrainz", id, today); err != nil {
			return sum, false, err
		}
		sum.MB[id.match]++
		if entry != nil {
			mbid = entry.ID
			if err := writeTags(ctx, pool, a.id, entry, today); err != nil {
				return sum, false, err
			}
		}
	}
	var rels []mbRel // none without a match: links are only the act's own
	if mbid != "" {
		entry, err := r.lookup(ctx, mbid)
		if err != nil {
			log.Warn("musicbrainz links", "err", err)
			return sum, true, nil
		}
		rels = entry.Relations
		if a.mbPerson { // the others' came with the search
			if err := writeTags(ctx, pool, a.id, &entry.mbArtist, today); err != nil {
				return sum, false, err
			}
		}
	}
	if err := writeLinks(ctx, pool, a.id, rels, today); err != nil {
		return sum, false, err
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return research.Links(ctx, tx, a.id, pagesToRead(rels)) }); err != nil {
		return sum, false, err
	}
	var id identity
	var fans int
	if a.dzPerson {
		sum.Kept++
		if a.dzid == "" {
			return sum, false, nil
		}
		id, fans, err = r.deezerByID(ctx, a.dzid, "person")
	} else {
		id, fans, err = r.deezer(ctx, a, mbid, rels)
	}
	if err != nil {
		log.Warn("deezer", "err", err)
		return sum, true, nil
	}
	if !a.dzPerson {
		if err := writeID(ctx, pool, a.id, "deezer", id, today); err != nil {
			return sum, false, err
		}
		sum.Deezer[id.match]++
	}
	if id.match == "match" {
		if _, err := pool.Exec(ctx, `
			INSERT INTO artist_stats (artist_id, source, taken, fans) VALUES ($1, 'deezer', $2, $3)
			ON CONFLICT (artist_id, source, taken) DO UPDATE SET fans = EXCLUDED.fans`, a.id, today, fans); err != nil {
			return sum, false, err
		}
		sum.Snapshots++
		titles, err := r.deezerTop(ctx, id.externalID, 10)
		if err != nil {
			log.Warn("deezer top", "err", err)
			return sum, true, nil
		}
		if err := WriteTopTracks(ctx, pool, a.id, "deezer", titles, today); err != nil {
			return sum, false, err
		}
		sum.TopTracks++
	}
	return sum, false, nil
}

func (s *Summary) add(o Summary) {
	for k, n := range o.MB {
		s.MB[k] += n
	}
	for k, n := range o.Deezer {
		s.Deezer[k] += n
	}
	s.Kept += o.Kept
	s.Snapshots += o.Snapshots
	s.TopTracks += o.TopTracks
}

// Run enriches every artist of a year and logs the run in refresh_log.
func Run(ctx context.Context, pool *pgxpool.Pool, year int, cfg Config) (Summary, error) {
	r := &runner{cfg: cfg}
	sum := Summary{MB: map[string]int{}, Deezer: map[string]int{}}
	rows, err := pool.Query(ctx, `
		SELECT a.id, a.name, coalesce(a.country, ''), coalesce(a.hometown, ''), coalesce(a.genre, ''),
		       coalesce(mb.how = 'person', false), coalesce(dz.how = 'person', false),
		       CASE WHEN mb.how = 'person' AND mb.match = 'match' THEN coalesce(mb.external_id, '') ELSE '' END,
		       CASE WHEN dz.how = 'person' AND dz.match = 'match' THEN coalesce(dz.external_id, '') ELSE '' END,
		       array(SELECT v.title FROM artist_videos v WHERE v.artist_id = a.id AND v.kind = 'sxsw' AND NOT v.hidden AND v.title IS NOT NULL ORDER BY v.rank),
		       coalesce(a.lastfm_match IN ('match', 'not_found'), false)
		FROM artists a
		LEFT JOIN artist_ids mb ON mb.artist_id = a.id AND mb.source = 'musicbrainz'
		LEFT JOIN artist_ids dz ON dz.artist_id = a.id AND dz.source = 'deezer'
		WHERE a.year = $1 ORDER BY a.name`, year)
	if err != nil {
		return sum, err
	}
	artists, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (artist, error) {
		var a artist
		err := row.Scan(&a.id, &a.name, &a.country, &a.hometown, &a.genre, &a.mbPerson, &a.dzPerson, &a.mbid, &a.dzid, &a.clips, &a.oneAct)
		return a, err
	})
	if err != nil {
		return sum, err
	}
	today := time.Now().UTC().Format(time.DateOnly)
	sum.Artists = len(artists)
	part := map[int64]Summary{} // of the refused
	pass := func(acts []artist) (refused []artist, err error) {
		for _, a := range acts {
			if err := ctx.Err(); err != nil {
				return refused, err
			}
			one, again, err := r.act(ctx, pool, a, today)
			if err != nil {
				if ctx.Err() != nil {
					return refused, err
				}
				// Whatever is wrong with this one, the others are still looked up.
				r.cfg.Log.Error("enrichment", "artist", a.name, "err", err)
				again = true
			}
			if again {
				refused = append(refused, a)
				part[a.id] = one
				continue
			}
			sum.add(one)
		}
		return refused, nil
	}
	refused, err := pass(artists)
	// MusicBrainz is often busy for some of them only: those are asked for once more. Not
	// when it hardly answered at all.
	if err == nil && len(refused)*2 < len(artists) {
		refused, err = pass(refused)
	}
	if err != nil {
		return sum, err
	}
	for _, a := range refused {
		sum.add(part[a.id])
	}
	sum.Errors = len(refused)
	notes, _ := json.Marshal(sum)
	_, err = pool.Exec(ctx, `INSERT INTO refresh_log (category, added, changed, notes) VALUES ('artist-sources', $1, 0, $2)`,
		sum.Snapshots, fmt.Sprintf("year %d, MusicBrainz + Deezer: %s", year, notes))
	return sum, err
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Matched is the entry of a source that is held to be the artist's, "" without one.
func Matched(ctx context.Context, tx pgx.Tx, artistID int64, source string) (id string, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(external_id, '') FROM artist_ids WHERE artist_id = $1 AND source = $2 AND match = 'match'`, artistID, source).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return id, err
}

// Forget deletes what was taken from an artist's entry in a source, for when that entry
// turns out not to be theirs: the figures, tags, similar acts and top tracks, with
// MusicBrainz the links, and with Deezer the sound of its clips. The style vote has to be
// run again after it (genre.Refresh).
func Forget(ctx context.Context, tx pgx.Tx, artistID int64, source string) error {
	for _, table := range []string{"artist_stats", "artist_tags", "artist_similar", "artist_top_tracks"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE artist_id = $1 AND source = $2`, artistID, source); err != nil {
			return err
		}
	}
	switch source {
	case "musicbrainz":
		if _, err := tx.Exec(ctx, `DELETE FROM artist_links WHERE artist_id = $1`, artistID); err != nil {
			return err
		}
		if err := spotifyLink(ctx, tx, artistID, "", ""); err != nil {
			return err
		}
		return research.Links(ctx, tx, artistID, nil)
	case "deezer":
		_, err := tx.Exec(ctx, `WITH clips AS (DELETE FROM artist_sound_tracks WHERE artist_id = $1 AND source = 'deezer' RETURNING 1)
			DELETE FROM artist_sound WHERE artist_id = $1 AND EXISTS (SELECT 1 FROM clips)`, artistID)
		return err
	}
	return nil
}

// putID stores an identity, unless a person settled it.
func putID(ctx context.Context, tx pgx.Tx, artistID int64, source string, id identity, today string) (stored bool, err error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO artist_ids (artist_id, source, external_id, external_name, match, how, note, checked)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (artist_id, source) DO UPDATE SET external_id = EXCLUDED.external_id,
		  external_name = EXCLUDED.external_name, match = EXCLUDED.match, how = EXCLUDED.how,
		  note = EXCLUDED.note, checked = EXCLUDED.checked
		WHERE artist_ids.how IS DISTINCT FROM 'person'`,
		artistID, source, nullable(id.externalID), nullable(id.externalName), id.match, nullable(id.how), nullable(id.note), today)
	return tag.RowsAffected() > 0, err
}

func writeID(ctx context.Context, pool *pgxpool.Pool, artistID int64, source string, id identity, today string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		was, err := Matched(ctx, tx, artistID, source)
		if err != nil {
			return err
		}
		stored, err := putID(ctx, tx, artistID, source, id, today)
		if err != nil || !stored { // settled by a person meanwhile
			return err
		}
		if id.match != "match" || was != "" && was != id.externalID {
			return Forget(ctx, tx, artistID, source)
		}
		return nil
	})
}

// writeTags replaces the artist's MusicBrainz tags, weights relative to the top count.
func writeTags(ctx context.Context, pool *pgxpool.Pool, artistID int64, e *mbArtist, today string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM artist_tags WHERE artist_id = $1 AND source = 'musicbrainz'`, artistID); err != nil {
			return err
		}
		top := 0
		for _, t := range e.Tags {
			top = max(top, t.Count)
		}
		seen := map[string]bool{}
		for _, t := range e.Tags {
			tag := strings.ToLower(strings.TrimSpace(t.Name))
			if tag == "" || t.Count <= 0 || seen[tag] {
				continue
			}
			seen[tag] = true
			if _, err := tx.Exec(ctx, `INSERT INTO artist_tags (artist_id, source, tag, weight, taken) VALUES ($1, 'musicbrainz', $2, $3, $4)`,
				artistID, tag, float64(t.Count)/float64(top), today); err != nil {
				return err
			}
		}
		return nil
	})
}
