package sound

// Reading the sound back: one artist's features and sound line, its tracks and
// neighbours (the artist_sound tool and GET /v1/artists/{id}), and "sounds like" a set
// of artists (the sounds_like tool). Embeddings are never returned (1280 floats).

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Features is one artist_sound row without the embedding, as read tools show it.
type Features struct {
	Status          string    `json:"status"`
	ModelSet        string    `json:"model_set"`
	Analysed        time.Time `json:"analysed"`
	Clips           int       `json:"clips"`
	TempoFeel       *string   `json:"tempo_feel"`
	TempoMin        *float64  `json:"tempo_min"`
	TempoMax        *float64  `json:"tempo_max"`
	LUFS            *float64  `json:"lufs"`
	LRA             *float64  `json:"lra"`
	Danceability    *float64  `json:"danceability"`
	Voice           *float64  `json:"voice"`
	Approachability *float64  `json:"approachability"`
	Engagement      *float64  `json:"engagement"`
	Spread          *float64  `json:"spread"`
	Moods           []Scored  `json:"moods"`
	Instruments     []Scored  `json:"instruments"`
	Styles          []Style   `json:"styles"`
	StylesUnsure    bool      `json:"styles_unsure"`
	Line            string    `json:"line"`
}

// TrackRow is one analysed clip as read tools show it.
type TrackRow struct {
	Title    string   `json:"title"`
	Source   string   `json:"source"`
	BPM      *float64 `json:"bpm"`
	Key      *string  `json:"key"`
	Mode     *string  `json:"mode"`
	LUFS     *float64 `json:"lufs"`
	TopStyle *string  `json:"top_style"`
}

// Neighbour is a stored sound neighbour (artist_similar source sound).
type Neighbour struct {
	Rank     int     `json:"rank"`
	ArtistID *int64  `json:"artist_id"` // nil if the name no longer matches a lineup act
	Name     string  `json:"name"`
	Cosine   float64 `json:"cosine"`
	// ListenerSimilar: the two are also listener-similar (either lists the other in
	// artist_similar with source lastfm or deezer).
	ListenerSimilar bool `json:"listener_similar"`
}

func r1(p *float64) *float64 { return rnd(p, 10) }
func r2(p *float64) *float64 { return rnd(p, 100) }
func rnd(p *float64, f float64) *float64 {
	if p == nil {
		return nil
	}
	v := math.Round(*p*f) / f
	return &v
}

// ReadFeatures returns an artist's artist_sound row with its sound line, nil when the
// artist has not been analysed.
func ReadFeatures(ctx context.Context, q Querier, artistID int64) (*Features, error) {
	var f Features
	err := q.QueryRow(ctx, `
		SELECT status, model_set, analysed, clips, tempo_feel, tempo_min, tempo_max, lufs, lra, danceability, voice,
		       approachability, engagement, spread, coalesce(moods, '[]'), coalesce(instruments, '[]'), coalesce(styles, '[]'), styles_unsure
		FROM artist_sound WHERE artist_id = $1`, artistID).Scan(
		&f.Status, &f.ModelSet, &f.Analysed, &f.Clips, &f.TempoFeel, &f.TempoMin, &f.TempoMax, &f.LUFS, &f.LRA,
		&f.Danceability, &f.Voice, &f.Approachability, &f.Engagement, &f.Spread, &f.Moods, &f.Instruments, &f.Styles, &f.StylesUnsure)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.TempoMin, f.TempoMax = rnd(f.TempoMin, 1), rnd(f.TempoMax, 1)
	f.LUFS, f.LRA = r1(f.LUFS), r1(f.LRA)
	f.Danceability, f.Voice, f.Approachability, f.Engagement, f.Spread = r2(f.Danceability), r2(f.Voice), r2(f.Approachability), r2(f.Engagement), r2(f.Spread)
	f.Line = Line(&f)
	return &f, nil
}

// ReadTracks returns the clips an artist's sound came from, title order.
func ReadTracks(ctx context.Context, q Querier, artistID int64) ([]TrackRow, error) {
	rows, err := q.Query(ctx, `SELECT title, source, bpm, key, mode, lufs, top_style
		FROM artist_sound_tracks WHERE artist_id = $1 ORDER BY title, source, track_id`, artistID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TrackRow, error) {
		var t TrackRow
		err := r.Scan(&t.Title, &t.Source, &t.BPM, &t.Key, &t.Mode, &t.LUFS, &t.TopStyle)
		t.BPM, t.LUFS = r1(t.BPM), r1(t.LUFS)
		return t, err
	})
	if out == nil {
		out = []TrackRow{}
	}
	return out, err
}

// ReadNeighbours returns an artist's stored sound neighbours, nearest first, at most
// limit; none unless the artist's status is ok.
func ReadNeighbours(ctx context.Context, q Querier, artistID int64, limit int) ([]Neighbour, error) {
	rows, err := q.Query(ctx, `
		SELECT s.rank, b.id, s.other_name, s.weight,
		       EXISTS (SELECT 1 FROM artist_similar l WHERE l.artist_id = a.id AND l.source IN ('lastfm', 'deezer')
		                 AND lower(l.other_name) = lower(s.other_name))
		       OR EXISTS (SELECT 1 FROM artist_similar l WHERE l.artist_id = b.id AND l.source IN ('lastfm', 'deezer')
		                 AND lower(l.other_name) = lower(a.name))
		FROM artist_similar s
		JOIN artists a ON a.id = s.artist_id
		JOIN artist_sound x ON x.artist_id = a.id AND x.status = 'ok'
		LEFT JOIN artists b ON b.year = a.year AND lower(b.name) = lower(s.other_name) AND b.id <> a.id
		WHERE s.artist_id = $1 AND s.source = 'sound'
		ORDER BY s.rank, s.other_name
		LIMIT $2`, artistID, limit)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Neighbour, error) {
		var n Neighbour
		var rank *int
		var w float64
		err := r.Scan(&rank, &n.ArtistID, &n.Name, &w, &n.ListenerSimilar)
		if rank != nil {
			n.Rank = *rank
		}
		n.Cosine = math.Round(w*1000) / 1000
		return n, err
	})
	if out == nil {
		out = []Neighbour{}
	}
	return out, err
}

// --- the sound line

// LineRules documents Line, for the tool description and the README.
const LineRules = "Sound line, parts in this order, each left out when its input is missing: " +
	"tempo (tempo_feel slow/mid/fast as \"mostly slow\", \"mostly mid-tempo\", \"mostly fast\" with the BPM range of the tracks, " +
	"e.g. \"mostly fast (128-164 BPM)\"; mixed, where the tracks really differ in speed, as the range alone, e.g. \"85-172 BPM\", " +
	"or \"mixed tempo\" when there is no range); " +
	"loudness (\"loud\" if lufs > -9, \"quiet\" if lufs < -14, else nothing); " +
	"the top two moods joined with \"/\" (e.g. \"dark/energetic\"); " +
	"the top instrument's family as \"<family>-driven\" (guitar, bass, synth, beat, keys, string, horn, woodwind, drum; voice is skipped); " +
	"voice (\"sung\" if voice >= 0.6, \"instrumental\" if <= 0.4, else \"partly sung\"). Joined with \", \"."

// instrumentFamily maps MTG-Jamendo instrument labels to the family the sound line names.
var instrumentFamily = map[string]string{
	"guitar": "guitar", "acousticguitar": "guitar", "electricguitar": "guitar", "classicalguitar": "guitar",
	"bass": "bass", "acousticbassguitar": "bass", "doublebass": "bass",
	"synthesizer": "synth", "pad": "synth", "computer": "synth", "sampler": "synth",
	"drummachine": "beat", "beat": "beat",
	"piano": "keys", "electricpiano": "keys", "rhodes": "keys", "keyboard": "keys", "organ": "keys", "pipeorgan": "keys", "accordion": "keys",
	"strings": "string", "violin": "string", "viola": "string", "cello": "string", "harp": "string", "orchestra": "string",
	"brass": "horn", "horn": "horn", "trumpet": "horn", "trombone": "horn", "saxophone": "horn",
	"clarinet": "woodwind", "flute": "woodwind", "oboe": "woodwind", "harmonica": "woodwind",
	"drums": "drum", "percussion": "drum", "bongo": "drum", "bell": "drum",
}

// Line builds the short human description of an artist's sound (LineRules), e.g.
// "mostly fast (128-164 BPM), loud, dark/energetic, guitar-driven, sung".
func Line(f *Features) string {
	var parts []string
	if f.TempoFeel != nil {
		t := map[string]string{"slow": "mostly slow", "mid": "mostly mid-tempo", "fast": "mostly fast", "mixed": "mixed tempo"}[*f.TempoFeel]
		if t != "" {
			if f.TempoMin != nil && f.TempoMax != nil {
				lo, hi := math.Round(*f.TempoMin), math.Round(*f.TempoMax)
				rng := fmt.Sprintf("%.0f-%.0f BPM", lo, hi)
				if lo == hi {
					rng = fmt.Sprintf("%.0f BPM", lo)
				}
				// Mixed means the tracks really differ in speed (checked against
				// half/double-time readings, docver sxsw-artist-insights
				// changes/sound-analysis.md): the range says more than a label.
				if *f.TempoFeel == "mixed" {
					t = rng
				} else {
					t += " (" + rng + ")"
				}
			}
			parts = append(parts, t)
		}
	}
	if f.LUFS != nil {
		switch {
		case *f.LUFS > -9:
			parts = append(parts, "loud")
		case *f.LUFS < -14:
			parts = append(parts, "quiet")
		}
	}
	var moods []string
	for _, m := range f.Moods {
		if len(moods) == 2 {
			break
		}
		if m.Name != "" {
			moods = append(moods, m.Name)
		}
	}
	if len(moods) > 0 {
		parts = append(parts, strings.Join(moods, "/"))
	}
	for _, in := range f.Instruments {
		if in.Name == "" || in.Name == "voice" {
			continue
		}
		fam := instrumentFamily[in.Name]
		if fam == "" {
			fam = in.Name
		}
		parts = append(parts, fam+"-driven")
		break
	}
	if f.Voice != nil {
		switch {
		case *f.Voice >= 0.6:
			parts = append(parts, "sung")
		case *f.Voice <= 0.4:
			parts = append(parts, "instrumental")
		default:
			parts = append(parts, "partly sung")
		}
	}
	return strings.Join(parts, ", ")
}

// --- sounds like a set of artists

// Like is one act ranked by sounds_like.
type Like struct {
	Rank     int     `json:"rank"`
	ArtistID int64   `json:"artist_id"`
	Name     string  `json:"name"`
	Cosine   float64 `json:"cosine"`
}

// Input is one of sounds_like's input artists and whether its sound was used.
type Input struct {
	ArtistID int64   `json:"artist_id"`
	Name     string  `json:"name"`
	Status   *string `json:"status"` // nil: not analysed
	ModelSet *string `json:"model_set"`
	Used     bool    `json:"used"`
	Why      string  `json:"why,omitempty"` // why it was not used
}

func unitVec(e []float32) []float64 {
	v := make([]float64, len(e))
	var n float64
	for i, f := range e {
		v[i] = float64(f)
		n += float64(f) * float64(f)
	}
	if n = math.Sqrt(n); n > 0 {
		for i := range v {
			v[i] /= n
		}
	}
	return v
}

// LikeSet ranks the year's ok artists by cosine to the mean of the inputs' unit
// embeddings, inputs left out. Only inputs with status ok, an embedding and the
// model_set of the first such input count; candidates must have that model_set too.
// Returns the inputs (with used and why), the model_set and the ranking.
func LikeSet(ctx context.Context, q Querier, year int, ids []int64, limit int) ([]Input, string, []Like, error) {
	inputs := make([]Input, 0, len(ids))
	var mean []float64
	modelSet := ""
	used := 0
	isInput := map[int64]bool{}
	for _, id := range ids {
		isInput[id] = true
		in := Input{ArtistID: id}
		var e []float32
		err := q.QueryRow(ctx, `SELECT a.name, s.status, s.model_set, s.embedding
			FROM artists a LEFT JOIN artist_sound s ON s.artist_id = a.id WHERE a.id = $1`, id).Scan(&in.Name, &in.Status, &in.ModelSet, &e)
		if err != nil {
			return nil, "", nil, err
		}
		switch {
		case in.Status == nil:
			in.Why = "not analysed"
		case *in.Status != "ok":
			in.Why = "status " + *in.Status
		case len(e) == 0:
			in.Why = "no embedding"
		case modelSet != "" && *in.ModelSet != modelSet:
			in.Why = "different model_set (results from different model sets are never compared)"
		default:
			modelSet = *in.ModelSet
			v := unitVec(e)
			if mean == nil {
				mean = make([]float64, len(v))
			}
			if len(v) == len(mean) {
				for i := range v {
					mean[i] += v[i]
				}
				in.Used = true
				used++
			} else {
				in.Why = "embedding length differs"
			}
		}
		inputs = append(inputs, in)
	}
	likes := []Like{}
	if used == 0 {
		return inputs, modelSet, likes, nil
	}
	mean = unitVec(func() []float32 {
		f := make([]float32, len(mean))
		for i, x := range mean {
			f[i] = float32(x)
		}
		return f
	}())
	rows, err := q.Query(ctx, `
		SELECT s.artist_id, a.name, s.embedding FROM artist_sound s JOIN artists a ON a.id = s.artist_id
		WHERE a.year = $1 AND s.status = 'ok' AND s.model_set = $2 AND s.embedding IS NOT NULL`, year, modelSet)
	if err != nil {
		return nil, "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l Like
		var e []float32
		if err := rows.Scan(&l.ArtistID, &l.Name, &e); err != nil {
			return nil, "", nil, err
		}
		if isInput[l.ArtistID] || len(e) != len(mean) {
			continue
		}
		v := unitVec(e)
		var dot float64
		for i := range v {
			dot += v[i] * mean[i]
		}
		l.Cosine = dot
		likes = append(likes, l)
	}
	if err := rows.Err(); err != nil {
		return nil, "", nil, err
	}
	sort.SliceStable(likes, func(i, j int) bool {
		if likes[i].Cosine != likes[j].Cosine {
			return likes[i].Cosine > likes[j].Cosine
		}
		return likes[i].Name < likes[j].Name
	})
	if len(likes) > limit {
		likes = likes[:limit]
	}
	for i := range likes {
		likes[i].Rank = i + 1
		likes[i].Cosine = math.Round(likes[i].Cosine*1000) / 1000
	}
	return inputs, modelSet, likes, nil
}
