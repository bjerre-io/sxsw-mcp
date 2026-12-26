package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// send makes a request with a JSON body as the person of the token.
func send(t *testing.T, srv *httptest.Server, method, path, tok string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	if s, ok := body.(string); ok {
		b = []byte(s)
	}
	req, _ := http.NewRequest(method, srv.URL+apiV1+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s %s: %d %q", method, path, res.StatusCode, raw)
		}
	}
	if cc := res.Header.Get("Cache-Control"); res.StatusCode == 200 && !strings.Contains(cc, "no-store") {
		t.Errorf("%s %s: Cache-Control %q", method, path, cc)
	}
	return res.StatusCode, m
}

type j = map[string]any

func TestMyLists(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	me, other := webToken(t, nil), webToken(t, jwt.MapClaims{"sub": "u2"})
	want := func(wantCode int, tok, method, path string, body any) map[string]any {
		t.Helper()
		code, m := send(t, srv, method, path, tok, body)
		if code != wantCode {
			t.Fatalf("%s %s %v: %d %v, want %d", method, path, body, code, m, wantCode)
		}
		return m
	}
	ids := func(m map[string]any, key string) (out []int64) {
		for _, i := range m[key].([]any) {
			out = append(out, int64(i.(map[string]any)["id"].(float64)))
		}
		return out
	}

	// Unrated first in a new list: the act with the most listeners is rated, so last.
	all := want(200, me, "GET", "/items?year=2027&mode=music", nil)
	dana := ids(all, "items")[0]
	want(200, me, "PUT", fmt.Sprintf("/me/ratings/artist/%d", dana), j{"triage": "must"})

	made := want(201, me, "POST", "/me/lists", j{"year": 2027, "mode": "music", "sub": "u2"})
	list := fmt.Sprintf("/me/lists/%v", made["id"])
	l := want(200, me, "GET", list, nil)
	if itemNames(l) != "Bram Punk,Ada Post,Cleo Nothing,Ezra Blank,Finn Rock,Dana Both" || l["name"] != "Music 2027" ||
		l["rated"].(float64) != 1 || l["position"] != nil || len(l["new"].([]any)) != 0 {
		t.Fatalf("new list: %s", mustJSON(l))
	}
	if ls := want(200, other, "GET", "/me/lists", nil)["lists"].([]any); len(ls) != 0 {
		t.Fatalf("sub in the body made a list for someone else: %v", ls)
	}

	// Another person's list looks like none, whatever is tried on it.
	x := ids(l, "items")
	for _, c := range []struct {
		method string
		body   any
	}{{"GET", nil}, {"PATCH", j{"name": "mine now"}}, {"PATCH", j{"position": x[0], "sub": "u1"}}, {"PATCH", j{"remove": x[:1]}}} {
		want(404, other, c.method, list, c.body)
		if a, b := want(404, other, c.method, list, c.body), want(404, other, c.method, "/me/lists/99999", c.body); mustJSON(a) != mustJSON(b) {
			t.Errorf("%s tells another's list from none: %v %v", c.method, a, b)
		}
	}

	// Reorder: the whole list, once each.
	turned := []int64{x[5], x[4], x[3], x[2], x[1], x[0]}
	want(204, me, "PATCH", list, j{"order": turned})
	if got := ids(want(200, me, "GET", list, nil), "items"); mustJSON(got) != mustJSON(turned) {
		t.Fatalf("order: %v, want %v", got, turned)
	}
	for name, order := range map[string][]int64{
		"missing one": turned[1:], "unknown one": append([]int64{99999}, turned[1:]...),
		"one more": append([]int64{99999}, turned...), "one twice": append([]int64{turned[1]}, turned[1:]...), "empty": {},
	} {
		if m := want(409, me, "PATCH", list, j{"order": order, "name": "half done"}); m["error"] != "conflict" {
			t.Errorf("%s: %v", name, m)
		}
	}
	if l = want(200, me, "GET", list, nil); mustJSON(ids(l, "items")) != mustJSON(turned) || l["name"] != "Music 2027" {
		t.Fatalf("a refused change left something behind: %s", mustJSON(l))
	}

	// The place in the list, and what removing does to it.
	want(204, me, "PATCH", list, j{"position": turned[2]})
	if l = want(200, me, "GET", list, nil); l["position"].(float64) != float64(turned[2]) || l["index"].(float64) != 3 {
		t.Fatalf("position: %v %v", l["position"], l["index"])
	}
	want(409, me, "PATCH", list, j{"position": 99999})
	want(204, me, "PATCH", list, j{"remove": turned[2:4]})
	if l = want(200, me, "GET", list, nil); l["count"].(float64) != 4 || l["position"].(float64) != float64(turned[4]) || l["index"].(float64) != 3 {
		t.Fatalf("after removing the item I was on: %s", mustJSON(l))
	}
	if len(l["new"].([]any)) != 0 {
		t.Fatalf("removed items are offered again: %v", l["new"])
	}
	want(204, me, "PATCH", list, j{"remove": turned[4:]})
	if l = want(200, me, "GET", list, nil); l["index"].(float64) != 2 {
		t.Fatalf("after removing the end: %v", l["index"])
	}

	// An act announced later comes in at the end; one taken out can be put back.
	if _, err := pool.Exec(context.Background(), `INSERT INTO artists (year, name) VALUES (2027, 'Gus New'), (2026, 'Old New')`); err != nil {
		t.Fatal(err)
	}
	l = want(200, me, "GET", list, nil)
	if itemNames(l) != "Dana Both,Finn Rock,Gus New" || l["count"].(float64) != 3 || len(l["new"].([]any)) != 0 {
		t.Fatalf("an act announced later: %s", mustJSON(l))
	}
	want(204, me, "PATCH", list, j{"add": []int64{turned[2]}})
	l = want(200, me, "GET", list, nil)
	if got := ids(l, "items"); len(got) != 4 || got[0] != turned[0] || got[3] != turned[2] || len(l["new"].([]any)) != 0 {
		t.Fatalf("after adding: %s", mustJSON(l))
	}
	var lastYear, film int64
	pool.QueryRow(context.Background(), `SELECT id FROM artists WHERE name = 'Last Year'`).Scan(&lastYear)
	pool.QueryRow(context.Background(), `SELECT max(id) FROM artists`).Scan(&film)
	want(400, me, "PATCH", list, j{"add": []int64{lastYear}})
	want(400, me, "PATCH", list, j{"add": []int64{film + 50}})

	// A second list, by its filter; the last used comes first.
	second := want(201, me, "POST", "/me/lists", j{"year": 2027, "mode": "speakers", "filter": j{"genre": "AI"}, "name": " Robots "})
	names := func() string {
		var out []string
		for _, l := range want(200, me, "GET", "/me/lists", nil)["lists"].([]any) {
			out = append(out, l.(map[string]any)["name"].(string))
		}
		return strings.Join(out, ",")
	}
	if got := names(); got != "Robots,Music 2027" {
		t.Fatalf("lists: %s", got)
	}
	want(204, me, "PATCH", list, j{"position": turned[0]})
	want(204, me, "PATCH", list, j{"name": "Friday"})
	if got := names(); got != "Friday,Robots" {
		t.Fatalf("lists after opening the first: %s", got)
	}
	if s := want(200, me, "GET", fmt.Sprintf("/me/lists/%v", second["id"]), nil); itemNames(s) != "Gail Robot" || s["mode"] != "speakers" {
		t.Fatalf("second: %v", s)
	}

	for _, bad := range []any{j{}, j{"year": 2027}, j{"mode": "music"}, j{"year": 2027, "mode": "music", "filter": j{"q": "zzz"}},
		j{"year": 2027, "mode": "music", "name": strings.Repeat("a", 201)}, j{"year": 2027, "mode": "films", "filter": j{"style": "x"}}, "not json", "[]"} {
		want(400, me, "POST", "/me/lists", bad)
	}
	for _, bad := range []any{j{}, j{"sub": "u2"}, j{"name": " "}, j{"order": "x"}} {
		want(400, me, "PATCH", list, bad)
	}
	// Deleting: only one's own, for good, and the ratings stay.
	want(404, other, "DELETE", list, nil)
	want(200, me, "GET", list, nil)
	want(204, me, "DELETE", list, nil)
	want(404, me, "GET", list, nil)
	want(404, me, "DELETE", list, nil)
	want(400, me, "DELETE", "/me/lists/x", nil)
	if ls := want(200, me, "GET", "/me/lists", nil)["lists"].([]any); len(ls) != 1 || ls[0].(map[string]any)["id"] != second["id"] {
		t.Errorf("lists after deleting one: %v", ls)
	}
	if rs := want(200, me, "GET", "/me/ratings", nil)["ratings"].([]any); len(rs) == 0 {
		t.Error("the ratings went with the list")
	}

	want(401, "", "GET", "/me/lists", nil)
	want(401, token(t, nil, key), "GET", "/me/lists", nil) // T-1: a token from another client
	if code, _ := send(t, srv, "GET", "/me/lists", webToken(t, jwt.MapClaims{"groups": []string{"other"}}), nil); code != 403 {
		t.Errorf("outside the group: %d", code)
	}
}

func TestMyRatings(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	me, other := webToken(t, nil), webToken(t, jwt.MapClaims{"sub": "u2"})
	id := func(sql string) (n int64) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ada, last := id(`SELECT id FROM artists WHERE name = 'Ada Post'`), id(`SELECT id FROM artists WHERE name = 'Last Year'`)
	film := id(`SELECT id FROM films WHERE title = 'Tin Rivers'`)
	path := fmt.Sprintf("/me/ratings/artist/%d", ada)
	shown := func(tok string) any {
		t.Helper()
		_, m := send(t, srv, "GET", "/items?year=2027&mode=music&q=Ada", tok, nil)
		return m["items"].([]any)[0].(map[string]any)["rating"]
	}

	// T-9: must with stars and a note, then maybe, then cleared.
	code, r := send(t, srv, "PUT", path, me, j{"triage": "must", "stars": 4, "note": " see twice ", "sub": "u2"})
	if code != 200 || r["triage"] != "must" || r["stars"].(float64) != 4 || r["note"] != "see twice" {
		t.Fatalf("rate: %d %v", code, r)
	}
	if got := shown(me).(map[string]any); got["triage"] != "must" || got["note"] != "see twice" {
		t.Fatalf("shown to me: %v", got)
	}
	if got := shown(other); got != nil {
		t.Fatalf("another person sees my rating: %v", got)
	}
	send(t, srv, "PUT", path, other, j{"triage": "skip"})
	if code, r = send(t, srv, "PUT", path, me, j{"triage": "maybe", "note": " "}); code != 200 || r["stars"] != nil || r["note"] != nil {
		t.Fatalf("rate again: %d %v", code, r)
	}
	send(t, srv, "PUT", fmt.Sprintf("/me/ratings/artist/%d", last), me, j{"triage": "must"})
	send(t, srv, "PUT", fmt.Sprintf("/me/ratings/film/%d", film), me, j{"triage": "must", "stars": 5})

	list := func(tok, query string) string {
		t.Helper()
		code, m := send(t, srv, "GET", "/me/ratings"+query, tok, nil)
		if code != 200 {
			t.Fatalf("ratings%s: %d %v", query, code, m)
		}
		var out []string
		for _, r := range m["ratings"].([]any) {
			r := r.(map[string]any)
			out = append(out, fmt.Sprintf("%v %v", r["name"], r["triage"]))
		}
		return strings.Join(out, ",")
	}
	for query, want := range map[string]string{
		"":                       "Tin Rivers must,Last Year must,Ada Post maybe",
		"?year=2027":             "Tin Rivers must,Ada Post maybe",
		"?year=2027&kind=artist": "Ada Post maybe",
		"?kind=speaker":          "",
	} {
		if got := list(me, query); got != want {
			t.Errorf("ratings%s: %q, want %q", query, got, want)
		}
	}
	if got := list(other, "?sub=u1"); got != "Ada Post skip" {
		t.Errorf("the other person's ratings: %q", got)
	}

	// The same over MCP, for the person of that token; the query tool can't read them.
	s, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out, isErr := call(t, s, "my_ratings", j{"triage": "must"})
	if rs := out["ratings"]; isErr || len(rs.([]any)) != 2 {
		t.Fatalf("my_ratings: %v", out)
	}
	send(t, srv, "POST", "/me/lists", me, j{"year": 2027, "mode": "films"})
	send(t, srv, "POST", "/me/lists", other, j{"year": 2027, "mode": "music"})
	out, _ = call(t, s, "my_lists", j{})
	ls := out["lists"].([]any)
	if len(ls) != 1 || ls[0].(map[string]any)["name"] != "Films 2027" {
		t.Fatalf("my_lists: %v", out)
	}
	if out, _ = call(t, s, "my_lists", j{"list_id": ls[0].(map[string]any)["id"]}); len(out["items"].([]any)) != 3 {
		t.Fatalf("my_lists one: %v", out)
	}
	if out, isErr = call(t, s, "my_lists", j{"list_id": id(`SELECT id FROM lists WHERE sub = 'u2'`)}); !isErr {
		t.Fatalf("my_lists shows another person's list: %v", out)
	}
	// Nor by leaving the role, or by asking for a table's rows as a text.
	for _, sql := range []string{
		`SELECT set_config('role', 'none', true) AS a, query_to_xml('SELECT * FROM ratings', true, true, '')::text AS b`,
		`SELECT set_config('role', 'sxsw', true) AS a, query_to_xml('SELECT * FROM ratings', true, true, '')::text AS b`,
		`SELECT set_config('session_authorization', 'sxsw', true) AS a, query_to_xml('SELECT * FROM tvs', true, true, '')::text AS b`,
		`SELECT table_to_xml('ratings', true, true, '')::text AS b`,
	} {
		if out, isErr := call(t, s, "query", j{"sql": sql}); !isErr || !strings.Contains(out["error"].(string), "permission denied") {
			t.Errorf("%s: %v", sql, out)
		}
	}
	// What a query sets is gone for the next.
	call(t, s, "query", j{"sql": "SELECT set_config('search_path', 'nowhere', false), pg_advisory_lock(1)::text"})
	if out, isErr := call(t, s, "query", j{"sql": "SELECT count(*) AS n FROM artists"}); isErr {
		t.Errorf("a query's settings stay: %v", out)
	}
	var held int
	for range 100 { // its connection is closed in the background
		pool.QueryRow(context.Background(), "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'").Scan(&held)
		if held == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if held != 0 {
		t.Error("a query's lock stays")
	}
	for _, table := range []string{"ratings", "lists", "list_items", "list_positions", "crews", "crew_members", "crew_invites", "crew_decisions", "crew_sessions", "tvs"} {
		if out, isErr := call(t, s, "query", j{"sql": "SELECT * FROM " + table}); !isErr || !strings.Contains(out["error"].(string), "permission denied") {
			t.Errorf("query reads %s: %v", table, out)
		}
	}

	if code, _ := send(t, srv, "DELETE", path, me, nil); code != 204 {
		t.Fatalf("clear: %d", code)
	}
	if code, _ := send(t, srv, "DELETE", path, me, nil); code != 204 || shown(me) != nil || shown(other) == nil {
		t.Fatalf("clear: %d, mine %v, the other's %v", code, shown(me), shown(other))
	}

	for path, c := range map[string]struct {
		body any
		want int
	}{
		path + "?a":                 {j{"triage": "love"}, 400},
		path + "?e":                 {j{"triage": nil, "note": " "}, 400},
		path + "?b":                 {j{"triage": "must", "stars": 6}, 400},
		path + "?c":                 {j{"triage": "must", "stars": 0}, 400},
		path + "?d":                 {j{"triage": "must", "note": strings.Repeat("a", 4001)}, 400},
		"/me/ratings/artist/999999": {j{"triage": "must"}, 404},
		"/me/ratings/party/1":       {j{"triage": "must"}, 400},
		fmt.Sprintf("/me/ratings/artist/x%d", ada): {j{"triage": "must"}, 400},
	} {
		if code, m := send(t, srv, "PUT", path, me, c.body); code != c.want {
			t.Errorf("PUT %s %v: %d %v, want %d", path, c.body, code, m, c.want)
		}
	}
	if code, _ := send(t, srv, "PUT", path, "", j{"triage": "must"}); code != 401 {
		t.Errorf("no token: %d", code)
	}
}
