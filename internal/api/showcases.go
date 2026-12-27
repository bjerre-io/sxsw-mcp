package api

import (
	"context"
	"net/http"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
)

// billsSQL: the bills artist $1 is on, by date, with who else plays.
const billsSQL = `
	SELECT coalesce(jsonb_agg(jsonb_build_object('id', p.id, 'name', p.name, 'date', p.event_date,
	  'start_time', to_char(p.start_time, 'HH24:MI'), 'venue', p.venue, 'set_time', to_char(l.set_time, 'HH24:MI'),
	  'others', (SELECT coalesce(jsonb_agg(o.artist_name ORDER BY o.set_order), '[]') FROM lineup o WHERE o.party_id = p.id AND o.id <> l.id))
	  ORDER BY p.event_date NULLS LAST, coalesce(l.set_time, p.start_time) NULLS LAST, p.name), '[]')
	FROM lineup l JOIN parties p ON p.id = l.party_id AND p.status <> 'cancelled' WHERE l.artist_id = $1`

// GET /v1/me/showcases?year=&of=me|crew: the bills by night, best first.
func (a *API) showcases(w http.ResponseWriter, r *http.Request) {
	y, err := year(r)
	if !params(w, err) {
		return
	}
	of := r.URL.Query().Get("of")
	if of == "" {
		of = "me"
	}
	var out []mine.Showcase
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		if of != "me" && of != "crew" {
			return items.Invalid("of: want me or crew")
		}
		out, err = mine.Showcases(ctx, tx, sub, y, of == "crew")
		return err
	}) {
		writeOwn(w, http.StatusOK, map[string]any{"year": y, "of": of, "showcases": out})
	}
}

// GET /v1/me/showcases/{id}: one bill, with the person's ratings of its acts.
func (a *API) showcase(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var out *mine.Showcase
	if a.me(w, r, false, func(ctx context.Context, tx pgx.Tx, sub string) (err error) {
		out, err = mine.OneShowcase(ctx, tx, sub, id)
		return err
	}) {
		writeOwn(w, http.StatusOK, out)
	}
}

// POST /v1/me/showcases/{id}/list {what: rest|again}: a list of its acts to rate, or to
// hear again; made or brought up to date. 201 {id}; 400 when there are none.
func (a *API) showcaseList(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var b struct{ What string }
	if !body(w, r, &b) {
		return
	}
	var list int64
	if a.mine(w, r, func(ctx context.Context, db store.DB, sub string) (err error) {
		list, err = mine.ShowcaseList(ctx, db, sub, id, b.What)
		return err
	}) {
		writeOwn(w, http.StatusCreated, map[string]any{"id": list})
	}
}
