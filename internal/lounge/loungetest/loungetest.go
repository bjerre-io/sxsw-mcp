// Package loungetest is a pretend TV with YouTube's lounge service in front of it, after
// what a Roku answered in the trial of 2026-12-24.
package loungetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

const (
	Code   = "123456789012" // what the TV shows
	Screen = "SECRET-SCREEN"
	Token  = "SECRET-TOKEN"
)

type TV struct {
	n        string // its number in a Row
	mu       sync.Mutex
	closed   bool // YouTube is not open on the TV, or it sleeps
	ad       bool // an ad comes first and stays
	video    string
	state    string
	sid      int
	events   []string
	wake     chan struct{}
	Connects int
}

// Row is several TVs, up to ten: the code of number n ends in n, and so do its secrets.
type Row []*TV

func (row Row) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	for _, field := range []string{"pairing_code", "screen_ids", "loungeIdToken"} {
		if v := r.Form.Get(field); v != "" {
			if n := int(v[len(v)-1] - '0'); n >= 0 && n < len(row) {
				row[n].n = fmt.Sprint(n)
				row[n].ServeHTTP(w, r)
				return
			}
		}
	}
	http.NotFound(w, r)
}

func (t *TV) with(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f()
}

// Off closes YouTube on the TV, or opens it. The service goes on answering ok.
func (t *TV) Off(off bool) { t.with(func() { t.closed = off }) }
func (t *TV) Ad(ad bool)   { t.with(func() { t.ad = ad }) }

// Drop makes the service forget the connection.
func (t *TV) Drop() { t.with(func() { t.sid++; t.signal() }) }

// Leave: the person closes YouTube, and the TV says so.
func (t *TV) Leave() {
	t.with(func() { t.closed = true; t.push("loungeScreenDisconnected", map[string]string{}) })
}

// On is what the TV shows.
func (t *TV) On() (video, state string) {
	t.with(func() { video, state = t.video, t.state })
	return
}

func (t *TV) signal() {
	if t.wake != nil {
		close(t.wake)
	}
	t.wake = make(chan struct{})
}
func (t *TV) push(name string, arg any) {
	b, _ := json.Marshal([]any{[]any{len(t.events), []any{name, arg}}})
	t.events = append(t.events, string(b))
	t.signal()
}

func (t *TV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	chunk := func(s string) { fmt.Fprintf(w, "%d\n%s\n", len(s)+1, s) }
	t.mu.Lock()
	defer t.mu.Unlock()
	code, token := Code, Token+t.n
	if t.n != "" {
		code = Code[:11] + t.n
	}
	switch {
	case r.URL.Path == "/pairing/get_screen":
		if r.Form.Get("pairing_code") != code {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"screen": {"screenId": %q, "loungeToken": %q, "name": "YouTube on TV"}}`, Screen+t.n, token)
	case r.URL.Path == "/pairing/get_lounge_token_batch":
		fmt.Fprintf(w, `{"screens": [{"screenId": %q, "loungeToken": %q}]}`, r.Form.Get("screen_ids"), token)
	case r.URL.Path != "/bc/bind" || r.Form.Get("loungeIdToken") != token:
		w.WriteHeader(401)
	case r.Form.Get("SID") == "":
		t.Connects++
		t.sid++
		t.events = nil
		first, _ := json.Marshal([]any{[]any{0, []any{"c", fmt.Sprint("sid", t.sid), "", 8}}, []any{1, []any{"S", "gid"}}})
		chunk(string(first))
		t.events = []string{"", ""}
		if !t.closed && t.video != "" {
			t.push("nowPlaying", map[string]string{"videoId": t.video, "state": t.state, "currentTime": "42.5"})
		}
	case r.Form.Get("SID") != fmt.Sprint("sid", t.sid):
		http.Error(w, "Unknown SID", 400)
	case r.Method == "POST":
		if t.closed {
			return
		}
		switch r.Form.Get("req0__sc") {
		case "setPlaylist":
			if t.video != "" { // late news of what was on
				t.push("nowPlaying", map[string]string{"videoId": t.video, "state": t.state, "currentTime": "50"})
			}
			t.video, t.state = r.Form.Get("req0_videoId"), "1"
			if t.ad {
				t.state = "1081"
				t.push("adPlaying", map[string]string{"contentVideoId": t.video, "adState": "1"})
				return
			}
			t.push("nowPlaying", map[string]string{"videoId": t.video, "state": "3", "currentTime": "0"})
		case "pause":
			t.state = "2"
		case "play":
			t.state = "1"
		}
		t.push("onStateChange", map[string]string{"state": t.state, "currentTime": "1.5"})
	default:
		sid := t.sid
		var n int
		fmt.Sscan(r.Form.Get("AID"), &n)
		for n++; ; n++ {
			for len(t.events) <= n || sid != t.sid {
				if sid != t.sid {
					return
				}
				if t.wake == nil {
					t.wake = make(chan struct{})
				}
				wake := t.wake
				w.(http.Flusher).Flush()
				t.mu.Unlock()
				select {
				case <-wake:
				case <-r.Context().Done():
				}
				t.mu.Lock()
				if r.Context().Err() != nil {
					return
				}
			}
			chunk(t.events[n])
		}
	}
}
