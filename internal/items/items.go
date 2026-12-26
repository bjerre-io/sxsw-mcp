// Package items reads the three modes of the web app (music, films, speakers) in one
// short form: the matching items of a filter, or the items of a list, each with the
// asking person's own rating. Design: docver set sxsw-web, spec/design.md "Modes,
// genres and keywords".
package items

import (
	"context"
	"encoding/json"
	"slices"
	"time"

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

// Rating is a person's rating of one item.
type Rating struct {
	Triage *string `json:"triage"` // null: stars or a note only, and not rated yet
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
	// Genres it counts under in /v1/facets, where Genre may be a style of one.
	Genres []string `json:"genres"`
	// Detail: an artist's hometown, a film's directors, a speaker's role.
	Detail    *string `json:"detail"`
	Country   *string `json:"country"`
	Thumbnail *string `json:"thumbnail"`
	Rating    *Rating `json:"rating"`
	// New: it came into the list by itself a short while ago, and isn't rated (InList).
	New bool `json:"new,omitempty"`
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

func read(ctx context.Context, tx pgx.Tx, sub, mode, where, order string, keep func(g, style, listed *string) bool, args ...any) ([]Item, error) {
	kind := kinds[mode]
	rows, err := tx.Query(ctx, `SELECT i.id, i.name, i.shown, i.detail, i.country, i.thumbnail, i.g, i.style, i.listed,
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
		var g, style, listed, triage, note *string
		var stars *int
		var shared bool
		var updated *time.Time
		if err := rows.Scan(&it.ID, &it.Name, &it.Genre, &it.Detail, &it.Country, &it.Thumbnail, &g, &style, &listed,
			&triage, &stars, &note, &shared, &updated); err != nil {
			return nil, err
		}
		if updated != nil {
			it.Rating = &Rating{Triage: triage, Stars: stars, Note: note, NoteShared: shared, Updated: *updated}
		}
		it.Genres = under(g, listed)
		if keep == nil || keep(g, style, listed) {
			out = append(out, it)
		}
	}
	return out, rows.Err()
}

// Rated: the person gave it a must, maybe or skip. Stars and a note alone don't count.
func (it *Item) Rated() bool { return it.Rating != nil && it.Rating.Triage != nil }

// Match returns a mode's items of a year that match the filter (checked with Check),
// in the default order of a new list: unrated first, then by listeners (music), then by
// name. With sub "" nothing is rated.
func Match(ctx context.Context, tx pgx.Tx, sub string, year int, mode string, f Filter) ([]Item, error) {
	// The keyword: words of the item's own text (and an artist's tags), or part of
	// its name, so that typing a name finds it before the word is complete.
	return read(ctx, tx, sub, mode,
		`i.year = $2 AND ($3 = '' OR i.search @@ websearch_to_tsquery('english', $3) OR strpos(lower(i.name), lower($3)) > 0)`,
		`(r.triage IS NOT NULL), i.weight DESC NULLS LAST, lower(i.name), i.id`, f.fits, year, f.Q)
}

// Arrived: the rows of list_items i, rated or not (r), that are marked as new.
const Arrived = `(i.arrived AND i.added > now() - interval '14 days' AND r.triage IS NULL)`

// InList returns a list's items in their order.
func InList(ctx context.Context, tx pgx.Tx, sub, mode string, list int64) ([]Item, error) {
	out, err := read(ctx, tx, sub, mode, `i.id IN (SELECT item_id FROM list_items WHERE list_id = $2)`,
		`(SELECT rank FROM list_items WHERE list_id = $2 AND item_id = i.id)`, nil, list)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT i.item_id FROM list_items i LEFT JOIN ratings r ON r.sub = $1 AND r.kind = $3 AND r.item_id = i.item_id
		WHERE i.list_id = $2 AND `+Arrived, sub, list, kinds[mode])
	if err != nil {
		return nil, err
	}
	fresh, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	for i := range out {
		out[i].New = slices.Contains(fresh, out[i].ID)
	}
	return out, err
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
