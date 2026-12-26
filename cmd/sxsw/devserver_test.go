package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/bjerre-io/sxsw-mcp/internal/lounge"
	"github.com/bjerre-io/sxsw-mcp/internal/lounge/loungetest"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/bjerre-io/sxsw-mcp/internal/enrich"
	"github.com/bjerre-io/sxsw-mcp/internal/pgtest"
	"github.com/bjerre-io/sxsw-mcp/internal/sound"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
)

// TestDevServer is not a test: with SXSW_DEVSERVER=<file> it runs a whole backend for
// sxsw-web's development and end-to-end tests until it's interrupted: a throwaway
// PostgreSQL with made-up data, this server, and a stand-in for Rauthy that signs in
// whoever you pick (people below). The file gets their URLs:
//
//	{"api": "http://127.0.0.1:…/sxsw/api", "issuer": "http://127.0.0.1:…/", "control": "http://127.0.0.1:…"}
//
// control: POST /reset?who=<n> forgets what the people with that number did; POST
// /announce?name=…&genre=… adds an act to 2025; POST /away?who=<n>&ms=… answers them for so
// long as the tunnel does while the server restarts.
func TestDevServer(t *testing.T) {
	out := os.Getenv("SXSW_DEVSERVER")
	if out == "" {
		t.Skip("SXSW_DEVSERVER is not set")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	dsn := pgtest.Start(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	read, err := store.OpenRead(ctx, pgtest.Read(dsn), "")
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	if _, err := pool.Exec(ctx, devData); err != nil {
		t.Fatal(err)
	}

	issuer := devIssuer(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var row loungetest.Row // a pretend TV for each worker, whose code ends in its number
	for range workers {
		row = append(row, &loungetest.TV{})
	}
	screens := httptest.NewServer(row)
	defer screens.Close()
	tvs := lounge.New(ctx, &http.Client{}, log)
	tvs.Base, tvs.Wait = screens.URL, 2*time.Second
	mux, err := newMux(ctx, log, pool, config{
		public: public, issuer: issuer.URL + "/", jwksURL: issuer.URL + "/certs",
		readGroups: []string{"sxsw"}, writeGroups: []string{"sxsw-write"}, togetherGroups: []string{"sxsw-together"},
		apiPrefix: "/sxsw/api", apiAudience: "sxsw-web",
		enrich: &enrich.Background{Pool: pool, Cfg: enrich.Defaults("dev", "", log)}, sound: &sound.Service{DB: pool, Log: log, Ctx: ctx},
		tv: tvs, read: read,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	back := map[string]time.Time{} // when the server is there again for the people with that number
	away := func(who string, d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		back[who] = time.Now().Add(d)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c jwt.RegisteredClaims
		jwt.NewParser().ParseUnverified(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), &c)
		_, who, _ := strings.Cut(c.Subject, "-")
		mu.Lock()
		gone := time.Now().Before(back[who])
		mu.Unlock()
		if gone {
			http.Error(w, "error code: 502", http.StatusBadGateway)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	control := http.NewServeMux()
	exec := func(w http.ResponseWriter, r *http.Request, sql string, args ...any) {
		if _, err := pool.Exec(r.Context(), sql, args...); err != nil {
			http.Error(w, err.Error(), 500)
		}
	}
	control.HandleFunc("POST /reset", func(w http.ResponseWriter, r *http.Request) {
		away(r.FormValue("who"), 0)
		exec(w, r, `WITH a AS (DELETE FROM lists WHERE sub LIKE '%-' || $1),
			c AS (DELETE FROM crews WHERE created_by LIKE '%-' || $1),
			i AS (DELETE FROM crew_invites WHERE email LIKE '%' || $1 || '@example.com'),
			t AS (DELETE FROM tvs WHERE sub LIKE '%-' || $1) DELETE FROM ratings WHERE sub LIKE '%-' || $1`, r.FormValue("who"))
	})
	control.HandleFunc("POST /away", func(w http.ResponseWriter, r *http.Request) {
		ms, err := strconv.Atoi(r.FormValue("ms"))
		if err != nil {
			http.Error(w, "ms", 400)
			return
		}
		away(r.FormValue("who"), time.Duration(ms)*time.Millisecond)
	})
	// What the worker's TV shows, "video state"; off=1 closes YouTube on it, off=0 opens it.
	control.HandleFunc("POST /tv", func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.FormValue("who"))
		if err != nil || n < 0 || n >= workers {
			http.Error(w, "who", 400)
			return
		}
		if off := r.FormValue("off"); off != "" {
			row[n].Off(off == "1")
		}
		video, state := row[n].On()
		fmt.Fprint(w, video, " ", state)
	})
	control.HandleFunc("POST /announce", func(w http.ResponseWriter, r *http.Request) {
		exec(w, r, `INSERT INTO artists (year, name, genre, source) VALUES (2025, $1, $2, 'announced')`, r.FormValue("name"), r.FormValue("genre"))
	})
	ctl := httptest.NewServer(control)
	defer ctl.Close()

	b, _ := json.Marshal(map[string]string{"api": srv.URL + "/sxsw/api", "issuer": issuer.URL + "/", "control": ctl.URL})
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(out)
	fmt.Println(string(b))
	<-ctx.Done()
}

// The people of the stand-in issuer, each of them workers times ("Ann 0", "Ann 1", …),
// so that tests running side by side don't see each other's lists and ratings. Kim's tokens run out at once, so that every
// request has to refresh them; Olga isn't in the group.
const workers = 6

var people = map[string]struct {
	name   string
	groups []string
	life   time.Duration
}{
	"ann":  {"Ann", []string{"sxsw", "sxsw-write", "sxsw-together"}, 15 * time.Minute},
	"ben":  {"Ben", []string{"sxsw", "sxsw-together"}, 15 * time.Minute},
	"kim":  {"Kim", []string{"sxsw", "sxsw-together"}, 30 * time.Second},
	"lee":  {"Lee", []string{"sxsw"}, 15 * time.Minute}, // may not listen together
	"olga": {"Olga", []string{"other"}, 15 * time.Minute},
}

// devIssuer speaks enough OpenID Connect for the app: discovery, a sign-in page with a
// link to each of the people, the token endpoint (code with PKCE, refresh) and the keys.
func devIssuer(t *testing.T) *httptest.Server {
	type grant struct{ person, who, nonce, challenge string }
	var mu sync.Mutex
	codes, refresh := map[string]grant{}, map[string]grant{}
	n := 0
	var srv *httptest.Server
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]string{"issuer": srv.URL + "/", "authorization_endpoint": srv.URL + "/authorize",
			"token_endpoint": srv.URL + "/token", "jwks_uri": srv.URL + "/certs", "end_session_endpoint": srv.URL + "/logout"})
	})
	mux.HandleFunc("GET /certs", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"keys": []any{rsaJWK(&key.PublicKey, "k1")}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		back, err := url.Parse(q.Get("redirect_uri"))
		if err != nil || q.Get("client_id") != "sxsw-web" || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "bad request", 400)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<!doctype html><meta name=viewport content='width=device-width'><h1>Development sign-in</h1>")
		mu.Lock()
		defer mu.Unlock()
		for _, p := range []string{"ann", "ben", "kim", "lee", "olga"} {
			io.WriteString(w, "<p>")
			for i := range workers {
				n++
				code, who := fmt.Sprintf("code-%d", n), fmt.Sprint(i)
				codes[code] = grant{p, who, q.Get("nonce"), q.Get("code_challenge")}
				b := *back
				b.RawQuery = url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
				fmt.Fprintf(w, "<a href=%q>%s %s</a> ", strings.ReplaceAll(b.String(), "&", "&amp;"), people[p].name, who)
			}
			io.WriteString(w, "</p>")
		}
	})
	mux.HandleFunc("GET /logout", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "signed out") })
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var g grant
		var ok bool
		switch r.FormValue("grant_type") {
		case "authorization_code":
			g, ok = codes[r.FormValue("code")]
			delete(codes, r.FormValue("code"))
			ok = ok && s256(r.FormValue("code_verifier")) == g.challenge
		case "refresh_token":
			g, ok = refresh[r.FormValue("refresh_token")]
		}
		if id, _, basic := r.BasicAuth(); !ok || !basic || id != "sxsw-web" {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		p := people[g.person]
		now := time.Now()
		sign := func(typ string, exp time.Time) string {
			c := jwt.MapClaims{"iss": srv.URL + "/", "aud": "sxsw-web", "azp": "sxsw-web", "sub": g.person + "-" + g.who, "typ": typ,
				"email": g.person + g.who + "@example.com", "email_verified": true, "name": p.name + " " + g.who, "groups": p.groups, "iat": now.Unix(), "exp": exp.Unix()}
			if g.nonce != "" {
				c["nonce"] = g.nonce
			}
			tok := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
			tok.Header["kid"] = "k1"
			s, err := tok.SignedString(key)
			if err != nil {
				panic(err)
			}
			return s
		}
		n++
		rt := fmt.Sprintf("refresh-%d", n)
		refresh[rt] = g
		reply(w, map[string]any{"access_token": sign("Bearer", now.Add(p.life)), "id_token": sign("Id", now.Add(time.Hour)),
			"refresh_token": rt, "token_type": "Bearer", "expires_in": int(p.life.Seconds())})
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}
