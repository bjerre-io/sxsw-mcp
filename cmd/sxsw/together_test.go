package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// TestTogether: T-18 and T-19 at the API, and that no route tells what another member
// thinks of an item before the person has rated it.
func TestTogether(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	who := func(sub string) string { return webToken(t, jwt.MapClaims{"sub": sub}) }
	ann, ben, cy := who("u1"), who("u2"), who("u3")
	want := func(code int, tok, method, path string, body any) map[string]any {
		t.Helper()
		got, m := send(t, srv, method, path, tok, body)
		if got != code {
			t.Fatalf("%s %s %v: %d %v, want %d", method, path, body, got, m, code)
		}
		return m
	}
	id := map[string]int64{}
	for _, i := range want(200, ann, "GET", "/items?year=2027&mode=music", nil)["items"].([]any) {
		i := i.(map[string]any)
		id[i["name"].(string)] = int64(i["id"].(float64))
	}
	path := func(what, name string) string { return fmt.Sprintf("/me/%s/artist/%d", what, id[name]) }
	rate := func(tok, name, triage string) map[string]any {
		t.Helper()
		return want(200, tok, "PUT", path("ratings", name), j{"triage": triage})
	}
	const view = "/me/together?year=2027&mode=music"
	see := func(tok string) string { // "agreed Ada Post 2 must; ..."
		t.Helper()
		var out []string
		for _, i := range want(200, tok, "GET", view, nil)["items"].([]any) {
			i := i.(map[string]any)
			s := fmt.Sprintf("%v %v %v %v", i["group"], i["name"], i["average"], i["result"])
			if d, _ := i["decision"].(map[string]any); d != nil && d["changed"].(bool) {
				s += " changed"
			}
			out = append(out, strings.ReplaceAll(s, "<nil>", "-"))
		}
		return strings.Join(out, "; ")
	}
	sees := func(tok, w string) {
		t.Helper()
		if got := see(tok); got != w {
			t.Fatalf("together:\n%s\nwant\n%s", got, w)
		}
	}

	// Alone: no crew, no view.
	want(409, ann, "GET", view, nil)
	want(409, ann, "PUT", path("crew/decisions", "Ada Post"), j{"triage": "must"})
	if r := rate(ann, "Ada Post", "must"); r["crew"] != nil {
		t.Fatalf("a crew from nowhere: %v", r)
	}
	if m := want(200, ann, "GET", path("crew/ratings", "Ada Post"), nil); m["crew"] != nil {
		t.Fatalf("a crew from nowhere: %v", m)
	}
	want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
	join := func(tok, as string) {
		t.Helper()
		want(204, tok, "POST", "/me/crew/join", j{"token": want(201, ann, "POST", "/me/crew/invites", nil)["token"], "as": as})
	}
	join(ben, "Ben")

	// Before Ben has rated: only that Ann has, on every route he can ask.
	want(200, ann, "PUT", path("ratings", "Ada Post"), j{"triage": "must", "stars": 5, "note": "zzsecret", "note_shared": true})
	rate(ann, "Bram Punk", "must")
	rate(ann, "Cleo Nothing", "skip")
	rate(ann, "Finn Rock", "must")
	list := fmt.Sprintf("/me/lists/%v", want(201, ann, "POST", "/me/lists", j{"year": 2027, "mode": "music"})["id"])
	want(204, ann, "PATCH", list, j{"shared": true})
	for _, p := range []string{view, list, "/me/lists", "/me/ratings", "/me/crew", "/items?year=2027&mode=music", path("crew/ratings", "Ada Post"),
		fmt.Sprintf("/artists/%d", id["Ada Post"])} {
		_, _, m := get(t, srv, apiV1+p, ben)
		s := mustJSON(m)
		for _, tell := range []string{`"must"`, `"skip"`, "zzsecret", `"stars":5`, `"average":2`, `"average":0`, `"result":"`} {
			if strings.Contains(s, tell) {
				t.Errorf("%s tells Ben %s: %s", p, tell, s)
			}
		}
	}
	c := want(200, ben, "GET", path("crew/ratings", "Ada Post"), nil)["crew"].(map[string]any)
	if a := c["ratings"].([]any)[0].(map[string]any); a["name"] != "Ann" || a["rated"] != true || a["you"] != false || a["triage"] != nil || c["for_you"] != true {
		t.Fatalf("Ben before rating: %s", mustJSON(c))
	}
	sees(ben, "waiting Ada Post - -; waiting Bram Punk - -; waiting Cleo Nothing - -; waiting Finn Rock - -")
	sees(ann, "waiting Ada Post - -; waiting Bram Punk - -; waiting Cleo Nothing - -; waiting Finn Rock - -")

	// What waits for him, as a list of its own, which is offered nothing more.
	waiting := func() string {
		t.Helper()
		return fmt.Sprintf("/me/lists/%v", want(201, ben, "POST", "/me/together/waiting", j{"year": 2027, "mode": "music"})["id"])
	}
	wl := waiting()
	w := want(200, ben, "GET", wl, nil)
	if itemNames(w) != "Ada Post,Bram Punk,Cleo Nothing,Finn Rock" || w["name"] != "Waiting for me: Music 2027" || len(w["new"].([]any)) != 0 {
		t.Fatalf("waiting list: %s", mustJSON(w))
	}
	want(400, ann, "POST", "/me/together/waiting", j{"year": 2027, "mode": "music"})

	// Asked again it is the same list, brought up to date: what he rated goes, what is new
	// comes last, his own order stays, and it starts at the first.
	x := w["items"].([]any)
	at := func(i int) any { return x[i].(map[string]any)["id"] }
	want(204, ben, "PATCH", wl, j{"order": []any{at(3), at(2), at(1), at(0)}, "position": at(1)})
	want(204, ben, "PATCH", wl, j{"remove": []any{at(2)}, "name": "To do"})
	rate(ben, "Bram Punk", "skip")
	rate(ann, "Ezra Blank", "maybe")
	if again := waiting(); again != wl {
		t.Fatalf("a second waiting list: %s and %s", wl, again)
	}
	w = want(200, ben, "GET", wl, nil)
	if itemNames(w) != "Finn Rock,Ada Post,Cleo Nothing,Ezra Blank" || w["name"] != "To do" || w["position"] != nil || len(w["new"].([]any)) != 0 {
		t.Fatalf("waiting list, asked again: %s", mustJSON(w))
	}
	want(204, ben, "DELETE", path("ratings", "Bram Punk"), nil)
	want(204, ann, "DELETE", path("ratings", "Ezra Blank"), nil)
	want(204, ben, "DELETE", wl, nil)
	if waiting() == wl {
		t.Fatal("a deleted list came back")
	}

	// T-18: rating answers what Ann thinks; then agreed, close, split and waiting.
	c = rate(ben, "Ada Post", "must")["crew"].(map[string]any)
	if a := c["ratings"].([]any)[0].(map[string]any); a["triage"] != "must" || a["stars"].(float64) != 5 || a["note"] != "zzsecret" || c["group"] != "agreed" {
		t.Fatalf("Ben after rating: %s", mustJSON(c))
	}
	rate(ben, "Bram Punk", "maybe")
	want(409, ben, "PUT", path("crew/decisions", "Cleo Nothing"), j{"triage": "maybe"}) // not rated by him
	want(200, ben, "PUT", path("ratings", "Cleo Nothing"), j{"triage": "must", "note": "zzprivate"})
	const t18 = "agreed Ada Post 2 must; close Bram Punk 1.5 -; split Cleo Nothing 1 -; waiting Finn Rock - -"
	sees(ann, t18)
	sees(ben, t18)
	if _, _, m := get(t, srv, apiV1+view, ann); strings.Contains(mustJSON(m), "zzprivate") || strings.Contains(mustJSON(m), "u2") {
		t.Errorf("Ann sees Ben's private note or subject: %s", mustJSON(m))
	}

	// T-19: settle the split; both ratings stay; then Ben changes his.
	cleo := path("crew/decisions", "Cleo Nothing")
	want(409, ann, "PUT", path("crew/decisions", "Ada Post"), j{"triage": "skip"})
	want(409, ann, "PUT", path("crew/decisions", "Finn Rock"), j{"triage": "must"})
	want(400, ann, "PUT", cleo, j{"triage": "love"})
	want(400, ann, "PUT", fmt.Sprintf("/me/crew/decisions/party/%d", id["Ada Post"]), j{"triage": "must"})
	want(204, ann, "PUT", cleo, j{"triage": "maybe", "note": " only if nothing else is on "})
	sees(ben, "agreed Ada Post 2 must; agreed Cleo Nothing 1 maybe; close Bram Punk 1.5 -; waiting Finn Rock - -")
	c = want(200, ben, "GET", path("crew/ratings", "Cleo Nothing"), nil)["crew"].(map[string]any)
	if d := c["decision"].(map[string]any); d["by"] != "Ann" || d["note"] != "only if nothing else is on" || d["changed"] != false ||
		c["ratings"].([]any)[0].(map[string]any)["triage"] != "skip" || c["ratings"].([]any)[1].(map[string]any)["triage"] != "must" {
		t.Fatalf("after settling: %s", mustJSON(c))
	}
	want(200, ben, "PUT", path("ratings", "Cleo Nothing"), j{"triage": "must", "stars": 3}) // the same triage
	sees(ann, "agreed Ada Post 2 must; agreed Cleo Nothing 1 maybe; close Bram Punk 1.5 -; waiting Finn Rock - -")
	rate(ben, "Cleo Nothing", "maybe")
	sees(ann, "agreed Ada Post 2 must; agreed Cleo Nothing 0.5 maybe changed; close Bram Punk 1.5 -; waiting Finn Rock - -")
	want(204, ben, "PUT", cleo, j{"triage": "skip"}) // either can settle it again
	sees(ann, "agreed Ada Post 2 must; agreed Cleo Nothing 0.5 skip; close Bram Punk 1.5 -; waiting Finn Rock - -")

	// Clearing one's rating hides the rest again, the decision too.
	want(204, ben, "DELETE", path("ratings", "Cleo Nothing"), nil)
	sees(ben, "agreed Ada Post 2 must; close Bram Punk 1.5 -; waiting Cleo Nothing - -; waiting Finn Rock - -")
	want(409, ben, "DELETE", cleo, nil)
	rate(ben, "Cleo Nothing", "maybe")
	want(204, ben, "DELETE", cleo, nil)
	want(204, ben, "DELETE", cleo, nil)
	sees(ben, "agreed Ada Post 2 must; close Bram Punk 1.5 -; close Cleo Nothing 0.5 -; waiting Finn Rock - -")

	// A third member: everything waits for them, by name, and for the others for them.
	want(204, ann, "PUT", cleo, j{"triage": "must"})
	join(cy, "Cy")
	sees(cy, "waiting Ada Post - -; waiting Bram Punk - -; waiting Cleo Nothing - -; waiting Finn Rock - -")
	sees(ann, "agreed Cleo Nothing 0.5 must; waiting Ada Post 2 -; waiting Bram Punk 1.5 -; waiting Finn Rock - -")
	want(409, cy, "PUT", cleo, j{"triage": "skip"})
	// What is settled can be changed all the same, by whoever has rated it.
	want(204, ben, "PUT", cleo, j{"triage": "maybe"})
	sees(ann, "agreed Cleo Nothing 0.5 maybe; waiting Ada Post 2 -; waiting Bram Punk 1.5 -; waiting Finn Rock - -")

	// Leaving stops the sharing at once, both ways.
	want(204, ben, "DELETE", "/me/crew", nil)
	want(409, ben, "GET", view, nil)
	if _, _, m := get(t, srv, apiV1+path("crew/ratings", "Ada Post"), ann); strings.Contains(mustJSON(m), "Ben") {
		t.Errorf("Ben is still there: %v", m)
	}
	for _, bad := range []string{"/me/together?year=2027&mode=parties", "/me/together?mode=music"} {
		want(400, ann, "GET", bad, nil)
	}
	want(400, ann, "GET", fmt.Sprintf("/me/crew/ratings/party/%d", id["Ada Post"]), nil)
	want(401, "", "GET", view, nil)
}
