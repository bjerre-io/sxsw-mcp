// Package mine holds what belongs to one signed-in person in the web app: their lists
// and their ratings, and the crew they share lists with (crew.go). Every function takes
// the person (sub, from the verified token) and reaches only that person's rows and the
// lists shared with their crew. Design: docver set sxsw-web, spec/design.md "Lists"
// and "Ratings", changes/first-version.md "Ratings and lists, ready for two people".
package mine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
)

// ErrNotFound: no such list or item, or the list is another person's. The two look the
// same to the caller on purpose.
var ErrNotFound = errors.New("not found")

// Conflict: the change was made on a version of the list that is no longer there.
type Conflict string

func (e Conflict) Error() string { return string(e) }

// List is a list without its items.
type List struct {
	ID     int64        `json:"id"`
	Year   int          `json:"year"`
	Mode   string       `json:"mode"`
	Name   string       `json:"name"`
	Filter items.Filter `json:"filter"`
	Fixed  bool         `json:"fixed"` // not made from a filter: nothing comes into it by itself
	Count  int          `json:"count"`
	Rated  int          `json:"rated"`
	// Arrived: how many are marked as new, having come in by themselves (items.Arrived).
	Arrived int     `json:"arrived"`
	Mine    bool    `json:"mine"`   // else another member's, shared with the crew
	Shared  bool    `json:"shared"` // the crew can open and edit it
	By      *string `json:"by"`     // what the crew calls the owner; null when not shared
	// Position is the item the person was last on, and Index its place (1 first);
	// null until they have opened one.
	Position *int64    `json:"position"`
	Index    *int      `json:"index"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
	Opened   time.Time `json:"opened"` // the later of updated and the last position
}

// Full is a list with its items in order, and what the next Fill would take in (New):
// items that match its filter by now, not those the person took out.
type Full struct {
	List
	Items []items.Item `json:"items"`
	New   []items.Item `json:"new"`
}

// stored is lists.filter: the filter, the items taken out by hand, and Fixed for a list
// that no filter made, which nothing comes into.
type stored struct {
	items.Filter
	Removed []int64 `json:"removed,omitempty"`
	Fixed   bool    `json:"fixed,omitempty"`
	// Showcase the list was made from, and What of it (ShowcaseList).
	Showcase int64  `json:"showcase,omitempty"`
	What     string `json:"what,omitempty"`
}

// UnmarshalJSON: the filter's own would otherwise be taken for the whole.
func (s *stored) UnmarshalJSON(b []byte) error {
	type rest struct {
		Removed  []int64 `json:"removed"`
		Fixed    bool    `json:"fixed"`
		Showcase int64   `json:"showcase"`
		What     string  `json:"what"`
	}
	var r rest
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	*s = stored{Removed: r.Removed, Fixed: r.Fixed, Showcase: r.Showcase, What: r.What}
	return json.Unmarshal(b, &s.Filter)
}

// open: the lists l that the person $1 can open, their own and their crew's. Changes
// other than deleting and sharing have the same rule.
const open = `(l.sub = $1 OR l.crew_id = (SELECT crew_id FROM crew_members WHERE sub = $1))`

const listSQL = `
	SELECT l.id, l.year, l.mode, l.name, l.filter, n.items, n.rated, n.arrived,
	       l.sub = $1, l.crew_id IS NOT NULL,
	       (SELECT display_name FROM crew_members m WHERE m.crew_id = l.crew_id AND m.sub = l.sub),
	       p.item_id, (SELECT rank FROM list_items WHERE list_id = l.id AND item_id = p.item_id),
	       l.created, l.updated, greatest(l.updated, p.updated) AS opened
	FROM lists l LEFT JOIN list_positions p ON p.list_id = l.id AND p.sub = $1,
	  LATERAL (SELECT count(*) AS items, count(r.triage) AS rated, count(*) FILTER (WHERE ` + items.Arrived + `) AS arrived
	    FROM list_items i LEFT JOIN ratings r ON r.item_id = i.item_id AND r.sub = $1
	      AND r.kind = CASE l.mode WHEN 'music' THEN 'artist' WHEN 'films' THEN 'film' ELSE 'speaker' END
	    WHERE i.list_id = l.id) n
	WHERE ` + open

func scan(row pgx.Row) (List, stored, error) {
	var l List
	var s stored
	if err := row.Scan(&l.ID, &l.Year, &l.Mode, &l.Name, &s, &l.Count, &l.Rated, &l.Arrived, &l.Mine, &l.Shared, &l.By, &l.Position, &l.Index,
		&l.Created, &l.Updated, &l.Opened); err != nil {
		return l, s, err
	}
	l.Filter, l.Fixed = s.Filter, s.Fixed
	return l, s, nil
}

// Lists returns the person's lists and those shared with them, the last used first.
func Lists(ctx context.Context, tx pgx.Tx, sub string) ([]List, error) {
	rows, err := tx.Query(ctx, listSQL+` ORDER BY opened DESC, l.id DESC`, sub)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []List{}
	for rows.Next() {
		l, _, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Get returns a list the person can open, with its items and their own ratings of them.
func Get(ctx context.Context, tx pgx.Tx, sub string, id int64) (*Full, error) {
	l, s, err := scan(tx.QueryRow(ctx, listSQL+` AND l.id = $2`, sub, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	f := &Full{List: l}
	if f.Items, err = items.InList(ctx, tx, sub, l.Mode, id); err != nil {
		return nil, err
	}
	have := make([]int64, len(f.Items))
	for i, it := range f.Items {
		have[i] = it.ID
	}
	f.New, err = s.missing(ctx, tx, l.Year, l.Mode, have)
	return f, err
}

// missing returns what matches the list's filter by now and is not in it, by listeners,
// then by name, whoever asks. have: the items it has.
func (s stored) missing(ctx context.Context, tx pgx.Tx, year int, mode string, have []int64) ([]items.Item, error) {
	if s.Fixed {
		return []items.Item{}, nil
	}
	matches, err := items.Match(ctx, tx, "", year, mode, s.Filter)
	return slices.DeleteFunc(matches, func(it items.Item) bool {
		return slices.Contains(have, it.ID) || slices.Contains(s.Removed, it.ID)
	}), err
}

// Fill takes into the lists the person can open what has come to match their filter,
// at the end; id is one of them, or 0 for all. It is no change of a list: what was used
// last stays so. Of two phones that find the same, one takes it in. A list that others are
// changing all the time is left for the next time: it can be read all the same.
func Fill(ctx context.Context, db store.DB, sub string, id int64) error {
	if id != 0 {
		err := db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
			ss, err := fills(ctx, tx, sub, id)
			return slices.Concat(ss...), err
		})
		if errors.Is(err, store.ErrBusy) {
			err = nil
		}
		return err
	}
	var each [][]store.Stmt
	if err := db.Read(ctx, func(tx pgx.Tx) (err error) { each, err = fills(ctx, tx, sub, 0); return err }); err != nil {
		return err
	}
	for _, ss := range each {
		if err := db.Batch(ctx, ss...); err != nil && !errors.Is(err, store.ErrLost) {
			return err
		}
	}
	return nil
}

// fills returns what Fill writes, for each list that something comes into.
func fills(ctx context.Context, tx pgx.Tx, sub string, id int64) ([][]store.Stmt, error) {
	rows, err := tx.Query(ctx, `SELECT id, version, year, mode, filter FROM lists l
		WHERE `+open+` AND ($2 = 0 OR id = $2) AND NOT filter @> '{"fixed": true}'`, sub, id)
	if err != nil {
		return nil, err
	}
	type list struct {
		ID      int64
		Version int
		Year    int
		Mode    string
		Filter  stored
	}
	lists, err := pgx.CollectRows(rows, pgx.RowToStructByPos[list])
	if err != nil {
		return nil, err
	}
	var out [][]store.Stmt
	for _, l := range lists {
		have, _, err := itemsOf(ctx, tx, l.ID)
		if err != nil {
			return nil, err
		}
		some, err := l.Filter.missing(ctx, tx, l.Year, l.Mode, have)
		if err != nil {
			return nil, err
		}
		if len(some) == 0 {
			continue
		}
		ids := make([]int64, len(some))
		for i, it := range some {
			ids[i] = it.ID
		}
		out = append(out, []store.Stmt{listAt(l.ID, l.Version), appendItems(l.ID, ids, true)})
	}
	return out, nil
}

// listAt starts every batch that changes a list: it is as it was read, and no longer.
func listAt(id int64, version int) store.Stmt {
	return store.Stmt{SQL: `UPDATE lists SET version = version + 1 WHERE id = $1 AND version = $2`, Args: []any{id, version}, Must: true}
}

func stmt(sql string, args ...any) store.Stmt { return store.Stmt{SQL: sql, Args: args} }

// itemsOf returns the ids of a list's items in order, and which of them came in by themselves.
func itemsOf(ctx context.Context, tx pgx.Tx, list int64) (ids, arrived []int64, err error) {
	rows, err := tx.Query(ctx, `SELECT item_id, arrived FROM list_items WHERE list_id = $1 ORDER BY rank`, list)
	if err != nil {
		return nil, nil, err
	}
	var id int64
	var itself bool
	_, err = pgx.ForEachRow(rows, []any{&id, &itself}, func() error {
		ids = append(ids, id)
		if itself {
			arrived = append(arrived, id)
		}
		return nil
	})
	return ids, arrived, err
}

// Create saves the items that match a filter (checked) as a new list, in their default
// order. Without a name the list is named after the filter.
func Create(ctx context.Context, db store.DB, sub string, year int, mode, name string, f items.Filter) (id int64, err error) {
	ref := rand.Text()
	if err := db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		matches, err := items.Match(ctx, tx, sub, year, mode, f)
		if err != nil {
			return nil, err
		}
		if len(matches) == 0 {
			return nil, items.Invalid("nothing matches this filter")
		}
		name := strings.TrimSpace(name)
		if name == "" {
			name = items.Name(year, mode, f)
		}
		if err := checkName(name); err != nil {
			return nil, err
		}
		ids := make([]int64, len(matches))
		for i, it := range matches {
			ids[i] = it.ID
		}
		return insert(ref, sub, year, mode, name, nil, stored{Filter: f}, ids), nil
	}); err != nil {
		return 0, err
	}
	err = db.Read(ctx, func(tx pgx.Tx) error { return tx.QueryRow(ctx, `SELECT id FROM lists WHERE ref = $1`, ref).Scan(&id) })
	return id, err
}

// insert makes a list with its items. madeFor: see makeFor.
func insert(ref, sub string, year int, mode, name string, madeFor *string, s stored, ids []int64) []store.Stmt {
	return []store.Stmt{
		stmt(`INSERT INTO lists (sub, year, mode, name, filter, made_for, ref) VALUES ($1, $2, $3, $4, $5, $6, $7)`, sub, year, mode, name, s, madeFor, ref),
		stmt(`INSERT INTO list_items (list_id, item_id, rank)
			SELECT l.id, x, n FROM lists l, unnest($2::bigint[]) WITH ORDINALITY t (x, n) WHERE l.ref = $1`, ref, ids),
	}
}

// makeFor makes the one list the person has for something, or gives the one there is
// exactly these items: those it has keep their order, the others follow, and everyone
// starts again at the first. f reads what it is to be. Two taps make one list: whoever
// comes second finds it.
func makeFor(ctx context.Context, db store.DB, sub, what string, f func(pgx.Tx) (year int, mode, name string, s stored, ids []int64, err error)) (id int64, err error) {
	if err := db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		var version int
		there := tx.QueryRow(ctx, `SELECT id, version FROM lists WHERE sub = $1 AND made_for = $2`, sub, what).Scan(&id, &version)
		if there != nil && !errors.Is(there, pgx.ErrNoRows) {
			return nil, there
		}
		year, mode, name, s, ids, err := f(tx)
		if err != nil {
			return nil, err
		}
		if there != nil {
			return insert(rand.Text(), sub, year, mode, name, &what, s, ids), nil
		}
		had, _, err := itemsOf(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		now := slices.DeleteFunc(had, func(x int64) bool { return !slices.Contains(ids, x) })
		for _, x := range ids {
			if !slices.Contains(now, x) {
				now = append(now, x)
			}
		}
		return []store.Stmt{
			listAt(id, version),
			stmt(`DELETE FROM list_items WHERE list_id = $1`, id),
			stmt(`DELETE FROM list_positions WHERE list_id = $1`, id),
			stmt(`UPDATE lists SET filter = filter - 'removed', updated = now() WHERE id = $1`, id),
			appendItems(id, now, false),
		}, nil
	}); err != nil {
		return 0, err
	}
	err = db.Read(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM lists WHERE sub = $1 AND made_for = $2`, sub, what).Scan(&id)
	})
	return id, err
}

func checkName(name string) error {
	if name == "" || len([]rune(name)) > 200 {
		return items.Invalid("name: 1 to 200 characters")
	}
	return nil
}

// appendItems puts items at the end of a list; arrived: they come in by themselves.
func appendItems(list int64, ids []int64, arrived bool) store.Stmt {
	return stmt(`INSERT INTO list_items (list_id, item_id, rank, arrived)
		SELECT $1, x, n + (SELECT coalesce(max(rank), 0) FROM list_items WHERE list_id = $1), $3
		FROM unnest($2::bigint[]) WITH ORDINALITY t (x, n)`, list, ids, arrived)
}

// Change to a list. What is there is applied in this order: Remove, Add (at the end),
// Order, Position.
type Change struct {
	Name   *string `json:"name"`
	Remove []int64 `json:"remove"`
	Add    []int64 `json:"add"`
	// Order is the whole new order: every item of the list, once. Those that came in by
	// themselves may be missing, as the person may not have seen them yet; they stay at the end.
	Order    []int64 `json:"order"`
	Position *int64  `json:"position"`
	Shared   *bool   `json:"shared"` // with the owner's crew; the owner only
}

// Update applies a change to a list the person can open. Changes from two devices or
// people follow each other: the second is applied to what the first has made of it.
func Update(ctx context.Context, db store.DB, sub string, id int64, c Change) error {
	if c.Name == nil && c.Remove == nil && c.Add == nil && c.Order == nil && c.Position == nil && c.Shared == nil {
		return items.Invalid("want name, order, remove, add, position or shared")
	}
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) { return update(ctx, tx, sub, id, c) })
}

func update(ctx context.Context, tx pgx.Tx, sub string, id int64, c Change) ([]store.Stmt, error) {
	// The crew's version too, so that a list can't stay shared by someone who is just
	// leaving. The crew before the list, as in Leave, or the two could wait for each other.
	var crew membership
	var noCrew error
	if c.Shared != nil && *c.Shared {
		if crew, noCrew = myCrew(ctx, tx, sub); noCrew != nil && !errors.As(noCrew, new(Conflict)) {
			return nil, noCrew
		}
	}
	var version, year int
	var mode string
	var s stored
	var own bool
	err := tx.QueryRow(ctx, `SELECT version, year, mode, filter, sub = $1 FROM lists l WHERE id = $2 AND `+open, sub, id).
		Scan(&version, &year, &mode, &s, &own)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	before, arrived, err := itemsOf(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	now := slices.Clone(before)
	var checks, ss []store.Stmt

	if c.Shared != nil {
		if !own {
			return nil, Forbidden("only its owner can share a list or stop sharing it")
		}
		if noCrew != nil {
			return nil, noCrew
		}
		var with *int64
		if *c.Shared {
			with = &crew.id
			checks = append(checks, crew.at())
		}
		ss = append(ss, stmt(`UPDATE lists SET crew_id = $2 WHERE id = $1`, id, with))
	}
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		if err := checkName(name); err != nil {
			return nil, err
		}
		ss = append(ss, stmt(`UPDATE lists SET name = $2 WHERE id = $1`, id, name))
	}
	if len(c.Remove) > 0 {
		gone := func(x int64) bool { return slices.Contains(c.Remove, x) }
		for _, x := range before {
			if gone(x) && !slices.Contains(s.Removed, x) {
				s.Removed = append(s.Removed, x)
			}
		}
		now = slices.DeleteFunc(now, gone)
		ss = append(ss, movePositions(id, before, now)...)
	}
	if len(c.Add) > 0 {
		known, err := items.Known(ctx, tx, year, mode, c.Add)
		if err != nil {
			return nil, err
		}
		for _, x := range c.Add {
			if !known[x] {
				return nil, items.Invalid("add: not an item of this list's mode and year")
			}
			if !slices.Contains(now, x) {
				now = append(now, x)
			}
		}
		s.Removed = slices.DeleteFunc(s.Removed, func(x int64) bool { return slices.Contains(c.Add, x) })
	}
	if c.Order != nil {
		order := slices.Clone(c.Order)
		for _, x := range now {
			if slices.Contains(arrived, x) && !slices.Contains(order, x) {
				order = append(order, x)
			}
		}
		a, b := slices.Clone(order), slices.Clone(now)
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			return nil, Conflict("order: want every item of the list once; it may have changed on another device")
		}
		now = order
	}
	if !slices.Equal(before, now) {
		ss = append(ss, stmt(`DELETE FROM list_items WHERE list_id = $1 AND item_id <> ALL ($2::bigint[])`, id, now),
			stmt(`INSERT INTO list_items (list_id, item_id, rank)
				SELECT $1, x, n FROM unnest($2::bigint[]) WITH ORDINALITY t (x, n)
				ON CONFLICT (list_id, item_id) DO UPDATE SET rank = excluded.rank`, id, now))
	}
	if c.Name != nil || !slices.Equal(before, now) {
		ss = append(ss, stmt(`UPDATE lists SET filter = $2, updated = now() WHERE id = $1`, id, s))
	}
	if len(ss) > 0 {
		ss = slices.Concat(checks, []store.Stmt{listAt(id, version)}, ss)
	}
	if c.Position != nil {
		if !slices.Contains(now, *c.Position) {
			return nil, Conflict("position: not an item of the list")
		}
		// A place alone doesn't change the list, only looks that the item is in it.
		ss = append(ss, store.Stmt{SQL: `INSERT INTO list_positions (list_id, sub, item_id)
			SELECT list_id, $2, item_id FROM list_items WHERE list_id = $1 AND item_id = $3
			ON CONFLICT (list_id, sub) DO UPDATE SET item_id = excluded.item_id, updated = now()`, Args: []any{id, sub, *c.Position}, Must: true})
	}
	return ss, nil
}

// Delete removes one of the person's own lists with its items and places. Ratings belong
// to the items, not to a list, and stay.
func Delete(ctx context.Context, db store.DB, sub string, id int64) error {
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		var own bool
		err := tx.QueryRow(ctx, `SELECT sub = $1 FROM lists l WHERE id = $2 AND `+open, sub, id).Scan(&own)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, ErrNotFound
		case err != nil:
			return nil, err
		case !own:
			return nil, Forbidden("only its owner can delete a list")
		}
		return []store.Stmt{stmt(`DELETE FROM lists WHERE id = $1 AND sub = $2`, id, sub)}, nil
	})
}

// movePositions moves the places that were on a removed item to the next item that is
// still there, else the one before; with nothing left there is no place.
func movePositions(list int64, before, now []int64) (ss []store.Stmt) {
	for i, x := range before {
		if slices.Contains(now, x) {
			continue
		}
		var to *int64
		for _, y := range before[i:] {
			if slices.Contains(now, y) {
				to = &y
				break
			}
		}
		if to == nil && len(now) > 0 {
			to = &now[len(now)-1]
		}
		sql, args := `DELETE FROM list_positions WHERE list_id = $1 AND item_id = $2`, []any{list, x}
		if to != nil {
			sql, args = `UPDATE list_positions SET item_id = $3 WHERE list_id = $1 AND item_id = $2`, append(args, *to)
		}
		ss = append(ss, stmt(sql, args...))
	}
	return ss
}

// Rate sets the person's rating of an item, replacing the one before. share lets their
// crew read the note.
func Rate(ctx context.Context, db store.DB, sub, kind string, id int64, triage *string, stars *int, note *string, share bool) (*items.Rating, error) {
	table, ok := items.Table(kind)
	if !ok {
		return nil, items.Invalid("kind: want artist, film or speaker")
	}
	if triage != nil && !slices.Contains([]string{"must", "maybe", "skip"}, *triage) {
		return nil, items.Invalid("triage: want must, maybe or skip, or null with stars or a note")
	}
	if stars != nil && (*stars < 1 || *stars > 5) {
		return nil, items.Invalid("stars: want 1 to 5, or null")
	}
	note, err := checkNote(note)
	if err != nil {
		return nil, err
	}
	share = share && note != nil
	if triage == nil && stars == nil && note == nil {
		return nil, items.Invalid("triage: want must, maybe or skip, or null with stars or a note")
	}
	r := &items.Rating{Triage: triage, Stars: stars, Note: note, NoteShared: share, Updated: time.Now().Truncate(time.Microsecond)}
	err = db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id = $1)`, id).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, ErrNotFound
		}
		return []store.Stmt{stmt(`INSERT INTO ratings (sub, kind, item_id, triage, stars, note, note_shared, updated) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (sub, kind, item_id) DO UPDATE SET triage = excluded.triage, stars = excluded.stars,
			  note = excluded.note, note_shared = excluded.note_shared, updated = excluded.updated`, sub, kind, id, triage, stars, note, share, r.Updated)}, nil
	})
	return r, err
}

// Clear deletes the person's rating of an item; there may be none.
func Clear(ctx context.Context, db store.DB, sub, kind string, id int64) error {
	if _, ok := items.Table(kind); !ok {
		return items.Invalid("kind: want artist, film or speaker")
	}
	return db.Batch(ctx, stmt(`DELETE FROM ratings WHERE sub = $1 AND kind = $2 AND item_id = $3`, sub, kind, id))
}

// Rated is one rating with the item it is of.
type Rated struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Year int    `json:"year"`
	items.Rating
}

// Ratings returns the person's ratings, musts first, those without a triage last, then by stars and name; year 0,
// kind "" and triage "" mean all.
func Ratings(ctx context.Context, tx pgx.Tx, sub string, year int, kind, triage string) ([]Rated, error) {
	if _, ok := items.Table(kind); kind != "" && !ok {
		return nil, items.Invalid("kind: want artist, film or speaker")
	}
	rows, err := tx.Query(ctx, `
		SELECT r.kind, r.item_id, i.name, i.year, r.triage, r.stars, r.note, r.note_shared, r.updated
		FROM ratings r JOIN (
		  SELECT 'artist' AS kind, id, name, year FROM artists
		  UNION ALL SELECT 'film', id, title, year FROM films
		  UNION ALL SELECT 'speaker', id, name, year FROM speakers) i ON i.kind = r.kind AND i.id = r.item_id
		WHERE r.sub = $1 AND ($2 = 0 OR i.year = $2) AND ($3 = '' OR r.kind = $3) AND ($4 = '' OR r.triage = $4)
		ORDER BY array_position(array['must','maybe','skip'], r.triage), r.stars DESC NULLS LAST, lower(i.name), i.id`,
		sub, year, kind, triage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rated{}
	for rows.Next() {
		var x Rated
		if err := rows.Scan(&x.Kind, &x.ID, &x.Name, &x.Year, &x.Triage, &x.Stars, &x.Note, &x.NoteShared, &x.Updated); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
