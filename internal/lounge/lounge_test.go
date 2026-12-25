package lounge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/lounge/loungetest"
)

func start(t *testing.T) (*Service, *loungetest.TV, *httptest.Server, *bytes.Buffer) {
	tv := &loungetest.TV{}
	srv := httptest.NewServer(tv)
	ctx, cancel := context.WithCancel(context.Background())
	var log bytes.Buffer
	s := New(ctx, &http.Client{}, slog.New(slog.NewTextHandler(&log, nil)))
	s.Base, s.Wait = srv.URL, 400*time.Millisecond
	t.Cleanup(func() { cancel(); srv.CloseClientConnections(); srv.Close() })
	return s, tv, srv, &log
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 200 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(what)
}

// What comes after the disconnect in the same breath, or after Forget, is let go.
func TestEventsAfterTheEnd(t *testing.T) {
	const news = `[2,["onStateChange",{"state":"1","currentTime":"3","videoId":"aaaaaaaaaaa"}]]`
	for _, first := range []string{`[1,["loungeScreenDisconnected"]],`, `[1,["loungeScreenDisconnected"]],[1,["loungeScreenDisconnected"]],`, ""} {
		x := &session{s: &Service{}, cancel: func() {}, changed: make(chan struct{})}
		if first == "" {
			x.end()
		}
		x.hear(strings.NewReader("99 [" + first + news + "]"))
		if x.end(); !x.over || x.now.State != "" {
			t.Errorf("%q: %+v", first, x.now)
		}
	}
}

func TestLounge(t *testing.T) {
	s, tv, srv, log := start(t)
	ctx := context.Background()

	for _, code := range []string{"", "12345", "999 999 999 999"} {
		if _, err := s.Pair(ctx, code); !errors.Is(err, ErrCode) {
			t.Fatalf("code %q: %v", code, err)
		}
	}
	screen, err := s.Pair(ctx, "123 456-789 012")
	if err != nil || screen != loungetest.Screen {
		t.Fatalf("pair: %q %v", screen, err)
	}

	if s.Now(screen) != nil {
		t.Fatal("something is on before anything was asked")
	}
	st, err := s.Play(ctx, screen, "aaaaaaaaaaa")
	if err != nil || st.Video != "aaaaaaaaaaa" || (st.State != "loading" && st.State != "playing") {
		t.Fatalf("play: %+v %v", st, err)
	}
	eventually(t, "not playing", func() bool { n := s.Now(screen); return n != nil && n.State == "playing" })
	if err := s.Pause(ctx, screen); err != nil {
		t.Fatal(err)
	}
	eventually(t, "not paused", func() bool { return s.Now(screen).State == "paused" })
	if err := s.Resume(ctx, screen); err != nil {
		t.Fatal(err)
	}

	// Another one: the late news of the first is not taken for it, and an ad counts.
	tv.Ad(true)
	if st, err = s.Play(ctx, screen, "bbbbbbbbbbb"); err != nil || st.Video != "bbbbbbbbbbb" || st.State != "ad" {
		t.Fatalf("play with an ad: %+v %v", st, err)
	}
	tv.Ad(false)
	if tv.Connects != 1 {
		t.Fatalf("connected %d times", tv.Connects)
	}

	// The service forgot us: connects again by itself.
	tv.Drop()
	if st, err = s.Play(ctx, screen, "ccccccccccc"); err != nil || st.Video != "ccccccccccc" {
		t.Fatalf("play after a drop: %+v %v", st, err)
	}

	// YouTube closed on the TV: the service says ok, and only the silence tells.
	tv.Leave()
	eventually(t, "still there", func() bool { return s.Now(screen) == nil })
	for _, f := range []func() error{
		func() error { _, err := s.Play(ctx, screen, "aaaaaaaaaaa"); return err },
		func() error { return s.Pause(ctx, screen) },
	} {
		if err := f(); !errors.Is(err, ErrSilent) {
			t.Fatalf("closed: %v", err)
		}
	}
	if s.Now(screen) != nil {
		t.Fatal("a silent TV shows something")
	}
	tv.Off(false)
	if _, err = s.Play(ctx, screen, "aaaaaaaaaaa"); err != nil {
		t.Fatalf("open again: %v", err)
	}

	// Asleep without a word, on an open connection.
	tv.Off(true)
	if _, err := s.Play(ctx, screen, "bbbbbbbbbbb"); !errors.Is(err, ErrSilent) {
		t.Fatalf("asleep: %v", err)
	}

	// No service at all: the error keeps the address, with its tokens, to itself.
	srv.CloseClientConnections()
	srv.Close()
	_, err = s.Play(ctx, screen, "aaaaaaaaaaa")
	if !errors.Is(err, ErrDown) || strings.Contains(err.Error()+log.String(), "SECRET") {
		t.Fatalf("down: %v; log %s", err, log)
	}
}

func TestLeftAlone(t *testing.T) {
	s, tv, _, _ := start(t)
	s.Idle = 0
	if _, err := s.Play(context.Background(), loungetest.Screen, "aaaaaaaaaaa"); err != nil && !errors.Is(err, ErrSilent) {
		t.Fatal(err)
	}
	tv.Drop()
	eventually(t, "still connected", func() bool { return s.Now(loungetest.Screen) == nil })
}

// While somebody looks at the remote the connection stays, without a command.
func TestWatchedIsUsed(t *testing.T) {
	s, _, _, _ := start(t)
	if _, err := s.Play(context.Background(), loungetest.Screen, "aaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	x := s.open[loungetest.Screen]
	x.mu.Lock()
	x.used = time.Now().Add(-time.Hour)
	x.mu.Unlock()
	if s.Now(loungetest.Screen) == nil {
		t.Fatal("nothing is on")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if time.Since(x.used) > time.Minute {
		t.Error("asking what is on doesn't count as use")
	}
}

// One phone gives up waiting: the others stay connected to the TV.
func TestCallerLeaves(t *testing.T) {
	s, tv, _, _ := start(t)
	if _, err := s.Play(context.Background(), loungetest.Screen, "aaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	tv.Off(true) // no report comes
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if _, err := s.Play(ctx, loungetest.Screen, "bbbbbbbbbbb"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("left: %v", err)
	}
	if s.Now(loungetest.Screen) == nil {
		t.Fatal("the others lost the TV")
	}
	tv.Off(false)
	if _, err := s.Play(context.Background(), loungetest.Screen, "ccccccccccc"); err != nil || tv.Connects != 1 {
		t.Fatalf("after: %v, connected %d times", err, tv.Connects)
	}
}
