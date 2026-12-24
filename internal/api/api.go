// Package api: the JSON API over the tracker for sxsw-web (sxsw.bjerre.io). It writes
// only a person's own lists and ratings (/v1/me, me.go); the tracker is read-only here.
// Resource-shaped and versioned (/v1/venues, /v1/parties, ...), not shaped for one
// page, so later pages reuse it. Each route names its columns: notes, sources and
// source keys stay out unless a page needs them.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/lounge"
	"github.com/bjerre-io/sxsw-mcp/internal/research"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	statementTimeout = "5s"
	partyCap         = 1000
)

type API struct {
	DB  *pgxpool.Pool
	Log *slog.Logger
	TV  *lounge.Service
}

// Handler serves the /v1 routes; mount it under the prefix with the token check in
// front (http.StripPrefix(prefix, ...)).
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/years", a.years)
	mux.HandleFunc("GET /v1/venues", a.venues)
	mux.HandleFunc("GET /v1/parties", a.parties)
	mux.HandleFunc("GET /v1/artists/{id}", a.artist)
	mux.HandleFunc("GET /v1/artists/{id}/videos", a.artistVideos)
	mux.HandleFunc("DELETE /v1/artists/{id}/videos/{video}", a.hideVideo)
	mux.HandleFunc("GET /v1/artists/{id}/research", a.artistResearch)
	mux.HandleFunc("GET /v1/films/{id}", a.film)
	mux.HandleFunc("GET /v1/speakers/{id}", a.speaker)
	mux.HandleFunc("GET /v1/facets", a.facets)
	mux.HandleFunc("GET /v1/items", a.items)
	mux.HandleFunc("GET /v1/me/lists", a.myLists)
	mux.HandleFunc("POST /v1/me/lists", a.newList)
	mux.HandleFunc("GET /v1/me/lists/{id}", a.myList)
	mux.HandleFunc("PATCH /v1/me/lists/{id}", a.changeList)
	mux.HandleFunc("DELETE /v1/me/lists/{id}", a.deleteList)
	mux.HandleFunc("GET /v1/me/crew", a.myCrew)
	mux.HandleFunc("POST /v1/me/crew", a.newCrew)
	mux.HandleFunc("DELETE /v1/me/crew", a.leaveCrew)
	mux.HandleFunc("POST /v1/me/crew/invites", a.invite)
	mux.HandleFunc("DELETE /v1/me/crew/invites", a.withdraw)
	mux.HandleFunc("POST /v1/me/crew/look", a.lookInvite)
	mux.HandleFunc("POST /v1/me/crew/join", a.joinCrew)
	mux.HandleFunc("GET /v1/me/crew/ratings/{kind}/{id}", a.crewLook)
	mux.HandleFunc("PUT /v1/me/crew/decisions/{kind}/{id}", a.settle)
	mux.HandleFunc("DELETE /v1/me/crew/decisions/{kind}/{id}", a.unsettle)
	mux.HandleFunc("GET /v1/me/crew/session", a.session)
	mux.HandleFunc("PUT /v1/me/crew/session", a.lead)
	mux.HandleFunc("DELETE /v1/me/crew/session", a.endSession)
	mux.HandleFunc("GET /v1/me/tvs", a.tvs)
	mux.HandleFunc("POST /v1/me/tvs", a.pairTV)
	mux.HandleFunc("GET /v1/me/tvs/{id}", a.tvNow)
	mux.HandleFunc("DELETE /v1/me/tvs/{id}", a.removeTV)
	mux.HandleFunc("POST /v1/me/tvs/{id}/play", a.tvPlay)
	mux.HandleFunc("POST /v1/me/tvs/{id}/pause", a.tvCommand((*lounge.Service).Pause))
	mux.HandleFunc("POST /v1/me/tvs/{id}/resume", a.tvCommand((*lounge.Service).Resume))
	mux.HandleFunc("GET /v1/me/together", a.together)
	mux.HandleFunc("POST /v1/me/together/waiting", a.waitingList)
	mux.HandleFunc("GET /v1/me/showcases", a.showcases)
	mux.HandleFunc("GET /v1/me/showcases/{id}", a.showcase)
	mux.HandleFunc("POST /v1/me/showcases/{id}/list", a.showcaseList)
	mux.HandleFunc("GET /v1/me/ratings", a.myRatings)
	mux.HandleFunc("PUT /v1/me/ratings/{kind}/{id}", a.rate)
	mux.HandleFunc("DELETE /v1/me/ratings/{kind}/{id}", a.unrate)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "no such route")
	})
	return mux
}

type badRequest struct{ msg string }

func (e badRequest) Error() string { return e.msg }

func writeErr(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}

// serve runs one query returning a single json(b) value, in a READ ONLY transaction
// with the statement timeout, and writes it. Responses depend on who asks, so they are
// private to the browser and short-lived.
func (a *API) serve(w http.ResponseWriter, r *http.Request, sql string, args ...any) {
	var body []byte
	err := a.readTx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), sql, args...).Scan(&body)
	})
	if err != nil {
		a.Log.Error("api query", "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusInternalServerError, "server_error", "query failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.Header().Set("Vary", "Authorization")
	w.Write(body)
	w.Write([]byte("\n"))
}

func (a *API) readTx(ctx context.Context, f func(pgx.Tx) error) error {
	tx, err := a.DB.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '"+statementTimeout+"'"); err != nil {
		return err
	}
	return f(tx)
}

// --- parameters

func year(r *http.Request) (int, error) {
	s := r.URL.Query().Get("year")
	if s == "" {
		return 0, badRequest{"year is required"}
	}
	y, err := strconv.Atoi(s)
	if err != nil || y < 2000 || y > 2100 {
		return 0, badRequest{"year: want a festival year such as 2027"}
	}
	return y, nil
}

func date(r *http.Request) (*time.Time, error) {
	s := r.URL.Query().Get("date")
	if s == "" {
		return nil, nil
	}
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		return nil, badRequest{"date: want YYYY-MM-DD"}
	}
	return &d, nil
}

func id(r *http.Request, name string) (*int64, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return nil, badRequest{name + ": want a positive integer"}
	}
	return &n, nil
}

func flag(r *http.Request, name string) (bool, error) {
	switch r.URL.Query().Get(name) {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	}
	return false, badRequest{name + ": want 1 or 0"}
}

func params(w http.ResponseWriter, errs ...error) bool {
	for _, err := range errs {
		var br badRequest
		if errors.As(err, &br) {
			writeErr(w, http.StatusBadRequest, "invalid_request", br.msg)
			return false
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", fmt.Sprint(err))
			return false
		}
	}
	return true
}

// --- routes

// GET /v1/years: the festival years with any data, newest first.
func (a *API) years(w http.ResponseWriter, r *http.Request) {
	a.serve(w, r, `
		SELECT jsonb_build_object('years', coalesce(jsonb_agg(year ORDER BY year DESC), '[]'))
		FROM (SELECT year FROM artists UNION SELECT year FROM speakers UNION SELECT year FROM parties
		      UNION SELECT year FROM films UNION SELECT year FROM venues) y`)
}

// GET /v1/venues?year=: a GeoJSON FeatureCollection of the venues with coordinates;
// the others under "unplaced", and party venue names with no venue row under
// "unmatched". "parties" counts the venue's parties that aren't cancelled.
func (a *API) venues(w http.ResponseWriter, r *http.Request) {
	y, err := year(r)
	if !params(w, err) {
		return
	}
	a.serve(w, r, `
		WITH v AS (
		  SELECT v.id, v.name, v.address, v.area, v.roles, v.on_map, v.lat, v.lng,
		         (SELECT count(*) FROM parties p WHERE p.venue_id = v.id AND p.status <> 'cancelled') AS parties
		  FROM venues v WHERE v.year = $1),
		props AS (
		  SELECT v.*, jsonb_build_object('id', id, 'name', name, 'address', address, 'area', area,
		           'roles', roles, 'on_map', on_map, 'parties', parties) AS p
		  FROM v)
		SELECT jsonb_build_object(
		  'type', 'FeatureCollection',
		  'year', $1::int,
		  'features', coalesce((SELECT jsonb_agg(jsonb_build_object(
		      'type', 'Feature', 'id', id,
		      'geometry', jsonb_build_object('type', 'Point', 'coordinates', jsonb_build_array(lng, lat)),
		      'properties', p) ORDER BY name) FROM props WHERE lat IS NOT NULL), '[]'),
		  'unplaced', coalesce((SELECT jsonb_agg(p ORDER BY name) FROM props WHERE lat IS NULL), '[]'),
		  'unmatched', coalesce((SELECT jsonb_agg(jsonb_build_object('venue', venue, 'parties', parties) ORDER BY venue)
		                         FROM unmatched_party_venues WHERE year = $1), '[]'))`, y)
}

// GET /v1/parties?year=&date=&venue_id=&free=1&no_badge=1&include_cancelled=1: in
// start-time order. "overlaps" lists the other parties of the same day (not cancelled,
// whatever the other filters) whose times intersect: a party without an end time
// counts as 3 hours, and an end time before the start time is past midnight.
func (a *API) parties(w http.ResponseWriter, r *http.Request) {
	y, err1 := year(r)
	d, err2 := date(r)
	venue, err3 := id(r, "venue_id")
	free, err4 := flag(r, "free")
	noBadge, err5 := flag(r, "no_badge")
	cancelled, err6 := flag(r, "include_cancelled")
	if !params(w, err1, err2, err3, err4, err5, err6) {
		return
	}
	a.serve(w, r, `
		WITH day AS (
		  SELECT p.*,
		         p.event_date + p.start_time AS s,
		         CASE WHEN p.end_time IS NULL THEN p.event_date + p.start_time + interval '3 hours'
		              WHEN p.end_time <= p.start_time THEN (p.event_date + 1) + p.end_time
		              ELSE p.event_date + p.end_time END AS e
		  FROM parties p
		  WHERE p.year = $1 AND ($2::date IS NULL OR p.event_date = $2)),
		sel AS (
		  SELECT * FROM day
		  WHERE ($6 OR status <> 'cancelled')
		    AND ($3::bigint IS NULL OR venue_id = $3)
		    AND (NOT $4 OR lower(free) LIKE 'yes%')
		    AND (NOT $5 OR lower(badge_required) LIKE 'no%')
		  ORDER BY event_date NULLS LAST, start_time NULLS LAST, name
		  LIMIT `+strconv.Itoa(partyCap+1)+`),
		rows AS (
		  SELECT jsonb_build_object(
		    'id', p.id, 'name', p.name, 'kind', p.kind, 'official', p.official,
		    'event_date', p.event_date,
		    'start_time', to_char(p.start_time, 'HH24:MI'), 'end_time', to_char(p.end_time, 'HH24:MI'),
		    'venue', p.venue, 'venue_id', p.venue_id, 'address', p.address, 'host', p.host,
		    'badge_required', p.badge_required, 'free', p.free,
		    'rsvp_required', p.rsvp_required, 'rsvp_platform', p.rsvp_platform,
		    'url', p.url, 'status', p.status,
		    'overlaps', coalesce((
		      SELECT jsonb_agg(jsonb_build_object('id', o.id, 'name', o.name) ORDER BY o.s, o.name)
		      FROM day o
		      WHERE o.id <> p.id AND o.event_date = p.event_date AND o.status <> 'cancelled'
		        AND o.s < p.e AND p.s < o.e), '[]')) AS j,
		    row_number() OVER (ORDER BY p.event_date NULLS LAST, p.start_time NULLS LAST, p.name) AS n
		  FROM sel p)
		SELECT jsonb_build_object(
		  'year', $1::int,
		  'parties', coalesce((SELECT jsonb_agg(j ORDER BY n) FROM rows WHERE n <= `+strconv.Itoa(partyCap)+`), '[]'),
		  'truncated', (SELECT count(*) > `+strconv.Itoa(partyCap)+` FROM rows))`,
		y, d, venue, free, noBadge, cancelled)
}

// GET /v1/artists/{id}/videos: the artist's YouTube links (SXSW's pick, popular, live),
// in the order to show them; 404 for an unknown artist.
func (a *API) artistVideos(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n <= 0 {
		writeErr(w, http.StatusBadRequest, "bad_request", "id: want a positive integer")
		return
	}
	var exists bool
	if err := a.readTx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM artists WHERE id = $1)`, n).Scan(&exists)
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", "query failed")
		return
	}
	if !exists {
		writeErr(w, http.StatusNotFound, "not_found", "no such artist")
		return
	}
	a.serve(w, r, `SELECT jsonb_build_object('artist_id', $1::bigint, 'videos', (`+videosSQL+`))`, n)
}

// videosSQL: an artist's ($1) visible YouTube links as a JSON array, in the order to
// show them.
const videosSQL = `
		SELECT coalesce(jsonb_agg(jsonb_build_object(
		  'video_id', video_id, 'kind', kind, 'title', title, 'channel', channel_title, 'views', views,
		  'duration_s', duration_s, 'published', published, 'track', track, 'how', how)
		  ORDER BY array_position(array['sxsw','popular','live'], kind), rank), '[]')
		FROM artist_videos WHERE artist_id = $1 AND NOT hidden`

// GET /v1/artists/{id}/research: the cited summary and the pages about the act.
func (a *API) artistResearch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var out *research.Result
	err := a.readTx(r.Context(), func(tx pgx.Tx) (err error) {
		out, err = research.Read(r.Context(), tx, id, false)
		return err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeErr(w, http.StatusNotFound, "not_found", "no such artist")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "server_error", "query failed")
	default:
		writeJSON(w, out)
	}
}
