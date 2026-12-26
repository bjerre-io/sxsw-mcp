// Package accounts asks Rauthy whether a mail address belongs to somebody who can use the
// app, for inviting them (docver sxsw-web changes/invite-by-mail.md). It takes an API key
// that may only read users; nothing but yes or no leaves this package, and no error has
// the address in it, since errors are logged.
package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	timeout  = 5 * time.Second
	maxTries = 20 // addresses a person may ask about in a day
)

// ErrTries: the person asked about too many addresses today.
var ErrTries = errors.New("too many addresses today: try again tomorrow, or send a join link")

type Service struct {
	Issuer string   // https://auth.bjerre.io/auth/v1/
	Key    string   // <name>$<secret>, Users: read
	Groups []string // any of these can use the app
	HTTP   *http.Client

	mu    sync.Mutex
	day   string
	tries map[string]int // per person; no addresses
}

func (s *Service) try(sub string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := time.Now().UTC().Format(time.DateOnly); d != s.day {
		s.day, s.tries = d, map[string]int{}
	}
	s.tries[sub]++
	return s.tries[sub] <= maxTries
}

// CanUse: whether the address is that of an account that can sign in to the app and be
// asked: enabled, not expired, the address checked, in one of the groups. sub is who wants
// to know.
func (s *Service) CanUse(ctx context.Context, sub, email string) (bool, error) {
	if !s.try(sub) {
		return false, ErrTries
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(s.Issuer, "/")+"/users/email/"+url.PathEscape(email), nil)
	if err != nil {
		return false, errors.New("rauthy: the address makes no request")
	}
	req.Header.Set("Authorization", "API-Key "+s.Key)
	req.Header.Set("Accept", "application/json")
	res, err := s.HTTP.Do(req)
	if err != nil {
		var u *url.Error // says the whole URL
		if errors.As(err, &u) {
			err = u.Err
		}
		return false, fmt.Errorf("rauthy: %w", err)
	}
	defer res.Body.Close()
	var a struct {
		Error    string   `json:"error"`
		Email    string   `json:"email"`
		Enabled  bool     `json:"enabled"`
		Verified bool     `json:"email_verified"`
		Expires  int64    `json:"user_expires"`
		Groups   []string `json:"groups"`
	}
	bad := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&a) != nil
	switch {
	case res.StatusCode == http.StatusNotFound && !bad && a.Error == "NotFound": // any other 404 is a wrong address of Rauthy's
		return false, nil
	case res.StatusCode != http.StatusOK || bad || a.Email == "":
		return false, fmt.Errorf("rauthy: answered %d, not an account", res.StatusCode)
	}
	return a.Enabled && a.Verified && (a.Expires == 0 || a.Expires > time.Now().Unix()) &&
		slices.ContainsFunc(a.Groups, func(g string) bool { return slices.Contains(s.Groups, g) }), nil
}
