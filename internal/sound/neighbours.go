package sound

import (
	"context"
	"math"
	"sort"

	"github.com/jackc/pgx/v5"
)

type vec struct {
	id   int64
	name string
	v    []float64 // unit length
}

// recompute replaces the year's sound edges (artist_similar source sound): for every
// artist with status ok, an embedding and this model_set, its Neighbours nearest such
// artists of the year by cosine, rank 1 nearest, weight the cosine clamped to 0-1.
// too_few_clips and no_identity artists get no edges and are nobody's neighbour.
// Returns the artists with edges and the edge count.
func recompute(ctx context.Context, tx pgx.Tx, year int, modelSet string) (int, int, error) {
	rows, err := tx.Query(ctx, `
		SELECT s.artist_id, a.name, s.embedding FROM artist_sound s JOIN artists a ON a.id = s.artist_id
		WHERE a.year = $1 AND s.status = 'ok' AND s.model_set = $2 AND s.embedding IS NOT NULL
		ORDER BY s.artist_id`, year, modelSet)
	if err != nil {
		return 0, 0, err
	}
	vs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (vec, error) {
		var x vec
		var e []float32
		if err := r.Scan(&x.id, &x.name, &e); err != nil {
			return x, err
		}
		x.v = make([]float64, len(e))
		var n float64
		for i, f := range e {
			x.v[i] = float64(f)
			n += float64(f) * float64(f)
		}
		if n = math.Sqrt(n); n > 0 {
			for i := range x.v {
				x.v[i] /= n
			}
		}
		return x, nil
	})
	if err != nil {
		return 0, 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM artist_similar s USING artists a
		WHERE a.id = s.artist_id AND a.year = $1 AND s.source = 'sound'`, year); err != nil {
		return 0, 0, err
	}
	var ids []int64
	var names []string
	var weights []float32
	var ranks []int32
	with := 0
	for i, a := range vs {
		type cand struct {
			j   int
			cos float64
		}
		cs := make([]cand, 0, len(vs)-1)
		for j, b := range vs {
			if i == j || len(a.v) != len(b.v) {
				continue
			}
			var dot float64
			for k := range a.v {
				dot += a.v[k] * b.v[k]
			}
			cs = append(cs, cand{j, dot})
		}
		sort.SliceStable(cs, func(x, y int) bool { return cs[x].cos > cs[y].cos })
		if len(cs) > Neighbours {
			cs = cs[:Neighbours]
		}
		if len(cs) > 0 {
			with++
		}
		for r, c := range cs {
			ids = append(ids, a.id)
			names = append(names, vs[c.j].name)
			weights = append(weights, float32(min(max(c.cos, 0), 1)))
			ranks = append(ranks, int32(r+1))
		}
	}
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO artist_similar (artist_id, source, other_name, weight, rank, taken)
			SELECT id, 'sound', name, weight, rank, current_date
			FROM unnest($1::bigint[], $2::text[], $3::real[], $4::int[]) AS u(id, name, weight, rank)`,
			ids, names, weights, ranks); err != nil {
			return 0, 0, err
		}
	}
	return with, len(ids), nil
}
