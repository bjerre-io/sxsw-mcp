package research

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type Anchor struct {
	Kind  string `json:"kind" jsonschema:"place, track, release, label, member, mbid or own_channel (the page is on or linked from the act's YouTube channel)"`
	Value string `json:"value" jsonschema:"what the page says: the place as fully as the page gives it (Eau Claire, Wisconsin), the title, the label's or member's name, the id"`
}

// Doc is a page as the routine read it.
type Doc struct {
	URL         string   `json:"url" jsonschema:"the page's own address, after redirects"`
	Kind        string   `json:"kind" jsonschema:"bio, review, feature, interview, premiere, news, live_review, label_pr (label or official page) or reference (Wikipedia, Discogs, ...)"`
	NamesArtist bool     `json:"names_artist" jsonschema:"the page names an act of this name"`
	Anchors     []Anchor `json:"anchors,omitempty" jsonschema:"what on the page ties it to this act; only what the page itself says"`
	SeveralActs bool     `json:"several_acts,omitempty" jsonschema:"the page mixes several acts of this name"`
	Contradicts *string  `json:"contradicts,omitempty" jsonschema:"what shows that the page is about another act"`
	HTTPStatus  *int     `json:"http_status,omitempty" jsonschema:"when the page could not be read"`
	Title       *string  `json:"title,omitempty"`
	Author      *string  `json:"author,omitempty"`
	Published   *string  `json:"published,omitempty" jsonschema:"YYYY-MM-DD"`
	Lang        *string  `json:"lang,omitempty" jsonschema:"en, de, ..."`
	Release     *string  `json:"release,omitempty" jsonschema:"the release a review is about"`
	Rating      *string  `json:"rating,omitempty" jsonschema:"as printed"`
	FoundVia    *string  `json:"found_via,omitempty" jsonschema:"search:<query>, outlet-site or person"`
	Claims      []Claim  `json:"claims,omitempty"`
	Descriptors []string `json:"descriptors,omitempty" jsonschema:"words the page uses for the sound"`
	Comparisons []string `json:"comparisons,omitempty" jsonschema:"acts the page compares it with, one name each"`
	Tone        string   `json:"tone,omitempty" jsonschema:"positive, mixed, neutral or negative"`
}

// Outcome of one page.
type Outcome struct {
	URL     string   `json:"url"`
	Match   string   `json:"match"`
	Reasons []string `json:"why,omitempty"` // the anchors that counted, or what contradicts
	Unknown []string `json:"anchors_not_counted,omitempty"`
	Outlet  *string  `json:"outlet"`
}

var (
	docKinds    = []string{"bio", "review", "feature", "interview", "premiere", "news", "live_review", "label_pr", "reference"}
	claimKinds  = []string{"origin", "members", "label", "release", "sound", "theme", "milestone", "quote"}
	anchorKinds = []string{"place", "track", "release", "label", "member", "mbid", "own_channel"}
	tones       = []string{"", "positive", "mixed", "neutral", "negative"}
)

func clean(list []string, most, long int, what string) ([]string, error) {
	out, seen := []string{}, map[string]bool{}
	for _, x := range list {
		x = strings.Join(strings.Fields(x), " ")
		if x == "" || seen[strings.ToLower(x)] {
			continue
		}
		if len([]rune(x)) > long {
			return nil, fmt.Errorf("%s %q: at most %d characters", what, x, long)
		}
		seen[strings.ToLower(x)] = true
		out = append(out, x)
	}
	if len(out) > most {
		return nil, fmt.Errorf("at most %d %ss", most, what)
	}
	return out, nil
}

// check keeps a page to links and short facts: nothing the length of a passage.
func (d *Doc) check() (anchors []string, x Extract, err error) {
	if d.URL, err = Canonical(d.URL); err != nil {
		return nil, x, err
	}
	if !slices.Contains(docKinds, d.Kind) {
		return nil, x, fmt.Errorf("kind must be one of %s", strings.Join(docKinds, ", "))
	}
	if !slices.Contains(tones, d.Tone) {
		return nil, x, errors.New("tone must be positive, mixed, neutral or negative")
	}
	if d.Published != nil {
		if _, err := time.Parse(time.DateOnly, *d.Published); err != nil {
			return nil, x, errors.New("published: want YYYY-MM-DD, or leave it out")
		}
	}
	if d.FoundVia != nil && strings.HasPrefix(*d.FoundVia, viaMB) {
		d.FoundVia = nil // only the server knows that
	}
	for _, a := range d.Anchors {
		if !slices.Contains(anchorKinds, a.Kind) {
			return nil, x, fmt.Errorf("anchor kind must be one of %s", strings.Join(anchorKinds, ", "))
		}
		anchors = append(anchors, a.Kind+":"+strings.TrimSpace(a.Value))
	}
	if anchors, err = clean(anchors, 20, 200, "anchor"); err != nil {
		return nil, x, err
	}
	if len(d.Claims) > 20 {
		return nil, x, errors.New("at most 20 claims a page")
	}
	for _, c := range d.Claims {
		c.Text = strings.Join(strings.Fields(c.Text), " ")
		switch {
		case !slices.Contains(claimKinds, c.Kind):
			return nil, x, fmt.Errorf("claim kind must be one of %s", strings.Join(claimKinds, ", "))
		case c.Text == "" || len([]rune(c.Text)) > 300:
			return nil, x, fmt.Errorf("claim %q: one fact, 1 to 300 characters", c.Text)
		}
		for _, q := range quoted.FindAllStringSubmatch(c.Text, -1) {
			if len(strings.Fields(q[1])) >= 25 {
				return nil, x, fmt.Errorf("quote %q: under 25 words", q[1])
			}
		}
		x.Claims = append(x.Claims, c)
	}
	if x.Descriptors, err = clean(d.Descriptors, 15, 40, "descriptor"); err != nil {
		return nil, x, err
	}
	if x.Comparisons, err = clean(d.Comparisons, 15, 80, "comparison"); err != nil {
		return nil, x, err
	}
	x.Tone = d.Tone
	return anchors, x, nil
}

// Record stores the pages read for an act and judges all of its pages again.
func Record(ctx context.Context, tx pgx.Tx, artist int64, docs []Doc) ([]Outcome, error) {
	ids := []int64{}
	for i := range docs {
		d := &docs[i]
		anchors, x, err := d.check()
		if err != nil {
			return nil, fmt.Errorf("page %d (%s): %w", i+1, d.URL, err)
		}
		if anchors == nil {
			anchors = []string{}
		}
		outlet, err := outletOf(ctx, tx, d.URL)
		if err != nil {
			return nil, err
		}
		if d.URL, err = stored(ctx, tx, artist, d.URL); err != nil {
			return nil, err
		}
		var id int64
		// A page that was read before and can't be read for now has not changed its mind.
		if s := d.HTTPStatus; s != nil && *s >= 400 && *s != 404 && *s != 410 {
			err := tx.QueryRow(ctx, `UPDATE artist_docs SET checked = current_date
				WHERE artist_id = $1 AND url = $2 AND checked IS NOT NULL AND coalesce(http_status, 0) < 400 RETURNING id`, artist, d.URL).Scan(&id)
			if err == nil {
				ids = append(ids, id)
				continue
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO artist_docs (artist_id, url, kind, outlet, title, author, published, lang, release, rating,
			  names_artist, several_acts, contradicts, anchors, found_via, extract, http_status, checked)
			VALUES ($1, $2, $3, $4, $5, $6, $7::text::date, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, current_date)
			ON CONFLICT (artist_id, url) DO UPDATE SET kind = EXCLUDED.kind, outlet = EXCLUDED.outlet, title = EXCLUDED.title, author = EXCLUDED.author,
			  published = EXCLUDED.published, lang = EXCLUDED.lang, release = EXCLUDED.release, rating = EXCLUDED.rating,
			  names_artist = EXCLUDED.names_artist, several_acts = EXCLUDED.several_acts, contradicts = EXCLUDED.contradicts,
			  anchors = EXCLUDED.anchors, found_via = coalesce(artist_docs.found_via, EXCLUDED.found_via), extract = EXCLUDED.extract,
			  http_status = EXCLUDED.http_status, checked = EXCLUDED.checked
			RETURNING id`, artist, d.URL, d.Kind, outlet, d.Title, d.Author, d.Published, d.Lang, d.Release, d.Rating,
			d.NamesArtist, d.SeveralActs, d.Contradicts, anchors, d.FoundVia, x, d.HTTPStatus).Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO artist_research (artist_id, researched, releases)
		SELECT id, current_date, `+releasesSQL+` FROM artists a WHERE id = $1
		ON CONFLICT (artist_id) DO UPDATE SET researched = EXCLUDED.researched, releases = EXCLUDED.releases`, artist); err != nil {
		return nil, err
	}
	unknown, err := rematch(ctx, tx, artist)
	if err != nil {
		return nil, err
	}
	out := []Outcome{}
	for _, id := range ids {
		o := Outcome{Unknown: unknown[id]}
		if err := tx.QueryRow(ctx, `SELECT url, match, outlet, reasons FROM artist_docs WHERE id = $1`, id).Scan(&o.URL, &o.Match, &o.Outlet, &o.Reasons); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// Refused is a summary that failed the checks.
type Refused struct{ Problems []string }

func (e *Refused) Error() string {
	return "refused: " + strings.Join(e.Problems, "; ") + ". Fix these and send it once more with retry true"
}

// Summarise checks and stores a summary; its status, or "unchanged" when there is one of
// the same claims. A second failure (retry) is stored as needs_review.
func Summarise(ctx context.Context, tx pgx.Tx, artist int64, text, hash string, model *string, retry, replace bool) (status string, problems []string, err error) {
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM artists WHERE id = $1 FOR NO KEY UPDATE`, artist).Scan(&name); err != nil {
		return "", nil, err
	}
	sources, err := Sources(ctx, tx, artist)
	if err != nil {
		return "", nil, err
	}
	now := Hash(sources)
	if now == nil {
		return "", nil, errors.New("no page of this act has claims: nothing to write a summary from")
	}
	if *now != hash {
		return "", nil, errors.New("inputs_hash is not of the sources as they are now: read them again with artist_research")
	}
	var there bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM artist_summary WHERE artist_id = $1 AND inputs_hash = $2 AND status <> 'needs_review')`, artist, hash).Scan(&there); err != nil {
		return "", nil, err
	}
	if there && !replace {
		return "unchanged", nil, nil
	}
	text, list, problems := Check(name, text, sources)
	status = "ok"
	switch {
	case len(problems) > 0 && !retry:
		return "", nil, &Refused{problems}
	case len(problems) > 0:
		status = "needs_review"
	case len(sources) < 2:
		status = "thin"
	}
	if there && status == "needs_review" {
		return "", nil, &Refused{problems} // the good one stays
	}
	var why []byte
	if len(problems) > 0 {
		why, _ = json.Marshal(problems)
	}
	_, err = tx.Exec(ctx, `INSERT INTO artist_summary (artist_id, summary_md, citations, status, problems, inputs_hash, model, prompt_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, (SELECT left(md5(prompt), 8) FROM prompts WHERE name = 'artist_summary' ORDER BY year DESC LIMIT 1))
		ON CONFLICT (artist_id) DO UPDATE SET summary_md = EXCLUDED.summary_md, citations = EXCLUDED.citations, status = EXCLUDED.status,
		  problems = EXCLUDED.problems, inputs_hash = EXCLUDED.inputs_hash, model = EXCLUDED.model, prompt_version = EXCLUDED.prompt_version, generated_at = now()`,
		artist, text, list, status, why, hash, model)
	return status, problems, err
}
