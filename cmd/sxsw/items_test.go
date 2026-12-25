package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const apiV1 = "/sxsw/api/v1"

// seedModes: artists with a Discogs genre, with only the SXSW text and with neither;
// films and speakers with and without a genre. Another year's rows must not show.
func seedModes(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, q := range []string{
		`DELETE FROM artists`,
		`INSERT INTO artists (year, name, hometown, country, genre, notes) VALUES
		 (2027, 'Ada Post', 'Cork', 'Ireland', 'Rock', 'private words'),
		 (2027, 'Bram Punk', 'Leeds', 'UK', 'Punk, Post-Punk', NULL),
		 (2027, 'Cleo Nothing', 'Austin, TX', 'US', NULL, NULL),
		 (2027, 'Dana Both', 'Dublin', 'Ireland', 'Post-Punk/Rock', NULL),
		 (2027, 'Ezra Blank', NULL, NULL, ' , ', NULL),
		 (2027, 'Finn Rock', NULL, 'US', NULL, NULL),
		 (2026, 'Last Year', NULL, 'Ireland', 'Rock', NULL)`,
		`INSERT INTO artist_genre (artist_id, genre, style, source, confidence, candidates)
		 SELECT id, 'Rock', CASE name WHEN 'Ada Post' THEN 'Post-Punk' END, 'vote', 0.9, '[]' FROM artists WHERE name IN ('Ada Post', 'Finn Rock')`,
		`INSERT INTO artist_tags (artist_id, source, tag, weight) SELECT id, 'lastfm', 'noisy guitars', 1 FROM artists WHERE name = 'Bram Punk'`,
		`INSERT INTO artist_stats (artist_id, source, listeners) SELECT id, 'lastfm', 5000 FROM artists WHERE name = 'Dana Both'`,
		`INSERT INTO artist_stats (artist_id, source, listeners) SELECT id, 'lastfm', 100 FROM artists WHERE name = 'Bram Punk'`,
		`INSERT INTO artist_videos (artist_id, video_id, kind, how, hidden) SELECT id, 'aaaaaaaaaaa', 'sxsw', 'person', true FROM artists WHERE name = 'Ada Post'`,
		`INSERT INTO artist_videos (artist_id, video_id, kind, how) SELECT id, 'bbbbbbbbbbb', 'live', 'person' FROM artists WHERE name = 'Ada Post'`,
		`INSERT INTO films (year, title, directors, festival_section, premiere_status, netflix, max, source, notes) VALUES
		 (2027, 'Paper Moons', 'R. Example', 'Narrative Spotlight', 'World Premiere', 'spring', '', 'src', 'secret'),
		 (2027, 'Tin Rivers', 'S. Example', 'Narrative Spotlight', NULL, NULL, NULL, NULL, NULL),
		 (2027, 'Untitled', NULL, ' ', NULL, NULL, NULL, NULL, NULL)`,
		`INSERT INTO speakers (year, name, role, session_type, event, session_title, session_date, session_venue, latest_work, source, notes) VALUES
		 (2027, 'Gail Robot', 'Robotics lead', 'Keynote', 'AI', 'Hands that help', '2027-03-13', 'Hall B', 'A book', 'src', 'secret'),
		 (2027, 'Hugo Panel', 'Host', 'Panel', NULL, 'Talking', NULL, NULL, NULL, NULL, NULL),
		 (2027, 'Iris None', NULL, NULL, '', NULL, NULL, NULL, NULL, NULL, NULL)`,
	} {
		if _, err := pool.Exec(context.Background(), q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
}

func itemNames(m map[string]any) string {
	var out []string
	for _, i := range m["items"].([]any) {
		out = append(out, i.(map[string]any)["name"].(string))
	}
	return strings.Join(out, ",")
}

// TestItems: T-2 and T-3 of docver sxsw-web qa/test-plan at the API.
func TestItems(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	tok := webToken(t, nil)
	items := func(query string) map[string]any {
		t.Helper()
		code, h, m := get(t, srv, apiV1+"/items?year=2027&"+query, tok)
		if code != 200 {
			t.Fatalf("%s: %d %v", query, code, m)
		}
		if h.Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s: %q, but it holds the person's ratings", query, h.Get("Cache-Control"))
		}
		return m
	}

	for query, want := range map[string]string{
		// By listeners, then by name; last year's act isn't there.
		"mode=music":                               "Dana Both,Bram Punk,Ada Post,Cleo Nothing,Ezra Blank,Finn Rock",
		"mode=music&genre=Rock":                    "Ada Post,Finn Rock",
		"mode=music&genre=Rock&style=Post-Punk":    "Ada Post",
		"mode=music&genre=post-punk&listed=1":      "Dana Both,Bram Punk",
		"mode=music&genre=rock&listed=1":           "Dana Both",
		"mode=music&none=1":                        "Cleo Nothing,Ezra Blank",
		"mode=music&q=ireland":                     "Dana Both,Ada Post",
		"mode=music&genre=post-punk&listed=1&q=UK": "Bram Punk",
		"mode=music&q=noisy":                       "Bram Punk", // a tag
		"mode=music&q=noisy+leeds":                 "Bram Punk", // a tag and a fact
		"mode=music&q=cle":                         "Cleo Nothing",
		"mode=music&q=%25":                         "", // no wildcards
		// Several choices: one of them has to fit, the keyword as well.
		"mode=music&genre=Rock&listed=rock&listed=post-punk&none=1": "Dana Both,Bram Punk,Ada Post,Cleo Nothing,Ezra Blank,Finn Rock",
		"mode=films&genre=Narrative+Spotlight&none=1&q=t":           "Tin Rivers,Untitled",
		"mode=films":                           "Paper Moons,Tin Rivers,Untitled",
		"mode=films&genre=Narrative+Spotlight": "Paper Moons,Tin Rivers",
		"mode=films&none=1":                    "Untitled",
		"mode=films&q=rivers":                  "Tin Rivers",
		"mode=speakers&genre=AI":               "Gail Robot",
		"mode=speakers&genre=Panel":            "Hugo Panel",
		"mode=speakers&none=1":                 "Iris None",
		"mode=speakers&genre=AI&q=robotics":    "Gail Robot",
		"mode=speakers&genre=Panel&q=robotics": "",
	} {
		if got := itemNames(items(query)); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}

	// What each counts under, as in the facets: a style's genre, SXSW's words, or nothing.
	for name, want := range map[string]string{"Ada Post": "[Rock]", "Dana Both": "[post-punk rock]", "Cleo Nothing": "[]", "Ezra Blank": "[]"} {
		it := items("mode=music&q=" + url.QueryEscape(name))["items"].([]any)[0].(map[string]any)
		if got := fmt.Sprint(it["genres"]); got != want {
			t.Errorf("%s: genres %s, want %s", name, got, want)
		}
	}

	// The short form; a hidden video is no thumbnail.
	m := items("mode=music&genre=Rock&style=Post-Punk&q=Cork")
	ada := m["items"].([]any)[0].(map[string]any)
	if ada["genre"] != "Post-Punk" || ada["country"] != "Ireland" || ada["detail"] != "Cork" || ada["rating"] != nil ||
		ada["thumbnail"] != "https://i.ytimg.com/vi/bbbbbbbbbbb/mqdefault.jpg" {
		t.Errorf("short form: %v", ada)
	}
	if m["name"] != `Music 2027: Rock (Post-Punk), with "Cork"` {
		t.Errorf("name: %v", m["name"])
	}

	// Every facet leads to as many items as it says, and all are reachable.
	for _, mode := range []string{"music", "films", "speakers"} {
		code, _, f := get(t, srv, apiV1+"/facets?year=2027&mode="+mode, tok)
		if code != 200 {
			t.Fatalf("facets %s: %d %v", mode, code, f)
		}
		reached := map[string]bool{}
		check := func(query string, want any) {
			t.Helper()
			got := items("mode=" + mode + "&" + query)["items"].([]any)
			if float64(len(got)) != want.(float64) {
				t.Errorf("%s %s: %d items, the facet says %v", mode, query, len(got), want)
			}
			for _, i := range got {
				reached[i.(map[string]any)["name"].(string)] = true
			}
		}
		for _, g := range f["genres"].([]any) {
			g := g.(map[string]any)
			q := "genre=" + url.QueryEscape(g["genre"].(string))
			check(q, g["count"])
			if ss, ok := g["styles"].([]any); ok {
				for _, s := range ss {
					s := s.(map[string]any)
					check(q+"&style="+url.QueryEscape(s["style"].(string)), s["count"])
				}
			}
		}
		if ls, ok := f["listed"].([]any); ok {
			for _, l := range ls {
				l := l.(map[string]any)
				check("listed=1&genre="+url.QueryEscape(l["genre"].(string)), l["count"])
			}
		}
		check("none=1", f["none"])
		if float64(len(reached)) != f["items"].(float64) {
			t.Errorf("%s: the facets reach %d of %v items", mode, len(reached), f["items"])
		}
	}

	// A style that two genres have is that of its genre only.
	if _, err := pool.Exec(context.Background(), `WITH a AS (INSERT INTO artists (year, name) VALUES (2027, 'Jo Noise') RETURNING id)
		INSERT INTO artist_genre (artist_id, genre, style, source, confidence, candidates) SELECT id, 'Electronic', 'Post-Punk', 'vote', 0.9, '[]' FROM a`); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"":                          "Ada Post,Finn Rock,Jo Noise",
		"&style=Rock:Post-Punk":     "Ada Post,Jo Noise",
		"&style=Electronic:Ambient": "Ada Post,Finn Rock",
		"&style=Rock:Post-Punk&style=Electronic:Ambient": "Ada Post",
	} {
		if got := itemNames(items("mode=music&genre=Rock&genre=Electronic" + query)); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}

	for _, bad := range []string{"mode=parties", "", "mode=music&genre=Rock&genre=Pop&style=Punk", "mode=films&style=x&genre=y",
		"mode=music&style=Post-Punk", "mode=music&listed=1", "mode=music&none=maybe", "mode=music&q=" + strings.Repeat("a", 201)} {
		if code, _, m := get(t, srv, apiV1+"/items?year=2027&"+bad, tok); code != 400 {
			t.Errorf("%q: %d %v, want 400", bad, code, m)
		}
	}
	if code, _, _ := get(t, srv, apiV1+"/items?year=2027&mode=music", ""); code != 401 {
		t.Errorf("no token: %d", code)
	}
	if code, _, _ := get(t, srv, apiV1+"/items?year=2027&mode=music", webToken(t, jwt.MapClaims{"groups": []string{"other"}})); code != 403 {
		t.Errorf("outside the group: %d", code)
	}
}

// TestCards: T-8 at the API: a film's and a speaker's facts, without notes and sources.
func TestCards(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	tok := webToken(t, nil)
	id := func(sql string) (n int64) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	film := id(`SELECT id FROM films WHERE title = 'Paper Moons'`)
	code, _, m := get(t, srv, fmt.Sprintf("%s/films/%d", apiV1, film), tok)
	if code != 200 || m["name"] != "Paper Moons" || m["genre"] != "Narrative Spotlight" || m["directors"] != "R. Example" ||
		m["premiere_status"] != "World Premiere" || mustJSON(m["streaming"]) != `{"netflix":"spring"}` {
		t.Fatalf("film: %d %v", code, m)
	}
	speaker := id(`SELECT id FROM speakers WHERE name = 'Gail Robot'`)
	code, _, s := get(t, srv, fmt.Sprintf("%s/speakers/%d", apiV1, speaker), tok)
	if code != 200 || s["role"] != "Robotics lead" || s["genre"] != "AI" || s["latest_work"] != "A book" || s["upcoming_work"] != nil ||
		mustJSON(s["session"]) != `{"date":"2027-03-13","title":"Hands that help","type":"Keynote","venue":"Hall B"}` {
		t.Fatalf("speaker: %d %v", code, s)
	}
	for _, card := range []map[string]any{m, s} {
		for _, k := range []string{"notes", "source", "search"} {
			if _, ok := card[k]; ok {
				t.Errorf("%s leaked: %v", k, card)
			}
		}
	}
	for path, want := range map[string]int{"/films/999999": 404, "/speakers/999999": 404, "/films/x": 400, "/speakers/0": 400} {
		if code, _, _ := get(t, srv, apiV1+path, tok); code != want {
			t.Errorf("%s: %d, want %d", path, code, want)
		}
	}
}
