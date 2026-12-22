package history_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/workers/core/history"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// now anchors the fixture at the real clock: the second prune below runs with
// the default time.Now, so a fixed date would age the "within MaxAge" rows
// out once the calendar passed it (#2654).
var now = time.Now().UTC().Truncate(time.Second)

// TestUnitPruneHistory: entries older than MaxAge go in batches of Batch,
// then each worker keeps its MaxEntries newest; nothing else changes.
func TestUnitPruneHistory(t *testing.T) {
	ctx := t.Context()
	store := wrkinmem.New(memtx.New())
	ws := store.Workers()
	for _, k := range []string{"a", "b"} {
		if err := ws.Create(ctx, model.Worker{Key: k, Action: "GENERIC_EVENT"}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(worker string, age time.Duration, n int) {
		for i := range n {
			id := fmt.Sprintf("%s-%s-%d", worker, age, i)
			if err := ws.AddExecution(ctx, model.WorkerExecution{
				ID: id, TraceID: id, WorkerKey: worker, Started: now.Add(-age).Add(time.Duration(i) * time.Second),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("a", 30*24*time.Hour, 7) // past the age
	add("a", time.Hour, 5)       // within it, over the cap of 3
	add("b", time.Hour, 2)       // within both
	counting := &countingStore{Store: store}
	p := &history.Pruner{
		Store: counting, MaxAge: 360 * time.Hour, MaxEntries: 3, Batch: 2,
		Now: func() time.Time { return now },
	}
	n, err := p.Prune(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 9 {
		t.Fatalf("pruned %d, want 7 old and 2 over the cap", n)
	}
	// Seven old rows in batches of two: four batches.
	if counting.batches != 4 {
		t.Fatalf("%d batches, want 4", counting.batches)
	}
	for worker, want := range map[string]int{"a": 3, "b": 2} {
		got, _, err := ws.Executions(ctx, port.ExecutionQuery{Worker: worker, IncludeTests: true})
		if err != nil || len(got) != want {
			t.Fatalf("%s keeps %d (%v), want %d", worker, len(got), err, want)
		}
		if worker == "a" && got[0].ID != "a-1h0m0s-4" {
			t.Fatalf("a kept %s first, want its newest", got[0].ID)
		}
	}
	// With defaults (time.Now, DefaultBatch) a second prune removes nothing.
	p = &history.Pruner{Store: store, MaxAge: 360 * time.Hour, MaxEntries: 3}
	if n, err := p.Prune(ctx); err != nil || n != 0 {
		t.Fatalf("second prune: %d %v", n, err)
	}
}

// TestUnitPruneHistoryFailures: a failing prune, list or trim names what
// failed.
func TestUnitPruneHistoryFailures(t *testing.T) {
	ctx := t.Context()
	store := wrkinmem.New(memtx.New())
	if err := store.Workers().Create(ctx, model.Worker{Key: "a", Action: "GENERIC_EVENT"}); err != nil {
		t.Fatal(err)
	}
	for fail, want := range map[string]string{
		"prune": "prune worker executions", "list": "list workers to trim", "trim": "trim worker a executions",
	} {
		p := &history.Pruner{Store: &countingStore{Store: store, fail: fail}, MaxAge: time.Hour, MaxEntries: 1}
		if _, err := p.Prune(ctx); !errors.Is(err, errDown) || err.Error()[:len(want)] != want {
			t.Errorf("%s: %v", fail, err)
		}
	}
}

var errDown = errors.New("store down")

// countingStore counts the prune batches and fails the call fail names.
type countingStore struct {
	port.Store
	batches int
	fail    string
}

func (s *countingStore) Workers() port.WorkerStore { return countingWorkers{s.Store.Workers(), s} }

type countingWorkers struct {
	port.WorkerStore
	s *countingStore
}

func (w countingWorkers) PruneExecutions(ctx context.Context, before time.Time, limit int) (int64, error) {
	if w.s.fail == "prune" {
		return 0, errDown
	}
	w.s.batches++
	return w.WorkerStore.PruneExecutions(ctx, before, limit) //nolint:wrapcheck // a test double
}

func (w countingWorkers) List(ctx context.Context, f port.WorkerFilter) ([]model.Worker, error) {
	if w.s.fail == "list" {
		return nil, errDown
	}
	return w.WorkerStore.List(ctx, f) //nolint:wrapcheck // a test double
}

func (w countingWorkers) TrimExecutions(ctx context.Context, worker string, keep int) (int64, error) {
	if w.s.fail == "trim" {
		return 0, errDown
	}
	return w.WorkerStore.TrimExecutions(ctx, worker, keep) //nolint:wrapcheck // a test double
}
