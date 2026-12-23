package enrich

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Background runs enrichment inside the server: on a schedule, and when the
// start_enrichment tool asks. One run at a time.
type Background struct {
	Pool *pgxpool.Pool
	Cfg  Config

	mu       sync.Mutex
	running  bool
	year     int
	started  time.Time
	finished time.Time
	last     *Summary
	lastErr  string
}

type Status struct {
	Running  bool       `json:"running"`
	Year     int        `json:"year,omitempty"`
	Started  *time.Time `json:"started,omitempty"`
	Finished *time.Time `json:"finished,omitempty"`
	Last     *Summary   `json:"last,omitempty"`
	Error    string     `json:"error,omitempty"`
}

func (b *Background) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := Status{Running: b.running, Year: b.year, Last: b.last, Error: b.lastErr}
	if !b.started.IsZero() {
		t := b.started
		s.Started = &t
	}
	if !b.finished.IsZero() {
		t := b.finished
		s.Finished = &t
	}
	return s
}

// Start begins a run for year in the background, unless one is running. ctx is the
// server's lifetime, not a request's.
func (b *Background) Start(ctx context.Context, year int) bool {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return false
	}
	b.running, b.year, b.started, b.lastErr = true, year, time.Now(), ""
	b.mu.Unlock()
	go func() {
		sum, err := Run(ctx, b.Pool, year, b.Cfg)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.running, b.finished, b.last = false, time.Now(), &sum
		if err != nil {
			b.lastErr = err.Error()
			b.Cfg.Log.Warn("enrichment", "year", year, "err", err)
		} else {
			b.Cfg.Log.Info("enrichment", "year", year, "artists", sum.Artists, "errors", sum.Errors)
		}
	}()
	return true
}

// Schedule starts a run for the latest year every interval, the first one interval
// after the last logged run (so a restart doesn't start one at once).
func (b *Background) Schedule(ctx context.Context, every time.Duration) {
	for {
		var last time.Time
		b.Pool.QueryRow(ctx, `SELECT coalesce(max(run_at), 'epoch') FROM refresh_log WHERE category = 'artist-sources'`).Scan(&last)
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
		if err := b.Pool.QueryRow(ctx, `SELECT coalesce(max(year), 0) FROM artists`).Scan(&year); err == nil && year > 0 {
			b.Start(ctx, year)
		}
		// wait for it, so the next turn reads its refresh_log row
		for b.Status().Running {
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
		}
	}
}
