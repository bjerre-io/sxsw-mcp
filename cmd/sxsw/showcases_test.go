package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// Showcases (docver sxsw-web, changes/showcases.md, R-23 to R-25).
func TestShowcases(t *testing.T) {
	srv, pool := setup(t)
	seedModes(t, pool)
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO parties (year, name, source, source_key, event_date, start_time, venue, status) VALUES
		(2027, 'Alpha Night', 's', 'alpha', '2027-03-16', '20:00', 'Hall A', 'announced'),
		(2027, 'Beta Night', 's', 'beta', '2027-03-16', '19:00', 'Hall B', 'announced'),
		(2027, 'Gamma Day', 's', 'gamma', '2027-03-15', NULL, NULL, 'announced'),
		(2027, 'Solo', 's', 'solo', '2027-03-15', NULL, NULL, 'announced'),
		(2027, 'Off', 's', 'off', '2027-03-15', NULL, NULL, 'cancelled'),
		(2026, 'Last Year''s', 's', 'old', '2026-03-15', NULL, NULL, 'announced')`)

	// The tool: ties names that are the same, lists the others, replaces a bill as a whole.
	w, err := connect(t, srv, token(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}}, key))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	lineup := func(year int, key string, acts ...string) string {
		t.Helper()
		var l []any
		for _, a := range acts {
			name, at, timed := strings.Cut(a, "@")
			x := map[string]any{"name": name}
			if timed {
				x["set_time"] = at
			}
			l = append(l, x)
		}
		out, _ := call(t, w, "set_lineup", map[string]any{"year": year, "source_key": key, "acts": l})
		return mustJSON(out)
	}
	if got := lineup(2027, "alpha", "Finn Rock"); !strings.Contains(got, `"matched":1`) {
		t.Fatalf("lineup: %s", got)
	}
	if got := lineup(2027, "alpha", "ada  POST@20:00", "Bram Punk@21:00", "Cleo Nothing@22:00", "Ada Post Trio@23:00"); !strings.Contains(got, `"matched":3,"unmatched":["Ada Post Trio"]`) {
		t.Fatalf("lineup: %s", got)
	}
	lineup(2027, "beta", "Dana Both", "Ada Post", "Finn Rock")
	lineup(2027, "gamma", "Ezra Blank", "Ada Post", "New Act")
	lineup(2027, "solo", "Ada Post")
	lineup(2027, "off", "Ada Post", "Bram Punk")
	lineup(2026, "old", "Last Year", "Ada Post")
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM lineup l JOIN artists a ON a.id = l.artist_id JOIN parties p ON p.id = l.party_id WHERE a.year <> p.year`).Scan(&n)
	if n != 0 {
		t.Errorf("%d acts tied to another year's", n)
	}
	for _, bad := range []map[string]any{
		{"year": 2027, "source_key": "nope", "acts": []any{map[string]any{"name": "X"}}},
		{"year": 2027, "source_key": "alpha", "acts": []any{}},
		{"year": 2027, "source_key": "alpha", "acts": []any{map[string]any{"name": "X"}, map[string]any{"name": " x "}}},
	} {
		if _, isErr := call(t, w, "set_lineup", bad); !isErr {
			t.Errorf("%v: accepted", bad)
		}
	}
	r, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, isErr := call(t, r, "set_lineup", map[string]any{"year": 2027, "source_key": "alpha", "clear": true, "acts": []any{}}); !isErr {
		t.Error("a reader set a lineup")
	}
	// Announced later, or renamed: tied by itself, and let go.
	tied := func() (n int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM lineup WHERE artist_name = 'New Act' AND artist_id IS NOT NULL`).Scan(&n)
		return n
	}
	exec(`INSERT INTO artists (year, name) VALUES (2027, 'new act')`)
	if tied() != 1 {
		t.Error("a new act didn't pick up its bill")
	}
	exec(`UPDATE artists SET name = 'Other Act' WHERE name = 'new act'`)
	if tied() != 0 {
		t.Error("a renamed act kept its bill")
	}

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
	id := map[string]int64{}
	for _, i := range want(200, ann, "GET", "/items?year=2027&mode=music", nil)["items"].([]any) {
		i := i.(map[string]any)
		id[i["name"].(string)] = int64(i["id"].(float64))
	}
	rate := func(tok, name, triage string) {
		t.Helper()
		want(200, tok, "PUT", fmt.Sprintf("/me/ratings/artist/%d", id[name]), j{"triage": triage})
	}
	bill := map[string]int64{}
	see := func(tok, of string) string { // "Alpha Night 1.5 1 2/3; ..."
		t.Helper()
		var out []string
		for _, s := range want(200, tok, "GET", "/me/showcases?year=2027&of="+of, nil)["showcases"].([]any) {
			s := s.(map[string]any)
			st := s["standing"].(map[string]any)
			bill[s["name"].(string)] = int64(s["id"].(float64))
			score := "-"
			if x, ok := st["score"].(float64); ok {
				score = fmt.Sprintf("%.2f", x)
			}
			out = append(out, fmt.Sprintf("%v %s %v %v/%v left %v", s["name"], score, st["musts"], st["counted"], st["acts"], st["left_out"]))
		}
		return strings.Join(out, "; ")
	}
	sees := func(tok, of, w string) {
		t.Helper()
		if got := see(tok, of); got != w {
			t.Fatalf("%s:\n%s\nwant\n%s", of, got, w)
		}
	}

	// By night. A single act is no showcase, a cancelled one is gone.
	sees(ann, "me", "Gamma Day - 0 0/2 left 0; Alpha Night - 0 0/3 left 0; Beta Night - 0 0/3 left 0")
	rate(ann, "Ada Post", "must")
	rate(ann, "Dana Both", "maybe")
	sees(ann, "me", "Gamma Day - 1 1/2 left 0; Beta Night 1.50 1 2/3 left 0; Alpha Night - 1 1/3 left 0")
	rate(ann, "Finn Rock", "must")
	rate(ann, "Bram Punk", "skip")
	rate(ann, "Cleo Nothing", "maybe")
	sees(ann, "me", "Gamma Day - 1 1/2 left 0; Beta Night 1.67 2 3/3 left 0; Alpha Night 1.00 1 3/3 left 0")

	// The card: every bill that isn't cancelled, with who else is on it.
	_, _, card := get(t, srv, fmt.Sprintf("%s/artists/%d", apiV1, id["Ada Post"]), ann)
	bills := mustJSON(card["bills"])
	for _, s := range []string{"Alpha Night", "Beta Night", "Gamma Day", "Solo", `"set_time":"20:00"`, `"others":["Bram Punk","Cleo Nothing","Ada Post Trio"]`} {
		if !strings.Contains(bills, s) {
			t.Errorf("bills lack %s: %s", s, bills)
		}
	}
	if strings.Contains(bills, "Off") {
		t.Errorf("a cancelled bill: %s", bills)
	}
	if _, _, m := get(t, srv, apiV1+"/facets?year=2027&mode=music", ann); m["showcases"] != 3.0 {
		t.Errorf("facets: %v showcases", m["showcases"])
	}

	// One bill, in the order they play.
	one := fmt.Sprintf("/me/showcases/%d", bill["Alpha Night"])
	var names []string
	for _, a := range want(200, ann, "GET", one, nil)["acts"].([]any) {
		a := a.(map[string]any)
		names = append(names, fmt.Sprintf("%v %v %v", a["name"], a["set_time"], a["item"] != nil))
	}
	if got := strings.Join(names, "; "); got != "ada POST 20:00 true; Bram Punk 21:00 true; Cleo Nothing 22:00 true; Ada Post Trio 23:00 false" {
		t.Errorf("acts: %s", got)
	}
	want(404, ann, "GET", "/me/showcases/999999", nil)

	// The lists.
	list := func(tok, name, what string) string {
		t.Helper()
		m := want(201, tok, "POST", fmt.Sprintf("/me/showcases/%d/list", bill[name]), j{"what": what})
		l := want(200, tok, "GET", fmt.Sprintf("/me/lists/%v", m["id"]), nil)
		return fmt.Sprintf("%v %v: %s", m["id"], l["name"], itemNames(l))
	}
	again := list(ann, "Alpha Night", "again")
	if !strings.HasSuffix(again, " Listen again: Alpha Night: Bram Punk,Cleo Nothing") {
		t.Errorf("again: %s", again)
	}
	if got := list(ann, "Alpha Night", "again"); got != again {
		t.Errorf("a second list: %s, %s", again, got)
	}
	if got := list(ben, "Alpha Night", "rest"); !strings.HasSuffix(got, " Hear the rest: Alpha Night: Ada Post,Bram Punk,Cleo Nothing") {
		t.Errorf("rest: %s", got)
	}
	want(400, ann, "POST", one+"/list", j{"what": "rest"})  // all rated
	want(400, ben, "POST", one+"/list", j{"what": "again"}) // no must
	want(400, ann, "POST", one+"/list", j{"what": "all"})

	// The crew's.
	want(409, ann, "GET", "/me/showcases?year=2027&of=crew", nil)
	want(400, ann, "GET", "/me/showcases?year=2027&of=all", nil)
	want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
	want(204, ben, "POST", "/me/crew/join", j{"token": want(201, ann, "POST", "/me/crew/invites", nil)["token"], "as": "Ben"})
	rate(ben, "Ada Post", "must")
	rate(ben, "Finn Rock", "maybe")
	// Ben has not rated the others, whatever Ann gave them: the same for him, always.
	ben1 := "Gamma Day - 1 1/2 left 1; Beta Night 1.75 1 2/3 left 1; Alpha Night - 1 1/3 left 2"
	sees(ben, "crew", ben1)
	for _, x := range []string{"must", "maybe", "skip"} {
		rate(ann, "Dana Both", x)
		rate(ann, "Bram Punk", x)
		sees(ben, "crew", ben1)
	}
	// Ann has rated them all; those Ben hasn't don't count, but she left nothing out but Ezra.
	sees(ann, "crew", "Gamma Day - 1 1/2 left 1; Beta Night 1.75 1 2/3 left 0; Alpha Night - 1 1/3 left 0")
	// A settled decision goes before the ratings.
	want(204, ann, "PUT", fmt.Sprintf("/me/crew/decisions/artist/%d", id["Finn Rock"]), j{"triage": "must"})
	sees(ben, "crew", "Gamma Day - 1 1/2 left 1; Beta Night 2.00 2 2/3 left 1; Alpha Night - 1 1/3 left 2")

	// The waiting list is another list than a showcase's.
	w1 := want(201, ben, "POST", "/me/together/waiting", j{"year": 2027, "mode": "music"})
	if l := want(200, ben, "GET", fmt.Sprintf("/me/lists/%v", w1["id"]), nil); !strings.HasPrefix(l["name"].(string), "Waiting for me") {
		t.Errorf("waiting: %v", l["name"])
	}
}
