package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// webToken: a user token issued to the sxsw-web client (aud is its client id).
func webToken(t *testing.T, claims jwt.MapClaims) string {
	c := jwt.MapClaims{"aud": []string{"sxsw-web"}, "azp": "sxsw-web"}
	for k, v := range claims {
		c[k] = v
	}
	return token(t, c, key)
}

func get(t *testing.T, srv *httptest.Server, path, tok string) (int, http.Header, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+path, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var m map[string]any
	json.NewDecoder(res.Body).Decode(&m)
	return res.StatusCode, res.Header, m
}

func seedVenues(t *testing.T, pool *pgxpool.Pool) {
	ctx := context.Background()
	for _, q := range []string{
		// "hall b" matches the party's "Hall B" (case and spacing don't matter);
		// "The Example Bar" has no coordinates; "Rooftop" has no venue row at all.
		`INSERT INTO venues (year, name, area, lat, lng, notes) VALUES
		 (2027, '  hall   b ', 'Downtown', 30.2635, -97.7395, 'private note'),
		 (2027, 'The Example Bar', 'East', NULL, NULL, NULL)`,
		`INSERT INTO parties (year, name, event_date, start_time, end_time, venue, free, source, source_key, notes) VALUES
		 (2027, 'After Hours', '2027-03-14', '23:00', '02:00', 'Hall B', 'yes', 'listing', 'after-hours', 'secret'),
		 (2027, 'Late Static', '2027-03-14', '21:30', '23:30', 'hall b', NULL, 'listing', 'late-static', NULL)`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAPIAuth(t *testing.T) {
	srv, _ := setup(t)
	path := "/sxsw/api/v1/years"
	if code, h, _ := get(t, srv, path, ""); code != 401 || !strings.HasPrefix(h.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("no token: %d %q", code, h.Get("WWW-Authenticate"))
	}
	for name, tok := range map[string]string{
		"MCP token (aud is the MCP URL)": token(t, nil, key),
		"wrong key":                      token(t, jwt.MapClaims{"aud": "sxsw-web"}, otherKey),
		"id token":                       webToken(t, jwt.MapClaims{"typ": "Id"}),
		"client credential":              webToken(t, jwt.MapClaims{"sub": nil, "groups": nil}),
	} {
		if code, _, _ := get(t, srv, path, tok); code != 401 {
			t.Errorf("%s: %d, want 401", name, code)
		}
	}
	if code, _, _ := get(t, srv, path, webToken(t, jwt.MapClaims{"groups": []string{"other"}})); code != 403 {
		t.Errorf("outside the group: %d, want 403", code)
	}
	code, h, m := get(t, srv, path, webToken(t, nil))
	if code != 200 || h.Get("Cache-Control") != "private, max-age=60" {
		t.Fatalf("web token: %d %q %v", code, h.Get("Cache-Control"), m)
	}
	if ys := m["years"].([]any); len(ys) != 1 || ys[0].(float64) != 2027 {
		t.Fatalf("years: %v", m)
	}
	// A web token doesn't open the MCP endpoint.
	if r := post(t, srv, webToken(t, nil)); r.StatusCode != 401 {
		t.Errorf("web token on MCP: %d, want 401", r.StatusCode)
	}
	if code, _, _ := get(t, srv, "/sxsw/api/v1/nope", webToken(t, nil)); code != 404 {
		t.Errorf("unknown route: %d", code)
	}
	if code, _, m := get(t, srv, "/sxsw/api/v1/venues", webToken(t, nil)); code != 400 || m["error"] != "invalid_request" {
		t.Errorf("no year: %d %v", code, m)
	}
	if code, _, _ := get(t, srv, "/sxsw/api/v1/parties?year=2027&date=14.03.", webToken(t, nil)); code != 400 {
		t.Errorf("bad date: %d", code)
	}
}

func TestAPIVenues(t *testing.T) {
	srv, pool := setup(t)
	seedVenues(t, pool)
	tok := webToken(t, nil)

	code, _, m := get(t, srv, "/sxsw/api/v1/venues?year=2027", tok)
	if code != 200 || m["type"] != "FeatureCollection" {
		t.Fatalf("%d %v", code, m)
	}
	fs := m["features"].([]any)
	if len(fs) != 1 {
		t.Fatalf("features: %s", mustJSON(m))
	}
	f := fs[0].(map[string]any)
	coords := f["geometry"].(map[string]any)["coordinates"].([]any)
	props := f["properties"].(map[string]any)
	if coords[0].(float64) != -97.7395 || coords[1].(float64) != 30.2635 {
		t.Errorf("coordinates are [lng, lat]: %v", coords)
	}
	// Static Night, After Hours and Late Static all say Hall B in some spelling.
	if props["parties"].(float64) != 3 {
		t.Errorf("parties at hall b: %v", props)
	}
	if _, ok := props["notes"]; ok {
		t.Errorf("notes leaked: %v", props)
	}
	if u := m["unplaced"].([]any); len(u) != 1 || u[0].(map[string]any)["name"] != "The Example Bar" {
		t.Errorf("unplaced: %v", u)
	}
	if u := m["unmatched"].([]any); len(u) != 1 || u[0].(map[string]any)["venue"] != "Rooftop" {
		t.Errorf("unmatched: %v", u)
	}

	// A venue added later picks up its parties; a rename lets them go again.
	ctx := context.Background()
	link := func(key string) *int64 {
		var id *int64
		if err := pool.QueryRow(ctx, `SELECT venue_id FROM parties WHERE source_key = $1`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if link("late-lanterns") != nil {
		t.Fatal("Rooftop linked before it exists")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO venues (year, name) VALUES (2027, 'ROOFTOP')`); err != nil {
		t.Fatal(err)
	}
	if link("late-lanterns") == nil {
		t.Fatal("a new venue didn't pick up its party")
	}
	if _, err := pool.Exec(ctx, `UPDATE venues SET name = 'Roof Deck' WHERE name = 'ROOFTOP'`); err != nil {
		t.Fatal(err)
	}
	if link("late-lanterns") != nil {
		t.Fatal("a renamed venue kept a party that names the old name")
	}
	// A party moved to another venue follows its text.
	if _, err := pool.Exec(ctx, `UPDATE parties SET venue = 'The Example Bar' WHERE source_key = 'after-hours'`); err != nil {
		t.Fatal(err)
	}
	var bar int64
	pool.QueryRow(ctx, `SELECT id FROM venues WHERE name = 'The Example Bar'`).Scan(&bar)
	if l := link("after-hours"); l == nil || *l != bar {
		t.Fatalf("moved party: %v, want %d", l, bar)
	}
	// upsert_venue sets coordinates; the venue then shows on the map.
	w, err := connect(t, srv, token(t, jwt.MapClaims{"groups": []string{"sxsw", "sxsw-write"}}, key))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if out, isErr := call(t, w, "upsert_venue", map[string]any{"year": 2027, "name": "The Example Bar", "lat": 30.2601, "lng": -97.7301}); isErr || out["result"] != "changed" {
		t.Fatalf("upsert_venue: %v", out)
	}
	if _, _, m := get(t, srv, "/sxsw/api/v1/venues?year=2027", tok); len(m["features"].([]any)) != 2 {
		t.Fatalf("after upsert_venue: %s", mustJSON(m))
	}
	// Coordinates come in pairs.
	if _, err := pool.Exec(ctx, `UPDATE venues SET lng = NULL WHERE name = 'The Example Bar'`); err == nil {
		t.Fatal("lat without lng was accepted (lng cleared)")
	}
}

func TestAPIParties(t *testing.T) {
	srv, pool := setup(t)
	seedVenues(t, pool)
	tok := webToken(t, nil)

	code, _, m := get(t, srv, "/sxsw/api/v1/parties?year=2027&date=2027-03-14", tok)
	if code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	ps := m["parties"].([]any)
	byName := map[string]map[string]any{}
	var order []string
	for _, p := range ps {
		p := p.(map[string]any)
		byName[p["name"].(string)] = p
		order = append(order, p["name"].(string))
	}
	if strings.Join(order, ",") != "Comet Day Party,Static Night,Late Static,After Hours" {
		t.Fatalf("order: %v", order)
	}
	names := func(p map[string]any) string {
		var out []string
		for _, o := range p["overlaps"].([]any) {
			out = append(out, o.(map[string]any)["name"].(string))
		}
		return strings.Join(out, ",")
	}
	// 23:00–02:00 runs past midnight: it overlaps 21:30–23:30, not 14:00–18:00.
	if got := names(byName["After Hours"]); got != "Late Static" {
		t.Errorf("After Hours overlaps %q", got)
	}
	if got := names(byName["Static Night"]); got != "Comet Day Party,Late Static" {
		t.Errorf("Static Night overlaps %q", got)
	}
	ah := byName["After Hours"]
	if ah["start_time"] != "23:00" || ah["end_time"] != "02:00" || ah["venue_id"] == nil {
		t.Errorf("After Hours: %v", ah)
	}
	for _, k := range []string{"notes", "source", "source_key", "search", "first_seen"} {
		if _, ok := ah[k]; ok {
			t.Errorf("%s leaked", k)
		}
	}

	// Filters: by venue, free. Overlaps still count the whole day.
	venue := int64(ah["venue_id"].(float64))
	_, _, m = get(t, srv, "/sxsw/api/v1/parties?year=2027&free=1&venue_id="+itoa(venue), tok)
	if ps := m["parties"].([]any); len(ps) != 1 || ps[0].(map[string]any)["name"] != "After Hours" ||
		names(ps[0].(map[string]any)) != "Late Static" {
		t.Fatalf("free at hall b: %s", mustJSON(m))
	}

	// The list_parties tool goes by the same: past midnight, and the whole day.
	s, err := connect(t, srv, token(t, nil, key))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out, _ := call(t, s, "list_parties", map[string]any{"year": 2027, "date": "2027-03-14", "free": true})
	tool := map[string]string{}
	for _, p := range out["rows"].([]any) {
		p := p.(map[string]any)
		tool[p["name"].(string)] = mustJSON(p["overlaps"])
		if p["e"] != nil || p["search"] != nil {
			t.Errorf("list_parties shows its own columns: %s", mustJSON(p))
		}
	}
	if tool["After Hours"] != `["Late Static"]` || tool["Late Static"] != "" {
		t.Errorf("list_parties: %v", tool)
	}

	// Cancelled ones: left out, and not counted as overlaps, unless asked for.
	pool.Exec(context.Background(), `UPDATE parties SET status = 'cancelled' WHERE source_key = 'late-static'`)
	_, _, m = get(t, srv, "/sxsw/api/v1/parties?year=2027&date=2027-03-14", tok)
	for _, p := range m["parties"].([]any) {
		p := p.(map[string]any)
		if p["name"] == "Late Static" || strings.Contains(names(p), "Late Static") {
			t.Fatalf("cancelled party shown: %s", mustJSON(m))
		}
	}
	_, _, m = get(t, srv, "/sxsw/api/v1/parties?year=2027&date=2027-03-14&include_cancelled=1", tok)
	if len(m["parties"].([]any)) != 4 {
		t.Fatalf("include_cancelled: %s", mustJSON(m))
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }
