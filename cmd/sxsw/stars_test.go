package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// TestStarsAlone (T-54): stars without a triage are kept, and count nowhere as rated: they
// show the person nobody's rating, and nobody theirs.
func TestStarsAlone(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	who := func(sub string) string { return webToken(t, jwt.MapClaims{"sub": sub}) }
	ann, ben := who("u1"), who("u2")
	want := func(code int, tok, method, path string, body any) map[string]any {
		t.Helper()
		got, m := send(t, srv, method, path, tok, body)
		if got != code {
			t.Fatalf("%s %s %v: %d %v, want %d", method, path, body, got, m, code)
		}
		return m
	}
	var ada float64
	for _, i := range want(200, ann, "GET", "/items?year=2027&mode=music&q=Ada", nil)["items"].([]any) {
		ada = i.(map[string]any)["id"].(float64)
	}
	rating, look := fmt.Sprintf("/me/ratings/artist/%v", ada), fmt.Sprintf("/me/crew/ratings/artist/%v", ada)
	want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
	token := want(201, ann, "POST", "/me/crew/invites", nil)["token"]
	want(204, ben, "POST", "/me/crew/join", j{"token": token, "as": "Ben"})
	list := fmt.Sprintf("/me/lists/%v", want(201, ben, "POST", "/me/lists", j{"year": 2027, "mode": "music"})["id"])

	want(200, ann, "PUT", rating, j{"triage": "must", "stars": 5, "note": "zzsecret", "note_shared": true})
	r := want(200, ben, "PUT", rating, j{"triage": nil, "stars": 4})
	if r["triage"] != nil || r["stars"].(float64) != 4 {
		t.Errorf("answer: %v", r)
	}
	for name, l := range map[string]any{"the answer": r["crew"], "the look": want(200, ben, "GET", look, nil)["crew"]} {
		l := l.(map[string]any)
		if s := fmt.Sprint(l); l["for_you"] != true || strings.Contains(s, "must") || strings.Contains(s, "zzsecret") {
			t.Errorf("%s gives away: %s", name, s)
		}
	}
	others := want(200, ann, "GET", look, nil)["crew"].(map[string]any)
	if b := others["ratings"].([]any)[1].(map[string]any); b["rated"] != false || b["stars"] != nil || others["group"] != "waiting" {
		t.Errorf("Ann sees %v", others)
	}
	want(409, ben, "DELETE", fmt.Sprintf("/me/crew/decisions/artist/%v", ada), nil)
	if l := want(200, ben, "GET", "/me/lists", nil)["lists"].([]any)[0].(map[string]any); l["rated"].(float64) != 0 {
		t.Errorf("the list counts it as rated: %v", l)
	}
	for _, i := range want(200, ben, "GET", list, nil)["items"].([]any) {
		if i := i.(map[string]any); i["id"] == ada && i["rating"].(map[string]any)["stars"].(float64) != 4 {
			t.Errorf("the list's item: %v", i)
		}
	}
	// With a triage the stars stay and it counts.
	r = want(200, ben, "PUT", rating, j{"triage": "must", "stars": 4})
	if c := r["crew"].(map[string]any); c["group"] != "agreed" || c["stars"].(float64) != 4.5 {
		t.Errorf("both: %v", c)
	}
}
