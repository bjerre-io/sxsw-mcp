package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
)

// The /v1/me routes act on the signed-in person's own lists and ratings. They need the
// read groups only (it's the person's own data), and the person is always the token's
// subject: a sub in a body or a query is ignored.

const maxBody = 256 << 10

// me runs f for the signed-in person, in a transaction with the statement timeout, and
// turns its errors into answers. ok is false when an answer has been written.
func (a *API) me(w http.ResponseWriter, r *http.Request, write bool, f func(ctx context.Context, tx pgx.Tx, sub string) error) (ok bool) {
	sub, ok := subject(w, r)
	if !ok {
		return false
	}
	ctx := r.Context()
	run := func(tx pgx.Tx) error { return f(ctx, tx, sub) }
	if write {
		return a.answer(w, r, store.WriteTx(ctx, a.DB, statementTimeout, run))
	}
	return a.answer(w, r, a.readTx(ctx, run))
}

// mine runs f, which changes what is the signed-in person's or their crew's, as me does.
func (a *API) mine(w http.ResponseWriter, r *http.Request, f func(ctx context.Context, db store.DB, sub string) error) (ok bool) {
	sub, ok := subject(w, r)
	return ok && a.answer(w, r, f(r.Context(), store.DB{Pool: a.DB, Limit: statementTimeout}, sub))
}

// answer turns an error into an answer; true when there is none.
func (a *API) answer(w http.ResponseWriter, r *http.Request, err error) bool {
	var invalid items.Invalid
	var conflict mine.Conflict
	var forbidden mine.Forbidden
	switch {
	case err == nil:
		return true
	case errors.As(err, &invalid):
		writeErr(w, http.StatusBadRequest, "invalid_request", invalid.Error())
	case errors.As(err, &conflict):
		writeErr(w, http.StatusConflict, "conflict", conflict.Error())
	case errors.Is(err, store.ErrBusy):
		a.Log.Warn("busy", "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusConflict, "conflict", store.ErrBusy.Error()+": try again")
	case errors.As(err, &forbidden):
		writeErr(w, http.StatusForbidden, "forbidden", forbidden.Error())
	case errors.Is(err, mine.ErrInvite):
		writeErr(w, http.StatusNotFound, "not_found", mine.ErrInvite.Error())
	case errors.Is(err, mine.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "no such list or item")
	default:
		a.fail(w, r, err)
	}
	return false
}

func body(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "body: want a JSON object of the documented fields")
		return false
	}
	return true
}

// GET /v1/me/lists: the person's lists, the last used first, without their items. What has
// come to match a list's filter is taken in first (mine.Fill), here and when one is read.
func (a *API) myLists(w http.ResponseWriter, r *http.Request) {
	var out []mine.List
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
		if err := mine.Fill(ctx, db, sub, 0); err != nil {
			return err
		}
		return db.Read(ctx, func(tx pgx.Tx) (err error) { out, err = mine.Lists(ctx, tx, sub); return err })
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"lists": out})
	}
}

// POST /v1/me/lists {year, mode, filter: {picks: [{genre, styles, listed, none}], q}, name}:
// a list of the items that match now; name is optional. Answers 201 with {id}.
func (a *API) newList(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Year   int          `json:"year"`
		Mode   string       `json:"mode"`
		Name   string       `json:"name"`
		Filter items.Filter `json:"filter"`
	}
	if !body(w, r, &b) {
		return
	}
	var id int64
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
		if b.Year < 2000 || b.Year > 2100 {
			return items.Invalid("year: want a festival year such as 2027")
		}
		if err := b.Filter.Check(b.Mode); err != nil {
			return err
		}
		id, err = mine.Create(ctx, db, sub, b.Year, b.Mode, b.Name, b.Filter)
		return err
	}) {
		writeOwn(w, http.StatusCreated, map[string]any{"id": id})
	}
}

// GET /v1/me/lists/{id}: a list with its items in order. new is empty here: see my_lists.
func (a *API) myList(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var out *mine.Full
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
		if err := mine.Fill(ctx, db, sub, id); err != nil {
			return err
		}
		return db.Read(ctx, func(tx pgx.Tx) (err error) { out, err = mine.Get(ctx, tx, sub, id); return err })
	}) {
		writeOwn(w, http.StatusOK, out)
	}
}

// PATCH /v1/me/lists/{id} {name, remove, add, order, position, shared}: see mine.Change.
// 204; 409 when the order or position doesn't fit the list as it is now.
func (a *API) changeList(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var c mine.Change
	if !body(w, r, &c) {
		return
	}
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.Update(ctx, db, sub, id, c)
	}) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// DELETE /v1/me/lists/{id}: the list is gone for good; the ratings stay. 204.
func (a *API) deleteList(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.Delete(ctx, db, sub, id)
	}) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// PUT /v1/me/ratings/{kind}/{id} {triage, stars, note, note_shared}: the whole rating;
// what is left out is cleared, and something has to be there. Without a triage it doesn't
// count as rated. Answers the rating, and as
// crew what the others think, which the person may see once they gave a triage.
func (a *API) rate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var b struct {
		Triage *string `json:"triage"`
		Stars  *int    `json:"stars"`
		Note   *string `json:"note"`
		Shared bool    `json:"note_shared"`
	}
	if !body(w, r, &b) {
		return
	}
	var out struct {
		*items.Rating
		Crew *mine.Look `json:"crew"`
	}
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
		kind := r.PathValue("kind")
		if out.Rating, err = mine.Rate(ctx, db, sub, kind, id, b.Triage, b.Stars, b.Note, b.Shared); err != nil {
			return err
		}
		return db.Read(ctx, func(tx pgx.Tx) (err error) { out.Crew, err = mine.CrewLook(ctx, tx, sub, kind, id); return err })
	}) {
		writeOwn(w, http.StatusOK, out)
	}
}

// DELETE /v1/me/ratings/{kind}/{id}: clears the rating; 204 also when there was none.
func (a *API) unrate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.Clear(ctx, db, sub, r.PathValue("kind"), id)
	}) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// GET /v1/me/ratings?year=&kind=: the person's ratings, both parameters optional.
func (a *API) myRatings(w http.ResponseWriter, r *http.Request) {
	y := 0
	if r.URL.Query().Get("year") != "" {
		var err error
		if y, err = year(r); !params(w, err) {
			return
		}
	}
	var out []mine.Rated
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.Ratings(ctx, tx, sub, y, r.URL.Query().Get("kind"), "")
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"ratings": out})
	}
}
