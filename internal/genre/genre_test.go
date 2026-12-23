package genre

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTextParts(t *testing.T) {
	got := TextParts(" Indie Rock / Shoegaze, post-punk,, indie rock ")
	if want := []string{"indie rock", "shoegaze", "post-punk"}; !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestCompute(t *testing.T) {
	// agreeing SXSW text and sound: one style, confidence 1, not rescaled
	r, ok := Compute(Inputs{FromSXSW: {{"Rock", "Post-Punk", 1}}, FromSound: {{"Rock", "Post-Punk", 0.3}, {"Rock", "Indie Rock", 0.1}}})
	if !ok || r.Genre != "Rock" || deref(r.Style) != "Post-Punk" || r.Confidence != 1 || r.Disputed {
		t.Fatalf("%+v", r)
	}
	if !slices.Equal(r.Sources, []string{FromSound, FromSXSW}) {
		t.Fatalf("sources %v", r.Sources)
	}
	// Post-Punk: text 0.2 + sound 0.3 of 0.4 = 0.5; Indie Rock: 0.1
	if c := r.Candidates[0]; c.Score != 0.5 || c.From[FromSXSW] != 0.2 || c.From[FromSound] != 0.3 {
		t.Fatalf("candidates %+v", r.Candidates)
	}

	// genre-level disagreement between the words and the sound: disputed
	r, _ = Compute(Inputs{FromSXSW: {{"Rock", "Shoegaze", 1}}, FromSound: {{"Electronic", "Darkwave", 0.4}, {"Rock", "Shoegaze", 0.1}}})
	if !r.Disputed || r.Genre != "Electronic" || len(r.Candidates) != 2 {
		t.Fatalf("%+v", r)
	}

	// tags decide disputed when there are any: the SXSW text is then not compared
	r, _ = Compute(Inputs{FromTags: {{"Electronic", "Synth-pop", 1}}, FromSXSW: {{"Rock", "Indie Rock", 1}}, FromSound: {{"Electronic", "Synth-pop", 1}}})
	if r.Disputed || r.Genre != "Electronic" || r.Confidence != 0.8 {
		t.Fatalf("%+v", r)
	}

	// genre-only votes count toward the genre, never a style
	r, _ = Compute(Inputs{FromTags: {{"Rock", "", 1}}})
	if r.Genre != "Rock" || r.Style != nil || r.Candidates[0].Style != nil {
		t.Fatalf("%+v", r)
	}
	// a genre won by genre-level votes still takes its best named style
	r, _ = Compute(Inputs{FromTags: {{"Rock", "", 1}}, FromSXSW: {{"Rock", "Punk", 1}}, FromSound: {{"Jazz", "Fusion", 1}}})
	if r.Genre != "Rock" || deref(r.Style) != "Punk" || r.Confidence != 0.6 || !r.Disputed {
		t.Fatalf("%+v", r)
	}

	if _, ok := Compute(Inputs{FromTags: nil, FromSound: {{"", "", 1}}}); ok {
		t.Fatal("no votes gave a result")
	}
}

func TestCanonical(t *testing.T) {
	if g, s, err := Canonical("jazz", "fusion"); err != nil || g != "Jazz" || s != "Fusion" {
		t.Fatalf("%q %q %v", g, s, err)
	}
	if g, s, err := Canonical("Funk / Soul", ""); err != nil || g != "Funk / Soul" || s != "" {
		t.Fatalf("%q %q %v", g, s, err)
	}
	for _, c := range [][2]string{{"Indie", ""}, {"Rock", "Bebop"}, {"Rock", "Nonsense"}} {
		if _, _, err := Canonical(c[0], c[1]); err == nil {
			t.Fatalf("accepted %v", c)
		}
	}
}

type row struct {
	Genre      string
	Style      *string
	Source     string
	Confidence *float32
	Disputed   bool
	Candidates []Candidate
}

func get(t *testing.T, pool *pgxpool.Pool, id int64) *row {
	t.Helper()
	var r row
	var cj []byte
	err := pool.QueryRow(context.Background(), `SELECT genre, style, source, confidence, disputed, candidates FROM artist_genre WHERE artist_id = $1`, id).
		Scan(&r.Genre, &r.Style, &r.Source, &r.Confidence, &r.Disputed, &cj)
	if err != nil {
		return nil
	}
	json.Unmarshal(cj, &r.Candidates)
	return &r
}

func TestRefresh(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, pgtest.Start(t)) // with the tag_style_map seed
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ids := map[string]int64{}
	for _, a := range [][2]string{
		{"Agree", "Post-Punk"}, {"Shoe", "Shoegaze"}, {"Unsure", "Post-Punk"}, {"Tagged", "Shoegaze"},
		{"Indie", ""}, {"Nothing", "Spoken Word Of Sorts"}, {"Person", "Post-Punk"},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO artists (year, name, genre) VALUES (2027, $1, nullif($2, '')) RETURNING id`, a[0], a[1]).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[a[0]] = id
	}
	sound := func(id int64, styles string, unsure bool) {
		if _, err := pool.Exec(ctx, `INSERT INTO artist_sound (artist_id, model_set, clips, status, styles, styles_unsure)
			VALUES ($1, 'm', 2, 'ok', $2::jsonb, $3)`, id, styles, unsure); err != nil {
			t.Fatal(err)
		}
	}
	sound(ids["Agree"], `[{"genre": "Rock", "style": "Post-Punk", "score": 0.4}]`, false)
	sound(ids["Shoe"], `[{"genre": "Electronic", "style": "Darkwave", "score": 0.3}, {"genre": "Rock", "style": "Shoegaze", "score": 0.1}]`, false)
	sound(ids["Unsure"], `[{"genre": "Electronic", "style": "Darkwave", "score": 0.1}]`, true)
	sound(ids["Person"], `[{"genre": "Rock", "style": "Post-Punk", "score": 0.4}]`, false)
	// MusicBrainz tags agreeing on Dream Pop outweigh the single SXSW part (shoegaze)
	if _, err := pool.Exec(ctx, `INSERT INTO artist_tags (artist_id, source, tag, weight) VALUES
		($1, 'musicbrainz', 'dream pop', 1), ($1, 'musicbrainz', 'Dream Pop ', 0.5), ($1, 'musicbrainz', 'seen live', 1),
		($2, 'lastfm', 'indie', 1)`, ids["Tagged"], ids["Indie"]); err != nil {
		t.Fatal(err)
	}
	// a person's choice and a stale vote row for an artist with no votes
	if _, err := pool.Exec(ctx, `INSERT INTO artist_genre (artist_id, genre, style, source, note) VALUES ($1, 'Jazz', 'Fusion', 'person', 'by ear'),
		($2, 'Pop', NULL, 'vote', NULL)`, ids["Person"], ids["Nothing"]); err != nil {
		t.Fatal(err)
	}

	sum, err := RunYear(ctx, pool, 2027)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Artists != 7 || sum.Voted != 5 || sum.Person != 1 || sum.NoVotes != 1 || sum.Removed != 1 || sum.Disputed != 1 {
		t.Fatalf("summary %+v", sum)
	}

	if r := get(t, pool, ids["Agree"]); r == nil || r.Genre != "Rock" || deref(r.Style) != "Post-Punk" || r.Disputed || *r.Confidence != 1 {
		t.Fatalf("Agree %+v", r)
	}
	r := get(t, pool, ids["Shoe"])
	if r == nil || !r.Disputed || len(r.Candidates) != 2 {
		t.Fatalf("Shoe %+v", r)
	}
	has := func(r *row, genre, style string) bool {
		return slices.ContainsFunc(r.Candidates, func(c Candidate) bool { return c.Genre == genre && deref(c.Style) == style })
	}
	if !has(r, "Electronic", "Darkwave") || !has(r, "Rock", "Shoegaze") {
		t.Fatalf("Shoe candidates %+v", r.Candidates)
	}
	// unsure sound does not vote: only the SXSW text, no "sound" in any candidate
	r = get(t, pool, ids["Unsure"])
	if r == nil || r.Genre != "Rock" || deref(r.Style) != "Post-Punk" || r.Disputed {
		t.Fatalf("Unsure %+v", r)
	}
	for _, c := range r.Candidates {
		if _, ok := c.From[FromSound]; ok {
			t.Fatalf("unsure sound voted: %+v", r.Candidates)
		}
	}
	if r = get(t, pool, ids["Tagged"]); r == nil || deref(r.Style) != "Dream Pop" || *r.Confidence != 1 {
		t.Fatalf("Tagged %+v", r)
	}
	if c := r.Candidates[0]; c.Score != 0.4 || c.From[FromTags] != 0.4 {
		t.Fatalf("Tagged candidates %+v", r.Candidates)
	}
	if r = get(t, pool, ids["Indie"]); r == nil || r.Genre != "Rock" || r.Style != nil {
		t.Fatalf("Indie %+v", r)
	}
	if r = get(t, pool, ids["Nothing"]); r != nil {
		t.Fatalf("Nothing kept a vote row: %+v", r)
	}
	// a person's style survives, its candidates are refreshed
	r = get(t, pool, ids["Person"])
	if r == nil || r.Source != "person" || r.Genre != "Jazz" || deref(r.Style) != "Fusion" || r.Confidence != nil || !has(r, "Rock", "Post-Punk") {
		t.Fatalf("Person %+v", r)
	}

	var logged int
	pool.QueryRow(ctx, `SELECT count(*) FROM refresh_log WHERE category = 'genres' AND added = 5 AND changed = 1`).Scan(&logged)
	if logged != 1 {
		t.Fatalf("refresh_log rows: %d", logged)
	}
}
