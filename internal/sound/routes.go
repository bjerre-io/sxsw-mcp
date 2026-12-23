package sound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/auth"
	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	statementTimeout = "15s"
	maxBody          = 1 << 20
	todoCap          = 2000
)

// Handler serves the /v1/sound/* routes and nothing else (404). Behind the token
// API, wrap it in RequireWrite; on the socket, in the peer check.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sound/todo", s.todo)
	mux.HandleFunc("GET /v1/sound/wait", s.wait)
	mux.HandleFunc("POST /v1/sound/runs", s.runs)
	mux.HandleFunc("POST /v1/sound/{artist_id}", s.result)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "no such route")
	})
	return mux
}

// RequireWrite: the token API's caller must be in a write group (the worker's routes).
func RequireWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if who := auth.FromContext(r.Context()); who == nil || !who.CanWrite {
			writeErr(w, http.StatusForbidden, "insufficient_scope", "the sound routes need the write group")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func (s *Service) tx(ctx context.Context, opts pgx.TxOptions, f func(pgx.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '"+statementTimeout+"'"); err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type httpErr struct {
	status int
	code   string
	msg    string
	extra  map[string]any
}

func (e *httpErr) Error() string { return e.msg }

func bad(format string, a ...any) error {
	return &httpErr{status: http.StatusBadRequest, code: "invalid_request", msg: fmt.Sprintf(format, a...)}
}

// fail writes err: an httpErr as is, a constraint violation as 400, anything else 500.
func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	var he *httpErr
	if errors.As(err, &he) {
		body := map[string]any{"error": he.code, "error_description": he.msg}
		for k, v := range he.extra {
			body[k] = v
		}
		writeJSON(w, he.status, body)
		return
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) && (strings.HasPrefix(pe.Code, "23") || strings.HasPrefix(pe.Code, "22")) {
		writeErr(w, http.StatusBadRequest, "invalid_request", pe.Message+" ("+pe.ConstraintName+pe.ColumnName+")")
		return
	}
	if s.Log != nil {
		s.Log.Error("sound api", "path", r.URL.Path, "err", err)
	}
	writeErr(w, http.StatusInternalServerError, "server_error", "query failed")
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return bad("body: %v", err)
	}
	return nil
}

func (s *Service) yearParam(ctx context.Context, r *http.Request) (int, error) {
	if v := r.URL.Query().Get("year"); v != "" {
		y, err := strconv.Atoi(v)
		if err != nil || y < 2000 || y > 2100 {
			return 0, bad("year: want a festival year such as 2027")
		}
		return y, nil
	}
	var y int
	if err := s.DB.QueryRow(ctx, `SELECT coalesce(max(year), 0) FROM artists`).Scan(&y); err != nil {
		return 0, err
	}
	if y == 0 {
		return 0, bad("no artists yet")
	}
	return y, nil
}

// GET /v1/sound/todo?year=&limit=: the artists due (DueRule), never analysed first.
func (s *Service) todo(w http.ResponseWriter, r *http.Request) {
	year, err := s.yearParam(r.Context(), r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	limit := todoCap
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			s.fail(w, r, bad("limit: want a positive integer"))
			return
		}
		limit = min(n, todoCap)
	}
	var out *Todo
	err = s.tx(r.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		out, err = todo(r.Context(), tx, year, limit)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /v1/sound/wait?timeout=<seconds>: {"run": true, "year": N} once a run is
// requested, {"run": false} after the timeout (default 60, at most 300).
func (s *Service) wait(w http.ResponseWriter, r *http.Request) {
	d := DefaultWait
	if v := r.URL.Query().Get("timeout"); v != "" {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n < 0 || math.IsNaN(n) {
			s.fail(w, r, bad("timeout: want seconds"))
			return
		}
		d = min(time.Duration(n*float64(time.Second)), MaxWait)
	}
	run, year := s.Wait(r.Context(), d)
	if !run {
		writeJSON(w, http.StatusOK, map[string]any{"run": false})
		return
	}
	if s.Log != nil {
		s.Log.Info("sound run handed out", "year", year)
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": true, "year": year})
}

// RunReport is POST /v1/sound/runs's body.
type RunReport struct {
	Year     int    `json:"year"`
	Analysed int    `json:"analysed"`
	Errors   int    `json:"errors"`
	Notes    string `json:"notes"`
}

// POST /v1/sound/runs: a refresh_log row (category sound, added = analysed,
// changed = errors).
func (s *Service) runs(w http.ResponseWriter, r *http.Request) {
	var rr RunReport
	if err := decode(r, &rr); err != nil {
		s.fail(w, r, err)
		return
	}
	if rr.Year < 2000 || rr.Year > 2100 || rr.Analysed < 0 || rr.Errors < 0 {
		s.fail(w, r, bad("want year (a festival year), analysed and errors >= 0"))
		return
	}
	notes := fmt.Sprintf("year %d: %d analysed, %d errors", rr.Year, rr.Analysed, rr.Errors)
	if n := strings.TrimSpace(rr.Notes); n != "" {
		notes += "; " + n
	}
	var id int64
	err := s.tx(r.Context(), pgx.TxOptions{}, func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `INSERT INTO refresh_log (category, added, changed, notes) VALUES ($1, $2, $3, $4) RETURNING id`,
			Category, rr.Analysed, rr.Errors, notes).Scan(&id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

// Scored is a mood or instrument with its mean score.
type Scored struct {
	Name  string  `json:"name"`
	Score float64 `json:"score"`
}

// Style is a Discogs style with its mean score.
type Style struct {
	Genre string  `json:"genre"`
	Style string  `json:"style"`
	Score float64 `json:"score"`
}

// Track is one analysed clip (artist_sound_tracks).
type Track struct {
	Source   string   `json:"source"`
	TrackID  string   `json:"track_id"`
	Title    string   `json:"title"`
	BPM      *float64 `json:"bpm,omitempty"`
	BPMConf  *float64 `json:"bpm_conf,omitempty"`
	Key      *string  `json:"key,omitempty"`
	Mode     *string  `json:"mode,omitempty"`
	LUFS     *float64 `json:"lufs,omitempty"`
	TopStyle *string  `json:"top_style,omitempty"`
}

// Result is POST /v1/sound/{artist_id}'s body: artist_sound's columns, the tracks,
// and replace_model_set.
type Result struct {
	ModelSet        string    `json:"model_set"`
	Status          string    `json:"status"`
	Clips           int       `json:"clips"`
	TempoFeel       *string   `json:"tempo_feel,omitempty"`
	TempoMin        *float64  `json:"tempo_min,omitempty"`
	TempoMax        *float64  `json:"tempo_max,omitempty"`
	LUFS            *float64  `json:"lufs,omitempty"`
	LRA             *float64  `json:"lra,omitempty"`
	Danceability    *float64  `json:"danceability,omitempty"`
	Voice           *float64  `json:"voice,omitempty"`
	Approachability *float64  `json:"approachability,omitempty"`
	Engagement      *float64  `json:"engagement,omitempty"`
	Moods           []Scored  `json:"moods,omitempty"`
	Instruments     []Scored  `json:"instruments,omitempty"`
	Styles          []Style   `json:"styles,omitempty"`
	StylesUnsure    bool      `json:"styles_unsure,omitempty"`
	Embedding       []float32 `json:"embedding,omitempty"`
	Spread          *float64  `json:"spread,omitempty"`
	Tracks          []Track   `json:"tracks,omitempty"`
	ReplaceModelSet bool      `json:"replace_model_set,omitempty"`
}

func unit(name string, v *float64) error {
	if v != nil && (*v < 0 || *v > 1) {
		return bad("%s: want 0-1", name)
	}
	return nil
}

func (res *Result) validate() error {
	res.ModelSet = strings.TrimSpace(res.ModelSet)
	if res.ModelSet == "" {
		return bad("model_set is required")
	}
	switch res.Status {
	case "ok":
		if res.Clips < 2 {
			return bad("status ok needs clips >= 2")
		}
		if res.Embedding == nil {
			return bad("status ok needs the embedding")
		}
	case "too_few_clips":
		if res.Clips > 1 {
			return bad("status too_few_clips needs clips <= 1")
		}
	case "no_identity":
		if res.Clips != 0 || res.Embedding != nil {
			return bad("status no_identity has no clips and no embedding")
		}
	default:
		return bad("status: want ok, too_few_clips or no_identity")
	}
	if len(res.Tracks) != res.Clips {
		return bad("clips is %d but %d tracks were sent", res.Clips, len(res.Tracks))
	}
	if res.Embedding != nil {
		if len(res.Embedding) != EmbeddingLen {
			return bad("embedding: want %d floats, got %d", EmbeddingLen, len(res.Embedding))
		}
		var n float64
		for _, x := range res.Embedding {
			n += float64(x) * float64(x)
		}
		if n == 0 || math.IsInf(n, 0) || math.IsNaN(n) {
			return bad("embedding: zero or not finite")
		}
	}
	for _, u := range []struct {
		n string
		v *float64
	}{{"danceability", res.Danceability}, {"voice", res.Voice}, {"approachability", res.Approachability}, {"engagement", res.Engagement}} {
		if err := unit(u.n, u.v); err != nil {
			return err
		}
	}
	for name, list := range map[string][]Scored{"moods": res.Moods, "instruments": res.Instruments} {
		for _, m := range list {
			if strings.TrimSpace(m.Name) == "" {
				return bad("%s: name is required", name)
			}
			if err := unit(name+" score", &m.Score); err != nil {
				return err
			}
		}
	}
	for _, st := range res.Styles {
		if strings.TrimSpace(st.Genre) == "" || strings.TrimSpace(st.Style) == "" {
			return bad("styles: genre and style are required")
		}
		if err := unit("styles score", &st.Score); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, t := range res.Tracks {
		if t.Source != "deezer" && t.Source != "itunes" {
			return bad("tracks: source must be deezer or itunes")
		}
		if strings.TrimSpace(t.TrackID) == "" || strings.TrimSpace(t.Title) == "" {
			return bad("tracks: track_id and title are required")
		}
		k := t.Source + "/" + t.TrackID
		if seen[k] {
			return bad("tracks: %s sent twice", k)
		}
		seen[k] = true
	}
	return nil
}

// POST /v1/sound/{artist_id}: store one artist's result and recompute the year's sound
// neighbours, in one transaction. 409 when the year has ok rows from another
// model_set, unless replace_model_set: then those artists' rows are deleted (they
// become due again).
func (s *Service) result(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	artistID, err := strconv.ParseInt(r.PathValue("artist_id"), 10, 64)
	if err != nil || artistID <= 0 {
		s.fail(w, r, bad("artist_id: want a positive integer"))
		return
	}
	var res Result
	if err := decode(r, &res); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := res.validate(); err != nil {
		s.fail(w, r, err)
		return
	}
	out := map[string]any{"artist_id": artistID, "status": res.Status, "model_set": res.ModelSet}
	err = s.tx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var year int
		if err := tx.QueryRow(ctx, `SELECT year FROM artists WHERE id = $1`, artistID).Scan(&year); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return &httpErr{status: http.StatusNotFound, code: "not_found", msg: "no such artist"}
			}
			return err
		}
		out["year"] = year
		// One writer per year: the neighbours are recomputed from the whole year.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('sxsw-sound'), $1)`, year); err != nil {
			return err
		}
		var others []string
		if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT s.model_set ORDER BY s.model_set), '{}')
			FROM artist_sound s JOIN artists a ON a.id = s.artist_id
			WHERE a.year = $1 AND s.status = 'ok' AND s.model_set <> $2 AND s.artist_id <> $3`,
			year, res.ModelSet, artistID).Scan(&others); err != nil {
			return err
		}
		if len(others) > 0 && !res.ReplaceModelSet {
			return &httpErr{status: http.StatusConflict, code: "model_set_conflict",
				msg: fmt.Sprintf("year %d has results from model_set %s; results from different model sets are never compared. "+
					"Send replace_model_set: true to drop them (those artists become due again).", year, strings.Join(others, ", ")),
				extra: map[string]any{"model_sets": others}}
		}
		voteAll := false // other artists' sound went: rerun their votes too
		if res.ReplaceModelSet {
			var dropped int
			if err := tx.QueryRow(ctx, `
				WITH gone AS (
				  DELETE FROM artist_sound s USING artists a
				  WHERE a.id = s.artist_id AND a.year = $1 AND s.model_set <> $2 AND s.artist_id <> $3
				  RETURNING s.artist_id),
				tracks AS (DELETE FROM artist_sound_tracks t USING gone WHERE t.artist_id = gone.artist_id)
				SELECT count(*) FROM gone`, year, res.ModelSet, artistID).Scan(&dropped); err != nil {
				return err
			}
			out["replaced"] = dropped
			if dropped > 0 {
				voteAll = true
			}
		}
		var emb any
		if res.Embedding != nil {
			emb = res.Embedding
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO artist_sound (artist_id, analysed, model_set, clips, status, tempo_feel, tempo_min, tempo_max, lufs, lra,
			  danceability, voice, approachability, engagement, moods, instruments, styles, styles_unsure, embedding, spread)
			VALUES ($1, now(), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::jsonb, $15::jsonb, $16::jsonb, $17, $18, $19)
			ON CONFLICT (artist_id) DO UPDATE SET analysed = now(), model_set = $2, clips = $3, status = $4, tempo_feel = $5,
			  tempo_min = $6, tempo_max = $7, lufs = $8, lra = $9, danceability = $10, voice = $11, approachability = $12,
			  engagement = $13, moods = $14::jsonb, instruments = $15::jsonb, styles = $16::jsonb, styles_unsure = $17,
			  embedding = $18, spread = $19`,
			artistID, res.ModelSet, res.Clips, res.Status, res.TempoFeel, res.TempoMin, res.TempoMax, res.LUFS, res.LRA,
			res.Danceability, res.Voice, res.Approachability, res.Engagement,
			jsonOrNil(res.Moods), jsonOrNil(res.Instruments), jsonOrNil(res.Styles), res.StylesUnsure, emb, res.Spread); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM artist_sound_tracks WHERE artist_id = $1`, artistID); err != nil {
			return err
		}
		for _, t := range res.Tracks {
			if _, err := tx.Exec(ctx, `INSERT INTO artist_sound_tracks (artist_id, source, track_id, title, bpm, bpm_conf, key, mode, lufs, top_style)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
				artistID, t.Source, t.TrackID, t.Title, t.BPM, t.BPMConf, t.Key, t.Mode, t.LUFS, t.TopStyle); err != nil {
				return err
			}
		}
		n, edges, err := recompute(ctx, tx, year, res.ModelSet)
		if err != nil {
			return err
		}
		out["neighbours"] = map[string]int{"artists": n, "edges": edges}
		// the artist's style vote, with the new sound styles
		if err := genre.Lock(ctx, tx, year); err != nil {
			return err
		}
		voteFor := artistID
		if voteAll {
			voteFor = 0
		}
		if _, err := genre.Refresh(ctx, tx, year, voteFor); err != nil {
			return err
		}
		var g map[string]any
		if err := tx.QueryRow(ctx, `SELECT jsonb_build_object('genre', genre, 'style', style, 'source', source,
			'confidence', confidence, 'disputed', disputed) FROM artist_genre WHERE artist_id = $1`, artistID).Scan(&g); err == nil {
			out["genre"] = g
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
