// Package sound is the server side of sound analysis (docver set
// sxsw-artist-insights, changes/sound-analysis.md): the work list for the sxsw-sound
// worker, the results it posts, the sound neighbours recomputed on every write, the
// run log, and the wake-up the worker long-polls for. The routes are served over the
// token API (group sxsw-write) and over a Unix socket on apps-1 (no token; the
// socket's permissions and the peer's uid are the credential).
package sound

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// Neighbours: sound edges kept per artist.
	Neighbours = 10
	// EmbeddingLen: effnet-discogs embedding size.
	EmbeddingLen = 1280
	// MaxWait caps GET /v1/sound/wait.
	MaxWait = 300 * time.Second
	// DefaultWait when the worker gives no timeout.
	DefaultWait = 60 * time.Second
	// Category in refresh_log.
	Category = "sound"
)

// Service holds the pool and the in-memory wake flag. Ctx is the server's lifetime:
// long polls end when it does.
type Service struct {
	DB  *pgxpool.Pool
	Log *slog.Logger
	Ctx context.Context

	mu        sync.Mutex
	pending   bool
	year      int
	requested time.Time
	handedOut time.Time
	wake      chan struct{}
}

// Request asks the worker for a run over year: the next (or a waiting) GET
// /v1/sound/wait returns it. A second request before it is handed out replaces the
// year. Not persisted: a restart forgets it, and the schedule asks again.
func (s *Service) Request(year int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending, s.year, s.requested = true, year, time.Now()
	if s.wake != nil {
		close(s.wake)
	}
	s.wake = make(chan struct{})
}

// Wait blocks until a run is requested (and takes the request), the timeout passes,
// ctx ends or the server stops. One waiter gets each request.
func (s *Service) Wait(ctx context.Context, timeout time.Duration) (bool, int) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var stop <-chan struct{}
	if s.Ctx != nil {
		stop = s.Ctx.Done()
	}
	for {
		s.mu.Lock()
		if s.pending {
			s.pending, s.handedOut = false, time.Now()
			y := s.year
			s.mu.Unlock()
			return true, y
		}
		if s.wake == nil {
			s.wake = make(chan struct{})
		}
		ch := s.wake
		s.mu.Unlock()
		select {
		case <-ch:
		case <-timer.C:
			return false, 0
		case <-ctx.Done():
			return false, 0
		case <-stop:
			return false, 0
		}
	}
}

// WakeState is what enrichment_status shows of the flag.
type WakeState struct {
	Pending       bool       `json:"pending"`
	Year          int        `json:"year,omitempty"`
	LastRequested *time.Time `json:"last_requested,omitempty"`
	LastHandedOut *time.Time `json:"last_handed_out,omitempty"`
}

func (s *Service) Wake() WakeState {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := WakeState{Pending: s.pending}
	if s.pending {
		w.Year = s.year
	}
	if !s.requested.IsZero() {
		t := s.requested
		w.LastRequested = &t
	}
	if !s.handedOut.IsZero() {
		t := s.handedOut
		w.LastHandedOut = &t
	}
	return w
}

// Schedule requests a run for the latest year every interval, the first one interval
// after the last run the worker logged (or the last request), so a restart doesn't
// ask at once.
func (s *Service) Schedule(ctx context.Context, every time.Duration) {
	for {
		var last time.Time
		s.DB.QueryRow(ctx, `SELECT coalesce(max(run_at), 'epoch') FROM refresh_log WHERE category = $1`, Category).Scan(&last)
		s.mu.Lock()
		if s.requested.After(last) {
			last = s.requested
		}
		s.mu.Unlock()
		wait := time.Until(last.Add(every))
		if wait < time.Minute {
			wait = time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		var year int
		if err := s.DB.QueryRow(ctx, `SELECT coalesce(max(year), 0) FROM artists`).Scan(&year); err == nil && year > 0 {
			s.Request(year)
			if s.Log != nil {
				s.Log.Info("sound run requested", "year", year, "by", "schedule")
			}
		}
	}
}
