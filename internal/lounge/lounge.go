// Package lounge plays YouTube videos on a TV that was paired by its code, through
// YouTube's "lounge" service, as the YouTube app on a phone does. That is not a documented
// API: it can change without notice, so everything that knows it is in this package.
// Learnt from pyytlounge (MIT) and a trial on a Roku (docver sxsw-web, changes/tv-trial.md).
//
// A screen's id and its tokens let anyone play on the TV. They are in the bodies and
// addresses of requests, so no error of this package has an address or an answer in it.
package lounge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ErrCode = errors.New("YouTube does not know this code: take a new one from the TV")
	// ErrSilent: YouTube takes the call also when the TV is off or in another app, and calls
	// it online. Only that the TV reports nothing tells.
	ErrSilent = errors.New("the TV does not answer: open YouTube on the TV, then try again")
	ErrDown   = errors.New("YouTube's TV service does not answer as expected")

	errLost = errors.New("the connection to the TV is over")
	errLeft = errors.New("who asked has gone")
)

// State is what the TV last reported.
type State struct {
	// Playing, paused, ad, loading or ended.
	State string  `json:"state"`
	Video string  `json:"video_id"`
	At    float64 `json:"at"` // seconds into the video when it was reported
}

type Service struct {
	Ctx  context.Context // ends the listening
	Log  *slog.Logger
	HTTP *http.Client // without a timeout: listening is one long answer
	Base string
	Name string        // what the TV shows as the device
	Wait time.Duration // for the TV to report
	Idle time.Duration // a TV nobody uses is left alone after this

	mu   sync.Mutex
	open map[string]*session // by screen
}

func New(ctx context.Context, client *http.Client, log *slog.Logger) *Service {
	return &Service{Ctx: ctx, Log: log, HTTP: client, Base: "https://www.youtube.com/api/lounge",
		Name: "SXSW", Wait: 10 * time.Second, Idle: 30 * time.Minute}
}

// post sends a form; the answer's status, or ErrDown without one.
func (s *Service) post(ctx context.Context, path string, query, form url.Values) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	u := s.Base + path
	if query != nil {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, "POST", u, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, ErrDown
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.HTTP.Do(req)
	if err != nil {
		return 0, nil, ErrDown // its text has the address
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, nil, ErrDown
	}
	return res.StatusCode, b, nil
}

func down(what string, status int) error { return fmt.Errorf("%w (%s: %d)", ErrDown, what, status) }

// Pair exchanges the code a TV shows for its screen id.
func (s *Service) Pair(ctx context.Context, code string) (screen string, err error) {
	code = strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, code)
	if len(code) != 12 {
		return "", ErrCode
	}
	status, b, err := s.post(ctx, "/pairing/get_screen", nil, url.Values{"pairing_code": {code}})
	if err != nil {
		return "", err
	}
	if status >= 400 && status < 500 {
		return "", ErrCode
	}
	var out struct {
		Screen struct {
			ID string `json:"screenId"`
		}
	}
	if status != 200 || json.Unmarshal(b, &out) != nil || out.Screen.ID == "" {
		return "", down("pair", status)
	}
	return out.Screen.ID, nil
}

// token: a fresh one for a screen; they last two weeks, so they are not kept.
func (s *Service) token(ctx context.Context, screen string) (string, error) {
	status, b, err := s.post(ctx, "/pairing/get_lounge_token_batch", nil, url.Values{"screen_ids": {screen}})
	if err != nil {
		return "", err
	}
	var out struct {
		Screens []struct {
			Token string `json:"loungeToken"`
		}
	}
	if status != 200 || json.Unmarshal(b, &out) != nil || len(out.Screens) == 0 || out.Screens[0].Token == "" {
		return "", down("token", status)
	}
	return out.Screens[0].Token, nil
}

// Play puts a video on the TV and waits until the TV reports it, or the ad before it.
func (s *Service) Play(ctx context.Context, screen, video string) (State, error) {
	return s.do(ctx, screen, video, "setPlaylist", url.Values{"req0_videoId": {video}})
}

// Pause and Resume what is on; ErrSilent when the TV isn't there.
func (s *Service) Pause(ctx context.Context, screen string) error {
	_, err := s.do(ctx, screen, "", "pause", nil)
	return err
}
func (s *Service) Resume(ctx context.Context, screen string) error {
	_, err := s.do(ctx, screen, "", "play", nil)
	return err
}

// Now is what the TV last reported, nil when nothing connects it to us.
func (s *Service) Now(screen string) *State {
	s.mu.Lock()
	x := s.open[screen]
	s.mu.Unlock()
	if x == nil {
		return nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.used = time.Now() // somebody has the remote open
	if x.over || x.now.State == "" {
		return nil
	}
	now := x.now
	return &now
}

// Forget ends the connection to a TV.
func (s *Service) Forget(screen string) {
	s.mu.Lock()
	x := s.open[screen]
	s.mu.Unlock()
	if x != nil {
		x.end()
	}
}

func (s *Service) do(ctx context.Context, screen, video, command string, args url.Values) (State, error) {
	for try := 0; ; try++ {
		x, fresh, err := s.session(ctx, screen)
		if err != nil {
			return State{}, err
		}
		wait := s.Wait
		if !fresh {
			wait /= 2 // the TV is there already, or this connection is no good any more
		}
		st, err := x.do(ctx, video, command, args, wait)
		if err == nil {
			return st, nil
		}
		if errors.Is(err, errLeft) {
			return State{}, ctx.Err() // the TV has the command, and others may be listening to it
		}
		x.end()
		if errors.Is(err, errLost) || errors.Is(err, ErrSilent) {
			if !fresh && try == 0 {
				continue // once more with a new connection
			}
			err = ErrSilent
		}
		return State{}, err
	}
}

// session returns the open connection to a TV, or makes one.
func (s *Service) session(ctx context.Context, screen string) (x *session, fresh bool, err error) {
	s.mu.Lock()
	x = s.open[screen]
	s.mu.Unlock()
	if x != nil {
		return x, false, nil
	}
	token, err := s.token(ctx, screen)
	if err != nil {
		return nil, false, err
	}
	lctx, cancel := context.WithCancel(s.Ctx)
	x = &session{s: s, screen: screen, token: token, cancel: cancel, changed: make(chan struct{}), used: time.Now()}
	if err := x.connect(ctx); err != nil {
		cancel()
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if other := s.open[screen]; other != nil { // somebody else was faster
		cancel()
		return other, false, nil
	}
	if s.open == nil {
		s.open = map[string]*session{}
	}
	s.open[screen] = x
	go x.listen(lctx)
	return x, true, nil
}

// session is a connection to one TV.
type session struct {
	s             *Service
	screen, token string
	cancel        context.CancelFunc

	sending sync.Mutex // one command after the other: they are numbered

	mu       sync.Mutex
	sid, gid string
	last     int // the last event heard
	sent     int
	now      State
	reported bool   // since the last command
	want     string // the video asked for, whose report is waited for
	changed  chan struct{}
	used     time.Time
	over     bool
}

func (x *session) end() {
	x.mu.Lock()
	if !x.over {
		x.over = true
		close(x.changed)
	}
	x.mu.Unlock()
	x.cancel()
	x.s.mu.Lock()
	if x.s.open[x.screen] == x {
		delete(x.s.open, x.screen)
	}
	x.s.mu.Unlock()
}

func (x *session) connect(ctx context.Context) error {
	device := make([]byte, 0, 32)
	for _, r := range x.s.Name { // the same device each time, or the TV's list of them grows
		device = append(device, []byte(strconv.FormatInt(int64(r), 16))...)
	}
	status, b, err := x.s.post(ctx, "/bc/bind", url.Values{"RID": {"1"}, "VER": {"8"}, "CVER": {"1"}, "auth_failure_option": {"send_error"}}, url.Values{
		"app": {"web"}, "mdx-version": {"3"}, "name": {x.s.Name}, "id": {string(device)}, "device": {"REMOTE_CONTROL"},
		"capabilities": {"que,dsdtr,atp,vsp"}, "magnaKey": {"cloudPairedDevice"}, "ui": {"false"}, "theme": {"cl"},
		"deviceContext": {"user_agent=dunno&window_width_points=&window_height_points=&os_name=android&ms="},
		"loungeIdToken": {x.token}})
	if err != nil {
		return err
	}
	if status != 200 {
		return down("connect", status)
	}
	x.hear(strings.NewReader(string(b)))
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.sid == "" || x.gid == "" {
		return down("connect", status)
	}
	return nil
}

// query is what every request of a connection has; call it with mu held.
func (x *session) query() url.Values {
	return url.Values{"name": {x.s.Name}, "loungeIdToken": {x.token}, "SID": {x.sid}, "AID": {strconv.Itoa(x.last)}, "gsessionid": {x.gid},
		"device": {"REMOTE_CONTROL"}, "app": {"youtube-desktop"}, "VER": {"8"}, "v": {"2"}}
}

// do sends a command and waits until the TV reports something: with a video, that one.
func (x *session) do(ctx context.Context, video, command string, args url.Values, wait time.Duration) (State, error) {
	x.sending.Lock()
	x.mu.Lock()
	known := x.now.State != ""
	x.reported, x.want, x.used = false, video, time.Now()
	x.sent++
	form := url.Values{"count": {"1"}, "ofs": {strconv.Itoa(x.sent)}, "req0__sc": {command}}
	for k, v := range args {
		form[k] = v
	}
	q := x.query()
	q.Set("RID", strconv.Itoa(x.sent+1))
	x.mu.Unlock()
	status, _, err := x.s.post(ctx, "/bc/bind", q, form)
	x.sending.Unlock()
	switch {
	case err != nil:
		return State{}, err
	case status == 400 || status == 401 || status == 404 || status == 410:
		return State{}, errLost
	case status != 200:
		return State{}, down(command, status)
	}
	if video == "" && known {
		return State{}, nil // it is there, and says so when it has done it
	}
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	for {
		x.mu.Lock()
		now, reported, over, changed, wanted := x.now, x.reported, x.over, x.changed, x.want
		x.mu.Unlock()
		switch {
		case over:
			return State{}, errLost
		case reported:
			return now, nil
		case wanted != video:
			return State{State: "loading", Video: wanted}, nil // somebody asked for another one meanwhile
		}
		select {
		case <-changed:
		case <-timeout.C:
			return State{}, ErrSilent
		case <-ctx.Done():
			return State{}, errLeft
		}
	}
}

// listen hears what the TV reports until the connection is over or nobody uses it.
func (x *session) listen(ctx context.Context) {
	defer x.end()
	for failed := 0; failed < 5; {
		x.mu.Lock()
		over, idle := x.over, time.Since(x.used) > x.s.Idle
		q := x.query()
		x.mu.Unlock()
		if over || idle || ctx.Err() != nil {
			return
		}
		q.Set("RID", "rpc")
		q.Set("CI", "0")
		q.Set("TYPE", "xmlhttp")
		// YouTube ends the answer now and then; it never lasts longer than this.
		lctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		req, err := http.NewRequestWithContext(lctx, "GET", x.s.Base+"/bc/bind?"+q.Encode(), nil)
		if err != nil {
			cancel()
			return
		}
		res, err := x.s.HTTP.Do(req)
		heard := false
		if err == nil {
			if res.StatusCode == 200 {
				heard = x.hear(res.Body)
			} else if res.StatusCode < 500 {
				failed = 5 // the connection is not known any more
			}
			res.Body.Close()
		}
		cancel()
		if heard {
			failed = 0
			continue
		}
		failed++
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
	x.s.Log.Info("tv: connection over")
}

// hear reads events as they come: a length, then a list [[number, [name, arguments...]], ...].
// Whether there were any.
func (x *session) hear(r io.Reader) (any bool) {
	d := json.NewDecoder(r)
	for {
		var chunk json.RawMessage
		if d.Decode(&chunk) != nil {
			return any
		}
		var events [][2]json.RawMessage
		if chunk[0] != '[' || json.Unmarshal(chunk, &events) != nil {
			continue // the length
		}
		for _, e := range events {
			var n int
			var event []json.RawMessage
			var name string
			if json.Unmarshal(e[0], &n) != nil || json.Unmarshal(e[1], &event) != nil || len(event) == 0 || json.Unmarshal(event[0], &name) != nil {
				continue
			}
			any = true
			x.event(n, name, event[1:])
		}
	}
}

var states = map[string]string{"-1": "ended", "0": "ended", "1": "playing", "2": "paused", "3": "loading", "5": "loading", "1081": "ad"}

func (x *session) event(n int, name string, args []json.RawMessage) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.over { // the rest of what was being read: nobody waits for it, and changed is closed
		return
	}
	x.last = max(x.last, n)
	text := func() (s string) {
		if len(args) > 0 {
			json.Unmarshal(args[0], &s)
		}
		return s
	}
	switch name {
	case "c":
		x.sid = text()
	case "S":
		x.gid = text()
	case "loungeScreenDisconnected":
		x.over = true
		close(x.changed)
		x.cancel()
	case "nowPlaying", "onStateChange", "adPlaying":
		var a struct {
			State   string `json:"state"`
			Time    string `json:"currentTime"`
			Video   string `json:"videoId"`
			Content string `json:"contentVideoId"`
		}
		if len(args) == 0 || json.Unmarshal(args[0], &a) != nil {
			return
		}
		if name == "adPlaying" {
			a.State, a.Video, a.Time = "1081", a.Content, "0"
		}
		st := states[a.State]
		if st == "" || (name == "nowPlaying" && a.Video == "") { // nothing is on
			return
		}
		if a.Video != "" {
			x.now.Video = a.Video
		}
		x.now.State = st
		x.now.At, _ = strconv.ParseFloat(a.Time, 64)
		// Late news of the video before is no answer to the command, nor is its ad. An ad
		// that begins without saying for which video is.
		if x.want == "" || x.now.Video == x.want || (st == "ad" && a.Video == "") {
			x.reported = true
		}
		close(x.changed)
		x.changed = make(chan struct{})
	}
}
