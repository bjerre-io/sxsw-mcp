package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"

	"github.com/bjerre-io/sxsw-mcp/internal/auth"
	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/bjerre-io/sxsw-mcp/internal/sound"
	"github.com/jackc/pgx/v5"
)

// writeJSON writes a body built in Go, with the same caching as serve.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.Header().Set("Vary", "Authorization")
	json.NewEncoder(w).Encode(v)
}

// artistCardSQL: the facts, listening per source (latest snapshot each, never mixed),
// top tags per source, listener-similar acts in the same year's lineup, the videos and
// a thumbnail, for artist $1. No notes, source or source_key.
const artistCardSQL = `
	SELECT jsonb_build_object(
	  'id', a.id, 'name', a.name, 'year', a.year, 'country', a.country, 'hometown', a.hometown,
	  'genre', a.genre, 'austin_local', a.austin_local,
	  'showcase', jsonb_build_object('date', a.showcase_date, 'venue', a.showcase_venue),
	  'latest_release', CASE WHEN a.latest_release IS NOT NULL
	    THEN jsonb_build_object('title', a.latest_release, 'date', a.latest_release_date) END,
	  'upcoming_release', CASE WHEN a.upcoming_release IS NOT NULL
	    THEN jsonb_build_object('title', a.upcoming_release, 'date', a.upcoming_release_date) END,
	  'listening', jsonb_build_object(
	    'lastfm', (SELECT jsonb_build_object('listeners', listeners, 'plays', plays, 'taken', taken)
	               FROM artist_stats WHERE artist_id = a.id AND source = 'lastfm' ORDER BY taken DESC LIMIT 1),
	    'deezer', (SELECT jsonb_build_object('fans', fans, 'taken', taken)
	               FROM artist_stats WHERE artist_id = a.id AND source = 'deezer' ORDER BY taken DESC LIMIT 1)),
	  'tags', (SELECT coalesce(jsonb_object_agg(source, tags), '{}') FROM (
	    SELECT source, jsonb_agg(jsonb_build_object('tag', tag, 'weight', round(weight::numeric, 2)) ORDER BY weight DESC, tag) AS tags
	    FROM (SELECT *, row_number() OVER (PARTITION BY source ORDER BY weight DESC, tag) AS n FROM artist_tags WHERE artist_id = a.id) t
	    WHERE n <= 10 GROUP BY source) s),
	  'similar_in_lineup', (SELECT coalesce(jsonb_agg(jsonb_build_object('artist_id', id, 'name', name, 'sources', sources,
	      'weight', round(weight::numeric, 2)) ORDER BY weight DESC, name), '[]') FROM (
	    SELECT b.id, b.name, jsonb_agg(DISTINCT s.source ORDER BY s.source) AS sources, max(s.weight) AS weight
	    FROM artist_similar s
	    JOIN artists b ON b.year = a.year AND b.id <> a.id
	     AND (s.artist_id = a.id AND lower(b.name) = lower(s.other_name)
	          OR s.artist_id = b.id AND lower(s.other_name) = lower(a.name))
	    WHERE s.source IN ('lastfm', 'deezer', 'review')
	    GROUP BY b.id, b.name) l),
	  'videos', (` + videosSQL + `),
	  'links', (` + linksSQL + `),
	  'bills', (` + billsSQL + `),
	  'thumbnail', (SELECT 'https://i.ytimg.com/vi/' || video_id || '/mqdefault.jpg' FROM artist_videos
	    WHERE artist_id = a.id AND NOT hidden ORDER BY ` + items.VideoOrder + ` LIMIT 1))
	FROM artists a WHERE a.id = $1`

// linksSQL: where else artist $1 can be heard, places to listen first: its own pages, and
// the artist or channel in Spotify, YouTube and Deezer that is surely theirs, with the
// playlist Spotify makes of it. A person's answer goes before a link of MusicBrainz.
const linksSQL = `
	SELECT coalesce(jsonb_agg(jsonb_build_object('site', site, 'url', url)
	  ORDER BY array_position(array['spotify_playlist','bandcamp','spotify','apple','soundcloud','youtube','deezer','tidal','site','instagram'], site)), '[]')
	FROM (SELECT site, url FROM artist_links WHERE artist_id = $1
	    AND NOT (site = 'spotify' AND EXISTS (SELECT 1 FROM artist_ids WHERE artist_id = $1 AND source = 'spotify' AND (match = 'match' OR how = 'person')))
	  UNION ALL SELECT source, CASE source WHEN 'youtube' THEN 'https://www.youtube.com/channel/' WHEN 'spotify' THEN 'https://open.spotify.com/artist/'
	    ELSE 'https://www.deezer.com/artist/' END || external_id
	  FROM artist_ids WHERE artist_id = $1 AND match = 'match' AND source IN ('youtube', 'deezer', 'spotify') AND external_id ~ '^[A-Za-z0-9_-]+$'
	  UNION ALL SELECT 'spotify_playlist', p.url FROM artist_playlists p
	  JOIN artist_ids i ON i.artist_id = p.artist_id AND i.source = 'spotify' AND i.match = 'match' AND i.external_id = p.spotify_artist
	  WHERE p.artist_id = $1) l`

// DELETE /v1/artists/{id}/videos/{video}: drop a wrong clip for good (sxsw-write).
func (a *API) hideVideo(w http.ResponseWriter, r *http.Request) {
	who := auth.FromContext(r.Context())
	if who == nil || !who.CanWrite {
		writeErr(w, http.StatusForbidden, "forbidden", "dropping a clip needs the group sxsw-write")
		return
	}
	n, ok := pathID(w, r)
	if !ok {
		return
	}
	video := r.PathValue("video")
	if a.me(w, r, true, func(ctx context.Context, tx pgx.Tx, _ string) error {
		var there bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM artist_videos WHERE artist_id = $1 AND video_id = $2)`, n, video).Scan(&there); err != nil {
			return err
		}
		if !there {
			return mine.ErrNotFound
		}
		return items.HideVideo(ctx, tx, n, video)
	}) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// GET /v1/artists/{id}: the full card for sxsw-web. Besides artistCardSQL: style
// (the Discogs genre/style block), sound (features and sound line, no tracks) and
// sound_neighbours. 404 for an unknown artist.
func (a *API) artist(w http.ResponseWriter, r *http.Request) {
	n, ok := pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var card map[string]any
	err := a.readTx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, artistCardSQL, n).Scan(&card); err != nil {
			return err
		}
		style, err := genre.Artist(ctx, tx, n)
		if err != nil {
			return err
		}
		card["style"] = style
		f, err := sound.ReadFeatures(ctx, tx, n)
		if err != nil {
			return err
		}
		card["sound"] = f
		nb, err := sound.ReadNeighbours(ctx, tx, n, sound.Neighbours)
		if err != nil {
			return err
		}
		card["sound_neighbours"] = nb
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not_found", "no such artist")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, card)
}

type facetStyle struct {
	Style    string `json:"style"`
	Count    int    `json:"count"`
	Disputed int    `json:"disputed"`
}

type facetGenre struct {
	Genre    string        `json:"genre"`
	Count    int           `json:"count"`
	Disputed int           `json:"disputed"`
	NoStyle  int           `json:"no_style"`
	Styles   []*facetStyle `json:"styles"`
}

type facetListed struct {
	Genre string `json:"genre"`
	Count int    `json:"count"`
}

// GET /v1/facets?year=&mode=music: the year's music genres with counts. Artists with
// an artist_genre row count under its Discogs genre and style (genres, two levels;
// no_style counts those with a genre only; disputed those whose tags and sound
// disagree). The others fall back to the SXSW genre text split into parts
// (genre.TextParts: lower case, split on "/" and ","), under listed; one artist can
// count under several parts. none: artists with neither. Biggest first. Films
// (festival section) and speakers (track, else session type) have one flat level:
// items.Facets.
func (a *API) facets(w http.ResponseWriter, r *http.Request) {
	y, err := year(r)
	if !params(w, err) {
		return
	}
	ctx := r.Context()
	switch mode := r.URL.Query().Get("mode"); mode {
	case "", "music":
	case "films", "speakers":
		var body json.RawMessage
		if err := a.readTx(ctx, func(tx pgx.Tx) (err error) {
			body, err = items.Facets(ctx, tx, y, mode)
			return err
		}); err != nil {
			a.fail(w, r, err)
			return
		}
		writeJSON(w, body)
		return
	default:
		writeErr(w, http.StatusBadRequest, "invalid_request", "mode: want music, films or speakers")
		return
	}
	byGenre := map[string]*facetGenre{}
	byStyle := map[[2]string]*facetStyle{}
	listed := map[string]int{}
	total, none, showcases := 0, 0, 0
	err = a.readTx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM parties p WHERE year = $1 AND status <> 'cancelled'
			AND (SELECT count(*) FROM lineup WHERE party_id = p.id) > 1`, y).Scan(&showcases); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT g.genre, g.style, g.disputed, a.genre
			FROM artists a LEFT JOIN artist_genre g ON g.artist_id = a.id WHERE a.year = $1`, y)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g, s, text *string
			var disputed *bool
			if err := rows.Scan(&g, &s, &disputed, &text); err != nil {
				return err
			}
			total++
			if g == nil {
				parts := []string{}
				if text != nil {
					parts = genre.TextParts(*text)
				}
				if len(parts) == 0 {
					none++
				}
				for _, p := range parts {
					listed[p]++
				}
				continue
			}
			fg := byGenre[*g]
			if fg == nil {
				fg = &facetGenre{Genre: *g, Styles: []*facetStyle{}}
				byGenre[*g] = fg
			}
			fg.Count++
			d := disputed != nil && *disputed
			if d {
				fg.Disputed++
			}
			if s == nil {
				fg.NoStyle++
				continue
			}
			k := [2]string{*g, *s}
			fs := byStyle[k]
			if fs == nil {
				fs = &facetStyle{Style: *s}
				byStyle[k] = fs
				fg.Styles = append(fg.Styles, fs)
			}
			fs.Count++
			if d {
				fs.Disputed++
			}
		}
		return rows.Err()
	})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	genres := make([]*facetGenre, 0, len(byGenre))
	for _, g := range byGenre {
		sort.Slice(g.Styles, func(i, j int) bool {
			if g.Styles[i].Count != g.Styles[j].Count {
				return g.Styles[i].Count > g.Styles[j].Count
			}
			return g.Styles[i].Style < g.Styles[j].Style
		})
		genres = append(genres, g)
	}
	sort.Slice(genres, func(i, j int) bool {
		if genres[i].Count != genres[j].Count {
			return genres[i].Count > genres[j].Count
		}
		return genres[i].Genre < genres[j].Genre
	})
	ls := make([]facetListed, 0, len(listed))
	for p, c := range listed {
		ls = append(ls, facetListed{p, c})
	}
	sort.Slice(ls, func(i, j int) bool {
		if ls[i].Count != ls[j].Count {
			return ls[i].Count > ls[j].Count
		}
		return ls[i].Genre < ls[j].Genre
	})
	writeJSON(w, map[string]any{"year": y, "mode": "music", "items": total, "artists": total, "genres": genres, "listed": ls, "none": none, "showcases": showcases})
}
