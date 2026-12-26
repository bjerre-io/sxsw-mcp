package mine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/jackc/pgx/v5"
)

// Rating together: what a crew's members think of an item, side by side. A person sees
// the others' ratings of an item, and all that follows from them (the group, the
// average, the crew's decision), only once they have rated it themselves; until then
// just who has rated it. Every answer goes through look, which holds that rule.

// Groups of the together view, in its order.
const (
	Agreed  = "agreed"  // everyone gave the same triage, or the crew has settled it
	Close   = "close"   // everyone rated, one step apart
	Split   = "split"   // everyone rated, with both a must and a skip
	Waiting = "waiting" // somebody has not rated it
)

var groups = []string{Agreed, Close, Split, Waiting}

// value of a triage in the average.
var value = map[string]int{"must": 2, "maybe": 1, "skip": 0}

// Opinion is one member's rating as the asking person may see it: triage, stars and
// note are null until both have rated, the note also unless it is shared.
type Opinion struct {
	Name   string  `json:"name"`
	You    bool    `json:"you"`
	Rated  bool    `json:"rated"`
	Triage *string `json:"triage"`
	Stars  *int    `json:"stars"`
	Note   *string `json:"note"`
}

type Decision struct {
	Triage  string    `json:"triage"`
	Note    *string   `json:"note"`
	By      *string   `json:"by"` // null when they have left the crew
	Updated time.Time `json:"updated"`
	// Changed: somebody's triage is not what it was when this was settled.
	Changed bool `json:"changed"`
}

// Look is an item as the crew sees it, for one of its members.
type Look struct {
	Group string `json:"group"`
	// ForYou: the asking person has not rated it.
	ForYou bool `json:"for_you"`
	// Result is what the crew goes by: the decision, else the triage all agree on.
	Result *string `json:"result"`
	// Average of the triages (must 2, maybe 1, skip 0) and of the stars, each when at
	// least two gave them.
	Average  *float64  `json:"average"`
	Stars    *float64  `json:"stars"`
	Ratings  []Opinion `json:"ratings"` // of every member, in the order they joined
	Decision *Decision `json:"decision"`
}

type person struct{ sub, name string }

type opinion struct {
	triage string
	stars  *int
	note   *string
	shared bool
}

type decided struct {
	Decision
	basedOn map[string]string
}

func look(crew []person, me string, by map[string]opinion, d *decided) Look {
	_, mine := by[me]
	l := Look{Group: Waiting, ForYou: !mine}
	var points, stars []int
	seen := map[string]bool{}
	for _, p := range crew {
		o, rated := by[p.sub]
		x := Opinion{Name: p.name, You: p.sub == me, Rated: rated}
		if rated && mine {
			x.Triage, x.Stars = &o.triage, o.stars
			if x.You || o.shared {
				x.Note = o.note
			}
			points = append(points, value[o.triage])
			seen[o.triage] = true
			if o.stars != nil {
				stars = append(stars, *o.stars)
			}
		}
		l.Ratings = append(l.Ratings, x)
	}
	if !mine {
		return l // nothing more, not even that it is settled
	}
	l.Average, l.Stars = mean(points), mean(stars)
	if len(crew) > 1 && len(points) == len(crew) {
		switch {
		case len(seen) == 1:
			l.Group = Agreed
			l.Result = l.Ratings[0].Triage
		case seen["must"] && seen["skip"]:
			l.Group = Split
		default:
			l.Group = Close
		}
	}
	if d != nil {
		x := d.Decision
		for _, p := range crew {
			if by[p.sub].triage != d.basedOn[p.sub] {
				x.Changed = true
			}
		}
		l.Group, l.Result, l.Decision = Agreed, &x.Triage, &x
	}
	return l
}

// mean of at least two.
func mean(xs []int) *float64 {
	if len(xs) < 2 {
		return nil
	}
	sum := 0
	for _, x := range xs {
		sum += x
	}
	m := float64(sum) / float64(len(xs))
	return &m
}

// known is all there is on a crew's items of one kind.
type known struct {
	crew      []person
	ratings   map[int64]map[string]opinion
	decisions map[int64]*decided
}

// gather reads a crew's ratings and decisions of one item, or with id 0 of a year. Stars
// or a note without a triage are no rating yet.
func gather(ctx context.Context, tx pgx.Tx, crew int64, kind string, id int64, year int) (*known, error) {
	table, ok := items.Table(kind)
	if !ok {
		return nil, items.Invalid("kind: want artist, film or speaker")
	}
	k := &known{ratings: map[int64]map[string]opinion{}, decisions: map[int64]*decided{}}
	rows, err := tx.Query(ctx, `SELECT sub, display_name FROM crew_members WHERE crew_id = $1 ORDER BY joined, sub`, crew)
	if err != nil {
		return nil, err
	}
	var p person
	if _, err := pgx.ForEachRow(rows, []any{&p.sub, &p.name}, func() error { k.crew = append(k.crew, p); return nil }); err != nil {
		return nil, err
	}
	these := ` AND item_id IN (SELECT id FROM ` + table + ` WHERE CASE WHEN $3::bigint = 0 THEN year = $4 ELSE id = $3 END)`
	rows, err = tx.Query(ctx, `SELECT item_id, sub, triage, stars, note, note_shared FROM ratings
		WHERE sub IN (SELECT sub FROM crew_members WHERE crew_id = $1) AND kind = $2 AND triage IS NOT NULL`+these, crew, kind, id, year)
	if err != nil {
		return nil, err
	}
	var item int64
	var sub string
	var o opinion
	if _, err := pgx.ForEachRow(rows, []any{&item, &sub, &o.triage, &o.stars, &o.note, &o.shared}, func() error {
		if k.ratings[item] == nil {
			k.ratings[item] = map[string]opinion{}
		}
		k.ratings[item][sub] = o
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT item_id, triage, note, updated, based_on,
		  (SELECT display_name FROM crew_members m WHERE m.crew_id = d.crew_id AND m.sub = d.decided_by)
		FROM crew_decisions d WHERE crew_id = $1 AND kind = $2`+these, crew, kind, id, year)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d decided
		var based []byte
		if err := rows.Scan(&item, &d.Triage, &d.Note, &d.Updated, &based, &d.By); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(based, &d.basedOn); err != nil {
			return nil, err
		}
		k.decisions[item] = &d
	}
	return k, rows.Err()
}

// CrewLook returns how the person's crew sees one item; nil without a crew.
func CrewLook(ctx context.Context, tx pgx.Tx, sub, kind string, id int64) (*Look, error) {
	crew, err := crewOf(ctx, tx, sub)
	if err != nil || crew == 0 {
		return nil, err
	}
	k, err := gather(ctx, tx, crew, kind, id, 0)
	if err != nil {
		return nil, err
	}
	l := look(k.crew, sub, k.ratings[id], k.decisions[id])
	return &l, nil
}

// Shared is an item of the together view.
type Shared struct {
	items.Item
	Look
}

// Together returns every item of a mode's year that somebody in the person's crew rated:
// by group, in a group by average, then stars, then name. What waits for the person comes
// by name only, before the rest that waits: any other order would tell what they may not
// know yet.
func Together(ctx context.Context, tx pgx.Tx, sub string, year int, mode string) ([]Shared, error) {
	kind, ok := items.Kind(mode)
	if !ok {
		return nil, items.Invalid("mode: want music, films or speakers")
	}
	crew, err := crewOf(ctx, tx, sub)
	if err != nil {
		return nil, err
	}
	if crew == 0 {
		return nil, noCrew
	}
	k, err := gather(ctx, tx, crew, kind, 0, year)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(k.ratings))
	for id := range k.ratings {
		ids = append(ids, id)
	}
	rated, err := items.ByID(ctx, tx, sub, mode, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Shared, len(rated)) // by name
	for i, it := range rated {
		out[i] = Shared{it, look(k.crew, sub, k.ratings[it.ID], k.decisions[it.ID])}
	}
	high := func(x *float64) float64 {
		if x == nil {
			return -1
		}
		return *x
	}
	slices.SortStableFunc(out, func(a, b Shared) int {
		c := cmp.Compare(slices.Index(groups, a.Group), slices.Index(groups, b.Group))
		if c == 0 && a.ForYou != b.ForYou {
			if c = 1; a.ForYou {
				c = -1
			}
		}
		return cmp.Or(c, cmp.Compare(high(b.Average), high(a.Average)), cmp.Compare(high(b.Look.Stars), high(a.Look.Stars)))
	})
	return out, nil
}

// WaitingList makes a list of the items others in the crew rated and the person has
// not, or brings the one they have for this year and mode up to date: what no longer
// waits goes, what is new comes at the end, and it starts at the first. Nothing new is
// offered for it in between.
func WaitingList(ctx context.Context, tx pgx.Tx, sub string, year int, mode string) (int64, error) {
	if _, err := lockMine(ctx, tx, sub); err != nil { // two taps make one list
		return 0, err
	}
	all, err := Together(ctx, tx, sub, year, mode)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for _, x := range all {
		if x.ForYou {
			ids = append(ids, x.ID)
		}
	}
	if len(ids) == 0 {
		return 0, items.Invalid("nothing is waiting for you")
	}
	var id int64
	err = tx.QueryRow(ctx, `SELECT id FROM lists WHERE sub = $1 AND year = $2 AND mode = $3 AND filter @> '{"fixed": true}' AND NOT filter ? 'showcase'
		ORDER BY id DESC LIMIT 1 FOR UPDATE`, sub, year, mode).Scan(&id)
	if err == nil {
		return id, refill(ctx, tx, id, ids)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	return insert(ctx, tx, sub, year, mode, "Waiting for me: "+items.Name(year, mode, items.Filter{}), stored{Fixed: true}, ids)
}

// refill gives a list exactly these items: those it has keep their order, the others
// follow. Everyone starts again at the first.
func refill(ctx context.Context, tx pgx.Tx, id int64, ids []int64) error {
	rows, err := tx.Query(ctx, `SELECT item_id FROM list_items WHERE list_id = $1 ORDER BY rank`, id)
	if err != nil {
		return err
	}
	had, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	now := slices.DeleteFunc(had, func(x int64) bool { return !slices.Contains(ids, x) })
	for _, x := range ids {
		if !slices.Contains(now, x) {
			now = append(now, x)
		}
	}
	for _, sql := range []string{`DELETE FROM list_items WHERE list_id = $1`, `DELETE FROM list_positions WHERE list_id = $1`,
		`UPDATE lists SET filter = filter - 'removed', updated = now() WHERE id = $1`} {
		if _, err := tx.Exec(ctx, sql, id); err != nil {
			return err
		}
	}
	return appendItems(ctx, tx, id, now, false)
}

// Settle sets the crew's decision on an item everyone in it has rated, and not alike;
// one that is there can be changed by whoever has rated it, also when somebody else has not
// (they joined later, or cleared theirs). Nobody's own rating is touched.
func Settle(ctx context.Context, tx pgx.Tx, sub, kind string, id int64, triage string, note *string) error {
	if _, ok := value[triage]; !ok {
		return items.Invalid("triage: want must, maybe or skip")
	}
	note, err := checkNote(note)
	if err != nil {
		return err
	}
	crew, err := lockMine(ctx, tx, sub)
	if err != nil {
		return err
	}
	k, err := gather(ctx, tx, crew, kind, id, 0)
	if err != nil {
		return err
	}
	based := map[string]string{}
	for s, o := range k.ratings[id] {
		based[s] = o.triage
	}
	switch l := look(k.crew, sub, k.ratings[id], k.decisions[id]); {
	case l.ForYou:
		return Conflict("rate it yourself first")
	case l.Decision == nil && (len(k.crew) < 2 || len(based) < len(k.crew)):
		return Conflict("everyone in the crew has to rate it first")
	case l.Group == Agreed && l.Decision == nil:
		return Conflict("you agree already")
	}
	_, err = tx.Exec(ctx, `INSERT INTO crew_decisions (crew_id, kind, item_id, triage, note, decided_by, based_on)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (crew_id, kind, item_id) DO UPDATE SET triage = excluded.triage, note = excluded.note,
		  decided_by = excluded.decided_by, based_on = excluded.based_on, updated = now()`,
		crew, kind, id, triage, note, sub, based)
	return err
}

// Unsettle takes the crew's decision on an item back; there may be none.
func Unsettle(ctx context.Context, tx pgx.Tx, sub, kind string, id int64) error {
	if _, ok := items.Table(kind); !ok {
		return items.Invalid("kind: want artist, film or speaker")
	}
	crew, err := lockMine(ctx, tx, sub)
	if err != nil {
		return err
	}
	var rated bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ratings WHERE sub = $1 AND kind = $2 AND item_id = $3 AND triage IS NOT NULL)`, sub, kind, id).Scan(&rated); err != nil {
		return err
	}
	if !rated {
		return Conflict("rate it yourself first")
	}
	_, err = tx.Exec(ctx, `DELETE FROM crew_decisions WHERE crew_id = $1 AND kind = $2 AND item_id = $3`, crew, kind, id)
	return err
}

// checkNote trims a note; an empty one is none.
func checkNote(note *string) (*string, error) {
	if note == nil {
		return nil, nil
	}
	n := strings.TrimSpace(*note)
	if n == "" {
		return nil, nil
	}
	if len([]rune(n)) > 4000 {
		return nil, items.Invalid("note: at most 4000 characters")
	}
	return &n, nil
}
