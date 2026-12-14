package remote

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// Recorder holds the instruments shared by both repository pools and policies.
// The module registers one instance per runtime.
type Recorder struct {
	Requests, Reads, Transitions metric.Int64Counter
	Active                       metric.Int64UpDownCounter
	Duration                     metric.Float64Histogram
	mu                           sync.Mutex
	offline                      map[string]*circuitSample
}

type circuitSample struct {
	pending  int
	source   model.SourceIdentity
	revision int64
	until    time.Time
	now      func() time.Time
}

func (r *Recorder) read(ctx context.Context, key, result string, err error) {
	if err != nil && result != "negative_hit" {
		result = "error"
	}
	r.Reads.Add(ctx, 1, metric.WithAttributes(attribute.String("repo", key), attribute.String("result", result)))
}

// Reserve the current repository's slot before starting a read or a
// transaction. Forget invalidates all outstanding observations by removing
// that slot, even if another repository later takes the same key.
func (r *Recorder) begin(key string) *circuitSample {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.offline == nil {
		r.offline = make(map[string]*circuitSample)
	}
	slot := r.offline[key]
	if slot == nil {
		slot = &circuitSample{}
		r.offline[key] = slot
	}
	slot.pending++
	return slot
}

func (r *Recorder) end(key string, slot *circuitSample) {
	if slot == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	slot.pending--
	// A failed first lookup must not leave an empty slot behind.
	if slot.pending == 0 && slot.now == nil && r.offline[key] == slot {
		delete(r.offline, key)
	}
}

func (r *Recorder) state(ctx context.Context, key string, slot *circuitSample, state model.RemoteSourceState, now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.offline[key] != slot {
		return
	}
	if slot.now == nil {
		// A known repository with no transitions has a real zero in both directions.
		r.transition(ctx, key, "online", 0)
		r.transition(ctx, key, "offline", 0)
	}
	// A read or an after-commit callback can arrive after a newer write.
	if slot.source != state.Source || slot.revision <= state.Revision {
		slot.source, slot.revision = state.Source, state.Revision
		slot.until, slot.now = state.OfflineUntil, now
	}
}

func (r *Recorder) transition(ctx context.Context, key, to string, n int64) {
	r.Transitions.Add(ctx, n, metric.WithAttributes(attribute.String("repo", key), attribute.String("to", to)))
}

// ObserveOffline takes its entire snapshot from memory. A cooldown can
// expire before the next read has attempted the recovery probe.
func (r *Recorder) ObserveOffline(_ context.Context, o metric.Int64Observer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, state := range r.offline {
		if state.now == nil {
			continue
		}
		var value int64
		if state.until.After(state.now()) {
			value = 1
		}
		o.Observe(value, metric.WithAttributes(attribute.String("repo", key)))
	}
	return nil
}

// Forget removes the deleted repository from the observable gauge.
func (r *Recorder) Forget(key string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.offline, key)
}
