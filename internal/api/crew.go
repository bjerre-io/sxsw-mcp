package api

import (
	"context"
	"net/http"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/jackc/pgx/v5"
)

// The crew routes. An invite's token is only ever in a body, so that it isn't in the
// path that logs keep, here or on the way.

// GET /v1/me/crew: the person's crew, or null.
func (a *API) myCrew(w http.ResponseWriter, r *http.Request) {
	var out *mine.Crew
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.MyCrew(ctx, tx, sub)
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"crew": out})
	}
}

// change runs a write that answers 204.
func (a *API) change(w http.ResponseWriter, r *http.Request, f func(ctx context.Context, tx pgx.Tx, sub string) error) {
	if a.me(w, r, true, f) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// POST /v1/me/crew {name, as}: a crew with the person in it, called as by the others.
// 409 for someone in a crew already.
func (a *API) newCrew(w http.ResponseWriter, r *http.Request) {
	var b struct{ Name, As string }
	if !body(w, r, &b) {
		return
	}
	a.change(w, r, func(ctx context.Context, tx pgx.Tx, sub string) error {
		return mine.NewCrew(ctx, tx, sub, b.Name, b.As)
	})
}

// DELETE /v1/me/crew: leaves it; sharing stops at once, both ways.
func (a *API) leaveCrew(w http.ResponseWriter, r *http.Request) { a.change(w, r, mine.Leave) }

// POST /v1/me/crew/invites: a single-use token for a join link; it isn't shown again.
func (a *API) invite(w http.ResponseWriter, r *http.Request) {
	var token string
	var expires time.Time
	if a.me(w, r, true, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		token, expires, err = mine.Invite(ctx, tx, sub)
		return err
	}) {
		writeOwn(w, http.StatusCreated, map[string]any{"token": token, "expires": expires})
	}
}

// DELETE /v1/me/crew/invites: the crew's unused links stop working.
func (a *API) withdraw(w http.ResponseWriter, r *http.Request) { a.change(w, r, mine.Withdraw) }

// POST /v1/me/crew/look {token}: who the invite is from, without using it.
func (a *API) lookInvite(w http.ResponseWriter, r *http.Request) {
	var b struct{ Token string }
	if !body(w, r, &b) {
		return
	}
	var out *mine.Invited
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.Look(ctx, tx, sub, b.Token)
		return err
	}) {
		writeOwn(w, http.StatusOK, out)
	}
}

// POST /v1/me/crew/join {token, as}: uses the invite. 404 when it was used, has expired
// or never existed; 409 for someone in a crew already, and then it isn't used up.
func (a *API) joinCrew(w http.ResponseWriter, r *http.Request) {
	var b struct{ Token, As string }
	if !body(w, r, &b) {
		return
	}
	a.change(w, r, func(ctx context.Context, tx pgx.Tx, sub string) error {
		return mine.Join(ctx, tx, sub, b.Token, b.As)
	})
}
