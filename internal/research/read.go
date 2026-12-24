package research

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Page about an act, for showing.
type Page struct {
	DocID     int64    `json:"doc_id"`
	URL       string   `json:"url"`
	Kind      string   `json:"kind"`
	Outlet    string   `json:"outlet"`
	Title     *string  `json:"title"`
	Published *string  `json:"published"`
	Rating    *string  `json:"rating"`
	Match     string   `json:"match"`
	Extract   *Extract `json:"extract,omitempty"`
}

type Cited struct {
	N int `json:"n"`
	Page
}

type Summary struct {
	Text      *string         `json:"text"` // null: not to be shown
	Status    string          `json:"status"`
	Citations []Cited         `json:"citations"`
	Current   bool            `json:"current"` // false: the pages have more, or other, claims by now
	Problems  json.RawMessage `json:"problems,omitempty"`
	Generated time.Time       `json:"generated_at"`
}

type Result struct {
	ArtistID   int64             `json:"artist_id"`
	Summary    *Summary          `json:"summary"`
	Pages      map[string][]Page `json:"pages"` // bio, national, local, label
	LocalPress bool              `json:"local_press"`
	Researched *string           `json:"researched"`
}

// Read returns an act's summary and pages; full adds the claims and why a summary failed.
// pgx.ErrNoRows for an unknown act.
func Read(ctx context.Context, tx pgx.Tx, artist int64, full bool) (*Result, error) {
	out := &Result{ArtistID: artist, Pages: map[string][]Page{"bio": {}, "national": {}, "local": {}, "label": {}}}
	var hash *string
	if err := tx.QueryRow(ctx, `SELECT r.researched::text, r.inputs_hash FROM artists a LEFT JOIN artist_research r ON r.artist_id = a.id WHERE a.id = $1`,
		artist).Scan(&out.Researched, &hash); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT d.id, d.url, d.kind, o.name, `+scopeSQL+`, d.title, d.published::text, d.rating, d.match, d.extract
		FROM artist_docs d JOIN artists a ON a.id = d.artist_id LEFT JOIN outlets o ON o.domain = d.outlet
		WHERE d.artist_id = $1 AND d.match IN ('confirmed', 'probable') ORDER BY d.published DESC NULLS LAST, d.id`, artist)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pages := map[int64]Page{}
	for rows.Next() {
		var p Page
		var outlet, scope *string
		var x Extract
		if err := rows.Scan(&p.DocID, &p.URL, &p.Kind, &outlet, &scope, &p.Title, &p.Published, &p.Rating, &p.Match, &x); err != nil {
			return nil, err
		}
		if p.Outlet = val(outlet); outlet == nil {
			p.Outlet = host(p.URL)
		}
		pages[p.DocID] = p
		if full {
			p.Extract = &x
		}
		group := "national"
		switch {
		case p.Kind == "label_pr" || val(scope) == "label":
			group = "label"
		case p.Kind == "bio" || p.Kind == "reference":
			group = "bio"
		case val(scope) == "local":
			group, out.LocalPress = "local", true
		}
		out.Pages[group] = append(out.Pages[group], p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var s Summary
	var text, on string
	var list []Citation
	err = tx.QueryRow(ctx, `SELECT summary_md, citations, status, problems, inputs_hash, generated_at FROM artist_summary WHERE artist_id = $1`, artist).
		Scan(&text, &list, &s.Status, &s.Problems, &on, &s.Generated)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	s.Current = val(hash) == on
	s.Citations = []Cited{}
	for _, c := range list {
		if p, ok := pages[c.DocID]; ok {
			s.Citations = append(s.Citations, Cited{N: c.N, Page: p})
		} else {
			s.Status = "needs_review" // it rests on a page that turned out not to be the act's
		}
	}
	if s.Status != "needs_review" || full {
		s.Text = &text
	}
	if !full {
		s.Problems = nil
	}
	out.Summary = &s
	return out, nil
}

// Todo is an act due for research, with what its pages can be checked against.
type Todo struct {
	ID          int64           `json:"-"`
	Name        string          `json:"name"`
	Why         []string        `json:"why"`
	Hometown    *string         `json:"hometown"`
	Country     *string         `json:"country"`
	Genre       *string         `json:"genre"`
	Latest      *string         `json:"latest_release"`
	Upcoming    *string         `json:"upcoming_release"`
	Notes       *string         `json:"notes,omitempty"`
	MBID        *string         `json:"mbid"`
	Channel     *string         `json:"youtube_channel"`
	LastfmMatch *string         `json:"lastfm_match"`
	TopTracks   []string        `json:"top_tracks"`
	Pages       json.RawMessage `json:"pages"`
	Outlets     json.RawMessage `json:"outlets_for_hometown"`
}

const releasesSQL = `concat_ws(' | ', a.latest_release, a.upcoming_release)`

// Due lists a year's acts to research, those never researched first, and how many there are.
func Due(ctx context.Context, tx pgx.Tx, year, limit int) ([]Todo, int, error) {
	rows, err := tx.Query(ctx, `
		WITH w AS (
		  SELECT a.*, r.researched, array_remove(ARRAY[
		    CASE WHEN r.researched IS NULL THEN 'never researched' END,
		    CASE WHEN r.researched IS NOT NULL AND r.releases IS DISTINCT FROM `+releasesSQL+` THEN 'new release' END,
		    CASE WHEN EXISTS (SELECT 1 FROM artist_docs d WHERE d.artist_id = a.id AND d.match = 'pending') THEN 'pages to read' END,
		    CASE WHEN r.researched < current_date - 30 THEN 'looked at over 30 days ago' END,
		    CASE WHEN r.researched IS NOT NULL AND r.inputs_hash IS NOT NULL AND r.inputs_hash IS DISTINCT FROM s.inputs_hash THEN 'summary to write' END], NULL) AS why
		  FROM artists a LEFT JOIN artist_research r ON r.artist_id = a.id LEFT JOIN artist_summary s ON s.artist_id = a.id
		  WHERE a.year = $1)
		SELECT count(*) OVER (), id, name, why, hometown, country, genre, latest_release, upcoming_release, notes,
		  (SELECT external_id FROM artist_ids WHERE artist_id = w.id AND source = 'musicbrainz' AND match = 'match'),
		  (SELECT external_id FROM artist_ids WHERE artist_id = w.id AND source = 'youtube' AND match = 'match'),
		  lastfm_match,
		  array(SELECT title FROM artist_top_tracks WHERE artist_id = w.id GROUP BY title ORDER BY min(rank), title LIMIT 8),
		  (SELECT coalesce(jsonb_agg(jsonb_build_object('url', url, 'kind', kind, 'match', match, 'checked', checked) ORDER BY match = 'pending' DESC, id), '[]')
		     FROM artist_docs WHERE artist_id = w.id),
		  (SELECT coalesce(jsonb_agg(jsonb_build_object('domain', domain, 'name', name, 'kind', kind, 'lang', lang) ORDER BY domain), '[]')
		     FROM outlets WHERE scope = 'local' AND w.hometown = ANY(hometowns))
		FROM w WHERE why <> '{}' ORDER BY researched NULLS FIRST, name LIMIT $2`, year, limit)
	if err != nil {
		return nil, 0, err
	}
	n := 0
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (x Todo, err error) {
		err = r.Scan(&n, &x.ID, &x.Name, &x.Why, &x.Hometown, &x.Country, &x.Genre, &x.Latest, &x.Upcoming, &x.Notes, &x.MBID, &x.Channel,
			&x.LastfmMatch, &x.TopTracks, &x.Pages, &x.Outlets)
		return x, err
	})
	return slices.Clip(out), n, err
}
