// Package research keeps the pages about an act and what they say, decides which of them
// are really about it, and checks the summary written from them. A Claude routine finds and
// reads the pages; the rules are here, not in its judgement (docver set
// sxsw-artist-insights, changes/artist-research.md).
package research

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Claim struct {
	Kind string `json:"kind" jsonschema:"origin, members, label, release, sound, theme, milestone or quote"`
	Text string `json:"text" jsonschema:"one fact in your own words (at most 300 characters); a quote is under 25 words and says who said it"`
}

type Extract struct {
	Claims      []Claim  `json:"claims,omitempty"`
	Descriptors []string `json:"descriptors,omitempty"`
	Comparisons []string `json:"comparisons,omitempty"`
	Tone        string   `json:"tone,omitempty"`
}

// Source is a page that a summary may cite, in the order they are numbered.
type Source struct {
	N         int        `json:"n"`
	ID        int64      `json:"doc_id"`
	URL       string     `json:"url"`
	Kind      string     `json:"kind"`
	Outlet    *string    `json:"outlet"`
	Scope     *string    `json:"scope"`
	Match     string     `json:"match"`
	Title     *string    `json:"title"`
	Author    *string    `json:"author"`
	Published *time.Time `json:"published"`
	Release   *string    `json:"release"`
	Rating    *string    `json:"rating"`
	Extract   Extract    `json:"extract"`
}

type Citation struct {
	N     int   `json:"n"`
	DocID int64 `json:"doc_id"`
}

func val(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (s Source) outletName() string {
	if s.Outlet != nil {
		return *s.Outlet
	}
	return host(s.URL)
}

func host(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func under(host, domain string) bool { return host == domain || strings.HasSuffix(host, "."+domain) }

// Canonical is a page's address without what only tracks the reader.
func Canonical(address string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || !strings.Contains(u.Hostname(), ".") {
		return "", errors.New("not a web address")
	}
	u.Scheme, u.Host, u.Fragment = "https", strings.ToLower(u.Host), ""
	q := u.Query()
	for k := range q {
		if strings.HasPrefix(k, "utm_") || slices.Contains([]string{"fbclid", "gclid", "igshid", "mc_cid", "mc_eid", "ref", "ref_src", "si"}, k) {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// outletOf: the outlet whose domain the address is under, the closest one.
func outletOf(ctx context.Context, tx pgx.Tx, address string) (domain *string, err error) {
	err = tx.QueryRow(ctx, `SELECT domain FROM outlets WHERE $1 = domain OR right($1, length(domain) + 1) = '.' || domain
		ORDER BY length(domain) DESC LIMIT 1`, host(address)).Scan(&domain)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return domain, err
}

// stored is the address an act's page is kept under: with or without a slash at the end it
// is one page.
func stored(ctx context.Context, tx pgx.Tx, artist int64, address string) (string, error) {
	err := tx.QueryRow(ctx, `SELECT url FROM artist_docs WHERE artist_id = $1 AND rtrim(url, '/') = rtrim($2, '/') ORDER BY url = $2 DESC LIMIT 1`,
		artist, address).Scan(&address)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return address, err
}

const viaMB = "mb-link" // found_via of a page that the act's MusicBrainz entry links to

// Links makes the pages that an act's MusicBrainz entry links to pages to read. One that is
// no longer linked (the entry was another act's) counts for nothing.
func Links(ctx context.Context, tx pgx.Tx, artist int64, pages map[string]string) error {
	addresses := []string{}
	for address, kind := range pages {
		address, err := Canonical(address)
		if err != nil {
			continue
		}
		if address, err = stored(ctx, tx, artist, address); err != nil {
			return err
		}
		addresses = append(addresses, address)
		outlet, err := outletOf(ctx, tx, address)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO artist_docs (artist_id, url, kind, outlet, found_via) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (artist_id, url) DO UPDATE SET found_via = EXCLUDED.found_via,
			  checked = CASE WHEN artist_docs.found_via = 'mb-link gone' THEN NULL ELSE artist_docs.checked END`,
			artist, address, kind, outlet, viaMB); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE artist_docs SET found_via = 'mb-link gone', checked = coalesce(checked, current_date)
		WHERE artist_id = $1 AND found_via = $2 AND url <> ALL($3)`, artist, viaMB, addresses); err != nil {
		return err
	}
	return Rematch(ctx, tx, artist)
}

// act is what is known of an artist without any page.
type act struct {
	name          string
	country       string
	places        gazetteer
	tracks        []string
	mbid, channel string
	linked        []string // its pages by MusicBrainz
	releases      []string
	hometown      *string
}

func load(ctx context.Context, tx pgx.Tx, id int64) (a act, err error) {
	var home, latest, upcoming *string
	err = tx.QueryRow(ctx, `SELECT name, hometown, country, latest_release, upcoming_release,
		array(SELECT title FROM artist_top_tracks WHERE artist_id = a.id UNION SELECT track FROM artist_videos WHERE artist_id = a.id AND track <> '' AND NOT hidden),
		coalesce((SELECT external_id FROM artist_ids WHERE artist_id = a.id AND source = 'musicbrainz' AND match = 'match'), ''),
		coalesce((SELECT external_id FROM artist_ids WHERE artist_id = a.id AND source = 'youtube' AND match = 'match'), ''),
		array(SELECT url FROM artist_links WHERE artist_id = a.id)
		FROM artists a WHERE id = $1`, id).Scan(&a.name, &a.hometown, &home, &latest, &upcoming, &a.tracks, &a.mbid, &a.channel, &a.linked)
	if err != nil {
		return a, err
	}
	a.country = val(home)
	rows, err := tx.Query(ctx, `SELECT country, code, name FROM place_regions`)
	if err != nil {
		return a, err
	}
	if a.places.regions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (x region, err error) {
		err = r.Scan(&x.country, &x.code, &x.name)
		return region{country(x.country), fold(x.code), fold(x.name)}, err
	}); err != nil {
		return a, err
	}
	if err := tx.QueryRow(ctx, `SELECT array(SELECT DISTINCT country FROM artists WHERE country <> ''),
		array(SELECT alias FROM place_aliases WHERE hometown = $1 ORDER BY alias)`, a.hometown).Scan(&a.places.countries, &a.places.aliases); err != nil {
		return a, err
	}
	for i, c := range a.places.countries {
		a.places.countries[i] = country(c)
	}
	for _, r := range []*string{latest, upcoming} {
		if val(r) != "" {
			a.releases = append(a.releases, *r)
		}
	}
	return a, nil
}

type doc struct {
	id                int64
	url               string
	match             string
	names, several    bool
	contradicts       *string
	anchors           []string
	via               *string
	extract           Extract
	read, unreachable bool
	local             bool // from an outlet of the act's hometown
	reasons           []string
}

// known: an anchor ties a page to the act when the tracker has it too, or, for a label or a
// member, when the claims of two confirmed pages from different sites have it.
func (a act) known(anchor string, confirmed []doc) bool {
	kind, value, _ := strings.Cut(anchor, ":")
	f := fold(value)
	if f == "" {
		return false
	}
	in := func(list []string) bool {
		return slices.ContainsFunc(list, func(x string) bool { return fold(x) == f || has(fold(x), f) && len(f) > 5 })
	}
	switch kind {
	case "track":
		return in(a.tracks)
	case "release":
		return in(a.releases)
	case "mbid":
		return a.mbid != "" && strings.EqualFold(value, a.mbid)
	case "own_channel":
		return a.channel != "" && value == a.channel
	case "label", "member":
		sites := map[string]bool{}
		for _, d := range confirmed {
			for _, c := range d.extract.Claims {
				if (c.Kind == "members") == (kind == "member") && has(fold(c.Text), f) {
					sites[host(d.url)] = true
				}
			}
		}
		return len(sites) >= 2
	}
	return false
}

// reports: the page has this label, member, release or track, as an anchor or in a claim.
func (d doc) reports(kind, value string) bool {
	f := fold(value)
	if f == "" {
		return false
	}
	if slices.ContainsFunc(d.anchors, func(x string) bool {
		k, v, _ := strings.Cut(x, ":")
		return k == kind && fold(v) == f
	}) {
		return true
	}
	return slices.ContainsFunc(d.extract.Claims, func(c Claim) bool {
		in := c.Kind == "label" || c.Kind == "release"
		if kind == "member" {
			in = c.Kind == "members"
		}
		return in && has(fold(c.Text), f)
	})
}

// teachers are the first two pages, of different sites, that both report at least so many of
// these; good are the pages that are the act's by what was known without them. What they
// agree on counts for the act's other pages, never for these two: they would confirm each
// other (D-29).
func teachers(good []doc, kind string, values []string, atLeast int) (a, b *doc) {
	for j := range good {
		for i := range j {
			n := 0
			for _, v := range values {
				if good[i].reports(kind, v) && good[j].reports(kind, v) {
					n++
				}
			}
			if n >= atLeast && host(good[i].url) != host(good[j].url) {
				return &good[i], &good[j]
			}
		}
	}
	return nil, nil
}

// learn adds to a page's anchors what two other pages agree on: a label, a release or a
// track, and members when there are two or more of them, as one anchor (line-ups change).
func (d *doc) learn(good []doc, kinds map[string]bool, unknown []string) (left []string) {
	from := func(kind string, values []string, atLeast int) string {
		a, b := teachers(good, kind, values, atLeast)
		if a == nil || a.id == d.id || b.id == d.id {
			return ""
		}
		return fmt.Sprintf(" (learned from %s and %s)", host(a.url), host(b.url))
	}
	members := []string{}
	for _, x := range unknown {
		kind, value, _ := strings.Cut(x, ":")
		switch kind {
		case "member":
			members = append(members, value)
			continue
		case "label", "release", "track":
			if why := from(kind, []string{value}, 1); why != "" {
				kinds[x] = true
				d.reasons = append(d.reasons, x+why)
				continue
			}
		}
		left = append(left, x)
	}
	if why := from("member", members, 2); why != "" {
		kinds["members"] = true
		d.reasons = append(d.reasons, "members: "+strings.Join(members, ", ")+why)
		return left
	}
	for _, m := range members {
		left = append(left, "member:"+m)
	}
	return left
}

// judge works out which pages are the act's, from the start each time: first from what the
// tracker knows, then with the labels and members that confirmed pages agree on, and last,
// once, with what two pages that are already the act's agree on.
func (a act) judge(docs []doc) (unknown map[int64][]string) {
	wikidata := slices.ContainsFunc(docs, func(d doc) bool { return under(host(d.url), "wikidata.org") && val(d.via) == viaMB })
	linked := func(d doc) bool {
		return val(d.via) == viaMB || slices.Contains(a.linked, d.url) || wikidata && under(host(d.url), "wikipedia.org")
	}
	var confirmed, good []doc
	for last := false; ; {
		unknown = map[int64][]string{}
		next := []doc{}
		for i := range docs {
			d := &docs[i]
			kinds := map[string]bool{} // two places are one anchor
			elsewhere := ""            // a town of the same name
			d.reasons = []string{}
			for _, x := range d.anchors {
				if reported, ok := strings.CutPrefix(x, "place:"); ok {
					switch f, why := a.places.match(val(a.hometown), a.country, reported, d.local); f {
					case agrees:
						kinds["place"] = true
						d.reasons = append(d.reasons, "place: "+why)
						continue
					case conflicts:
						elsewhere = "contradicts: " + why
					}
				} else if a.known(x, confirmed) {
					kinds[x] = true
					d.reasons = append(d.reasons, x)
					continue
				}
				unknown[d.id] = append(unknown[d.id], x)
			}
			if last && unknown[d.id] != nil {
				unknown[d.id] = d.learn(good, kinds, unknown[d.id])
			}
			if kinds["place"] {
				elsewhere = ""
			}
			if linked(*d) {
				d.reasons = append(d.reasons, "linked from the act's MusicBrainz entry")
			}
			if elsewhere != "" {
				d.reasons = []string{elsewhere}
			}
			switch {
			case !d.read:
				d.match = "pending"
			case d.unreachable || !d.names || d.several || val(d.contradicts) != "" || elsewhere != "" || val(d.via) == "mb-link gone":
				d.match = "rejected"
			case linked(*d) || len(kinds) >= 2:
				d.match = "confirmed"
				next = append(next, *d)
			case len(kinds) == 1:
				d.match = "probable"
			default:
				d.match = "rejected"
			}
		}
		if last {
			return unknown
		}
		if len(next) <= len(confirmed) {
			last = true
			for _, d := range docs {
				if d.match == "confirmed" || d.match == "probable" {
					good = append(good, d)
				}
			}
			continue
		}
		confirmed = next
	}
}

// Rematch judges an act's pages again and brings what follows from them up to date: tags
// and similar acts from the press, and the hash of what a summary can use.
func Rematch(ctx context.Context, tx pgx.Tx, artist int64) error {
	_, err := rematch(ctx, tx, artist)
	return err
}

func rematch(ctx context.Context, tx pgx.Tx, artist int64) (unknown map[int64][]string, err error) {
	// One at a time per act: a run of the server and a routine may meet.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM artists WHERE id = $1 FOR NO KEY UPDATE`, artist); err != nil {
		return nil, err
	}
	a, err := load(ctx, tx, artist)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id, url, match, names_artist, several_acts, contradicts, anchors, found_via, extract,
		checked IS NOT NULL, coalesce(http_status >= 400, false), reasons,
		EXISTS (SELECT 1 FROM outlets o WHERE o.domain = d.outlet AND o.scope = 'local' AND $2 = ANY(o.hometowns))
		FROM artist_docs d WHERE artist_id = $1 ORDER BY id`, artist, a.hometown)
	if err != nil {
		return nil, err
	}
	docs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (d doc, err error) {
		err = r.Scan(&d.id, &d.url, &d.match, &d.names, &d.several, &d.contradicts, &d.anchors, &d.via, &d.extract, &d.read, &d.unreachable, &d.reasons, &d.local)
		return d, err
	})
	if err != nil {
		return nil, err
	}
	before := map[int64]doc{}
	for _, d := range docs {
		before[d.id] = d
	}
	unknown = a.judge(docs)
	tags, similar := map[string]int{}, map[string]int{}
	spelled := map[string]string{}
	for _, d := range docs {
		if d.match != before[d.id].match || !slices.Equal(d.reasons, before[d.id].reasons) {
			if _, err := tx.Exec(ctx, `UPDATE artist_docs SET match = $2, reasons = $3 WHERE id = $1`, d.id, d.match, d.reasons); err != nil {
				return nil, err
			}
		}
		if d.match != "confirmed" && d.match != "probable" {
			continue
		}
		for _, x := range d.extract.Descriptors {
			tags[strings.ToLower(x)]++
		}
		for _, x := range d.extract.Comparisons {
			k := strings.ToLower(x)
			if k == strings.ToLower(a.name) {
				continue
			}
			if spelled[k] == "" {
				spelled[k] = x
			}
			similar[k]++
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM artist_tags WHERE artist_id = $1 AND source = 'review'`, artist); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM artist_similar WHERE artist_id = $1 AND source = 'review'`, artist); err != nil {
		return nil, err
	}
	most := func(m map[string]int) (n int) {
		for _, c := range m {
			n = max(n, c)
		}
		return n
	}
	for tag, n := range tags {
		if _, err := tx.Exec(ctx, `INSERT INTO artist_tags (artist_id, source, tag, weight) VALUES ($1, 'review', $2, $3)`,
			artist, tag, float64(n)/float64(most(tags))); err != nil {
			return nil, err
		}
	}
	for k, n := range similar {
		if _, err := tx.Exec(ctx, `INSERT INTO artist_similar (artist_id, source, other_name, weight) VALUES ($1, 'review', $2, $3)`,
			artist, spelled[k], float64(n)/float64(most(similar))); err != nil {
			return nil, err
		}
	}
	src, err := Sources(ctx, tx, artist)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO artist_research (artist_id, inputs_hash) VALUES ($1, $2)
		ON CONFLICT (artist_id) DO UPDATE SET inputs_hash = EXCLUDED.inputs_hash`, artist, Hash(src))
	return unknown, err
}

// Sources: the pages a summary may use, numbered: the act's, with claims.
func Sources(ctx context.Context, tx pgx.Tx, artist int64) ([]Source, error) {
	rows, err := tx.Query(ctx, `SELECT d.id, d.url, d.kind, o.name, `+scopeSQL+`, d.match, d.title, d.author, d.published, d.release, d.rating, d.extract
		FROM artist_docs d JOIN artists a ON a.id = d.artist_id LEFT JOIN outlets o ON o.domain = d.outlet
		WHERE d.artist_id = $1 AND d.match IN ('confirmed', 'probable') AND jsonb_array_length(coalesce(d.extract->'claims', '[]')) > 0
		ORDER BY d.id`, artist)
	if err != nil {
		return nil, err
	}
	n := 0
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (s Source, err error) {
		n++
		s.N = n
		err = r.Scan(&s.ID, &s.URL, &s.Kind, &s.Outlet, &s.Scope, &s.Match, &s.Title, &s.Author, &s.Published, &s.Release, &s.Rating, &s.Extract)
		return s, err
	})
}

// scopeSQL: a local outlet is local only for the acts of its hometowns.
const scopeSQL = `CASE WHEN o.scope = 'local' AND NOT coalesce(a.hometown = ANY(o.hometowns), false) THEN 'elsewhere' ELSE o.scope END`

// Hash of what a summary rests on, the claims and how sure their pages are; nil without
// sources.
func Hash(sources []Source) *string {
	if len(sources) == 0 {
		return nil
	}
	type input struct {
		ID      int64
		Match   string
		Extract Extract
	}
	in := []input{}
	for _, s := range sources {
		in = append(in, input{s.ID, s.Match, s.Extract})
	}
	b, _ := json.Marshal(in)
	h := fmt.Sprintf("%x", sha256.Sum256(b))[:16]
	return &h
}

// Rejudge judges the pages of every act again, for when the rules or the places have
// changed; how many pages came out differently.
func Rejudge(ctx context.Context, db *pgxpool.Pool) (changed int, err error) {
	rows, err := db.Query(ctx, `SELECT DISTINCT artist_id FROM artist_docs WHERE checked IS NOT NULL ORDER BY 1`)
	if err != nil {
		return 0, err
	}
	acts, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, err
	}
	const matches = `SELECT array(SELECT id || match FROM artist_docs WHERE artist_id = $1 ORDER BY id)`
	for _, id := range acts {
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			// locked first, so that what is counted is only what this changes
			if _, err := tx.Exec(ctx, `SELECT 1 FROM artists WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil {
				return err
			}
			var before, after []string
			if err := tx.QueryRow(ctx, matches, id).Scan(&before); err != nil {
				return err
			}
			if err := Rematch(ctx, tx, id); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, matches, id).Scan(&after); err != nil {
				return err
			}
			for i := range before {
				if before[i] != after[i] {
					changed++
				}
			}
			return nil
		}); err != nil {
			return changed, err
		}
	}
	return changed, nil
}
