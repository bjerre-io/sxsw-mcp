package mine

import (
	"context"
	"errors"
	"slices"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
)

// Listening together (docver sxsw-web, changes/listen-together.md): one member leads and
// the others' phones show the same item. Says how many have rated it, never what. On a TV
// everybody in the crew can move it (changes/shared-remote.md).

// A session that has not moved for this long is over.
const sessionLife = `interval '2 hours'`

// the TV a session s plays on, as long as somebody of the crew has it
const sessionTV = ` LEFT JOIN tvs t ON t.id = s.tv_id AND t.sub IN (SELECT sub FROM crew_members WHERE crew_id = s.crew_id) `

const notLeading = Conflict("you are not leading: somebody else is, or it has ended")

type Session struct {
	Leader string `json:"leader"`
	You    bool   `json:"you"` // whether the person leads
	Year   int    `json:"year"`
	Mode   string `json:"mode"`
	// Item with the person's own rating.
	Item items.Item `json:"item"`
	// Rated of Members have rated it.
	Rated   int `json:"rated"`
	Members int `json:"members"`
	// TV it plays on, nil for the leader's phone. On one there may be a previous and a next
	// item for everybody to go to.
	TV       *SessionTV `json:"tv"`
	Previous bool       `json:"previous"`
	Next     bool       `json:"next"`
}

type SessionTV struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// CrewSession returns what the person's crew listens to now, nil without a crew or session.
func CrewSession(ctx context.Context, tx pgx.Tx, sub string) (*Session, error) {
	var s Session
	var id int64
	var tv *int64
	var tvName *string
	err := tx.QueryRow(ctx, `SELECT l.display_name, s.leader = $1, s.year, s.mode, s.item_id,
		  (SELECT count(*) FROM crew_members WHERE crew_id = s.crew_id), t.id, t.name,
		  t.id IS NOT NULL AND coalesce(array_position(s.queue, s.item_id) > 1, false),
		  t.id IS NOT NULL AND coalesce(array_position(s.queue, s.item_id) < cardinality(s.queue), false)
		FROM crew_members me JOIN crew_sessions s ON s.crew_id = me.crew_id
		JOIN crew_members l ON l.crew_id = s.crew_id AND l.sub = s.leader`+sessionTV+`
		WHERE me.sub = $1 AND s.moved > now() - `+sessionLife, sub).Scan(&s.Leader, &s.You, &s.Year, &s.Mode, &id, &s.Members, &tv, &tvName, &s.Previous, &s.Next)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if tv != nil {
		s.TV = &SessionTV{ID: *tv, Name: *tvName}
	}
	found, err := items.ByID(ctx, tx, sub, s.Mode, []int64{id})
	if err != nil || len(found) == 0 { // the item is gone
		return nil, err
	}
	s.Item = found[0]
	kind, _ := items.Kind(s.Mode)
	err = tx.QueryRow(ctx, `SELECT count(*) FROM ratings r JOIN crew_members m ON m.sub = r.sub
		WHERE m.crew_id = (SELECT crew_id FROM crew_members WHERE sub = $1) AND r.kind = $2 AND r.item_id = $3 AND r.triage IS NOT NULL`, sub, kind, id).Scan(&s.Rated)
	return &s, err
}

// theirs: the session that the person $1 leads, unless it is over.
const theirs = ` WHERE crew_id = ` + crewNow + ` AND leader = $1 AND moved > now() - ` + sessionLife

// leading fails with notLeading unless the person leads their crew's session.
func leading(ctx context.Context, tx pgx.Tx, sub string) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM crew_sessions`+theirs+`)`, sub).Scan(&ok)
	if err == nil && !ok {
		err = notLeading
	}
	return err
}

// Lead moves the session the person leads to an item. Only with take does it start one or
// take over somebody else's, on the TV that one plays on: the phone of a former leader must
// not bring theirs back. queue is what the leader goes through, nil: as it was.
func Lead(ctx context.Context, db store.DB, sub string, year int, mode string, id int64, queue []int64, take bool) error {
	if _, ok := items.Kind(mode); !ok {
		return items.Invalid("mode: want music, films or speakers")
	}
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		if _, err := myCrew(ctx, tx, sub); err != nil {
			return nil, err
		}
		known, err := items.Known(ctx, tx, year, mode, []int64{id})
		if err != nil {
			return nil, err
		}
		if !known[id] {
			return nil, ErrNotFound
		}
		args := []any{sub, year, mode, id, queue}
		if take {
			return []store.Stmt{{SQL: `INSERT INTO crew_sessions AS s (crew_id, leader, year, mode, item_id, queue)
				SELECT crew_id, sub, $2, $3, $4, coalesce($5::bigint[], '{}') FROM crew_members WHERE sub = $1
				ON CONFLICT (crew_id) DO UPDATE SET leader = excluded.leader, year = excluded.year, mode = excluded.mode,
				  item_id = excluded.item_id, queue = excluded.queue, moved = now(), version = s.version + 1,
				  tv_id = CASE WHEN s.moved > now() - ` + sessionLife + ` THEN s.tv_id END`, Args: args, Must: true}}, nil
		}
		if err := leading(ctx, tx, sub); err != nil {
			return nil, err
		}
		return []store.Stmt{{SQL: `UPDATE crew_sessions SET year = $2, mode = $3, item_id = $4, queue = coalesce($5::bigint[], queue),
			moved = now(), version = version + 1` + theirs, Args: args, Must: true}}, nil
	})
}

// SessionOnTV puts the session the person leads on a TV they may play on, nil: back on
// their phone.
func SessionOnTV(ctx context.Context, db store.DB, sub string, tv *int64) error {
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		if _, err := myCrew(ctx, tx, sub); err != nil {
			return nil, err
		}
		if tv != nil {
			if _, err := Screen(ctx, tx, sub, *tv); err != nil {
				return nil, err
			}
		}
		if err := leading(ctx, tx, sub); err != nil {
			return nil, err
		}
		return []store.Stmt{{SQL: `UPDATE crew_sessions SET tv_id = $2, moved = now(), version = version + 1` + theirs, Args: []any{sub, tv}, Must: true}}, nil
	})
}

// MoveSession takes a session that plays on a TV to the previous or the next item, for
// anybody in the crew. from is the item they see: of two at the same time only one moves
// it, and the other finds at its next try that it has gone on.
func MoveSession(ctx context.Context, db store.DB, sub, to string, from int64) (out *Session, err error) {
	step := map[string]int{"previous": -1, "next": 1}[to]
	if step == 0 {
		return nil, items.Invalid("to: want previous or next")
	}
	if err := db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		crew, err := myCrew(ctx, tx, sub)
		if err != nil {
			return nil, err
		}
		var version, year int
		var mode string
		var at int64
		var queue []int64
		var onTV bool
		err = tx.QueryRow(ctx, `SELECT s.version, s.year, s.mode, s.item_id, s.queue, t.id IS NOT NULL FROM crew_sessions s`+sessionTV+`
			WHERE s.crew_id = $1 AND s.moved > now() - `+sessionLife, crew.id).Scan(&version, &year, &mode, &at, &queue, &onTV)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, Conflict("it has ended")
		case err != nil:
			return nil, err
		case !onTV:
			return nil, Conflict("it does not play on a TV: only who leads can move it")
		case at != from:
			return nil, Conflict("it has gone on already")
		}
		known, err := items.Known(ctx, tx, year, mode, queue)
		if err != nil {
			return nil, err
		}
		if i := slices.Index(queue, at); i >= 0 {
			for i += step; i >= 0 && i < len(queue); i += step {
				if known[queue[i]] { // else gone since
					return []store.Stmt{{SQL: `UPDATE crew_sessions SET item_id = $3, moved = now(), version = version + 1
						WHERE crew_id = $1 AND version = $2`, Args: []any{crew.id, version, queue[i]}, Must: true}}, nil
				}
			}
		}
		return nil, Conflict("there is no " + to + " one")
	}); err != nil {
		return nil, err
	}
	err = db.Read(ctx, func(tx pgx.Tx) (err error) { out, err = CrewSession(ctx, tx, sub); return err })
	return out, err
}

// EndSession ends the session the person leads; fine when there is none.
func EndSession(ctx context.Context, db store.DB, sub string) error {
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		crew, err := myCrew(ctx, tx, sub)
		if err != nil {
			return nil, err
		}
		var version int
		var others bool
		err = tx.QueryRow(ctx, `SELECT version, leader <> $2 AND moved > now() - `+sessionLife+` FROM crew_sessions WHERE crew_id = $1`, crew.id, sub).Scan(&version, &others)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, nil
		case err != nil:
			return nil, err
		case others:
			return nil, notLeading
		}
		return []store.Stmt{{SQL: `DELETE FROM crew_sessions WHERE crew_id = $1 AND version = $2`, Args: []any{crew.id, version}, Must: true}}, nil
	})
}
