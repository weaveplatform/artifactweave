package work_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	platinmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// settleFault answers the n'th store call, counted from one, that records how
// key's run ended or reads the item before recording it again. nil passes the
// call to the store.
type settleFault func(ctx context.Context, key string, n int64) error

// settleStore is a store whose calls that settle a run can fail.
type settleStore struct {
	*platinmem.Store
	fault settleFault
	calls *atomic.Int64
}

func (s settleStore) WorkQueue() work.WorkQueue { return settleQueue{s.Store.WorkQueue(), s} }

type settleQueue struct {
	work.WorkQueue
	s settleStore
}

func (q settleQueue) Get(ctx context.Context, k, key string) (work.WorkItem, error) {
	if err := q.s.fault(ctx, key, q.s.calls.Add(1)); err != nil {
		return work.WorkItem{}, err
	}
	return q.WorkQueue.Get(ctx, k, key) //nolint:wrapcheck // the test store's error as it is
}

func (q settleQueue) Complete(ctx context.Context, k, key string, gen int64, now time.Time) error {
	if err := q.s.fault(ctx, key, q.s.calls.Add(1)); err != nil {
		return err
	}
	return q.WorkQueue.Complete(ctx, k, key, gen, now) //nolint:wrapcheck // the test store's error as it is
}

func (q settleQueue) Fail(ctx context.Context, k, key string, gen int64, f work.WorkFailure) error {
	if err := q.s.fault(ctx, key, q.s.calls.Add(1)); err != nil {
		return err
	}
	return q.WorkQueue.Fail(ctx, k, key, gen, f) //nolint:wrapcheck // the test store's error as it is
}

func (q settleQueue) Release(ctx context.Context, k, key string, gen int64, now time.Time) error {
	if err := q.s.fault(ctx, key, q.s.calls.Add(1)); err != nil {
		return err
	}
	return q.WorkQueue.Release(ctx, k, key, gen, now) //nolint:wrapcheck // the test store's error as it is
}

// refuse and hang are the two ways a store fails a call: at once, and by not
// answering before the caller gives up.
func refuse(context.Context) error { return errStore }

func hang(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// settleWorld is a world over a settleStore, with the queue's log.
type settleWorld struct {
	*world
	calls atomic.Int64
	log   strings.Builder
}

// newSettleWorld returns a queue with one worker and h for kind. Call it in a
// synctest bubble: its times are the bubble's.
func newSettleWorld(t *testing.T, lease time.Duration, fault settleFault, h work.Handler) *settleWorld {
	t.Helper()
	w := &settleWorld{}
	st := platinmem.New(memtx.New())
	reader := sdkmetric.NewManualReader()
	q, err := work.New(settleStore{Store: st, fault: fault, calls: &w.calls}, work.Options{
		Workers: 1, Lease: lease,
		Log:    slog.New(slog.NewTextHandler(&w.log, nil)),
		Meters: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Handle(kind, h); err != nil {
		t.Fatal(err)
	}
	w.world = &world{t: t, st: st, q: q, reader: reader}
	return w
}

// start runs the queue and returns a function that stops it and says how long
// that took.
func (w *settleWorld) start() (stop func() time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = w.q.Run(ctx)
		close(done)
	}()
	return func() time.Duration {
		began := time.Now()
		cancel()
		<-done
		return time.Since(began)
	}
}

// logged checks how many lines of the log hold text. Stop the queue first.
func (w *settleWorld) logged(text string, want int) {
	w.t.Helper()
	if got := strings.Count(w.log.String(), text); got != want {
		w.t.Errorf("%q logged %d times, want %d:\n%s", text, got, want, &w.log)
	}
}

// A failed run whose record times out once is recorded by the next attempt,
// and the item runs again as soon as that is done: its backoff counted from
// the end of the run, and its lease of two minutes did not have to end.
func TestUnitSettleRecordsAFailureAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var ran []time.Duration
		w := newSettleWorld(t, work.DefaultLease,
			func(ctx context.Context, _ string, n int64) error {
				if n > 1 {
					return nil
				}
				return hang(ctx)
			},
			func(context.Context, work.WorkItem) error {
				ran = append(ran, time.Since(began))
				if len(ran) == 1 {
					return errors.New("broken")
				}
				return nil
			})
		w.enqueue("k")
		stop := w.start()
		time.Sleep(30 * time.Second)
		stop()
		if len(ran) != 2 || ran[1] > 10500*time.Millisecond {
			t.Fatalf("ran at %v, want again just after the ten seconds of the first attempt", ran)
		}
		if _, err := w.item("k"); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("after the second run: %v", err)
		}
		if runs, _, _ := w.metrics(); runs["failed"] != 1 || runs["completed"] != 1 || len(runs) != 2 {
			t.Errorf("runs %v, want one failed and one completed", runs)
		}
		w.logged("work item failed; retrying", 1)
		w.logged("could not record", 0)
	})
}

// A completed run whose record fails once is done: the item leaves the queue
// and does not run again when its lease would have ended.
func TestUnitSettleRecordsACompletionAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ran atomic.Int64
		w := newSettleWorld(t, work.DefaultLease,
			func(_ context.Context, _ string, n int64) error {
				if n == 1 {
					return errStore
				}
				return nil
			},
			func(context.Context, work.WorkItem) error {
				ran.Add(1)
				return nil
			})
		w.enqueue("k")
		stop := w.start()
		time.Sleep(time.Second)
		if _, err := w.item("k"); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("a second after the run: %v", err)
		}
		time.Sleep(2 * work.DefaultLease)
		stop()
		if ran.Load() != 1 {
			t.Errorf("ran %d times, want 1", ran.Load())
		}
		if runs, _, _ := w.metrics(); runs["completed"] != 1 || len(runs) != 1 {
			t.Errorf("runs %v, want one completed", runs)
		}
	})
}

// An item that changed hands between two attempts is left as it stands, and
// the run counts as lost. That holds for an item completed by an attempt whose
// answer was lost and asked for afresh, whose run has the same generation.
func TestUnitSettleLeavesAnItemTakenOver(t *testing.T) {
	elsewhere := func(t *testing.T, w *settleWorld, now time.Time) {
		t.Helper()
		_, took, err := w.st.WorkQueue().LeaseKey(context.Background(), kind, "k", work.WorkLease{
			Holder: "elsewhere", Until: now.Add(time.Hour), Now: now,
		})
		if err != nil || !took {
			t.Errorf("leasing elsewhere: %v %v", took, err)
		}
	}
	for name, tc := range map[string]struct {
		between func(t *testing.T, w *settleWorld)
		runErr  error
		check   func(it work.WorkItem) bool
	}{
		"taken over": {
			between: func(t *testing.T, w *settleWorld) {
				t.Helper()
				elsewhere(t, w, time.Now().Add(work.DefaultLease))
			},
			check: func(it work.WorkItem) bool { return it.LeasedBy == "elsewhere" && it.Generation == 2 },
		},
		"completed and asked for afresh": {
			between: func(t *testing.T, w *settleWorld) {
				t.Helper()
				if err := w.st.WorkQueue().Complete(context.Background(), kind, "k", 1, time.Now()); err != nil {
					t.Error(err)
				}
				time.Sleep(time.Millisecond)
				w.enqueue("k")
				elsewhere(t, w, time.Now())
			},
			check: func(it work.WorkItem) bool { return it.LeasedBy == "elsewhere" && it.Generation == 1 },
		},
		"failure recorded, answer lost": {
			between: func(t *testing.T, w *settleWorld) {
				t.Helper()
				if err := w.st.WorkQueue().Fail(context.Background(), kind, "k", 1, work.WorkFailure{
					Error: "recorded", RetryAt: time.Now().Add(time.Hour), Now: time.Now(),
				}); err != nil {
					t.Error(err)
				}
			},
			runErr: errors.New("broken"),
			check:  func(it work.WorkItem) bool { return it.State == work.WorkPending && it.LastError == "recorded" },
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var w *settleWorld
				w = newSettleWorld(t, work.DefaultLease,
					func(_ context.Context, _ string, n int64) error {
						if n > 1 {
							return nil
						}
						tc.between(t, w)
						return errStore
					},
					func(context.Context, work.WorkItem) error { return tc.runErr })
				w.enqueue("k")
				stop := w.start()
				time.Sleep(10 * time.Second)
				stop()
				if it, err := w.item("k"); err != nil || !tc.check(it) {
					t.Errorf("the item afterwards: %+v %v", it, err)
				}
				if runs, _, _ := w.metrics(); runs["lost"] != 1 || len(runs) != 1 {
					t.Errorf("runs %v, want one lost", runs)
				}
				w.logged("could not record", 0)
			})
		})
	}
}

// Over a store that never takes one item's record, the only worker goes on to
// the next item after a minute, or when the item's lease ends if that is
// sooner. The lease counts from its last extension.
func TestUnitSettleGivesUp(t *testing.T) {
	for name, tc := range map[string]struct {
		lease, run, want time.Duration
	}{
		"after a minute":            {lease: work.DefaultLease, want: time.Minute},
		"when the lease ends":       {lease: 20 * time.Second, want: 20 * time.Second},
		"when an extended one ends": {lease: 40 * time.Second, run: 50 * time.Second, want: 80 * time.Second},
		"at the shortest lease":     {lease: time.Second, want: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				next := make(chan time.Duration, 1)
				var tries atomic.Int64
				w := newSettleWorld(t, tc.lease,
					func(_ context.Context, key string, _ int64) error {
						if key == "k" {
							tries.Add(1)
							return errStore
						}
						return nil
					},
					func(_ context.Context, it work.WorkItem) error {
						if it.Key == "k" {
							time.Sleep(tc.run)
							return nil
						}
						next <- time.Since(began)
						// Hold the worker, so that it does not take k again.
						time.Sleep(100 * time.Millisecond)
						return nil
					})
				// Due at one time, the two are leased in the order of their keys.
				w.enqueue("k")
				w.enqueue("next")
				stop := w.start()
				if got := (<-next).Round(time.Second); got != tc.want {
					t.Errorf("the next item ran after %s, want %s", got, tc.want)
				}
				made := tries.Load()
				stop()
				w.logged(fmt.Sprintf("could not record a run\" kind=%s key=k record_attempts=%d ", kind, made), 1)
				if runs, _, _ := w.metrics(); made < 2 || runs["completed"] != 2 || len(runs) != 1 {
					t.Errorf("runs %v after %d attempts, want each run counted once", runs, made)
				}
			})
		})
	}
}

// A reader that ran the work waits no longer for its record than one attempt
// may take.
func TestUnitSettleHoldsAReaderBriefly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newSettleWorld(t, work.DefaultLease,
			func(context.Context, string, int64) error { return errStore },
			func(context.Context, work.WorkItem) error { return nil })
		w.enqueue("k")
		began := time.Now()
		if err := w.q.EnsureFresh(context.Background(), kind, "k"); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > 10*time.Second || w.calls.Load() < 3 {
			t.Fatalf("the reader waited %s over %d store calls", took, w.calls.Load())
		}
	})
}

// A queue that stops while a worker tries to record a run makes one more
// attempt at most, so it ends at once when the store answers, and within one
// attempt's ten seconds when it does not.
func TestUnitSettleStops(t *testing.T) {
	up := func(context.Context) error { return nil }
	for name, tc := range map[string]struct {
		// before and after are the store's answers up to the stop, which comes
		// during a wait unless the store hangs by then, and from the stop on.
		before, after func(ctx context.Context) error
		took          time.Duration
		recorded      bool
	}{
		"the store refuses":       {before: refuse, after: refuse},
		"the store has recovered": {before: refuse, after: up, recorded: true},
		// The second attempt began after 10.1 of the 15 seconds.
		"the store hangs":            {before: hang, after: hang, took: 5100 * time.Millisecond},
		"the store hangs from there": {before: refuse, after: hang, took: 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var stopped atomic.Bool
				w := newSettleWorld(t, work.DefaultLease,
					func(ctx context.Context, _ string, _ int64) error {
						if stopped.Load() {
							return tc.after(ctx)
						}
						return tc.before(ctx)
					},
					func(context.Context, work.WorkItem) error { return nil })
				w.enqueue("k")
				stop := w.start()
				time.Sleep(15 * time.Second)
				synctest.Wait()
				before := w.calls.Load()
				stopped.Store(true)
				if took := stop(); took != tc.took {
					t.Errorf("stopping took %s, want %s", took, tc.took)
				}
				_, err := w.item("k")
				if recorded := errors.Is(err, kernel.ErrNotFound); recorded != tc.recorded {
					t.Errorf("recorded %t, want %t: %v", recorded, tc.recorded, err)
				}
				// The attempt after the stop is a read, and a write once that is
				// answered.
				if more := w.calls.Load() - before; !tc.recorded && more > 1 {
					t.Errorf("%d more attempts after the stop", more)
				}
			})
		})
	}
}

// A run cut short by the stop is released in one attempt: a store that
// refuses it does not hold the stop, and the run is logged as not recorded.
func TestUnitSettleReleasesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newSettleWorld(t, work.DefaultLease,
			func(ctx context.Context, _ string, _ int64) error { return refuse(ctx) },
			func(ctx context.Context, _ work.WorkItem) error { return hang(ctx) })
		w.enqueue("k")
		stop := w.start()
		synctest.Wait()
		if took := stop(); took != 0 || w.calls.Load() != 1 {
			t.Errorf("stopping took %s over %d store calls, want one call", took, w.calls.Load())
		}
		if it, err := w.item("k"); err != nil || it.State != work.WorkLeased {
			t.Errorf("the item afterwards: %+v %v", it, err)
		}
		if runs, _, _ := w.metrics(); runs["released"] != 1 || len(runs) != 1 {
			t.Errorf("runs %v, want one released", runs)
		}
		w.logged("key=k record_attempts=1 ", 1)
	})
}

// newHandBackWorld returns a world with an item for each key that asks for
// itself once more during its first run, so that a pass makes a run of each and
// then hands them all back. Its store calls are first one completion for each
// key, then the releases.
func newHandBackWorld(t *testing.T, fault settleFault, keys ...string) *settleWorld {
	t.Helper()
	var w *settleWorld
	ran := map[string]bool{}
	w = newSettleWorld(t, work.DefaultLease, fault, func(ctx context.Context, it work.WorkItem) error {
		// RunDue runs one item at a time, so ran needs no lock.
		if ran[it.Key] {
			return nil
		}
		ran[it.Key] = true
		return w.q.Enqueue(ctx, it.Kind, it.Key, nil)
	})
	for _, key := range keys {
		w.enqueue(key)
	}
	return w
}

// handedBack reports whether key's item is pending with no attempt counted.
func (w *settleWorld) handedBack(key string) bool {
	w.t.Helper()
	it, err := w.item(key)
	if err != nil {
		w.t.Fatal(err)
	}
	return it.State == work.WorkPending && it.Attempts == 0
}

// A held item whose release fails once is handed back by the next attempt.
func TestUnitHandBackRepeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newHandBackWorld(t, func(_ context.Context, _ string, n int64) error {
			if n == 2 {
				return errStore
			}
			return nil
		}, "a")
		began := time.Now()
		if n, err := w.q.RunDue(t.Context(), kind); n != 1 || err != nil {
			t.Fatalf("the pass: %d runs, %v", n, err)
		}
		if took := time.Since(began); took > time.Second || !w.handedBack("a") {
			t.Errorf("after %s, handed back: %t", took, w.handedBack("a"))
		}
	})
}

// A held item that the store always refuses is given up after a minute and
// reported, and does not keep the next one from being handed back.
func TestUnitHandBackGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newHandBackWorld(t, func(_ context.Context, key string, n int64) error {
			if n > 2 && key == "a" {
				return errStore
			}
			return nil
		}, "a", "b")
		began := time.Now()
		if n, err := w.q.RunDue(t.Context(), kind); n != 2 || !errors.Is(err, errStore) {
			t.Fatalf("the pass: %d runs, %v", n, err)
		}
		if took := time.Since(began); took != time.Minute {
			t.Errorf("gave up after %s, want a minute", took)
		}
		if w.handedBack("a") || !w.handedBack("b") {
			t.Errorf("handed back: a %t, b %t; want only b", w.handedBack("a"), w.handedBack("b"))
		}
	})
}

// A stop leaves ten seconds for all the items still to be handed back, however
// many they are, over a store that hangs, and one round over one that refuses.
func TestUnitHandBackStops(t *testing.T) {
	for name, tc := range map[string]struct {
		down func(ctx context.Context) error
		took time.Duration
	}{
		"the store refuses": {down: refuse},
		"the store hangs":   {down: hang, took: 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newHandBackWorld(t, func(ctx context.Context, _ string, n int64) error {
					if n > 3 {
						return tc.down(ctx)
					}
					return nil
				}, "a", "b", "c")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					_, err := w.q.RunDue(ctx, kind)
					done <- err
				}()
				time.Sleep(15 * time.Second)
				synctest.Wait()
				stopped := time.Now()
				cancel()
				if err := <-done; err == nil {
					t.Error("the items not handed back were not reported")
				}
				if took := time.Since(stopped); took != tc.took {
					t.Errorf("stopping took %s, want %s", took, tc.took)
				}
			})
		})
	}
}

// A failure whose text holds a NUL or invalid UTF-8, which PostgreSQL refuses
// to store, is recorded with those replaced, and backs off.
func TestUnitSettleStoresValidErrorText(t *testing.T) {
	w := newWorld(t, work.Options{Backoff: func(int) time.Duration { return time.Hour }})
	if err := w.q.Handle(kind, func(context.Context, work.WorkItem) error {
		return errors.New(storekit.ErrorText)
	}); err != nil {
		t.Fatal(err)
	}
	w.enqueue("k")
	if n, err := w.q.RunDue(t.Context(), kind); n != 1 || err != nil {
		t.Fatalf("the pass: %d runs, %v", n, err)
	}
	it, err := w.item("k")
	if err != nil || it.State != work.WorkPending || !it.NotBefore.After(time.Now()) ||
		it.LastError != storekit.StoredErrorText {
		t.Fatalf("the failed item: %+v %v", it, err)
	}
}
