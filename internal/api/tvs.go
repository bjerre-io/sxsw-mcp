package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/bjerre-io/sxsw-mcp/internal/lounge"
	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/jackc/pgx/v5"
)

// The TV routes. A screen id is enough to play on a TV: it is in no answer and no log, and
// neither is the text of what YouTube answers.

// tvErr answers for a TV that didn't do it. Not with a 5xx for one that is off: that is
// no fault, and what is in between may put a page of its own in its place.
func (a *API) tvErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, lounge.ErrCode):
		writeErr(w, http.StatusBadRequest, "invalid_code", err.Error())
	case errors.Is(err, lounge.ErrSilent):
		writeErr(w, http.StatusConflict, "tv_silent", err.Error())
	case r.Context().Err() != nil: // the person left
	default:
		a.Log.Warn("tv", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "tv_unavailable", lounge.ErrDown.Error())
	}
}

// GET /v1/me/tvs: the TVs the person can play on, their own and the crew's.
func (a *API) tvs(w http.ResponseWriter, r *http.Request) {
	var out []mine.TV
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.TVs(ctx, tx, sub)
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"tvs": out})
	}
}

// POST /v1/me/tvs {code, name}: pairs with the code the TV shows. 201 {id}; 400 for a
// code YouTube doesn't know.
func (a *API) pairTV(w http.ResponseWriter, r *http.Request) {
	var b struct{ Code, Name string }
	if !body(w, r, &b) {
		return
	}
	if !a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		b.Name, err = mine.CanAddTV(ctx, tx, sub, b.Name)
		return err
	}) {
		return
	}
	screen, err := a.TV.Pair(r.Context(), b.Code)
	if err != nil {
		a.tvErr(w, r, err)
		return
	}
	var id int64
	if a.me(w, r, true, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		id, err = mine.AddTV(ctx, tx, sub, b.Name, screen)
		return err
	}) {
		writeOwn(w, http.StatusCreated, map[string]any{"id": id})
	}
}

// DELETE /v1/me/tvs/{id}: forgets it; only who paired it.
func (a *API) removeTV(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var screen string
	var unused bool
	if a.me(w, r, true, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		screen, unused, err = mine.RemoveTV(ctx, tx, sub, id)
		return err
	}) {
		if unused {
			a.TV.Forget(screen)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// screen of the path's TV, when the person may play on it.
func (a *API) screen(w http.ResponseWriter, r *http.Request, also func(ctx context.Context, tx pgx.Tx) error) (id int64, screen string, ok bool) {
	if id, ok = pathID(w, r); !ok {
		return
	}
	ok = a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		if screen, err = mine.Screen(ctx, tx, sub, id); err == nil && also != nil {
			err = also(ctx, tx)
		}
		return err
	})
	return
}

// GET /v1/me/tvs/{id}: what it last reported, or null.
func (a *API) tvNow(w http.ResponseWriter, r *http.Request) {
	if _, screen, ok := a.screen(w, r, nil); ok {
		writeOwn(w, http.StatusOK, map[string]any{"now": a.TV.Now(screen)})
	}
}

// POST /v1/me/tvs/{id}/play {artist_id, video_id}: one of the act's stored videos, without
// video_id the card's first. Answers once the TV reports it; 409 when it doesn't.
func (a *API) tvPlay(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Artist int64  `json:"artist_id"`
		Video  string `json:"video_id"`
	}
	if !body(w, r, &b) {
		return
	}
	id, screen, ok := a.screen(w, r, func(ctx context.Context, tx pgx.Tx) (err error) {
		b.Video, err = mine.Clip(ctx, tx, b.Artist, b.Video)
		return err
	})
	if !ok {
		return
	}
	now, err := a.TV.Play(r.Context(), screen, b.Video)
	if err != nil {
		a.tvErr(w, r, err)
		return
	}
	if a.me(w, r, true, func(ctx context.Context, tx pgx.Tx, _ string) error { return mine.TVWorked(ctx, tx, id) }) {
		writeOwn(w, http.StatusOK, map[string]any{"now": now})
	}
}

// POST /v1/me/tvs/{id}/pause and /resume: 204.
func (a *API) tvCommand(f func(s *lounge.Service, ctx context.Context, screen string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, screen, ok := a.screen(w, r, nil); ok {
			if err := f(a.TV, r.Context(), screen); err != nil {
				a.tvErr(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
