// Package mine holds what belongs to one signed-in person in the web app: their lists
// and their ratings, and the crew they share lists with (crew.go). Every function takes
// the person (sub, from the verified token) and reaches only that person's rows and the
// lists shared with their crew. Design: docver set sxsw-web, spec/design.md "Lists"
// and "Ratings", changes/first-version.md "Ratings and lists, ready for two people".
package mine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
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
// last stays so.
func Fill(ctx context.Context, tx pgx.Tx, sub string, id int64) error {
	rows, err := tx.Query(ctx, `SELECT id FROM lists l WHERE `+open+` AND ($2 = 0 OR id = $2) AND NOT filter @> '{"fixed": true}'`, sub, id)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, list := range ids {
		// Looked at without a lock first: there is seldom anything.
		if some, _, err := arrivals(ctx, tx, list, ""); err != nil {
			return err
		} else if len(some) == 0 {
			continue
		}
		// Then again with it, so that two phones don't both take them in. Of several lists
		// one that somebody is changing is left for the next time: waiting for a second
		// lock while holding one could be for good.
		lock := "FOR UPDATE"
		if id == 0 {
			lock += " SKIP LOCKED"
		}
		some, ok, err := arrivals(ctx, tx, list, lock)
		if err != nil {
			return err
		}
		if ok && len(some) > 0 {
			if err := appendItems(ctx, tx, list, some, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// arrivals: the ids that Fill takes into a list; ok is false when it is gone, or locked
// and to be skipped.
func arrivals(ctx context.Context, tx pgx.Tx, list int64, lock string) (ids []int64, ok bool, err error) {
	var year int
	var mode string
	var s stored
	err = tx.QueryRow(ctx, `SELECT year, mode, filter FROM lists WHERE id = $1 `+lock, list).Scan(&year, &mode, &s)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	have, _, err := itemsOf(ctx, tx, list)
	if err != nil {
		return nil, false, err
	}
	some, err := s.missing(ctx, tx, year, mode, have)
	for _, it := range some {
		ids = append(ids, it.ID)
	}
	return ids, true, err
}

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
func Create(ctx context.Context, tx pgx.Tx, sub string, year int, mode, name string, f items.Filter) (int64, error) {
	matches, err := items.Match(ctx, tx, sub, year, mode, f)
	if err != nil {
		return 0, err
	}
	if len(matches) == 0 {
		return 0, items.Invalid("nothing matches this filter")
	}
	if name = strings.TrimSpace(name); name == "" {
		name = items.Name(year, mode, f)
	}
	if err := checkName(name); err != nil {
		return 0, err
	}
	ids := make([]int64, len(matches))
	for i, it := range matches {
		ids[i] = it.ID
	}
	return insert(ctx, tx, sub, year, mode, name, stored{Filter: f}, ids)
}

func insert(ctx context.Context, tx pgx.Tx, sub string, year int, mode, name string, s stored, ids []int64) (int64, error) {
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO lists (sub, year, mode, name, filter) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		sub, year, mode, name, s).Scan(&id); err != nil {
		return 0, err
	}
	return id, appendItems(ctx, tx, id, ids, false)
}

func checkName(name string) error {
	if name == "" || len([]rune(name)) > 200 {
		return items.Invalid("name: 1 to 200 characters")
	}
	return nil
}

// appendItems puts items at the end of a list; arrived: they come in by themselves.
func appendItems(ctx context.Context, tx pgx.Tx, list int64, ids []int64, arrived bool) error {
	_, err := tx.Exec(ctx, `INSERT INTO list_items (list_id, item_id, rank, arrived)
		SELECT $1, x, n + (SELECT coalesce(max(rank), 0) FROM list_items WHERE list_id = $1), $3
		FROM unnest($2::bigint[]) WITH ORDINALITY t (x, n)`, list, ids, arrived)
	return err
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

// Update applies a change to a list the person can open.
func Update(ctx context.Context, tx pgx.Tx, sub string, id int64, c Change) error {
	if c.Name == nil && c.Remove == nil && c.Add == nil && c.Order == nil && c.Position == nil && c.Shared == nil {
		return items.Invalid("want name, order, remove, add, position or shared")
	}
	var year int
	var mode string
	var s stored
	var own bool
	// The crew before the list, as in Leave, or the two could wait for each other. Locked,
	// so that a list can't stay shared by someone who is just leaving.
	var crew *int64
	var noCrew error
	if c.Shared != nil && *c.Shared {
		id, err := lockMine(ctx, tx, sub)
		if noCrew = err; err != nil && !errors.As(err, new(Conflict)) {
			return err
		}
		crew = &id
	}
	// The lock makes changes from two devices or people follow each other.
	err := tx.QueryRow(ctx, `SELECT year, mode, filter, sub = $1 FROM lists l WHERE id = $2 AND `+open+` FOR UPDATE`, sub, id).
		Scan(&year, &mode, &s, &own)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	before, arrived, err := itemsOf(ctx, tx, id)
	if err != nil {
		return err
	}
	now := slices.Clone(before)

	if c.Shared != nil {
		if !own {
			return Forbidden("only its owner can share a list or stop sharing it")
		}
		if noCrew != nil {
			return noCrew
		}
		if _, err := tx.Exec(ctx, `UPDATE lists SET crew_id = $2 WHERE id = $1`, id, crew); err != nil {
			return err
		}
	}
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		if err := checkName(name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE lists SET name = $2 WHERE id = $1`, id, name); err != nil {
			return err
		}
	}
	if len(c.Remove) > 0 {
		gone := func(x int64) bool { return slices.Contains(c.Remove, x) }
		for _, x := range before {
			if gone(x) && !slices.Contains(s.Removed, x) {
				s.Removed = append(s.Removed, x)
			}
		}
		now = slices.DeleteFunc(now, gone)
		if err := movePositions(ctx, tx, id, before, now); err != nil {
			return err
		}
	}
	if len(c.Add) > 0 {
		known, err := items.Known(ctx, tx, year, mode, c.Add)
		if err != nil {
			return err
		}
		for _, x := range c.Add {
			if !known[x] {
				return items.Invalid("add: not an item of this list's mode and year")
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
			return Conflict("order: want every item of the list once; it may have changed on another device")
		}
		now = order
	}
	if !slices.Equal(before, now) {
		if _, err := tx.Exec(ctx, `DELETE FROM list_items WHERE list_id = $1 AND item_id <> ALL ($2::bigint[])`, id, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO list_items (list_id, item_id, rank)
			SELECT $1, x, n FROM unnest($2::bigint[]) WITH ORDINALITY t (x, n)
			ON CONFLICT (list_id, item_id) DO UPDATE SET rank = excluded.rank`, id, now); err != nil {
			return err
		}
	}
	if c.Name != nil || !slices.Equal(before, now) {
		if _, err := tx.Exec(ctx, `UPDATE lists SET filter = $2, updated = now() WHERE id = $1`, id, s); err != nil {
			return err
		}
	}
	if c.Position != nil {
		if !slices.Contains(now, *c.Position) {
			return Conflict("position: not an item of the list")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO list_positions (list_id, sub, item_id) VALUES ($1, $2, $3)
			ON CONFLICT (list_id, sub) DO UPDATE SET item_id = excluded.item_id, updated = now()`, id, sub, *c.Position); err != nil {
			return err
		}
	}
	return nil
}

// Delete removes one of the person's own lists with its items and places. Ratings belong
// to the items, not to a list, and stay.
func Delete(ctx context.Context, tx pgx.Tx, sub string, id int64) error {
	tag, err := tx.Exec(ctx, `DELETE FROM lists WHERE id = $1 AND sub = $2`, id, sub)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	var shared bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM lists l WHERE id = $2 AND `+open+`)`, sub, id).Scan(&shared); err != nil {
		return err
	}
	if shared {
		return Forbidden("only its owner can delete a list")
	}
	return ErrNotFound
}

// movePositions moves the places that were on a removed item to the next item that is
// still there, else the one before; with nothing left there is no place.
func movePositions(ctx context.Context, tx pgx.Tx, list int64, before, now []int64) error {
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
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return err
		}
	}
	return nil
}

// Rate sets the person's rating of an item, replacing the one before. share lets their
// crew read the note.
func Rate(ctx context.Context, tx pgx.Tx, sub, kind string, id int64, triage *string, stars *int, note *string, share bool) (*items.Rating, error) {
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
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id = $1)`, id).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	r := &items.Rating{Triage: triage, Stars: stars, Note: note, NoteShared: share}
	err = tx.QueryRow(ctx, `INSERT INTO ratings (sub, kind, item_id, triage, stars, note, note_shared) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (sub, kind, item_id) DO UPDATE SET triage = excluded.triage, stars = excluded.stars,
		  note = excluded.note, note_shared = excluded.note_shared, updated = now()
		RETURNING updated`, sub, kind, id, triage, stars, note, share).Scan(&r.Updated)
	return r, err
}

// Clear deletes the person's rating of an item; there may be none.
func Clear(ctx context.Context, tx pgx.Tx, sub, kind string, id int64) error {
	if _, ok := items.Table(kind); !ok {
		return items.Invalid("kind: want artist, film or speaker")
	}
	_, err := tx.Exec(ctx, `DELETE FROM ratings WHERE sub = $1 AND kind = $2 AND item_id = $3`, sub, kind, id)
	return err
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
