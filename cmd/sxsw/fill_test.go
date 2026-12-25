package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// T-31 of docver sxsw-web qa/test-plan at the API: a list made from a filter takes in
// what comes to match it, and loses nothing.
func TestListsFill(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	ann, ben := webToken(t, nil), webToken(t, jwt.MapClaims{"sub": "u2"})
	want := func(wantCode int, tok, method, path string, body any) map[string]any {
		t.Helper()
		code, m := send(t, srv, method, path, tok, body)
		if code != wantCode {
			t.Fatalf("%s %s %v: %d %v, want %d", method, path, body, code, m, wantCode)
		}
		return m
	}
	// The items in order, those marked as new with a star.
	shows := func(tok, path string) string {
		t.Helper()
		var out []string
		for _, i := range want(200, tok, "GET", path, nil)["items"].([]any) {
			i := i.(map[string]any)
			star := ""
			if i["new"] == true {
				star = "*"
			}
			out = append(out, i["name"].(string)+star)
		}
		return strings.Join(out, ",")
	}
	is := func(tok, path, w string) {
		t.Helper()
		if got := shows(tok, path); got != w {
			t.Fatalf("%s: %s, want %s", path, got, w)
		}
	}
	id := func(name string) (n int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT id FROM artists WHERE name = $1 AND year = 2027`, name).Scan(&n); err != nil {
			t.Fatal(name, err)
		}
		return n
	}
	// The person's list with this id, as the home page has it.
	brief := func(tok string, id any) map[string]any {
		t.Helper()
		for _, l := range want(200, tok, "GET", "/me/lists", nil)["lists"].([]any) {
			if l := l.(map[string]any); l["id"] == id {
				return l
			}
		}
		t.Fatalf("list %v is not there", id)
		return nil
	}

	// Made by this version, and one stored before it.
	made := want(201, ann, "POST", "/me/lists", j{"year": 2027, "mode": "music",
		"filter": j{"picks": []j{{"genre": "Rock"}, {"listed": "post-punk"}}}})["id"]
	list := fmt.Sprintf("/me/lists/%v", made)
	is(ann, list, "Dana Both,Bram Punk,Ada Post,Finn Rock")
	if l := brief(ann, made); l["name"] != "Music 2027: Rock or post-punk" || mustJSON(l["filter"]) != `{"picks":[{"genre":"Rock"},{"listed":"post-punk"}]}` || l["fixed"] != false {
		t.Fatalf("list: %v", l)
	}
	exec(`INSERT INTO lists (sub, year, mode, name, filter) VALUES ('u1', 2027, 'music', 'Old', '{"genre": "post-punk", "listed": true, "removed": [` + fmt.Sprint(id("Dana Both")) + `]}')`)
	var old int64
	if err := pool.QueryRow(ctx, `SELECT max(id) FROM lists`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	is(ann, fmt.Sprintf("/me/lists/%d", old), "Bram Punk*")

	// Two that fit come in at the end, by listeners; the order made by hand, the place and
	// when it was used last stay. What was taken out stays out.
	order := []int64{id("Finn Rock"), id("Ada Post"), id("Dana Both")}
	want(204, ann, "PATCH", list, j{"remove": []int64{id("Bram Punk")}, "order": order, "position": order[1]})
	before := brief(ann, made)
	exec(`INSERT INTO artists (year, name, genre) VALUES (2027, 'Kit Small', 'Post-Punk'), (2027, 'Lou Big', 'post-punk / folk'), (2027, 'Moe Folk', 'Folk')`)
	exec(`INSERT INTO artist_stats (artist_id, source, listeners) VALUES ($1, 'lastfm', 9000)`, id("Lou Big"))
	after := brief(ann, made)
	if after["count"].(float64) != 5 || after["arrived"].(float64) != 2 || after["updated"] != before["updated"] || after["opened"] != before["opened"] || after["position"] != before["position"] {
		t.Fatalf("after two came in: %v, before: %v", after, before)
	}
	is(ann, list, "Finn Rock,Ada Post,Dana Both,Lou Big*,Kit Small*")

	// A phone that doesn't know of them sends its order: they stay at the end. One that
	// lacks anything else, or has it twice, is refused as before.
	want(204, ann, "PATCH", list, j{"order": []int64{order[2], order[0], order[1]}})
	is(ann, list, "Dana Both,Finn Rock,Ada Post,Lou Big*,Kit Small*")
	want(409, ann, "PATCH", list, j{"order": order[1:]})
	want(409, ann, "PATCH", list, j{"order": append([]int64{order[0]}, order...)})
	want(204, ann, "PATCH", list, j{"order": []int64{id("Kit Small"), order[0], order[1], order[2]}})
	is(ann, list, "Kit Small*,Finn Rock,Ada Post,Dana Both,Lou Big*")

	// No longer new when it is rated, or after two weeks.
	want(200, ann, "PUT", fmt.Sprintf("/me/ratings/artist/%d", id("Kit Small")), j{"triage": "maybe"})
	is(ann, list, "Kit Small,Finn Rock,Ada Post,Dana Both,Lou Big*")
	exec(`UPDATE list_items SET added = now() - interval '15 days' WHERE list_id = $1`, made)
	is(ann, list, "Kit Small,Finn Rock,Ada Post,Dana Both,Lou Big")
	if l := brief(ann, made); l["arrived"].(float64) != 0 || l["rated"].(float64) != 1 {
		t.Fatalf("arrived: %v", l)
	}

	// A corrected genre takes nothing out, and a list from no filter takes nothing in.
	exec(`UPDATE artists SET genre = 'Jazz' WHERE name = 'Lou Big'`)
	is(ann, list, "Kit Small,Finn Rock,Ada Post,Dana Both,Lou Big")

	// Shared: opened by both at once, an act is in it once, and new for each of them.
	want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
	want(204, ben, "POST", "/me/crew/join", j{"token": want(201, ann, "POST", "/me/crew/invites", nil)["token"], "as": "Ben"})
	want(204, ann, "PATCH", list, j{"shared": true})
	waiting := want(201, ben, "POST", "/me/together/waiting", j{"year": 2027, "mode": "music"})["id"]
	exec(`INSERT INTO artists (year, name, genre) VALUES (2027, 'Nia Late', 'post-punk')`)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			path := list
			if i%3 == 0 {
				path = "/me/lists"
			}
			if code, m := send(t, srv, "GET", path, []string{ann, ben}[i%2], nil); code != 200 {
				t.Errorf("GET %s: %d %v", path, code, m)
			}
		})
	}
	wg.Wait()
	is(ann, list, "Kit Small,Finn Rock,Ada Post,Dana Both,Lou Big,Nia Late*")
	want(200, ann, "PUT", fmt.Sprintf("/me/ratings/artist/%d", id("Nia Late")), j{"triage": "must"})
	is(ann, list, "Kit Small,Finn Rock,Ada Post,Dana Both,Lou Big,Nia Late")
	is(ben, list, "Kit Small,Finn Rock,Ada Post,Dana Both,Lou Big,Nia Late*")
	if l := brief(ben, waiting); l["fixed"] != true || l["count"].(float64) != 1 {
		t.Fatalf("a list from no filter: %v", l)
	}

	// The MCP tool only reads: it says what would come in.
	exec(`INSERT INTO artists (year, name, genre) VALUES (2027, 'Oz Last', 'post-punk')`)
	s, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 2 {
		out, bad := call(t, s, "my_lists", j{"list_id": made})
		if n := out["new"].([]any); bad || len(n) != 1 || n[0].(map[string]any)["name"] != "Oz Last" || out["count"].(float64) != 6 {
			t.Fatalf("my_lists: %v", out)
		}
	}
}
