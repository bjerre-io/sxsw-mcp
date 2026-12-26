package main

import (
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// T-62: who isn't in the group rates with a crew as everybody does, but has no sessions and no TVs.
func TestListenOnlyInGroup(t *testing.T) {
	srv, _ := setup(t)
	out := webToken(t, jwt.MapClaims{"groups": []string{"sxsw"}})
	writer := webToken(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}})
	in := webToken(t, nil)
	for _, r := range [][2]string{
		{"GET", "/me/crew/session"}, {"PUT", "/me/crew/session"}, {"PUT", "/me/crew/session/tv"}, {"POST", "/me/crew/session/move"}, {"DELETE", "/me/crew/session"},
		{"GET", "/me/tvs"}, {"POST", "/me/tvs"}, {"GET", "/me/tvs/1"}, {"DELETE", "/me/tvs/1"}, {"POST", "/me/tvs/1/play"}, {"POST", "/me/tvs/1/pause"}, {"POST", "/me/tvs/1/resume"},
	} {
		for _, who := range []string{out, writer} {
			if code, _ := send(t, srv, r[0], r[1], who, nil); code != 403 {
				t.Errorf("%s %s outside the group: %d, want 403", r[0], r[1], code)
			}
		}
	}
	for _, path := range []string{"/me/crew", "/me/lists", "/me/ratings"} {
		if code, _ := send(t, srv, "GET", path, out, nil); code != 200 {
			t.Errorf("GET %s outside the group: %d, want 200", path, code)
		}
	}
	if code, _ := send(t, srv, "GET", "/me/tvs", in, nil); code != 200 {
		t.Errorf("GET /me/tvs in the group: %d, want 200", code)
	}
}
