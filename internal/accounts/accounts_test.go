package accounts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCanUse(t *testing.T) {
	const ok = `{"email":"x@example.com","enabled":true,"email_verified":true,"groups":["sxsw"]}`
	for name, c := range map[string]struct {
		status int
		body   string
		can    bool
		fails  bool
	}{
		"in the group":     {200, ok, true, false},
		"write group only": {200, strings.Replace(ok, `"sxsw"`, `"sxsw-write"`, 1), true, false},
		"another group":    {200, strings.Replace(ok, `"sxsw"`, `"docs"`, 1), false, false},
		"no groups":        {200, `{"email":"x@example.com","enabled":true,"email_verified":true}`, false, false},
		"disabled":         {200, strings.Replace(ok, `"enabled":true`, `"enabled":false`, 1), false, false},
		"not checked":      {200, strings.Replace(ok, `"email_verified":true`, `"email_verified":false`, 1), false, false},
		"expired":          {200, strings.Replace(ok, `{`, `{"user_expires":1000,`, 1), false, false},
		"not yet expired":  {200, strings.Replace(ok, `{`, `{"user_expires":99999999999,`, 1), true, false},
		"nobody":           {404, `{"timestamp":1,"error":"NotFound","message":"no rows"}`, false, false},
		"wrong address":    {404, `<html>`, false, true},
		"wrong key":        {401, `{"error":"Unauthorized"}`, false, true},
		"down":             {502, `error code: 502`, false, true},
		"something else":   {200, `{}`, false, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "API-Key app$secret" || r.URL.EscapedPath() != "/auth/v1/users/email/a%2Fb@example.com" {
				t.Errorf("asked %s with %q", r.URL.EscapedPath(), r.Header.Get("Authorization"))
			}
			w.WriteHeader(c.status)
			w.Write([]byte(c.body))
		}))
		s := &Service{Issuer: srv.URL + "/auth/v1/", Key: "app$secret", Groups: []string{"sxsw", "sxsw-write"}, HTTP: srv.Client()}
		can, err := s.CanUse(context.Background(), "u1", "a/b@example.com")
		srv.Close()
		if can != c.can || (err != nil) != c.fails {
			t.Errorf("%s: %v %v", name, can, err)
		}
		if _, err = s.CanUse(context.Background(), "u1", "a/b@example.com"); err == nil || strings.Contains(err.Error(), "example.com") || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: no connection: %v", name, err) // not the address, not the key
		}
	}
}

func TestTries(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	s := &Service{Issuer: srv.URL, HTTP: srv.Client()}
	for i := range maxTries + 1 {
		if _, err := s.CanUse(context.Background(), "u1", "x@example.com"); errors.Is(err, ErrTries) != (i == maxTries) {
			t.Fatalf("try %d: %v", i+1, err)
		}
	}
	if _, err := s.CanUse(context.Background(), "u2", "x@example.com"); errors.Is(err, ErrTries) {
		t.Error("another person's tries count")
	}
	s.day = "2026-01-01"
	if _, err := s.CanUse(context.Background(), "u1", "x@example.com"); errors.Is(err, ErrTries) {
		t.Error("yesterday's tries count")
	}
}
