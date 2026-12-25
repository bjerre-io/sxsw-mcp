package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/bjerre-io/sxsw-mcp/internal/auth"
	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/jackc/pgx/v5"
)

// fail logs an unexpected error and answers 500.
func (a *API) fail(w http.ResponseWriter, r *http.Request, err error) {
	a.Log.Error("api", "method", r.Method, "path", r.URL.Path, "err", err)
	writeErr(w, http.StatusInternalServerError, "server_error", "query failed")
}

// writeOwn writes a body that holds the person's own ratings or lists: never cached.
func writeOwn(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// subject is the signed-in person, from the verified token only. The token check in
// front refuses tokens without one; without that check there is nobody to act for.
func subject(w http.ResponseWriter, r *http.Request) (string, bool) {
	who := auth.FromContext(r.Context())
	if who == nil || who.Subject == "" {
		writeErr(w, http.StatusUnauthorized, "invalid_token", "no user")
		return "", false
	}
	return who.Subject, true
}

// pathID is the {id} of the path.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request", "id: want a positive integer")
		return 0, false
	}
	return n, true
}

// GET /v1/items?year=&mode=&genre=…&style=…&listed=…&none=1&q=: the items that match (see
// items.FromQuery), in short form with the person's own rating, in a new list's default order.
func (a *API) items(w http.ResponseWriter, r *http.Request) {
	sub, ok := subject(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	mode := q.Get("mode")
	y, err1 := year(r)
	none, err2 := flag(r, "none")
	f, err3 := items.FromQuery(q["genre"], q["style"], q["listed"], none, q.Get("q"))
	if !params(w, err1, err2, err3) || !params(w, f.Check(mode)) {
		return
	}
	var out []items.Item
	if err := a.readTx(r.Context(), func(tx pgx.Tx) (err error) {
		out, err = items.Match(r.Context(), tx, sub, y, mode, f)
		return err
	}); err != nil {
		a.fail(w, r, err)
		return
	}
	writeOwn(w, http.StatusOK, map[string]any{"year": y, "mode": mode, "filter": f, "chosen": f.Chosen(), "name": items.Name(y, mode, f), "items": out})
}

// one serves a single row's card; 404 when there is none.
func (a *API) one(w http.ResponseWriter, r *http.Request, what, sql string) {
	n, ok := pathID(w, r)
	if !ok {
		return
	}
	var card json.RawMessage
	err := a.readTx(r.Context(), func(tx pgx.Tx) error { return tx.QueryRow(r.Context(), sql, n).Scan(&card) })
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not_found", "no such "+what)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, card)
}

// GET /v1/films/{id}: the tracker's facts; streaming has only the services with a text.
// No notes or source.
func (a *API) film(w http.ResponseWriter, r *http.Request) {
	a.one(w, r, "film", `
		SELECT jsonb_build_object('id', id, 'name', title, 'year', year, 'genre', nullif(btrim(festival_section), ''),
		  'directors', directors, 'premiere_status', premiere_status, 'announced', announced,
		  'theater_release_date', theater_release_date,
		  'streaming', jsonb_strip_nulls(jsonb_build_object('netflix', nullif(netflix, ''), 'hulu_disney_plus', nullif(hulu_disney_plus, ''),
		    'prime_video', nullif(prime_video, ''), 'max', nullif(max, ''), 'peacock', nullif(peacock, ''),
		    'apple_tv_plus', nullif(apple_tv_plus, ''), 'other', nullif(other_vod, ''))))
		FROM films WHERE id = $1`)
}

// GET /v1/speakers/{id}: the tracker's facts for one speaker in one session. No notes
// or source.
func (a *API) speaker(w http.ResponseWriter, r *http.Request) {
	a.one(w, r, "speaker", `
		SELECT jsonb_build_object('id', id, 'name', name, 'year', year,
		  'genre', coalesce(nullif(btrim(event), ''), nullif(btrim(session_type), '')),
		  'role', role, 'event', event, 'announced', announced,
		  'session', jsonb_build_object('title', session_title, 'type', session_type, 'date', session_date, 'venue', session_venue),
		  'latest_work', latest_work,
		  'upcoming_work', CASE WHEN upcoming_work IS NOT NULL
		    THEN jsonb_build_object('title', upcoming_work, 'date', upcoming_work_date) END)
		FROM speakers WHERE id = $1`)
}
