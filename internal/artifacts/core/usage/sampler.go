package usage

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// Sampler holds the last successful storage summary for telemetry.
type Sampler struct {
	store Store
	loc   Location
	log   *slog.Logger
	last  atomic.Pointer[sample]
}

type sample struct {
	summary      Summary
	at           time.Time
	repositories map[repositoryGroup]repositoryUsage
}

// NewSampler makes a sampler that does no I/O until Run starts.
func NewSampler(st Store, loc Location, log *slog.Logger) *Sampler {
	if log == nil {
		log = slog.Default()
	}
	return &Sampler{store: st, loc: loc, log: log}
}

// Run samples once, then every interval until ctx ends.
func (s *Sampler) Run(ctx context.Context, every time.Duration) {
	s.collect(ctx)
	ticks := time.NewTicker(every)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
			s.collect(ctx)
		}
	}
}

func (s *Sampler) collect(ctx context.Context) {
	sum, err := Summarize(ctx, s.store, s.loc)
	if err != nil {
		s.log.WarnContext(ctx, "storage metric sample failed", "error", err)
		return
	}
	repositories := groupRepositories(sum.Rows)
	s.last.Store(&sample{summary: sum, at: time.Now(), repositories: repositories})
}

// Latest returns the last successful summary and its completion time, or
// false before one is available. The returned summary is read-only.
func (s *Sampler) Latest() (Summary, time.Time, bool) {
	snapshot := s.last.Load()
	if snapshot == nil {
		return Summary{}, time.Time{}, false
	}
	return snapshot.summary, snapshot.at, true
}
