package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/research"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestResearch does what the research routine does, over MCP: the work list, an outlet, the
// pages, a summary; and reads it back as the web app does.
func TestResearch(t *testing.T) {
	srv, pool := setup(t)
	ctx := context.Background()
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	const name = "Marigold Static"
	exec(`UPDATE artists SET hometown = 'Leeds, England', country = 'UK', latest_release = 'Wet Cement' WHERE name = $1`, name)
	exec(`INSERT INTO artist_top_tracks (artist_id, source, rank, title) SELECT id, 'lastfm', 1, 'Last Bus' FROM artists WHERE name = $1`, name)
	var id int64
	pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = $1`, name).Scan(&id)
	links := func(pages map[string]string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return research.Links(ctx, tx, id, pages) }); err != nil {
			t.Fatal(err)
		}
	}
	links(map[string]string{"http://marigold.example/": "bio", "https://old.example/": "bio"})

	r, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	w, err := connect(t, srv, token(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}}, key))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ok := func(s *mcp.ClientSession, tool string, args map[string]any) map[string]any {
		t.Helper()
		out, isErr := call(t, s, tool, args)
		if isErr {
			t.Fatalf("%s: %v", tool, out["error"])
		}
		return out
	}
	refused := func(s *mcp.ClientSession, tool string, args map[string]any, why string) {
		t.Helper()
		if out, isErr := call(t, s, tool, args); !isErr || !strings.Contains(mustJSON(out), why) {
			t.Fatalf("%s: want refused with %q, got %v", tool, why, out)
		}
	}
	why := func() string {
		t.Helper()
		for _, x := range ok(r, "research_todo", j{"year": 2027, "limit": 25})["artists"].([]any) {
			if x.(map[string]any)["name"] == name {
				return mustJSON(x)
			}
		}
		return ""
	}

	todo := ok(r, "research_todo", j{"year": 2027, "limit": 1})
	if len(todo["artists"].([]any)) != 1 || todo["due"].(float64) < 2 {
		t.Fatalf("todo: %v", todo)
	}
	if x := why(); !strings.Contains(x, "never researched") || !strings.Contains(x, "pages to read") || !strings.Contains(x, "https://marigold.example/") ||
		!strings.Contains(x, `"outlets_for_hometown":[]`) || !strings.Contains(x, "Last Bus") {
		t.Fatalf("todo: %s", x)
	}

	page := func(url string, more j) j {
		d := j{"url": url, "kind": "review", "names_artist": true}
		for k, v := range more {
			d[k] = v
		}
		return d
	}
	place := j{"kind": "place", "value": "Leeds, UK"}
	claim := func(kind, text string) []j { return []j{{"kind": kind, "text": text}} }
	docs := []j{
		page("https://thequietus.com/marigold?utm_source=x", j{"anchors": []j{place, {"kind": "release", "value": "Wet Cement"}}, "claims": claim("sound", "clipped guitars over motorik drums"),
			"descriptors": []string{"Motorik", "clipped"}, "comparisons": []string{"The Velvet Comets"}, "rating": "8/10"}),
		page("https://www.leedspaper.example/marigold", j{"kind": "feature", "anchors": []j{place}, "claims": claim("milestone", "played a first show at the Brudenell in 2022"), "descriptors": []string{"motorik"}}),
		page("https://other.example/marigold", j{"claims": claim("sound", "death metal"), "descriptors": []string{"brutal"}}),
		page("https://last.fm/music/marigold", j{"kind": "bio", "several_acts": true, "anchors": []j{place, {"kind": "track", "value": "Last Bus"}}}),
		page("https://marigold.example", j{"kind": "bio", "claims": claim("members", "a four-piece led by Zoë Marsh")}),
		page("https://old.example/", j{"kind": "bio", "claims": claim("origin", "from Ohio")}),
	}
	send1 := j{"year": 2027, "name": name, "docs": docs}
	refused(r, "record_research", send1, "sxsw-write")
	refused(w, "record_research", j{"year": 2027, "name": name, "docs": []j{page("https://x.example/", j{"claims": claim("sound", strings.Repeat("long ", 80))})}}, "300 characters")
	refused(w, "record_research", j{"year": 2027, "name": "Nobody", "docs": []j{}}, "no artist")
	links(map[string]string{"http://marigold.example/": "bio"}) // MusicBrainz doesn't link the old one any more
	got := ok(w, "record_research", send1)
	want := []string{"confirmed", "probable", "rejected", "rejected", "confirmed", "rejected"}
	for i, x := range got["pages"].([]any) {
		if m := x.(map[string]any)["match"]; m != want[i] {
			t.Errorf("%v: %v, want %s", docs[i]["url"], m, want[i])
		}
	}
	if len(got["sources"].([]any)) != 3 || got["summary_due"] != true {
		t.Fatalf("sources: %v", got)
	}
	again := ok(w, "record_research", send1)
	var n int
	if pool.QueryRow(ctx, `SELECT count(*) FROM artist_docs WHERE artist_id = $1`, id).Scan(&n); n != 6 || again["inputs_hash"] != got["inputs_hash"] {
		t.Fatalf("sent twice: %d rows, %v %v", n, again["inputs_hash"], got["inputs_hash"])
	}
	// Not to be read for now: what it said stays. Linked without its slash it is the same page.
	busy := ok(w, "record_research", j{"year": 2027, "name": name, "docs": []j{page("https://thequietus.com/marigold", j{"names_artist": false, "http_status": 503})}})
	if x := busy["pages"].([]any)[0].(map[string]any); x["match"] != "confirmed" || busy["inputs_hash"] != got["inputs_hash"] {
		t.Errorf("busy page: %v", busy)
	}
	links(map[string]string{"http://marigold.example": "bio"})
	if pool.QueryRow(ctx, `SELECT count(*) FROM artist_docs WHERE artist_id = $1`, id).Scan(&n); n != 6 {
		t.Errorf("a slash made another page: %d", n)
	}
	// Words and names of the act's pages only, the most used first.
	src := ok(r, "artist_sources", j{"year": 2027, "name": name})
	if tags := mustJSON(src["tags"]); !strings.Contains(tags, `"tag":"motorik","weight":1`) || !strings.Contains(tags, `"tag":"clipped","weight":0.5`) || strings.Contains(tags, "brutal") {
		t.Errorf("tags: %s", tags)
	}
	if !strings.Contains(mustJSON(src["showcase_links"]), "The Velvet Comets") {
		t.Errorf("links: %v", src["showcase_links"])
	}
	if x := mustJSON(ok(r, "identity_review", j{"year": 2027})["pages_of_several_acts"]); !strings.Contains(x, "last.fm") {
		t.Errorf("identity_review: %s", x)
	}

	// The town's paper is saved as an outlet: its page is local press now.
	refused(r, "upsert_outlet", j{"domain": "x.example", "name": "X", "scope": "national"}, "sxsw-write")
	if out := ok(w, "upsert_outlet", j{"domain": "www.LeedsPaper.example", "name": "Leeds Paper", "scope": "local", "kind": "paper", "hometowns": []string{"Leeds, England", "Leeds"}}); out["pages_linked"] != float64(1) || len(out["hometowns_not_in_the_tracker"].([]any)) != 1 {
		t.Errorf("outlet: %v", out)
	}
	if out := ok(r, "outlets", j{"hometown": "Leeds, England"}); len(out["outlets"].([]any)) != 1 {
		t.Errorf("outlets: %v", out)
	}
	if x := why(); !strings.Contains(x, `"why":["summary to write"]`) {
		t.Errorf("todo after research: %s", x)
	}

	n1 := map[string]int{}
	for _, x := range ok(r, "artist_research", j{"year": 2027, "name": name})["sources"].([]any) {
		s := x.(map[string]any)
		n1[s["url"].(string)] = int(s["n"].(float64))
	}
	q, l, own := n1["https://thequietus.com/marigold"], n1["https://www.leedspaper.example/marigold"], n1["https://marigold.example/"]
	text := fmt.Sprintf("Marigold Static are a four-piece led by Zoë Marsh, who bring a loud and restless set that suits a small room late in the evening [%d]. "+
		"The songs run on clipped guitars over motorik drums, steady and dry, with little let-up between them, and The Quietus gave the record 8/10 [%d]. "+
		"Per Leeds Paper, the band played a first show at the Brudenell in 2022 [%d].", own, q, l)
	sum := func(text string, more j) j {
		a := j{"year": 2027, "name": name, "summary": text, "inputs_hash": got["inputs_hash"], "model": "test"}
		for k, v := range more {
			a[k] = v
		}
		return a
	}
	refused(r, "record_summary", sum(text, nil), "sxsw-write")
	refused(w, "record_summary", sum(text, j{"inputs_hash": "stale"}), "read them again")
	wrong := strings.Replace(text, "2022", "2002", 1)
	refused(w, "record_summary", sum(wrong, nil), "2002")

	read := func() (map[string]any, map[string]any) {
		t.Helper()
		code, _, m := get(t, srv, fmt.Sprintf("/sxsw/api/v1/artists/%d/research", id), webToken(t, nil))
		if code != 200 {
			t.Fatalf("research: %d %v", code, m)
		}
		s, _ := m["summary"].(map[string]any)
		return m, s
	}
	if _, s := read(); s != nil {
		t.Fatalf("a refused summary is stored: %v", s)
	}
	if out := ok(w, "record_summary", sum(wrong, j{"retry": true})); out["status"] != "needs_review" {
		t.Fatalf("second failure: %v", out)
	}
	if _, s := read(); s["text"] != nil || s["status"] != "needs_review" || s["problems"] != nil {
		t.Fatalf("a failed summary shows: %v", s)
	}
	if out := ok(w, "record_summary", sum(text, nil)); out["status"] != "ok" {
		t.Fatalf("summary: %v", out)
	}
	m, s := read()
	if s["status"] != "ok" || s["current"] != true || len(s["citations"].([]any)) != 3 || m["local_press"] != true || strings.Contains(mustJSON(m), "claims") ||
		!strings.Contains(s["text"].(string), "evening [1].") {
		t.Fatalf("research: %v", m)
	}
	pages := m["pages"].(map[string]any)
	for group, want := range map[string]int{"bio": 1, "national": 1, "local": 1, "label": 0} {
		if len(pages[group].([]any)) != want {
			t.Errorf("%s: %v", group, pages[group])
		}
	}
	if out := ok(w, "record_summary", sum(text, nil)); out["status"] != "unchanged" {
		t.Errorf("same claims again: %v", out)
	}
	refused(w, "record_summary", sum(wrong, j{"retry": true, "replace": true}), "2002") // the good one stays
	if x := why(); x != "" {
		t.Errorf("still due: %s", x)
	}
	exec(`UPDATE artists SET latest_release = 'Dry Cement' WHERE id = $1`, id)
	if x := why(); !strings.Contains(x, "new release") {
		t.Errorf("a new release is not due: %s", x)
	}
	exec(`UPDATE artists SET latest_release = 'Wet Cement' WHERE id = $1`, id)

	// A cited page turns out to be another act's: the summary isn't shown any more.
	ok(w, "record_research", j{"year": 2027, "name": name, "docs": []j{page("https://thequietus.com/marigold", j{"contradicts": "the Marigold Static of Ohio"})}})
	if _, s := read(); s["text"] != nil || s["status"] != "needs_review" || s["current"] != false {
		t.Errorf("shown with a rejected page: %v", s)
	}
	// Gone is gone.
	if x := ok(w, "record_research", j{"year": 2027, "name": name, "docs": []j{page("https://www.leedspaper.example/marigold", j{"http_status": 404})}}); !strings.Contains(mustJSON(x["pages"]), "rejected") {
		t.Errorf("a page that is gone: %v", x["pages"])
	}
	if code, _, _ := get(t, srv, "/sxsw/api/v1/artists/999999/research", webToken(t, nil)); code != 404 {
		t.Errorf("unknown artist: %d", code)
	}
	if out := ok(r, "query", j{"sql": "SELECT prompt FROM prompts WHERE name = 'artist_summary' AND prompt LIKE '%source once, in the first sentence%' AND prompt LIKE '%give the source''s year%'"}); !strings.Contains(fmt.Sprint(out["rows"]), "60-100 words") {
		t.Errorf("the wording rules of 00017 are not in the prompt: %v", out)
	}
	if out := ok(r, "query", j{"sql": "SELECT prompt FROM prompts WHERE name = 'artist_research' AND prompt LIKE '%read each claim again next to the page%'"}); !strings.Contains(fmt.Sprint(out["rows"]), "Call record_research once") {
		t.Errorf("the rule of 00018 is not in the prompt: %v", out)
	}
	if out := ok(r, "query", j{"sql": "SELECT count(*) FROM artist_docs, outlets, artist_summary, artist_research"}); out["rows"] == nil {
		t.Errorf("query: %v", out)
	}
}

// TestResearchPlaces is the case that failed in the first try from Claude Duet: two pages of
// an act's hometown paper, whose identities are all unsure.
func TestResearchPlaces(t *testing.T) {
	srv, pool := setup(t)
	ctx := context.Background()
	const name = "Marigold Static"
	if _, err := pool.Exec(ctx, `UPDATE artists SET hometown = 'Eau Claire, WI', country = 'USA' WHERE name = $1`, name); err != nil {
		t.Fatal(err)
	}
	w, err := connect(t, srv, token(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}}, key))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	page := func(url, place string) j {
		return j{"url": url, "kind": "feature", "names_artist": true, "anchors": []j{{"kind": "place", "value": place}, {"kind": "member", "value": "Lo Berg"}},
			"claims": []j{{"kind": "members", "text": "Lo Berg sings"}}}
	}
	out, isErr := call(t, w, "record_research", j{"year": 2027, "name": name, "docs": []j{
		page("https://volumeone.org/a", "Eau Claire, Wisconsin"), page("https://volumeone.org/b", "Eau Claire"),
		page("https://pitchfork.com/c", "Eau Claire"), page("https://pitchfork.com/d", "Eau Claire, Michigan"), page("https://eauclaire.example/e", "Eau Claire")}})
	if isErr {
		t.Fatal(out)
	}
	check := func(got []any, want ...string) {
		t.Helper()
		for i, x := range got {
			if m := x.(map[string]any)["match"]; m != want[i] {
				t.Errorf("page %d: %v, want %s", i, x, want[i])
			}
		}
	}
	check(out["pages"].([]any), "probable", "probable", "rejected", "rejected", "rejected")
	if x := mustJSON(out); !strings.Contains(x, "region expanded WI = Wisconsin") || !strings.Contains(x, "contradicts: Eau Claire, Michigan is not Eau Claire, WI") {
		t.Errorf("reasons: %s", x)
	}
	// A new hometown outlet lifts the page it already has.
	if out, isErr := call(t, w, "upsert_outlet", j{"domain": "eauclaire.example", "name": "EC", "scope": "local", "hometowns": []string{"Eau Claire, WI"}}); isErr {
		t.Fatal(out)
	}
	stored := func() (s string) {
		pool.QueryRow(ctx, `SELECT string_agg(match, ' ' ORDER BY id) FROM artist_docs`).Scan(&s)
		return s
	}
	if s := stored(); s != "probable probable rejected rejected probable" {
		t.Errorf("after the outlet: %s", s)
	}
	// Judged by older rules: put right when the server starts.
	if _, err := pool.Exec(ctx, `UPDATE artist_docs SET match = 'rejected', reasons = '{}'`); err != nil {
		t.Fatal(err)
	}
	if n, err := research.Rejudge(ctx, pool); err != nil || n != 3 || stored() != "probable probable rejected rejected probable" {
		t.Errorf("rejudge: %d %v %s", n, err, stored())
	}
}
