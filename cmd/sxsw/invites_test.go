package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/bjerre-io/sxsw-mcp/internal/accounts"
	"github.com/bjerre-io/sxsw-mcp/internal/mine"
)

// TestInviteAddress: an invite for an address is seen and used only by who signs in with
// it, checked (T-45, T-47 without the mail). u1 (Ann) invites; Ben is u2.
func TestInviteAddress(t *testing.T) {
	var logged bytes.Buffer
	logTo = &logged
	defer func() { logTo = io.Discard }()
	srv, pool := setup(t)
	ctx := context.Background()
	who := func(sub, email string, checked any) string {
		return webToken(t, jwt.MapClaims{"sub": sub, "email": email, "email_verified": checked})
	}
	ann, ben, cy := who("u1", "ann@example.com", true), who("u2", "Ben@Example.com", true), who("u3", "cy@example.com", true)
	want := func(code int, tok, method, path string, body any) map[string]any {
		t.Helper()
		got, m := send(t, srv, method, path, tok, body)
		if got != code {
			t.Fatalf("%s %s %v: %d %v, want %d", method, path, body, got, m, code)
		}
		return m
	}
	list := func(tok, path string) []any { t.Helper(); return want(200, tok, "GET", path, nil)["invites"].([]any) }
	n := func(tok, path string, w int) {
		t.Helper()
		if got := list(tok, path); len(got) != w {
			t.Fatalf("%s: %v, want %d", path, got, w)
		}
	}
	invite := func(tok, to string) string {
		t.Helper()
		m := want(201, tok, "POST", "/me/crew/invites", j{"email": to})
		if m["token"] != nil || len(m) != 3 {
			t.Fatalf("the answer for an address: %v", m)
		}
		return fmt.Sprintf("/me/invites/%v", m["id"])
	}

	want(409, ann, "POST", "/me/crew/invites", j{"email": "ben@example.com"})
	n(ann, "/me/crew/invites", 0)
	want(204, ann, "POST", "/me/crew", j{"name": "Us", "as": "Ann"})
	for _, bad := range []string{"", "ben", "ben@example", "Ben <ben@example.com>", "a@example.com, b@example.com", "ben@example.com\r\nBcc: x@example.com",
		"ANN@example.com", strings.Repeat("a", 250) + "@example.com"} {
		want(400, ann, "POST", "/me/crew/invites", j{"email": bad})
	}

	// Typed in capitals, for who has it in others.
	at := invite(ann, " BEN@example.COM ")
	mine4 := list(ben, "/me/invites")
	if len(mine4) != 1 {
		t.Fatalf("Ben's invites: %v", mine4)
	}
	if v := mine4[0].(map[string]any); v["crew"] != "Us" || v["from"] != "Ann" || mustJSON(v["members"]) != `["Ann"]` || len(v) != 5 {
		t.Fatalf("Ben's invite: %v", v)
	}
	// Nobody else: another address, Ben's not checked, not said to be, or none.
	refused := mustJSON(want(404, cy, "POST", "/me/invites/99999", j{"as": "Cy"}))
	for name, tok := range map[string]string{"another": cy, "not checked": who("u4", "ben@example.com", false), "not said": who("u4", "ben@example.com", nil),
		"no address": who("u4", "", true)} {
		n(tok, "/me/invites", 0)
		if got := mustJSON(want(404, tok, "POST", at, j{"as": "Ben"})); got != refused {
			t.Errorf("%s: %s", name, got)
		}
		want(404, tok, "DELETE", at, nil)
	}
	n(cy, "/me/crew/invites", 0) // the crew's own list is the crew's
	want(409, cy, "DELETE", strings.Replace(at, "/me/invites", "/me/crew/invites", 1), nil)

	// The same address again is the same invite, with new time; a link stands beside it.
	pool.Exec(ctx, `UPDATE crew_invites SET expires = now() + interval '1 hour'`)
	if again := invite(ann, "ben@example.com"); again != at {
		t.Errorf("invited twice: %s and %s", at, again)
	}
	link := want(201, ann, "POST", "/me/crew/invites", nil)["token"]
	open := list(ann, "/me/crew/invites")
	if len(open) != 2 || open[0].(map[string]any)["email"] != nil || open[1].(map[string]any)["email"] != "ben@example.com" {
		t.Fatalf("open: %v", open)
	}
	var days int
	pool.QueryRow(ctx, `SELECT round(extract(epoch FROM expires - now()) / 86400)::int FROM crew_invites WHERE email IS NOT NULL`).Scan(&days)
	if days != 7 {
		t.Errorf("%d days", days)
	}

	// In a crew already: told, and the invite stands.
	want(204, ben, "POST", "/me/crew", j{"name": "Mine", "as": "Ben"})
	want(409, ben, "POST", at, j{"as": "Ben"})
	want(204, ben, "DELETE", "/me/crew", nil)
	want(400, ben, "POST", at, j{"as": " "})
	want(204, ben, "POST", at, j{"as": "Ben"})
	want(404, ben, "POST", at, j{"as": "Ben"})
	kept := func() (k int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM crew_invites WHERE email IS NOT NULL`).Scan(&k)
		return k
	}
	if kept() != 0 {
		t.Error("the address is kept after joining")
	}

	// No thanks, withdrawn, over, and joined by the link instead.
	at = invite(ben, "cy@example.com")
	n(cy, "/me/invites", 1)
	want(204, cy, "DELETE", at, nil)
	n(ann, "/me/crew/invites", 1)
	at = invite(ben, "cy@example.com")
	own := strings.Replace(at, "/me/invites", "/me/crew/invites", 1)
	want(204, ann, "DELETE", own, nil)
	want(204, ann, "DELETE", own, nil)
	want(404, cy, "POST", at, j{"as": "Cy"})
	at = invite(ann, "cy@example.com")
	pool.Exec(ctx, `UPDATE crew_invites SET expires = now() - interval '1 hour' WHERE email IS NOT NULL`)
	n(cy, "/me/invites", 0)
	want(404, cy, "POST", at, j{"as": "Cy"})
	for _, c := range []struct{ hours, left int }{{1, 1}, {25, 0}} {
		pool.Exec(ctx, `UPDATE crew_invites SET expires = now() - make_interval(hours => $1) WHERE email IS NOT NULL`, c.hours)
		if _, err := mine.ForgetAddresses(ctx, pool); err != nil || kept() != c.left {
			t.Errorf("%d hours after its end: %d kept, %v", c.hours, kept(), err)
		}
	}
	invite(ann, "cy@example.com")
	want(204, cy, "POST", "/me/crew/join", j{"token": link, "as": "Cy"})
	n(ann, "/me/crew/invites", 0)

	// Ten in all, links and addresses; one that is open may be asked for again.
	for i := range 5 {
		invite(ann, fmt.Sprintf("p%d@example.com", i))
		want(201, ben, "POST", "/me/crew/invites", j{})
	}
	want(409, ann, "POST", "/me/crew/invites", j{"email": "more@example.com"})
	want(409, ann, "POST", "/me/crew/invites", nil)
	invite(ben, "p1@example.com")
	// Who leaves takes theirs along: Ann's, but for the one Ben asked for again.
	want(204, ann, "DELETE", "/me/crew", nil)
	n(ben, "/me/crew/invites", 6)
	if kept() != 1 {
		t.Errorf("%d addresses kept after Ann left", kept())
	}
	// Also when it goes wrong: without the table every one of these is an error, and logged.
	pool.Exec(ctx, `ALTER TABLE crew_invites RENAME TO gone`)
	want(500, ben, "POST", "/me/crew/invites", j{"email": "secret@example.com"})
	want(500, ben, "GET", "/me/invites", nil)
	want(500, ben, "DELETE", at, nil)
	if s := logged.String(); !strings.Contains(s, "crew_invites") {
		t.Fatalf("the errors are not in the log, so this shows nothing: %q", s)
	} else if strings.Contains(strings.ToLower(s), "@example.com") {
		t.Errorf("an address in the log: %s", s)
	}
}

// TestInviteAccount: with a key for Rauthy only an address that can use the app is invited;
// while Rauthy doesn't answer, any, and the log has no address.
func TestInviteAccount(t *testing.T) {
	var logged bytes.Buffer
	var down bool
	rauthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case down:
			http.Error(w, "error code: 502", http.StatusBadGateway)
		case r.URL.Path == "/users/email/ben@example.com":
			io.WriteString(w, `{"email":"ben@example.com","enabled":true,"email_verified":true,"groups":["sxsw"]}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"NotFound","message":"no"}`)
		}
	}))
	defer rauthy.Close()
	logTo, testAccounts = &logged, &accounts.Service{Issuer: rauthy.URL + "/", Key: "k$s", Groups: []string{"sxsw"}, HTTP: rauthy.Client()}
	defer func() { logTo, testAccounts = io.Discard, nil }()
	srv, _ := setup(t)
	ann := webToken(t, jwt.MapClaims{"sub": "u1", "email": "ann@example.com", "email_verified": true})
	want := func(code int, to string) {
		t.Helper()
		if got, m := send(t, srv, "POST", "/me/crew/invites", ann, j{"email": to}); got != code {
			t.Fatalf("invite %s: %d %v, want %d", to, got, m, code)
		}
	}
	if code, _ := send(t, srv, "POST", "/me/crew", ann, j{"name": "Us", "as": "Ann"}); code != 204 {
		t.Fatal(code)
	}
	want(201, " Ben@Example.com")
	want(409, "stranger@example.com")
	want(400, "nonsense")
	if code, _ := send(t, srv, "POST", "/me/crew/invites", ann, nil); code != 201 {
		t.Errorf("a join link: %d", code)
	}
	down = true
	want(201, "stranger@example.com")
	if s := logged.String(); !strings.Contains(s, "answered 502") || strings.Contains(s, "@example.com") {
		t.Errorf("log: %s", s)
	}
}
