// Package genre chooses one Discogs genre and style per artist (artist_genre) by a
// weighted vote of three sources (docver set sxsw-artist-insights,
// changes/sound-analysis.md "The Discogs style per artist (R-4)"):
//
//   - tags: Last.fm and MusicBrainz tags (artist_tags), each through tag_style_map,
//     weighted by its stored weight 0-1;
//   - sound: the sound model's top styles (artist_sound.styles, status ok, not
//     styles_unsure), weighted by their scores;
//   - sxsw: the SXSW genre text split on "/" and "," into parts, each part through
//     tag_style_map, one vote each.
//
// Within a source the votes are normalised to sum 1, then multiplied by the source's
// weight. A source with no mapped votes is left out and the others are not rescaled.
// A genre-only mapping (tag_style_map.style NULL) counts toward its genre but toward
// no style. The winner is the genre with the most weight, its style the style with the
// most weight within that genre (NULL when the genre has only genre-level votes), and
// confidence the winner genre's weight over all weight cast.
//
// A person's choice (source = person) is never overwritten: a vote refreshes only its
// candidates, disputed and taken.
package genre

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Source weights: starting values from the design (tags 0.4, sound 0.4, SXSW text
// 0.2), to be tuned after the first full run is checked by ear.
const (
	WeightTags  = 0.4
	WeightSound = 0.4
	WeightSXSW  = 0.2
)

// Source names, as in a candidate's "from".
const (
	FromTags  = "tags"
	FromSound = "sound"
	FromSXSW  = "sxsw"
)

// Category in refresh_log for a year run.
const Category = "genres"

// Vote is one weighted vote of one source before normalisation. Style "" is a
// genre-level vote.
type Vote struct {
	Genre, Style string
	Weight       float64
}

// Inputs are one artist's votes per source (FromTags, FromSound, FromSXSW).
type Inputs map[string][]Vote

// Candidate is one (genre, style) of the vote, as stored in artist_genre.candidates.
type Candidate struct {
	Genre string             `json:"genre"`
	Style *string            `json:"style"`
	Score float64            `json:"score"`
	From  map[string]float64 `json:"from"`
}

// Result of a vote.
type Result struct {
	Genre      string
	Style      *string
	Confidence float64
	Disputed   bool
	Candidates []Candidate
	Sources    []string // the sources that voted, in FromTags, FromSound, FromSXSW order
}

var weights = map[string]float64{FromTags: WeightTags, FromSound: WeightSound, FromSXSW: WeightSXSW}
var order = []string{FromTags, FromSound, FromSXSW}

func round(x float64) float64 { return math.Round(x*10000) / 10000 }

// topGenre: the genre with the most weight in one source's votes ("" if none).
func topGenre(vs []Vote) string {
	m := map[string]float64{}
	for _, v := range vs {
		m[v.Genre] += v.Weight
	}
	return best(m)
}

// best: the key with the largest value; ties go to the smaller key, so runs agree.
func best(m map[string]float64) string {
	k, w := "", -1.0
	for g, x := range m {
		if x > w+1e-12 || math.Abs(x-w) <= 1e-12 && g < k {
			k, w = g, x
		}
	}
	return k
}

// Compute runs the vote. ok is false when no source has a mapped vote.
func Compute(in Inputs) (Result, bool) {
	type key struct{ genre, style string }
	cands := map[key]map[string]float64{}
	genres := map[string]float64{}
	var r Result
	total := 0.0
	for _, src := range order {
		var sum float64
		var vs []Vote
		for _, v := range in[src] {
			if v.Genre != "" && v.Weight > 0 {
				vs = append(vs, v)
				sum += v.Weight
			}
		}
		if sum <= 0 {
			continue
		}
		r.Sources = append(r.Sources, src)
		total += weights[src]
		for _, v := range vs {
			w := v.Weight / sum * weights[src]
			k := key{v.Genre, v.Style}
			if cands[k] == nil {
				cands[k] = map[string]float64{}
			}
			cands[k][src] += w
			genres[v.Genre] += w
		}
	}
	if total == 0 {
		return Result{}, false
	}
	r.Genre = best(genres)
	r.Confidence = round(min(genres[r.Genre]/total, 1))
	styles := map[string]float64{}
	for k, from := range cands {
		var s float64
		for _, w := range from {
			s += w
		}
		if k.genre == r.Genre && k.style != "" {
			styles[k.style] += s
		}
		c := Candidate{Genre: k.genre, Score: round(s), From: map[string]float64{}}
		if k.style != "" {
			st := k.style
			c.Style = &st
		}
		for src, w := range from {
			c.From[src] = round(w)
		}
		r.Candidates = append(r.Candidates, c)
	}
	if s := best(styles); s != "" {
		r.Style = &s
	}
	sort.Slice(r.Candidates, func(i, j int) bool {
		a, b := r.Candidates[i], r.Candidates[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Genre != b.Genre {
			return a.Genre < b.Genre
		}
		return deref(a.Style) < deref(b.Style)
	})
	// Disputed: the words (tags, or the SXSW text when there are no tags) and the
	// sound point to different genres.
	words := in[FromTags]
	if topGenre(words) == "" {
		words = in[FromSXSW]
	}
	if w, s := topGenre(words), topGenre(in[FromSound]); w != "" && s != "" && w != s {
		r.Disputed = true
	}
	return r, true
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// TextParts splits an SXSW genre text the way tag_style_map was seeded: on "/" and
// ",", lower case, trimmed, empty and repeated parts dropped.
func TextParts(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.FieldsFunc(text, func(r rune) bool { return r == '/' || r == ',' }) {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// DB is what the vote reads and writes through: a pool or a transaction.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Summary of a refresh.
type Summary struct {
	Year     int `json:"year"`
	Artists  int `json:"artists"`  // artists of the year (or the one artist) looked at
	Voted    int `json:"voted"`    // vote rows written
	Person   int `json:"person"`   // person rows whose candidates were refreshed
	Disputed int `json:"disputed"` // rows marked disputed
	NoVotes  int `json:"no_votes"` // artists with no mapped vote (no vote row)
	Removed  int `json:"removed"`  // vote rows deleted because nothing votes any more
}

type mapped struct{ genre, style string }

// Lock serialises vote writers for a year (a year run, a sound result, a person's
// choice). Take it inside the transaction before reading the inputs.
func Lock(ctx context.Context, db DB, year int) error {
	_, err := db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('sxsw-genre'), $1)`, year)
	return err
}

// Refresh recomputes artist_genre for one artist (artistID > 0) or every artist of
// year (artistID 0). Run it in a transaction that holds Lock.
func Refresh(ctx context.Context, db DB, year int, artistID int64) (Summary, error) {
	sum := Summary{Year: year}
	tsm := map[string]mapped{}
	rows, err := db.Query(ctx, `SELECT tag, genre, coalesce(style, '') FROM tag_style_map WHERE genre IS NOT NULL`)
	if err != nil {
		return sum, err
	}
	for rows.Next() {
		var t string
		var m mapped
		if err := rows.Scan(&t, &m.genre, &m.style); err != nil {
			rows.Close()
			return sum, err
		}
		tsm[t] = m
	}
	if err := rows.Err(); err != nil {
		return sum, err
	}

	filter, args := `a.year = $1`, []any{year}
	if artistID > 0 {
		filter, args = `a.id = $1`, []any{artistID}
	}
	in := map[int64]Inputs{}
	var ids []int64
	add := func(id int64, src string, v Vote) {
		if in[id] == nil {
			in[id] = Inputs{}
		}
		in[id][src] = append(in[id][src], v)
	}

	// SXSW genre text
	rows, err = db.Query(ctx, `SELECT a.id, coalesce(a.genre, '') FROM artists a WHERE `+filter+` ORDER BY a.id`, args...)
	if err != nil {
		return sum, err
	}
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			rows.Close()
			return sum, err
		}
		ids = append(ids, id)
		for _, p := range TextParts(text) {
			if m, ok := tsm[p]; ok {
				add(id, FromSXSW, Vote{m.genre, m.style, 1})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return sum, err
	}
	sum.Artists = len(ids)
	if len(ids) == 0 {
		return sum, nil
	}

	// tags, Last.fm and MusicBrainz together, each by its stored weight
	rows, err = db.Query(ctx, `SELECT t.artist_id, t.tag, t.weight FROM artist_tags t JOIN artists a ON a.id = t.artist_id
		WHERE `+filter+` AND t.source IN ('lastfm', 'musicbrainz')`, args...)
	if err != nil {
		return sum, err
	}
	for rows.Next() {
		var id int64
		var tag string
		var w float32
		if err := rows.Scan(&id, &tag, &w); err != nil {
			rows.Close()
			return sum, err
		}
		if m, ok := tsm[strings.ToLower(strings.TrimSpace(tag))]; ok {
			add(id, FromTags, Vote{m.genre, m.style, float64(w)})
		}
	}
	if err := rows.Err(); err != nil {
		return sum, err
	}

	// sound: the top styles, unless the model was unsure or the result is not ok
	rows, err = db.Query(ctx, `SELECT s.artist_id, s.styles FROM artist_sound s JOIN artists a ON a.id = s.artist_id
		WHERE `+filter+` AND s.status = 'ok' AND NOT s.styles_unsure AND s.styles IS NOT NULL`, args...)
	if err != nil {
		return sum, err
	}
	for rows.Next() {
		var id int64
		var b []byte
		if err := rows.Scan(&id, &b); err != nil {
			rows.Close()
			return sum, err
		}
		var styles []struct {
			Genre string  `json:"genre"`
			Style string  `json:"style"`
			Score float64 `json:"score"`
		}
		if err := json.Unmarshal(b, &styles); err != nil {
			rows.Close()
			return sum, fmt.Errorf("artist %d: styles: %w", id, err)
		}
		if len(styles) > 5 {
			styles = styles[:5]
		}
		for _, s := range styles {
			add(id, FromSound, Vote{s.Genre, s.Style, s.Score})
		}
	}
	if err := rows.Err(); err != nil {
		return sum, err
	}

	for _, id := range ids {
		r, ok := Compute(in[id])
		if !ok {
			sum.NoVotes++
			tag, err := db.Exec(ctx, `DELETE FROM artist_genre WHERE artist_id = $1 AND source = 'vote'`, id)
			if err != nil {
				return sum, err
			}
			sum.Removed += int(tag.RowsAffected())
			// a person's row stays, with nothing to compare it to
			tag, err = db.Exec(ctx, `UPDATE artist_genre SET candidates = '[]', disputed = false, taken = current_date
				WHERE artist_id = $1 AND source = 'person'`, id)
			if err != nil {
				return sum, err
			}
			sum.Person += int(tag.RowsAffected())
			continue
		}
		cj, err := json.Marshal(r.Candidates)
		if err != nil {
			return sum, err
		}
		var source string
		if err := db.QueryRow(ctx, `
			INSERT INTO artist_genre (artist_id, genre, style, source, confidence, disputed, candidates, taken)
			VALUES ($1, $2, $3, 'vote', $4, $5, $6::jsonb, current_date)
			ON CONFLICT (artist_id) DO UPDATE SET
			  candidates = excluded.candidates, disputed = excluded.disputed, taken = excluded.taken,
			  genre      = CASE WHEN artist_genre.source = 'person' THEN artist_genre.genre ELSE excluded.genre END,
			  style      = CASE WHEN artist_genre.source = 'person' THEN artist_genre.style ELSE excluded.style END,
			  confidence = CASE WHEN artist_genre.source = 'person' THEN artist_genre.confidence ELSE excluded.confidence END
			RETURNING source`, id, r.Genre, r.Style, r.Confidence, r.Disputed, string(cj)).Scan(&source); err != nil {
			return sum, fmt.Errorf("artist %d: %w", id, err)
		}
		if source == "person" {
			sum.Person++
		} else {
			sum.Voted++
		}
		if r.Disputed {
			sum.Disputed++
		}
	}
	return sum, nil
}

// RunYear recomputes a year in one transaction and logs it in refresh_log (category
// genres: added = vote rows written, changed = person rows refreshed).
func RunYear(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, year int) (Summary, error) {
	var sum Summary
	err := beginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := Lock(ctx, tx, year); err != nil {
			return err
		}
		var err error
		if sum, err = Refresh(ctx, tx, year, 0); err != nil {
			return err
		}
		notes := fmt.Sprintf("year %d: %d artists, %d voted, %d person, %d disputed, %d without votes, %d removed",
			year, sum.Artists, sum.Voted, sum.Person, sum.Disputed, sum.NoVotes, sum.Removed)
		_, err = tx.Exec(ctx, `INSERT INTO refresh_log (category, added, changed, notes) VALUES ($1, $2, $3, $4)`,
			Category, sum.Voted, sum.Person, notes)
		return err
	})
	return sum, err
}

func beginFunc(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, f func(pgx.Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

var (
	stylesOnce sync.Once
	genreNames map[string]string            // lower case -> canonical genre
	styleNames map[string]map[string]string // canonical genre -> lower-case style -> canonical style
)

func loadStyles() {
	genreNames, styleNames = map[string]string{}, map[string]map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(store.DiscogsStyles))
	for sc.Scan() {
		g, s, ok := strings.Cut(strings.TrimSpace(sc.Text()), "---")
		if !ok {
			continue
		}
		genreNames[strings.ToLower(g)] = g
		if styleNames[g] == nil {
			styleNames[g] = map[string]string{}
		}
		styleNames[g][strings.ToLower(s)] = s
	}
}

// Canonical checks a genre and an optional style against the Discogs classes the sound
// model uses (case ignored) and returns them as spelt there. The style must belong to
// the genre.
func Canonical(genre, style string) (string, string, error) {
	stylesOnce.Do(loadStyles)
	g, ok := genreNames[strings.ToLower(strings.TrimSpace(genre))]
	if !ok {
		names := make([]string, 0, len(genreNames))
		for _, n := range genreNames {
			names = append(names, n)
		}
		sort.Strings(names)
		return "", "", fmt.Errorf("unknown Discogs genre %q; one of: %s", genre, strings.Join(names, "; "))
	}
	style = strings.TrimSpace(style)
	if style == "" {
		return g, "", nil
	}
	s, ok := styleNames[g][strings.ToLower(style)]
	if !ok {
		for og, m := range styleNames {
			if os, found := m[strings.ToLower(style)]; found {
				return "", "", fmt.Errorf("style %q is under %s, not %s", os, og, g)
			}
		}
		return "", "", fmt.Errorf("unknown Discogs style %q for %s", style, g)
	}
	return g, s, nil
}

// ArtistSQL: one artist's artist_genre row as JSON, with the sources that voted and
// the top five candidates. The genre block of artist_sources, artist_sound and
// GET /v1/artists/{id}.
const ArtistSQL = `
	SELECT jsonb_build_object('genre', genre, 'style', style, 'source', source,
	  'confidence', round(confidence::numeric, 2), 'disputed', disputed, 'note', note, 'taken', taken::text,
	  'voted', (SELECT coalesce(jsonb_agg(DISTINCT k ORDER BY k), '[]') FROM jsonb_array_elements(candidates) c, jsonb_object_keys(c->'from') k),
	  'top_candidates', jsonb_path_query_array(candidates, '$[0 to 4]'))
	FROM artist_genre WHERE artist_id = $1`

// Artist returns the genre block (ArtistSQL), nil when the artist has no row.
func Artist(ctx context.Context, db DB, id int64) (map[string]any, error) {
	var m map[string]any
	err := db.QueryRow(ctx, ArtistSQL, id).Scan(&m)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return m, err
}
