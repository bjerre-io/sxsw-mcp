package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/bjerre-io/sxsw-mcp/internal/lounge/loungetest"
	"github.com/golang-jwt/jwt/v5"
)

// Listening together (docver sxsw-web, changes/listen-together.md, R-26 and R-28).
func TestCrewSession(t *testing.T) {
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
	const path = "/me/crew/session"
	is := func(tok, w string) { // "Ann: Ada Post 0/2", * when it is who asks
		t.Helper()
		got := "none"
		if s, _ := want(200, tok, "GET", path, nil)["session"].(map[string]any); s != nil {
			if len(s) != 10 {
				t.Errorf("a session shows something else: %v", s)
			}
			you := ""
			if s["you"].(bool) {
				you = "*"
			}
			got = fmt.Sprintf("%v%s: %v %v/%v", s["leader"], you, s["item"].(map[string]any)["name"], s["rated"], s["members"])
		}
		if got != w {
			t.Fatalf("session: %q, want %q", got, w)
		}
	}
	id := func(table, name string) (id int64) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), `SELECT id FROM `+table+` WHERE year = 2027 AND name = $1`, name).Scan(&id); err != nil {
			t.Fatal(name, err)
		}
		return id
	}
	ada, bram := id("artists", "Ada Post"), id("artists", "Bram Punk")
	at := func(item int64, take bool) j { return j{"year": 2027, "mode": "music", "item_id": item, "take": take} }

	is(ann, "none")
	want(409, ann, "PUT", path, at(ada, true)) // no crew
	want(409, ann, "DELETE", path, nil)
	want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
	want(204, ben, "POST", "/me/crew/join", j{"token": want(201, ann, "POST", "/me/crew/invites", nil)["token"], "as": "Ben"})
	want(204, cy, "POST", "/me/crew", j{"name": "Them", "as": "Cy"})

	// A move starts nothing by itself, and only a known item of that year and mode will do.
	want(409, ann, "PUT", path, at(ada, false))
	want(204, ann, "DELETE", path, nil)
	want(404, ann, "PUT", path, j{"year": 2026, "mode": "music", "item_id": ada, "take": true})
	want(404, ann, "PUT", path, at(999999, true))
	want(400, ann, "PUT", path, j{"year": 2027, "mode": "tapes", "item_id": ada, "take": true})
	is(ann, "none")

	want(204, ann, "PUT", path, at(ada, true))
	is(ann, "Ann*: Ada Post 0/2")
	is(ben, "Ann: Ada Post 0/2")
	is(cy, "none")
	want(409, cy, "PUT", path, at(bram, false))

	// How many have rated it, not what; ratings of outsiders don't count.
	rating := func(item int64) string { return fmt.Sprintf("/me/ratings/artist/%d", item) }
	want(200, ann, "PUT", rating(ada), j{"triage": "must"})
	want(200, cy, "PUT", rating(ada), j{"triage": "skip"})
	is(ben, "Ann: Ada Post 1/2")
	s := want(200, ben, "GET", path, nil)["session"].(map[string]any)
	if r := s["item"].(map[string]any)["rating"]; r != nil {
		t.Fatalf("Ann's rating shows as Ben's: %v", r)
	}

	// Only the leader moves and ends it, until somebody takes over.
	want(409, ben, "PUT", path, at(bram, false))
	want(409, ben, "DELETE", path, nil)
	want(204, ann, "PUT", path, at(bram, false))
	is(ben, "Ann: Bram Punk 0/2")
	want(204, ben, "PUT", path, at(bram, true))
	is(ann, "Ben: Bram Punk 0/2")
	want(409, ann, "PUT", path, at(ada, false))
	is(ann, "Ben: Bram Punk 0/2")

	// Two hours without a move: over, and the late move doesn't revive it.
	if _, err := pool.Exec(context.Background(), `UPDATE crew_sessions SET moved = now() - interval '121 minutes'`); err != nil {
		t.Fatal(err)
	}
	is(ann, "none")
	want(409, ben, "PUT", path, at(ada, false))
	want(204, ann, "DELETE", path, nil)

	// The leader leaves the crew: over for the rest.
	want(204, ben, "PUT", path, at(ada, true))
	want(204, ben, "DELETE", "/me/crew", nil)
	is(ann, "none")
	is(ben, "none")
	want(204, ann, "PUT", path, at(ada, true))
	want(204, ann, "DELETE", path, nil)
	is(ann, "none")
	want(204, ann, "PUT", path, at(ada, true))
	// Films and speakers too.
	for mode, table := range map[string]string{"films": "films", "speakers": "speakers"} {
		var item int64
		var name string
		if err := pool.QueryRow(context.Background(), `SELECT id, coalesce(to_jsonb(x)->>'name', to_jsonb(x)->>'title') FROM `+table+` x WHERE year = 2027 ORDER BY id LIMIT 1`).Scan(&item, &name); err != nil {
			t.Fatal(table, err)
		}
		want(204, ann, "PUT", path, j{"year": 2027, "mode": mode, "item_id": item})
		is(ann, "Ann*: "+name+" 0/1")
	}
	want(204, ann, "DELETE", "/me/crew", nil) // the last one: the crew goes with its session
}

// On a TV the whole crew has the remote (docver sxsw-web, changes/shared-remote.md, R-38).
func TestCrewSessionOnTV(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	ctx := context.Background()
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
	const path = "/me/crew/session"
	show := func(m map[string]any) string { // "Ann: Ada Post on Den < >"
		s, _ := m["session"].(map[string]any)
		if s == nil {
			return "none"
		}
		out := fmt.Sprintf("%v: %v", s["leader"], s["item"].(map[string]any)["name"])
		if tv, _ := s["tv"].(map[string]any); tv != nil {
			out += fmt.Sprintf(" on %v", tv["name"])
		}
		if s["previous"].(bool) {
			out += " <"
		}
		if s["next"].(bool) {
			out += " >"
		}
		return out
	}
	is := func(tok, w string) {
		t.Helper()
		if got := show(want(200, tok, "GET", path, nil)); got != w {
			t.Fatalf("session: %q, want %q", got, w)
		}
	}
	var ids []int64 // Ada Post, Bram Punk and a third
	if err := pool.QueryRow(ctx, `SELECT array_agg(id ORDER BY name) FROM (SELECT id, name FROM artists WHERE year = 2027 ORDER BY name LIMIT 3) a`).Scan(&ids); err != nil || len(ids) != 3 {
		t.Fatal(ids, err)
	}
	name := func(id int64) (n string) {
		if err := pool.QueryRow(ctx, `SELECT name FROM artists WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	a, b, c := name(ids[0]), name(ids[1]), name(ids[2])
	at := func(item int64, more j) j {
		out := j{"year": 2027, "mode": "music", "item_id": item}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	move := func(code int, tok, to string, from int64) string {
		t.Helper()
		return show(want(code, tok, "POST", path+"/move", j{"to": to, "from": from}))
	}

	tv := want(201, ben, "POST", "/me/tvs", j{"code": loungetest.Code, "name": "Den"})["id"]
	move(409, ann, "next", ids[0]) // no crew
	want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
	want(204, ann, "PUT", path, at(ids[0], j{"take": true, "queue": ids}))
	want(404, ann, "PUT", path+"/tv", j{"tv_id": tv}) // not yet the crew's
	want(204, ben, "POST", "/me/crew/join", j{"token": want(201, ann, "POST", "/me/crew/invites", nil)["token"], "as": "Ben"})

	// On the leader's phone nobody else moves it.
	is(ben, "Ann: "+a)
	move(409, ben, "next", ids[0])
	want(409, ben, "PUT", path+"/tv", j{"tv_id": tv})
	want(204, ann, "PUT", path+"/tv", j{"tv_id": tv})
	is(ben, "Ann: "+a+" on Den >")

	// Anybody does on a TV: one step, however many ask for it.
	if got := move(200, ben, "next", ids[0]); got != "Ann: "+b+" on Den < >" {
		t.Fatalf("moved: %q", got)
	}
	move(409, ann, "next", ids[0])
	is(ann, "Ann: "+b+" on Den < >")
	move(200, ben, "next", ids[1])
	is(ann, "Ann: "+c+" on Den <")
	move(409, ben, "next", ids[2])
	move(200, ann, "previous", ids[2])
	move(400, ann, "up", ids[1])
	move(409, cy, "next", ids[1])

	// The leader's own move keeps the queue, another list replaces it, and what is gone is
	// passed over.
	want(204, ann, "PUT", path, at(ids[0], nil))
	is(ben, "Ann: "+a+" on Den >")
	want(204, ann, "PUT", path, at(ids[0], j{"queue": []int64{ids[2], 999999, ids[0]}}))
	is(ben, "Ann: "+a+" on Den <")
	if got := move(200, ben, "previous", ids[0]); got != "Ann: "+c+" on Den >" {
		t.Fatalf("moved: %q", got)
	}

	// Taking over: the same TV, what the new leader goes through.
	want(204, ben, "PUT", path, at(ids[1], j{"take": true, "queue": ids}))
	is(ann, "Ben: "+b+" on Den < >")
	want(409, ann, "PUT", path+"/tv", j{"tv_id": nil})
	want(204, ben, "PUT", path+"/tv", j{"tv_id": nil})
	is(ann, "Ben: "+b)
	move(409, ann, "next", ids[1])

	// One that is over leaves no TV to the next, nor does a TV that is forgotten.
	want(204, ben, "PUT", path+"/tv", j{"tv_id": tv})
	if _, err := pool.Exec(ctx, `UPDATE crew_sessions SET moved = now() - interval '121 minutes'`); err != nil {
		t.Fatal(err)
	}
	move(409, ann, "next", ids[1])
	want(204, ann, "PUT", path, at(ids[0], j{"take": true, "queue": ids}))
	is(ben, "Ann: "+a)
	want(204, ann, "PUT", path+"/tv", j{"tv_id": tv})
	is(ben, "Ann: "+a+" on Den >")
	want(204, ben, "DELETE", fmt.Sprintf("/me/tvs/%v", tv), nil)
	is(ben, "Ann: "+a)

	// Whose TV it is leaves the crew: it plays on the leader's phone again.
	tv = want(201, ben, "POST", "/me/tvs", j{"code": loungetest.Code, "name": "Den"})["id"]
	want(204, ann, "PUT", path+"/tv", j{"tv_id": tv})
	want(204, ben, "DELETE", "/me/crew", nil)
	is(ann, "Ann: "+a)
	move(409, ann, "next", ids[0])
}
