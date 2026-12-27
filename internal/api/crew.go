package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/accounts"
	"github.com/bjerre-io/sxsw-mcp/internal/auth"
	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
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
func (a *API) change(w http.ResponseWriter, r *http.Request, f func(ctx context.Context, db store.DB, sub string) error) {
	if a.mine(w, r, f) {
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
	a.change(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.NewCrew(ctx, db, sub, b.Name, b.As)
	})
}

// DELETE /v1/me/crew: leaves it; sharing stops at once, both ways.
func (a *API) leaveCrew(w http.ResponseWriter, r *http.Request) { a.change(w, r, mine.Leave) }

// POST /v1/me/crew/invites {email}: invites who signs in with that address; without one,
// a single-use token for a join link, which isn't shown again. 409 when nobody who can use
// the app has the address, if Rauthy can be asked and answers.
func (a *API) invite(w http.ResponseWriter, r *http.Request) {
	var b struct{ Email *string }
	if r.ContentLength != 0 && !body(w, r, &b) {
		return
	}
	if b.Email != nil {
		if !a.canInvite(w, r, *b.Email) {
			return
		}
		var inv mine.OpenInvite
		if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
			inv, err = mine.InviteAddress(ctx, db, sub, address(r), *b.Email)
			return err
		}) {
			writeOwn(w, http.StatusCreated, inv)
		}
		return
	}
	var token string
	var expires time.Time
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
		token, expires, err = mine.Invite(ctx, db, sub)
		return err
	}) {
		writeOwn(w, http.StatusCreated, map[string]any{"token": token, "expires": expires})
	}
}

// canInvite asks Rauthy about the address, and answers the request when it can't be
// invited. A Rauthy that doesn't answer is no reason to refuse.
func (a *API) canInvite(w http.ResponseWriter, r *http.Request, email string) bool {
	sub, ok := subject(w, r)
	if !ok || a.Accounts == nil {
		return ok
	}
	to, err := mine.Address(email)
	if err != nil {
		return true // refused for that by InviteAddress
	}
	can, err := a.Accounts.CanUse(r.Context(), sub, to)
	switch {
	case errors.Is(err, accounts.ErrTries):
		writeErr(w, http.StatusTooManyRequests, "too_many", err.Error())
		return false
	case err != nil:
		a.Log.Warn("invites: whether there is an account isn't known", "err", err)
	case !can:
		writeErr(w, http.StatusConflict, "no_account", "Nobody with that address can use this app yet. They need an account first, or have one with another address: then send a join link.")
		return false
	}
	return true
}

// address is the caller's, lower case; empty unless Rauthy has checked it.
func address(r *http.Request) string {
	if who := auth.FromContext(r.Context()); who != nil {
		return who.Address
	}
	return ""
}

// GET /v1/me/crew/invites: the crew's open invites; email null for a join link.
func (a *API) openInvites(w http.ResponseWriter, r *http.Request) {
	var out []mine.OpenInvite
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.OpenInvites(ctx, tx, sub)
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"invites": out})
	}
}

// DELETE /v1/me/crew/invites: all the crew's unused invites stop working.
func (a *API) withdraw(w http.ResponseWriter, r *http.Request) { a.change(w, r, mine.Withdraw) }

// DELETE /v1/me/crew/invites/{id}: one of them does. 204 also when it is gone.
func (a *API) withdrawOne(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a.change(w, r, func(ctx context.Context, db store.DB, sub string) error { return mine.WithdrawOne(ctx, db, sub, id) })
}

// GET /v1/me/invites: the crews that invite the caller's address.
func (a *API) invitesForMe(w http.ResponseWriter, r *http.Request) {
	var out []mine.ForMe
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.InvitesForMe(ctx, tx, sub, address(r))
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"invites": out})
	}
}

// POST /v1/me/invites/{id} {as}: joins. 404 also when the invite is somebody else's; 409
// for someone in a crew already, and then it stands.
func (a *API) joinInvited(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var b struct{ As string }
	if !body(w, r, &b) {
		return
	}
	a.change(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.JoinInvited(ctx, db, sub, address(r), id, b.As)
	})
}

// DELETE /v1/me/invites/{id}: no thanks. The crew isn't told why it is gone.
func (a *API) decline(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a.change(w, r, func(ctx context.Context, db store.DB, _ string) error { return mine.Decline(ctx, db, address(r), id) })
}

// POST /v1/me/crew/look {token}: who the invite is from, without using it.
func (a *API) lookInvite(w http.ResponseWriter, r *http.Request) {
	var b struct{ Token string }
	if !body(w, r, &b) {
		return
	}
	var out *mine.Invited
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.LookInvite(ctx, tx, sub, b.Token)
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
	a.change(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.Join(ctx, db, sub, address(r), b.Token, b.As)
	})
}

// GET /v1/me/crew/ratings/{kind}/{id}: how the crew sees one item; null without a crew.
func (a *API) crewLook(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var out *mine.Look
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.CrewLook(ctx, tx, sub, r.PathValue("kind"), id)
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"crew": out})
	}
}

// PUT /v1/me/crew/decisions/{kind}/{id} {triage, note}: the crew's decision. 204; 409
// unless everyone has rated the item, and not alike.
func (a *API) settle(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var b struct {
		Triage string
		Note   *string
	}
	if !body(w, r, &b) {
		return
	}
	a.change(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.Settle(ctx, db, sub, r.PathValue("kind"), id, b.Triage, b.Note)
	})
}

// DELETE /v1/me/crew/decisions/{kind}/{id}: takes the decision back; 204 also without one.
func (a *API) unsettle(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a.change(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.Unsettle(ctx, db, sub, r.PathValue("kind"), id)
	})
}

// GET /v1/me/together?year=&mode=: what the crew rated, by how far it agrees.
func (a *API) together(w http.ResponseWriter, r *http.Request) {
	y, err := year(r)
	if !params(w, err) {
		return
	}
	mode := r.URL.Query().Get("mode")
	var out []mine.Shared
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.Together(ctx, tx, sub, y, mode)
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"year": y, "mode": mode, "items": out})
	}
}

// POST /v1/me/together/waiting {year, mode}: the person's list of what others rated and
// they have not, made or brought up to date. 201 {id}; 400 when nothing waits.
func (a *API) waitingList(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Year int
		Mode string
	}
	if !body(w, r, &b) {
		return
	}
	var id int64
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
		id, err = mine.WaitingList(ctx, db, sub, b.Year, b.Mode)
		return err
	}) {
		writeOwn(w, http.StatusCreated, map[string]any{"id": id})
	}
}

// GET /v1/me/crew/session: what the crew listens to together now, or null.
func (a *API) session(w http.ResponseWriter, r *http.Request) {
	var out *mine.Session
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.CrewSession(ctx, tx, sub)
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"session": out})
	}
}

// PUT /v1/me/crew/session {year, mode, item_id, queue, take}: moves the session the person
// leads; with take, starts one or takes it over. queue: the ids of what they go through, for
// the crew's previous and next. 409 for who doesn't lead.
func (a *API) lead(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Year  int
		Mode  string
		Item  int64 `json:"item_id"`
		Queue []int64
		Take  bool
	}
	if !body(w, r, &b) {
		return
	}
	a.change(w, r, func(ctx context.Context, db store.DB, sub string) error {
		return mine.Lead(ctx, db, sub, b.Year, b.Mode, b.Item, b.Queue, b.Take)
	})
}

// PUT /v1/me/crew/session/tv {tv_id}: puts the session the person leads on a TV, null: back.
func (a *API) sessionTV(w http.ResponseWriter, r *http.Request) {
	var b struct {
		TV *int64 `json:"tv_id"`
	}
	if !body(w, r, &b) {
		return
	}
	a.change(w, r, func(ctx context.Context, db store.DB, sub string) error { return mine.SessionOnTV(ctx, db, sub, b.TV) })
}

// POST /v1/me/crew/session/move {to, from}: on a TV, anybody in the crew goes to the
// previous or the next one from the item they see. Answers the session; 409 when it has
// gone on already.
func (a *API) moveSession(w http.ResponseWriter, r *http.Request) {
	var b struct {
		To   string
		From int64
	}
	if !body(w, r, &b) {
		return
	}
	var out *mine.Session
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
		out, err = mine.MoveSession(ctx, db, sub, b.To, b.From)
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"session": out})
	}
}

// DELETE /v1/me/crew/session: ends it; 409 while somebody else leads.
func (a *API) endSession(w http.ResponseWriter, r *http.Request) { a.change(w, r, mine.EndSession) }
