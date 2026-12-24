package mine

import (
	"context"
	"errors"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/jackc/pgx/v5"
)

// Listening together (docver sxsw-web, changes/listen-together.md): one member leads and
// the others' phones show the same item. Says how many have rated it, never what.

// A session that has not moved for this long is over.
const sessionLife = `interval '2 hours'`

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
}

// CrewSession returns what the person's crew listens to now, nil without a crew or session.
func CrewSession(ctx context.Context, tx pgx.Tx, sub string) (*Session, error) {
	var s Session
	var id int64
	err := tx.QueryRow(ctx, `SELECT l.display_name, s.leader = $1, s.year, s.mode, s.item_id,
		  (SELECT count(*) FROM crew_members WHERE crew_id = s.crew_id)
		FROM crew_members me JOIN crew_sessions s ON s.crew_id = me.crew_id
		JOIN crew_members l ON l.crew_id = s.crew_id AND l.sub = s.leader
		WHERE me.sub = $1 AND s.moved > now() - `+sessionLife, sub).Scan(&s.Leader, &s.You, &s.Year, &s.Mode, &id, &s.Members)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	found, err := items.ByID(ctx, tx, sub, s.Mode, []int64{id})
	if err != nil || len(found) == 0 { // the item is gone
		return nil, err
	}
	s.Item = found[0]
	kind, _ := items.Kind(s.Mode)
	err = tx.QueryRow(ctx, `SELECT count(*) FROM ratings r JOIN crew_members m ON m.sub = r.sub
		WHERE m.crew_id = (SELECT crew_id FROM crew_members WHERE sub = $1) AND r.kind = $2 AND r.item_id = $3`, sub, kind, id).Scan(&s.Rated)
	return &s, err
}

// Lead moves the session the person leads to an item. Only with take does it start one or
// take over somebody else's: the phone of a former leader must not bring theirs back.
func Lead(ctx context.Context, tx pgx.Tx, sub string, year int, mode string, id int64, take bool) error {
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
		_, err = tx.Exec(ctx, `INSERT INTO crew_sessions (crew_id, leader, year, mode, item_id) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (crew_id) DO UPDATE SET leader = $2, year = $3, mode = $4, item_id = $5, moved = now()`, crew, sub, year, mode, id)
		return err
	}
	t, err := tx.Exec(ctx, `UPDATE crew_sessions SET year = $3, mode = $4, item_id = $5, moved = now()
		WHERE crew_id = $1 AND leader = $2 AND moved > now() - `+sessionLife, crew, sub, year, mode, id)
	if err == nil && t.RowsAffected() == 0 {
		err = notLeading
	}
	return err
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
