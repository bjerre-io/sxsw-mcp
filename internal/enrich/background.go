package enrich

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/jackc/pgx/v5/pgxpool"
)

// What a run does: MusicBrainz and Deezer (identities, tags, fans, top tracks), YouTube
// (channels and links), or both, YouTube last since it uses the others' answers.
const (
	Sources = "musicbrainz_deezer"
	YouTube = "youtube"
	All     = "all"
)

// Background runs enrichment inside the server: on a schedule, and when the
// start_enrichment tool asks. One run at a time.
type Background struct {
	Pool *pgxpool.Pool
	Cfg  Config

	mu       sync.Mutex
	running  bool
	year     int
	what     string
	started  time.Time
	finished time.Time
	last     *Summary
	lastErr  string
}

type Status struct {
	Running  bool       `json:"running"`
	Year     int        `json:"year,omitempty"`
	What     string     `json:"what,omitempty"`
	Started  *time.Time `json:"started,omitempty"`
	Finished *time.Time `json:"finished,omitempty"`
	Last     *Summary   `json:"last,omitempty"`
	Error    string     `json:"error,omitempty"`
}

func (b *Background) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := Status{Running: b.running, Year: b.year, What: b.what, Last: b.last, Error: b.lastErr}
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
// server's lifetime, not a request's. what is Sources, YouTube or All.
func (b *Background) Start(ctx context.Context, year int, what string) bool {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return false
	}
	b.running, b.year, b.what, b.started, b.lastErr = true, year, what, time.Now(), ""
	b.mu.Unlock()
	go func() {
		var sum Summary
		var err error
		if what != YouTube {
			sum, err = Run(ctx, b.Pool, year, b.Cfg)
		}
		if what != Sources && err == nil {
			yt, yerr := RunYouTube(ctx, b.Pool, year, b.Cfg)
			sum.YouTube, err = &yt, yerr
		}
		if what != YouTube && ctx.Err() == nil {
			// tags may have changed: rerun the style vote over the year
			if g, gerr := genre.RunYear(ctx, b.Pool, year); gerr != nil {
				b.Cfg.Log.Warn("genre vote", "year", year, "err", gerr)
			} else {
				sum.Genres = &g
			}
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.running, b.finished, b.last = false, time.Now(), &sum
		if err != nil {
			b.lastErr = err.Error()
			b.Cfg.Log.Warn("enrichment", "year", year, "what", what, "err", err)
		} else {
			done := []any{"year", year, "what", what}
			if what != YouTube {
				done = append(done, "artists", sum.Artists, "errors", sum.Errors)
			}
			if yt := sum.YouTube; yt != nil {
				done = append(done, slog.Group("youtube", "units", yt.Units, "popular", yt.Popular, "live", yt.Live, "errors", yt.Errors, "stopped", yt.Stopped, "skipped", yt.Skipped))
			}
			b.Cfg.Log.Info("enrichment", done...)
		}
	}()
	return true
}

// Schedule starts a run of what for the latest year every interval, the first one
// interval after the last run logged under category (so a restart doesn't start one at
// once). A run already going (the other schedule, or a tool's) is waited for.
func (b *Background) Schedule(ctx context.Context, every time.Duration, category, what string) {
	failed := false
	for {
		var last time.Time
		b.Pool.QueryRow(ctx, `SELECT coalesce(max(run_at), 'epoch') FROM refresh_log WHERE category = $1`, category).Scan(&last)
		if !sleep(ctx, pause(time.Until(last.Add(every)), failed)) {
			return
		}
		var year int
		if err := b.Pool.QueryRow(ctx, `SELECT coalesce(max(year), 0) FROM artists`).Scan(&year); err == nil && year > 0 {
			for !b.Start(ctx, year, what) {
				if !sleep(ctx, time.Minute) {
					return
				}
			}
		}
		// wait for it, so the next turn reads its refresh_log row
		for b.Status().Running {
			if !sleep(ctx, 10*time.Second) {
				return
			}
		}
		failed = b.Status().Error != ""
	}
}

// pause: how long to wait for a run that is due in so long. One that failed may have logged
// nothing, and would be due at once: the sources are not asked again and again.
func pause(due time.Duration, failed bool) time.Duration {
	if failed {
		return max(due, time.Hour)
	}
	return max(due, time.Minute)
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
