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
	a.change(w, r, func(ctx context.Context, tx pgx.Tx, sub string) error {
		return mine.Join(ctx, tx, sub, b.Token, b.As)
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
	a.change(w, r, func(ctx context.Context, tx pgx.Tx, sub string) error {
		return mine.Settle(ctx, tx, sub, r.PathValue("kind"), id, b.Triage, b.Note)
	})
}

// DELETE /v1/me/crew/decisions/{kind}/{id}: takes the decision back; 204 also without one.
func (a *API) unsettle(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a.change(w, r, func(ctx context.Context, tx pgx.Tx, sub string) error {
		return mine.Unsettle(ctx, tx, sub, r.PathValue("kind"), id)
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
	if a.me(w, r, true, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		id, err = mine.WaitingList(ctx, tx, sub, b.Year, b.Mode)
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
	a.change(w, r, func(ctx context.Context, tx pgx.Tx, sub string) error {
		return mine.Lead(ctx, tx, sub, b.Year, b.Mode, b.Item, b.Queue, b.Take)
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
	a.change(w, r, func(ctx context.Context, tx pgx.Tx, sub string) error { return mine.SessionOnTV(ctx, tx, sub, b.TV) })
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
	if a.me(w, r, true, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.MoveSession(ctx, tx, sub, b.To, b.From)
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"session": out})
	}
}

// DELETE /v1/me/crew/session: ends it; 409 while somebody else leads.
func (a *API) endSession(w http.ResponseWriter, r *http.Request) { a.change(w, r, mine.EndSession) }
