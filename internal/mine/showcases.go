package mine

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/jackc/pgx/v5"
)

// Showcases (docver sxsw-web, changes/showcases.md): bills ranked by what was rated.
// The crew's ranking is made of what the person may know (look): an act they have not
// rated is left out whatever the others gave it, or a bill's place would tell.

// Bill is a party with a lineup.
type Bill struct {
	ID       int64   `json:"id"`
	Name     string  `json:"name"`
	Official bool    `json:"official"`
	Host     *string `json:"host"`
	Date     *string `json:"date"`
	Start    *string `json:"start_time"`
	End      *string `json:"end_time"`
	Venue    *string `json:"venue"`
	Address  *string `json:"address"`
	URL      *string `json:"url"`
	Acts     []Act   `json:"acts"`
}

// Act on a bill, in the order they play. Item is null for one that is not in SXSW's
// lineup, which can't be rated.
type Act struct {
	Name string      `json:"name"`
	Time *string     `json:"set_time"`
	Item *items.Item `json:"item"`
}

// Standing is what a bill is ranked by.
type Standing struct {
	// Score: the mean of its best three acts (must 2, maybe 1, skip 0); null with
	// fewer than two that count, which is too few to rank it.
	Score *float64 `json:"score"`
	Musts int      `json:"musts"`
	// Counted of Acts, the acts of the bill that can be rated.
	Counted int `json:"counted"`
	Acts    int `json:"acts"`
	// LeftOut of the crew's ranking because the person has not rated them.
	LeftOut int `json:"left_out"`
}

type Showcase struct {
	Bill
	Standing Standing `json:"standing"`
}

// bills reads the bills of a year with at least two acts, or with id the one.
func bills(ctx context.Context, tx pgx.Tx, sub string, year int, id int64) ([]Bill, error) {
	rows, err := tx.Query(ctx, `SELECT p.id, p.name, p.official, p.host, p.event_date::text,
		  to_char(p.start_time, 'HH24:MI'), to_char(p.end_time, 'HH24:MI'), p.venue, p.address, p.url,
		  l.artist_name, to_char(l.set_time, 'HH24:MI'), l.artist_id
		FROM parties p JOIN lineup l ON l.party_id = p.id
		WHERE p.status <> 'cancelled' AND CASE WHEN $2::bigint = 0
		  THEN p.year = $1 AND (SELECT count(*) FROM lineup WHERE party_id = p.id) > 1 ELSE p.id = $2 END
		ORDER BY p.event_date NULLS LAST, lower(p.name), p.id, l.set_order, l.id`, year, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Bill
	var of []*int64 // the acts' ids, over all bills
	var ids []int64
	for rows.Next() {
		var b Bill
		var a Act
		var act *int64
		if err := rows.Scan(&b.ID, &b.Name, &b.Official, &b.Host, &b.Date, &b.Start, &b.End, &b.Venue, &b.Address, &b.URL,
			&a.Name, &a.Time, &act); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != b.ID {
			out = append(out, b)
		}
		out[len(out)-1].Acts = append(out[len(out)-1].Acts, a)
		if of = append(of, act); act != nil {
			ids = append(ids, *act)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	found, err := items.ByID(ctx, tx, sub, "music", ids)
	if err != nil {
		return nil, err
	}
	byID := map[int64]*items.Item{}
	for i := range found {
		byID[found[i].ID] = &found[i]
	}
	n := 0
	for _, b := range out {
		for i := range b.Acts {
			if of[n] != nil {
				b.Acts[i].Item = byID[*of[n]]
			}
			n++
		}
	}
	return out, nil
}

// standing of a bill; points gives an act's, or false when it doesn't count.
func standing(b Bill, points func(*items.Item) (float64, bool)) Standing {
	var s Standing
	var ps []float64
	for _, a := range b.Acts {
		if a.Item == nil {
			continue
		}
		s.Acts++
		if p, ok := points(a.Item); ok {
			ps = append(ps, p)
			if p == 2 {
				s.Musts++
			}
		}
	}
	s.Counted = len(ps)
	if len(ps) > 1 {
		slices.SortFunc(ps, func(a, b float64) int { return cmp.Compare(b, a) })
		best := ps[:min(3, len(ps))]
		sum := 0.0
		for _, p := range best {
			sum += p
		}
		m := sum / float64(len(best))
		s.Score = &m
	}
	return s
}

func own(it *items.Item) (float64, bool) {
	if it.Rating == nil {
		return 0, false
	}
	return float64(value[it.Rating.Triage]), true
}

// Showcases returns a year's bills by night, each night's best first; those with too
// little rated come last in their night, without a score. crew: by the crew's ratings.
func Showcases(ctx context.Context, tx pgx.Tx, sub string, year int, crew bool) ([]Showcase, error) {
	points := own
	if crew {
		id, err := crewOf(ctx, tx, sub)
		if err != nil {
			return nil, err
		}
		if id == 0 {
			return nil, noCrew
		}
		k, err := gather(ctx, tx, id, "artist", 0, year)
		if err != nil {
			return nil, err
		}
		points = func(it *items.Item) (float64, bool) {
			l := look(k.crew, sub, k.ratings[it.ID], k.decisions[it.ID])
			switch {
			case l.ForYou:
				return 0, false
			case l.Decision != nil:
				return float64(value[l.Decision.Triage]), true
			case l.Average == nil || slices.ContainsFunc(l.Ratings, func(o Opinion) bool { return !o.Rated }):
				return 0, false
			}
			return *l.Average, true
		}
	}
	all, err := bills(ctx, tx, sub, year, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Showcase, len(all))
	for i, b := range all {
		out[i] = Showcase{b, standing(b, points)}
		for _, a := range b.Acts {
			if crew && a.Item != nil && a.Item.Rating == nil {
				out[i].Standing.LeftOut++
			}
		}
	}
	night := func(s Showcase) string {
		if s.Date == nil {
			return "~" // after every date
		}
		return *s.Date
	}
	score := func(s Showcase) float64 {
		if s.Standing.Score == nil {
			return -1
		}
		return *s.Standing.Score
	}
	slices.SortStableFunc(out, func(a, b Showcase) int { // by name before
		c := cmp.Or(cmp.Compare(night(a), night(b)), cmp.Compare(score(b), score(a)))
		if c == 0 && a.Standing.Score != nil {
			c = cmp.Compare(b.Standing.Musts, a.Standing.Musts)
		}
		return c
	})
	return out, nil
}

// OneShowcase returns a bill with the person's ratings, and where they put it.
func OneShowcase(ctx context.Context, tx pgx.Tx, sub string, id int64) (*Showcase, error) {
	b, err := bills(ctx, tx, sub, 0, id)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, ErrNotFound
	}
	return &Showcase{b[0], standing(b[0], own)}, nil
}

// ShowcaseList makes a list of a bill's acts, or brings the one there is up to date:
// "rest", those the person has not rated; "again", those they gave a maybe or a skip on a
// bill with a must.
func ShowcaseList(ctx context.Context, tx pgx.Tx, sub string, id int64, what string) (int64, error) {
	title := map[string]string{"rest": "Hear the rest: ", "again": "Listen again: "}[what]
	if title == "" {
		return 0, items.Invalid("what: want rest or again")
	}
	// Two taps make one list.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('showcase list ' || $1, 0))`, sub); err != nil {
		return 0, err
	}
	s, err := OneShowcase(ctx, tx, sub, id)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for _, a := range s.Acts {
		if a.Item == nil {
			continue
		}
		r := a.Item.Rating
		if what == "rest" && r == nil || what == "again" && r != nil && r.Triage != "must" && s.Standing.Musts > 0 {
			ids = append(ids, a.Item.ID)
		}
	}
	if len(ids) == 0 {
		return 0, items.Invalid("no acts for this list")
	}
	var year int
	if err := tx.QueryRow(ctx, `SELECT year FROM parties WHERE id = $1`, id).Scan(&year); err != nil {
		return 0, err
	}
	var list int64
	err = tx.QueryRow(ctx, `SELECT id FROM lists WHERE sub = $1 AND filter @> jsonb_build_object('showcase', $2::bigint, 'what', $3::text)
		ORDER BY id DESC LIMIT 1 FOR UPDATE`, sub, id, what).Scan(&list)
	if err == nil {
		return list, refill(ctx, tx, list, ids)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	name := []rune(title + strings.TrimSpace(s.Name))
	return insert(ctx, tx, sub, year, "music", string(name[:min(200, len(name))]), stored{Fixed: true, Showcase: id, What: what}, ids)
}
