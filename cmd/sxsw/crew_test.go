package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// TestCrew: making, inviting, joining and leaving a crew (T-17's first half), and lists
// shared with it (T-20). The people are u1 (Ann), u2 (Ben), u3 (Cy) and u4 (Di).
func TestCrew(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	ctx := context.Background()
	who := func(sub string) string { return webToken(t, jwt.MapClaims{"sub": sub}) }
	ann, ben, cy, di := who("u1"), who("u2"), who("u3"), who("u4")
	want := func(code int, tok, method, path string, body any) map[string]any {
		t.Helper()
		got, m := send(t, srv, method, path, tok, body)
		if got != code {
			t.Fatalf("%s %s %v: %d %v, want %d", method, path, body, got, m, code)
		}
		return m
	}
	crew := func(tok string) string { // "Us: Ann, Ben* (1)", * is who asks
		t.Helper()
		c, _ := want(200, tok, "GET", "/me/crew", nil)["crew"].(map[string]any)
		if c == nil {
			return "none"
		}
		var names []string
		for _, m := range c["members"].([]any) {
			m := m.(map[string]any)
			if len(m) != 3 {
				t.Errorf("a member shows more than name, you and joined: %v", m)
			}
			n := m["name"].(string)
			if m["you"].(bool) {
				n += "*"
			}
			names = append(names, n)
		}
		return fmt.Sprintf("%v: %s (%v)", c["name"], strings.Join(names, ", "), c["invites"])
	}
	is := func(tok, w string) {
		t.Helper()
		if got := crew(tok); got != w {
			t.Fatalf("crew: %q, want %q", got, w)
		}
	}
	invite := func(tok string) string {
		t.Helper()
		return want(201, tok, "POST", "/me/crew/invites", nil)["token"].(string)
	}

	// Without a crew there is nothing to invite to, share with or leave.
	is(ann, "none")
	want(409, ann, "POST", "/me/crew/invites", nil)
	want(409, ann, "DELETE", "/me/crew", nil)
	made := want(201, ann, "POST", "/me/lists", j{"year": 2027, "mode": "music"})
	list := fmt.Sprintf("/me/lists/%v", made["id"])
	want(409, ann, "PATCH", list, j{"shared": true})
	want(404, ben, "PATCH", list, j{"shared": true})

	for _, bad := range []any{j{}, j{"name": "Us"}, j{"as": "Ann"}, j{"name": " ", "as": "Ann"}, j{"name": "Us", "as": strings.Repeat("a", 61)}, "[]"} {
		want(400, ann, "POST", "/me/crew", bad)
	}
	want(204, ann, "POST", "/me/crew", j{"name": " Us ", "as": "Ann", "sub": "u2"})
	want(409, ann, "POST", "/me/crew", j{"name": "More", "as": "Ann"})
	is(ann, "Us: Ann* (0)")
	is(ben, "none")

	// Inviting: looking uses nothing up, joining does, and only its hash is kept.
	tok := invite(ann)
	v := want(200, ben, "POST", "/me/crew/look", j{"token": tok})
	if v["crew"] != "Us" || v["from"] != "Ann" || mustJSON(v["members"]) != `["Ann"]` || v["expires"] == nil || len(v) != 4 {
		t.Fatalf("look: %v", v)
	}
	var kept string
	pool.QueryRow(ctx, `SELECT crew_invites::text FROM crew_invites`).Scan(&kept)
	if kept == "" || strings.Contains(kept, tok) || strings.Contains(kept, fmt.Sprintf("%x", tok)) {
		t.Fatalf("the token is stored: %s", kept)
	}
	is(ann, "Us: Ann* (1)")
	want(400, ben, "POST", "/me/crew/join", j{"token": tok, "as": ""})
	want(204, ben, "POST", "/me/crew/join", j{"token": tok, "as": "Ben"})
	is(ben, "Us: Ann, Ben* (0)")

	// Used, unknown, expired and withdrawn all look the same.
	old, gone := invite(ann), invite(ben)
	if _, err := pool.Exec(ctx, `UPDATE crew_invites SET expires = now() - interval '1 second' WHERE used_at IS NULL AND created_by = 'u1'`); err != nil {
		t.Fatal(err)
	}
	want(200, cy, "POST", "/me/crew/look", j{"token": gone})
	want(204, ann, "DELETE", "/me/crew/invites", nil)
	refused := mustJSON(want(404, cy, "POST", "/me/crew/look", j{"token": "nonsense"}))
	for name, tok := range map[string]string{"used": tok, "expired": old, "withdrawn": gone, "empty": ""} {
		if a, b := want(404, cy, "POST", "/me/crew/look", j{"token": tok}), want(404, cy, "POST", "/me/crew/join", j{"token": tok, "as": "Cy"}); mustJSON(a) != refused || mustJSON(b) != refused {
			t.Errorf("%s: %v %v", name, a, b)
		}
	}
	is(cy, "none")

	// Somebody in a crew can't join another, and doesn't use the invite up trying.
	tok = invite(ann)
	want(409, ben, "POST", "/me/crew/join", j{"token": tok, "as": "Ben"})
	// Two people with one link at the same time: one gets in.
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, p := range []string{cy, di} {
		wg.Go(func() { codes[i], _ = send(t, srv, "POST", "/me/crew/join", p, j{"token": tok, "as": "New"}) })
	}
	wg.Wait()
	if codes[0]+codes[1] != 204+404 {
		t.Fatalf("one link, two people: %v", codes)
	}
	for i, p := range []string{cy, di} {
		if codes[i] == 204 {
			want(204, p, "DELETE", "/me/crew", nil)
		}
	}
	for range 10 {
		invite(ann)
	}
	want(409, ben, "POST", "/me/crew/invites", nil)
	want(204, ben, "DELETE", "/me/crew/invites", nil)

	// A list is private until its owner shares it.
	ids := func(l map[string]any) (out []int64) {
		for _, i := range l["items"].([]any) {
			out = append(out, int64(i.(map[string]any)["id"].(float64)))
		}
		return out
	}
	want(404, ben, "GET", list, nil)
	want(204, ann, "PATCH", list, j{"shared": true})
	x := ids(want(200, ann, "GET", list, nil))
	want(200, ann, "PUT", fmt.Sprintf("/me/ratings/artist/%d", x[0]), j{"triage": "must", "stars": 5, "note": "only mine"})
	want(204, ann, "PATCH", list, j{"position": x[3]})
	l := want(200, ben, "GET", list, nil)
	if l["mine"] != false || l["shared"] != true || l["by"] != "Ann" || l["position"] != nil || l["rated"].(float64) != 0 {
		t.Fatalf("shared list for Ben: %s", mustJSON(l))
	}
	if s := mustJSON(l); strings.Contains(s, "must") || strings.Contains(s, "only mine") || strings.Contains(s, "u1") {
		t.Fatalf("Ben's view of the list has Ann's rating or subject: %s", s)
	}
	if ls := want(200, ben, "GET", "/me/lists", nil)["lists"].([]any); len(ls) != 1 {
		t.Fatalf("Ben's lists: %v", ls)
	}
	want(404, di, "GET", list, nil)

	// Same items and order for both, own place each.
	turned := append([]int64{x[len(x)-1]}, x[:len(x)-1]...)
	want(204, ben, "PATCH", list, j{"order": turned, "position": x[1]})
	l = want(200, ann, "GET", list, nil)
	if mustJSON(ids(l)) != mustJSON(turned) || int64(l["position"].(float64)) != x[3] || l["rated"].(float64) != 1 || l["mine"] != true {
		t.Fatalf("Ann's after Ben moved one: %s", mustJSON(l))
	}
	if l = want(200, ben, "GET", list, nil); int64(l["position"].(float64)) != x[1] {
		t.Fatalf("Ben's place: %v", l["position"])
	}
	// Deleting and sharing are the owner's.
	want(403, ben, "DELETE", list, nil)
	want(403, ben, "PATCH", list, j{"shared": false})
	want(403, ben, "PATCH", list, j{"shared": true, "name": "half done"})
	if l = want(200, ann, "GET", list, nil); l["name"] != "Music 2027" {
		t.Fatalf("a refused change left something behind: %v", l["name"])
	}
	want(204, ann, "PATCH", list, j{"shared": false})
	want(404, ben, "GET", list, nil)
	want(404, ben, "PATCH", list, j{"position": x[0]})

	// Leaving ends the sharing at once, both ways, and the links the person sent.
	bens := fmt.Sprintf("/me/lists/%v", want(201, ben, "POST", "/me/lists", j{"year": 2027, "mode": "films"})["id"])
	want(204, ben, "PATCH", bens, j{"shared": true})
	want(204, ann, "PATCH", list, j{"shared": true})
	want(200, ann, "GET", bens, nil)
	tok = invite(ben)
	want(204, ben, "DELETE", "/me/crew", nil)
	want(404, ben, "GET", list, nil)
	want(404, ann, "GET", bens, nil)
	want(404, cy, "POST", "/me/crew/look", j{"token": tok})
	if l = want(200, ben, "GET", bens, nil); l["shared"] != false || l["by"] != nil {
		t.Fatalf("Ben's own list after leaving: %s", mustJSON(l))
	}
	is(ann, "Us: Ann* (0)")
	// The one who made it can leave too; the last one ends it.
	want(204, ben, "POST", "/me/crew/join", j{"token": invite(ann), "as": "Benny"})
	want(204, ann, "DELETE", "/me/crew", nil)
	is(ben, "Us: Benny* (0)")
	want(204, ben, "DELETE", "/me/crew", nil)
	var left int
	pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM crews) + (SELECT count(*) FROM crew_invites)`).Scan(&left)
	if left != 0 {
		t.Errorf("%d crews and invites left", left)
	}
	want(200, ann, "GET", list, nil)

	// Sharing and leaving at the same time: never an error, never left shared.
	for range 5 {
		want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
		var a, b int
		wg.Go(func() { a, _ = send(t, srv, "PATCH", list, ann, j{"shared": true}) })
		wg.Go(func() { b, _ = send(t, srv, "DELETE", "/me/crew", ann, nil) })
		wg.Wait()
		if l = want(200, ann, "GET", list, nil); (a != 204 && a != 409) || b != 204 || l["shared"] != false {
			t.Fatalf("share %d, leave %d, shared %v", a, b, l["shared"])
		}
	}

	want(401, "", "GET", "/me/crew", nil)
	s, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, table := range []string{"crews", "crew_members", "crew_invites"} {
		if out, isErr := call(t, s, "query", j{"sql": "SELECT * FROM " + table}); !isErr || !strings.Contains(out["error"].(string), "permission denied") {
			t.Errorf("query reads %s: %v", table, out)
		}
	}
}
