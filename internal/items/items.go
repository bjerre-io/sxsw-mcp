// Package items reads the three modes of the web app (music, films, speakers) in one
// short form: the matching items of a filter, or the items of a list, each with the
// asking person's own rating. Design: docver set sxsw-web, spec/design.md "Modes,
// genres and keywords".
package items

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/jackc/pgx/v5"
)

// Modes, and the kind a rating of that mode's items has.
var kinds = map[string]string{"music": "artist", "films": "film", "speakers": "speaker"}

// tables: the table each kind's ids are from.
var tables = map[string]string{"artist": "artists", "film": "films", "speaker": "speakers"}

// Kind is the rating kind of a mode's items; ok is false for an unknown mode.
func Kind(mode string) (string, bool) { k, ok := kinds[mode]; return k, ok }

// Table holds a kind's rows; ok is false for an unknown kind.
func Table(kind string) (string, bool) { t, ok := tables[kind]; return t, ok }

// Filter narrows a mode's year, as /v1/facets offers it: a genre of the mode, or the
// items without one, and a keyword within that.
type Filter struct {
	// Genre is a value of the mode's facets. For music it's a Discogs genre, or with
	// Listed one part of the SXSW genre text of an artist without a Discogs genre.
	Genre string `json:"genre,omitempty"`
	// Style is a Discogs style within Genre (music only).
	Style  string `json:"style,omitempty"`
	Listed bool   `json:"listed,omitempty"`
	// None: only items with no genre at all.
	None bool   `json:"none,omitempty"`
	Q    string `json:"q,omitempty"`
}

// Invalid is a filter that can't be answered; its text is for the caller.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// Check trims the filter and refuses combinations that mean nothing.
func (f *Filter) Check(mode string) error {
	f.Genre, f.Style, f.Q = strings.TrimSpace(f.Genre), strings.TrimSpace(f.Style), strings.TrimSpace(f.Q)
	switch {
	case kinds[mode] == "":
		return Invalid("mode: want music, films or speakers")
	case max(utf8.RuneCountInString(f.Q), utf8.RuneCountInString(f.Genre), utf8.RuneCountInString(f.Style)) > 200:
		return Invalid("filter: at most 200 characters each")
	case f.None && (f.Genre != "" || f.Style != "" || f.Listed):
		return Invalid("none: not together with a genre")
	case mode != "music" && (f.Style != "" || f.Listed):
		return Invalid("style and listed are for music")
	case f.Style != "" && (f.Genre == "" || f.Listed):
		return Invalid("style: needs its Discogs genre")
	case f.Listed && f.Genre == "":
		return Invalid("listed: needs a genre")
	}
	return nil
}

// Rating is a person's rating of one item.
type Rating struct {
	Triage string  `json:"triage"`
	Stars  *int    `json:"stars"`
	Note   *string `json:"note"`
	// NoteShared: the person's crew may read the note.
	NoteShared bool      `json:"note_shared"`
	Updated    time.Time `json:"updated"`
}

// Item is the short form of an artist, film or speaker.
type Item struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Genre to show: for music the Discogs style, else the Discogs genre, else the
	// SXSW text; a film's section; a speaker's track, else the session type.
	Genre *string `json:"genre"`
	// Detail: an artist's hometown, a film's directors, a speaker's role.
	Detail    *string `json:"detail"`
	Country   *string `json:"country"`
	Thumbnail *string `json:"thumbnail"`
	Rating    *Rating `json:"rating"`
}

// The modes' rows in one shape. g: the Discogs genre (music) or the
// mode's genre; style: the Discogs style; listed: the SXSW text of an artist without a
// Discogs genre; weight orders music by Last.fm listeners.
var selects = map[string]string{
	"music": `
		SELECT a.id, a.year, a.name, coalesce(g.style, g.genre, nullif(btrim(a.genre), '')) AS shown,
		       a.hometown AS detail, a.country,
		       (SELECT 'https://i.ytimg.com/vi/' || video_id || '/mqdefault.jpg' FROM artist_videos
		        WHERE artist_id = a.id AND NOT hidden
		        ORDER BY ` + VideoOrder + ` LIMIT 1) AS thumbnail,
		       g.genre AS g, g.style, CASE WHEN g.genre IS NULL THEN a.genre END AS listed,
		       (SELECT listeners FROM artist_stats WHERE artist_id = a.id AND source = 'lastfm'
		        ORDER BY taken DESC LIMIT 1)::bigint AS weight,
		       a.search || coalesce((SELECT to_tsvector('english', string_agg(tag, ' ')) FROM artist_tags
		                             WHERE artist_id = a.id), '') AS search
		FROM artists a LEFT JOIN artist_genre g ON g.artist_id = a.id`,
	"films": `
		SELECT f.id, f.year, f.title AS name, nullif(btrim(f.festival_section), '') AS shown,
		       f.directors AS detail, NULL::text AS country, NULL::text AS thumbnail,
		       nullif(btrim(f.festival_section), '') AS g, NULL::text AS style, NULL::text AS listed,
		       NULL::bigint AS weight, f.search
		FROM films f`,
	"speakers": `
		SELECT s.id, s.year, s.name, coalesce(nullif(btrim(s.event), ''), nullif(btrim(s.session_type), '')) AS shown,
		       s.role AS detail, NULL::text AS country, NULL::text AS thumbnail,
		       coalesce(nullif(btrim(s.event), ''), nullif(btrim(s.session_type), '')) AS g, NULL::text AS style,
		       NULL::text AS listed, NULL::bigint AS weight, s.search
		FROM speakers s`,
}

func read(ctx context.Context, tx pgx.Tx, sub, mode, where, order string, keep func(g, listed *string) bool, args ...any) ([]Item, error) {
	kind := kinds[mode]
	rows, err := tx.Query(ctx, `SELECT i.id, i.name, i.shown, i.detail, i.country, i.thumbnail, i.g, i.listed,
		  r.triage, r.stars, r.note, coalesce(r.note_shared, false), r.updated
		FROM (`+selects[mode]+`) i
		LEFT JOIN ratings r ON r.sub = $1 AND r.kind = '`+kind+`' AND r.item_id = i.id
		WHERE `+where+` ORDER BY `+order, append([]any{sub}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		var it Item
		var g, listed, triage, note *string
		var stars *int
		var shared bool
		var updated *time.Time
		if err := rows.Scan(&it.ID, &it.Name, &it.Genre, &it.Detail, &it.Country, &it.Thumbnail, &g, &listed,
			&triage, &stars, &note, &shared, &updated); err != nil {
			return nil, err
		}
		if triage != nil {
			it.Rating = &Rating{Triage: *triage, Stars: stars, Note: note, NoteShared: shared, Updated: *updated}
		}
		if keep == nil || keep(g, listed) {
			out = append(out, it)
		}
	}
	return out, rows.Err()
}

// Match returns a mode's items of a year that match the filter (checked with Check),
// in the default order of a new list: unrated first, then by listeners (music), then by
// name.
func Match(ctx context.Context, tx pgx.Tx, sub string, year int, mode string, f Filter) ([]Item, error) {
	// The keyword: words of the item's own text (and an artist's tags), or part of
	// its name, so that typing a name finds it before the word is complete.
	where := `i.year = $2 AND ($3 = '' OR i.search @@ websearch_to_tsquery('english', $3) OR strpos(lower(i.name), lower($3)) > 0)
		AND ($4 = '' OR i.g = $4) AND ($5 = '' OR i.style = $5)`
	g := f.Genre
	var keep func(g, listed *string) bool
	if f.Listed || f.None {
		g = ""
		keep = func(g, listed *string) bool {
			if g != nil {
				return false
			}
			var parts []string
			if listed != nil {
				parts = genre.TextParts(*listed)
			}
			if f.None {
				return len(parts) == 0
			}
			return slices.Contains(parts, f.Genre)
		}
	}
	return read(ctx, tx, sub, mode, where, `(r.triage IS NOT NULL), i.weight DESC NULLS LAST, lower(i.name), i.id`,
		keep, year, f.Q, g, f.Style)
}

// InList returns a list's items in their order.
func InList(ctx context.Context, tx pgx.Tx, sub, mode string, list int64) ([]Item, error) {
	return read(ctx, tx, sub, mode, `i.id IN (SELECT item_id FROM list_items WHERE list_id = $2)`,
		`(SELECT rank FROM list_items WHERE list_id = $2 AND item_id = i.id)`, nil, list)
}

// ByID returns the items with these ids, by name.
func ByID(ctx context.Context, tx pgx.Tx, sub, mode string, ids []int64) ([]Item, error) {
	return read(ctx, tx, sub, mode, `i.id = ANY($2)`, `lower(i.name), i.id`, nil, ids)
}

// Known returns which of the ids are items of the mode in that year.
func Known(ctx context.Context, tx pgx.Tx, year int, mode string, ids []int64) (map[int64]bool, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM `+tables[kinds[mode]]+` WHERE year = $1 AND id = ANY($2)`, year, ids)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	out := map[int64]bool{}
	for _, id := range found {
		out[id] = true
	}
	return out, err
}

// Name of a filter for people: "Music 2027: post-punk, ireland".
func Name(year int, mode string, f Filter) string {
	name := fmt.Sprintf("%s %d", strings.ToUpper(mode[:1])+mode[1:], year)
	var parts []string
	switch {
	case f.None:
		parts = append(parts, "no genre")
	case f.Style != "":
		parts = append(parts, f.Style)
	case f.Genre != "":
		parts = append(parts, f.Genre)
	}
	if f.Q != "" {
		parts = append(parts, f.Q)
	}
	if len(parts) > 0 {
		name += ": " + strings.Join(parts, ", ")
	}
	if r := []rune(name); len(r) > 200 {
		name = string(r[:200])
	}
	return name
}

// Facets of films or speakers: how many items the year has, how many each genre
// (biggest first), and how many have none. Music's are richer: see the api package.
func Facets(ctx context.Context, tx pgx.Tx, year int, mode string) (json.RawMessage, error) {
	var b json.RawMessage
	err := tx.QueryRow(ctx, `
		WITH i AS (SELECT g FROM (`+selects[mode]+`) s WHERE year = $1)
		SELECT jsonb_build_object('year', $1::int, 'mode', $2::text,
		  'items', (SELECT count(*) FROM i),
		  'genres', (SELECT coalesce(jsonb_agg(jsonb_build_object('genre', g, 'count', n) ORDER BY n DESC, g), '[]')
		             FROM (SELECT g, count(*) AS n FROM i WHERE g IS NOT NULL GROUP BY g) c),
		  'none', (SELECT count(*) FROM i WHERE g IS NULL))`, year, mode).Scan(&b)
	return b, err
}
