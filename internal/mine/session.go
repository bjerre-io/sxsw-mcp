package mine

import (
	"context"
	"errors"
	"slices"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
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

// Lead moves the session the person leads to an item. Only with take does it start one or
// take over somebody else's, on the TV that one plays on: the phone of a former leader must
// not bring theirs back. queue is what the leader goes through, nil: as it was.
func Lead(ctx context.Context, tx pgx.Tx, sub string, year int, mode string, id int64, queue []int64, take bool) error {
	if _, ok := items.Kind(mode); !ok {
		return items.Invalid("mode: want music, films or speakers")
	}
	crew, err := lockMine(ctx, tx, sub)
	if err != nil {
		return err
	}
	known, err := items.Known(ctx, tx, year, mode, []int64{id})
	if err != nil {
		return err
	}
	if !known[id] {
		return ErrNotFound
	}
	if take {
		_, err = tx.Exec(ctx, `INSERT INTO crew_sessions AS s (crew_id, leader, year, mode, item_id, queue) VALUES ($1, $2, $3, $4, $5, coalesce($6::bigint[], '{}'))
			ON CONFLICT (crew_id) DO UPDATE SET leader = $2, year = $3, mode = $4, item_id = $5, queue = excluded.queue, moved = now(),
			  tv_id = CASE WHEN s.moved > now() - `+sessionLife+` THEN s.tv_id END`, crew, sub, year, mode, id, queue)
		return err
	}
	t, err := tx.Exec(ctx, `UPDATE crew_sessions SET year = $3, mode = $4, item_id = $5, queue = coalesce($6::bigint[], queue), moved = now()
		WHERE crew_id = $1 AND leader = $2 AND moved > now() - `+sessionLife, crew, sub, year, mode, id, queue)
	if err == nil && t.RowsAffected() == 0 {
		err = notLeading
	}
	return err
}

// SessionOnTV puts the session the person leads on a TV they may play on, nil: back on
// their phone.
func SessionOnTV(ctx context.Context, tx pgx.Tx, sub string, tv *int64) error {
	crew, err := lockMine(ctx, tx, sub)
	if err != nil {
		return err
	}
	if tv != nil {
		if _, err := Screen(ctx, tx, sub, *tv); err != nil {
			return err
		}
	}
	t, err := tx.Exec(ctx, `UPDATE crew_sessions SET tv_id = $3, moved = now()
		WHERE crew_id = $1 AND leader = $2 AND moved > now() - `+sessionLife, crew, sub, tv)
	if err == nil && t.RowsAffected() == 0 {
		err = notLeading
	}
	return err
}

// MoveSession takes a session that plays on a TV to the previous or the next item, for
// anybody in the crew. from is the item they see: of two at the same time only one moves it.
func MoveSession(ctx context.Context, tx pgx.Tx, sub, to string, from int64) (*Session, error) {
	step := map[string]int{"previous": -1, "next": 1}[to]
	if step == 0 {
		return nil, items.Invalid("to: want previous or next")
	}
	crew, err := lockMine(ctx, tx, sub)
	if err != nil {
		return nil, err
	}
	var year int
	var mode string
	var at int64
	var queue []int64
	var onTV bool
	err = tx.QueryRow(ctx, `SELECT s.year, s.mode, s.item_id, s.queue, t.id IS NOT NULL FROM crew_sessions s`+sessionTV+`
		WHERE s.crew_id = $1 AND s.moved > now() - `+sessionLife, crew).Scan(&year, &mode, &at, &queue, &onTV)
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
			if !known[queue[i]] {
				continue // gone since
			}
			if _, err := tx.Exec(ctx, `UPDATE crew_sessions SET item_id = $2, moved = now() WHERE crew_id = $1`, crew, queue[i]); err != nil {
				return nil, err
			}
			return CrewSession(ctx, tx, sub)
		}
	}
	return nil, Conflict("there is no " + to + " one")
}

// EndSession ends the session the person leads; fine when there is none.
func EndSession(ctx context.Context, tx pgx.Tx, sub string) error {
	crew, err := lockMine(ctx, tx, sub)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM crew_sessions WHERE crew_id = $1 AND (leader = $2 OR moved <= now() - `+sessionLife+`)`, crew, sub); err != nil {
		return err
	}
	var others bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM crew_sessions WHERE crew_id = $1)`, crew).Scan(&others); err != nil {
		return err
	}
	if others {
		return notLeading
	}
	return nil
}
