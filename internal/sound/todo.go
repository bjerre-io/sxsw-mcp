package sound

import (
	"context"
	"encoding/json"

	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
)

// DueRule, as the work list explains it. An artist of the year is due when it has a
// source of clips (a Deezer identity that is a match or was settled by a person, or
// stored top tracks for the iTunes fallback) and:
//
//   - never: it was never analysed;
//   - stale: it was analysed more than 90 days ago;
//   - retry: its status is too_few_clips or no_identity and it was analysed more
//     than 30 days ago;
//   - identity_found: its status is no_identity and it has a Deezer identity now;
//   - tracks_changed: its status is ok, its top tracks were taken on a later day than
//     the analysis, and one of the first five (Deezer's list, else Last.fm's; titles
//     the worker skips, such as intro or remix, left out) names no analysed track.
//     Enrichment rewrites the top tracks every week, so the date alone would make
//     every artist due weekly; the titles say whether the choice could change. A
//     track with no preview stays "missing", so such an artist comes back weekly.
//
// Artists with neither a Deezer identity nor top tracks are counted (without_source),
// never returned as work.
const DueRule = "Due: never analysed; or analysed more than 90 days ago; or too_few_clips/no_identity analysed more than 30 days ago; " +
	"or no_identity and a Deezer identity has appeared since; or ok, the top tracks were taken on a later day than the analysis, " +
	"and one of the first five (Deezer, else Last.fm; intro/interlude/skit/remix/live/acoustic/stripped left out) names no analysed track. " +
	"Artists with neither a Deezer identity (match or settled by a person) nor top tracks are counted as without_source, not returned."

// dueSQL: one row per artist of year $1 with its reason (empty when not due,
// 'no_source' when there is nothing to analyse from).
const dueSQL = `
WITH base AS (
  SELECT a.id, a.name, a.country, d.external_id AS deezer_id,
         s.analysed, s.status, tt.source AS tt_source, tt.titles, tt.taken AS tt_taken
  FROM artists a
  LEFT JOIN artist_ids d ON d.artist_id = a.id AND d.source = 'deezer' AND d.external_id IS NOT NULL
        AND (d.match = 'match' OR d.how = 'person')
  LEFT JOIN artist_sound s ON s.artist_id = a.id
  LEFT JOIN LATERAL (
    SELECT t.source, array_agg(t.title ORDER BY t.rank) AS titles, max(t.taken) AS taken
    FROM artist_top_tracks t WHERE t.artist_id = a.id
    GROUP BY t.source ORDER BY (t.source = 'deezer') DESC LIMIT 1) tt ON true
  WHERE a.year = $1),
due AS (
  SELECT b.*, CASE
    WHEN b.deezer_id IS NULL AND b.titles IS NULL THEN 'no_source'
    WHEN b.analysed IS NULL THEN 'never'
    WHEN b.analysed < now() - interval '90 days' THEN 'stale'
    WHEN b.status <> 'ok' AND b.analysed < now() - interval '30 days' THEN 'retry'
    WHEN b.status = 'no_identity' AND b.deezer_id IS NOT NULL THEN 'identity_found'
    WHEN b.status = 'ok' AND b.tt_taken > b.analysed::date AND EXISTS (
      SELECT 1 FROM unnest(b.titles[1:5]) AS t(title)
      WHERE t.title !~* '\m(intro|interlude|skit|remix|live|acoustic|stripped)\M'
        AND NOT EXISTS (SELECT 1 FROM artist_sound_tracks st WHERE st.artist_id = b.id
          AND (position(lower(t.title) IN lower(st.title)) > 0 OR position(lower(st.title) IN lower(t.title)) > 0)))
      THEN 'tracks_changed'
    ELSE '' END AS reason
  FROM base b)`

// TodoArtist is one artist of the work list.
type TodoArtist struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Country         *string  `json:"country"`
	DeezerID        *string  `json:"deezer_id"`
	TopTracksSource *string  `json:"top_tracks_source"`
	TopTracks       []string `json:"top_tracks"`
	Reason          string   `json:"reason"`
	Analysed        *string  `json:"analysed"`
	Status          *string  `json:"status"`
}

// Todo is GET /v1/sound/todo's body.
type Todo struct {
	Year          int          `json:"year"`
	Artists       []TodoArtist `json:"artists"`
	Due           int          `json:"due"`
	WithoutSource int          `json:"without_source"`
	ModelSets     []string     `json:"model_sets"`
	Rule          string       `json:"rule"`
}

func todo(ctx context.Context, tx pgx.Tx, year, limit int) (*Todo, error) {
	out := &Todo{Year: year, Artists: []TodoArtist{}, Rule: DueRule}
	rows, err := tx.Query(ctx, dueSQL+`
		SELECT id, name, country, deezer_id, tt_source, coalesce(titles, '{}'), reason,
		       to_char(analysed AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), status
		FROM due WHERE reason NOT IN ('', 'no_source')
		ORDER BY analysed NULLS FIRST, name LIMIT $2`, year, limit)
	if err != nil {
		return nil, err
	}
	out.Artists, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (TodoArtist, error) {
		var a TodoArtist
		err := r.Scan(&a.ID, &a.Name, &a.Country, &a.DeezerID, &a.TopTracksSource, &a.TopTracks, &a.Reason, &a.Analysed, &a.Status)
		return a, err
	})
	if err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, dueSQL+`
		SELECT count(*) FILTER (WHERE reason NOT IN ('', 'no_source')), count(*) FILTER (WHERE reason = 'no_source') FROM due`,
		year).Scan(&out.Due, &out.WithoutSource); err != nil {
		return nil, err
	}
	out.ModelSets, err = modelSets(ctx, tx, year)
	return out, err
}

func modelSets(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, year int) ([]string, error) {
	var sets []string
	err := q.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT s.model_set ORDER BY s.model_set), '{}')
		FROM artist_sound s JOIN artists a ON a.id = s.artist_id WHERE a.year = $1`, year).Scan(&sets)
	return sets, err
}

// Status is the sound block of enrichment_status, for the latest year.
func (s *Service) Status(ctx context.Context) (map[string]any, error) {
	out := map[string]any{"run_request": s.Wake()}
	var year int
	if err := s.DB.QueryRow(ctx, `SELECT coalesce(max(year), 0) FROM artists`).Scan(&year); err != nil {
		return nil, err
	}
	var at, notes *string
	var added, errs *int
	if err := s.DB.QueryRow(ctx, `SELECT to_char(run_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), added, changed, notes
		FROM refresh_log WHERE category = $1 ORDER BY run_at DESC LIMIT 1`, Category).Scan(&at, &added, &errs, &notes); err == nil {
		out["last_logged"] = map[string]any{"run_at": at, "analysed": added, "errors": errs, "notes": notes}
	}
	if year == 0 {
		return out, nil
	}
	var analysed, ok, due, without int
	var sets []string
	if err := store.ReadTx(ctx, s.DB, statementTimeout, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, dueSQL+`
		SELECT count(*) FILTER (WHERE analysed IS NOT NULL), count(*) FILTER (WHERE status = 'ok'),
		       count(*) FILTER (WHERE reason NOT IN ('', 'no_source')), count(*) FILTER (WHERE reason = 'no_source')
		FROM due`, year).Scan(&analysed, &ok, &due, &without); err != nil {
			return err
		}
		var err error
		sets, err = modelSets(ctx, tx, year)
		return err
	}); err != nil {
		return nil, err
	}
	out["year"] = year
	out["analysed"] = analysed
	out["ok"] = ok
	out["due"] = due
	out["without_source"] = without
	out["model_sets"] = sets
	return out, nil
}

// jsonOrNil: a JSON array for a jsonb column, NULL when empty.
func jsonOrNil[T any](v []T) any {
	if len(v) == 0 {
		return nil
	}
	b, _ := json.Marshal(v)
	return string(b)
}
