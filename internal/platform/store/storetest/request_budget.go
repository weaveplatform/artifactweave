package storetest

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func requestBudget(key string, limit int64) apilimit.RequestBudget {
	return apilimit.RequestBudget{Key: replayDigest(key), Limit: limit, Reset: storekit.At(1)}
}

func runRequestBudgets(t *testing.T, factory func(*testing.T) Store) {
	t.Run("RequestBudgets", func(t *testing.T) {
		s := factory(t)
		ctx := t.Context()
		r := apilimit.BudgetRequest{
			Now:     storekit.Base,
			MaxKeys: 3,
			Budgets: []apilimit.RequestBudget{
				requestBudget("global", 10), requestBudget("alice", 2),
			},
		}
		var allowed atomic.Int64
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				out, err := s.RequestBudgets().Take(ctx, r)
				if err != nil {
					t.Error(err)
				} else if out.Allowed {
					allowed.Add(1)
				}
			})
		}
		wg.Wait()
		if allowed.Load() != 2 {
			t.Fatalf("admitted %d requests to a 2-request quota", allowed.Load())
		}
		r.Budgets[1] = requestBudget("bob", 2)
		out := storekit.Get[apilimit.BudgetDecision](t)(s.RequestBudgets().Take(ctx, r))
		if !out.Allowed || out.Balances[0].Remaining != 7 || out.Balances[1].Remaining != 1 {
			t.Fatalf("one principal consumed another's budget: %+v", out)
		}
		r.Budgets[1] = requestBudget("charlie", 2)
		out, err := s.RequestBudgets().Take(ctx, r)
		storekit.WantErr(t, err, apilimit.ErrBudgetCapacity)
		if out.Allowed {
			t.Fatal("capacity failure granted admission")
		}
		r.Budgets = r.Budgets[:1]
		out = storekit.Get[apilimit.BudgetDecision](t)(s.RequestBudgets().Take(ctx, r))
		if out.Balances[0].Remaining != 6 {
			t.Fatalf("capacity failure charged global budget: %+v", out)
		}
		storekit.Must(t, func() error {
			err := s.Tx(ctx, func(ctx context.Context) error {
				if _, err := s.RequestBudgets().Take(ctx, r); err != nil {
					return err //nolint:wrapcheck // WantErr reports any error but ErrConflict
				}
				return kernel.ErrConflict
			})
			storekit.WantErr(t, err, kernel.ErrConflict)
			return nil
		}())
		// A charge is its own unit of work: it neither waits for the caller's
		// transaction nor is refunded by its rollback (issue 2045).
		out = storekit.Get[apilimit.BudgetDecision](t)(s.RequestBudgets().Take(ctx, r))
		if out.Balances[0].Remaining != 4 {
			t.Fatalf("a caller's rollback refunded an admission: %+v", out)
		}
		r.Now, r.Budgets[0].Reset = storekit.At(1), storekit.At(2)
		out = storekit.Get[apilimit.BudgetDecision](t)(s.RequestBudgets().Take(ctx, r))
		if !out.Allowed || out.Balances[0].Remaining != 9 {
			t.Fatalf("window did not reset: %+v", out)
		}
		// A late request from the old window cannot reset a newer counter.
		r.Now, r.Budgets[0].Reset = storekit.Base, storekit.At(1)
		out = storekit.Get[apilimit.BudgetDecision](t)(s.RequestBudgets().Take(ctx, r))
		if out.Balances[0].Remaining != 8 ||
			!out.Balances[0].Reset.Equal(kernel.Normalise(storekit.At(2))) {
			t.Fatalf("older clock reset the window: %+v", out)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err = s.RequestBudgets().Take(canceled, r)
		storekit.WantErr(t, err, context.Canceled)
		for _, bad := range []apilimit.BudgetRequest{
			{},
			{Now: storekit.Base, MaxKeys: 1},
			{Now: storekit.Base, MaxKeys: 0, Budgets: r.Budgets},
			{Now: storekit.Base, MaxKeys: 65537, Budgets: r.Budgets},
			{Now: storekit.Base, MaxKeys: 2, Budgets: []apilimit.RequestBudget{r.Budgets[0], r.Budgets[0]}},
			{Now: storekit.Base, MaxKeys: 1, Budgets: []apilimit.RequestBudget{{Key: "invalid", Limit: 1, Reset: storekit.At(1)}}},
			{Now: storekit.Base, MaxKeys: 1, Budgets: []apilimit.RequestBudget{requestBudget("zero", 0)}},
			{Now: storekit.At(2), MaxKeys: 1, Budgets: r.Budgets},
		} {
			_, err := s.RequestBudgets().Take(ctx, bad)
			storekit.WantErr(t, err, kernel.ErrInvalid)
		}
	})
	t.Run("RequestBudgetBesideWriter", func(t *testing.T) {
		testRequestBudgetBesideWriter(t, factory(t))
	})
	t.Run("RequestBudgetUnderLoad", func(t *testing.T) {
		testRequestBudgetUnderLoad(t, factory(t))
	})
	t.Run("RequestBudgetBoundedPruning", func(t *testing.T) {
		s := factory(t)
		r := apilimit.BudgetRequest{Now: storekit.Base, MaxKeys: 256}
		storekit.Must(t, s.Tx(t.Context(), func(ctx context.Context) error {
			for i := range 129 {
				r.Budgets = []apilimit.RequestBudget{requestBudget(fmt.Sprintf("key-%d", i), 1)}
				if _, err := s.RequestBudgets().Take(ctx, r); err != nil {
					return err //nolint:wrapcheck // Must reports it
				}
			}
			return nil
		}))
		r.Now, r.MaxKeys = storekit.At(1), 1
		r.Budgets = []apilimit.RequestBudget{
			{Key: replayDigest("new"), Limit: 1, Reset: storekit.At(2)},
		}
		_, err := s.RequestBudgets().Take(t.Context(), r)
		storekit.WantErr(t, err, apilimit.ErrBudgetCapacity)
		out, err := s.RequestBudgets().Take(t.Context(), r)
		storekit.Must(t, err)
		if !out.Allowed {
			t.Fatal("capacity failure rolled back bounded cleanup")
		}
	})
}

// holdWriter opens a write transaction on s that stays open until the
// returned function releases it, which then fails t if the write failed.
func holdWriter(t *testing.T, s Store) (release func()) {
	t.Helper()
	ctx := t.Context()
	holding, done := make(chan struct{}), make(chan struct{})
	writer := make(chan error, 1)
	go func() {
		writer <- s.Tx(ctx, func(ctx context.Context) error {
			if err := s.WorkQueue().Enqueue(ctx, "maven", "held", nil, storekit.Base); err != nil {
				return err //nolint:wrapcheck // Must reports it
			}
			close(holding)
			<-done
			return nil
		})
	}()
	select {
	case <-holding:
	case err := <-writer:
		t.Fatalf("writer ended before holding its transaction: %v", err)
	}
	return func() {
		close(done)
		storekit.Must(t, <-writer)
	}
}

// testRequestBudgetBesideWriter holds a write transaction open past the
// default budget deadline while sixteen requests charge their budgets. On
// SQLite each charge used to wait for the one writer, and on PostgreSQL for
// the project authority guard that every root transaction of the composite
// store holds, so a long write refused every request with 503 (issue 2045).
func testRequestBudgetBesideWriter(t *testing.T, s Store) {
	ctx := t.Context()
	release := holdWriter(t, s)
	deadline := apilimit.Default().BudgetTimeout
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, deadline)
			defer cancel()
			out, err := s.RequestBudgets().Take(ctx, apilimit.BudgetRequest{
				Now:     storekit.Base,
				MaxKeys: 16,
				Budgets: []apilimit.RequestBudget{
					requestBudget("global", 100),
					requestBudget(fmt.Sprintf("principal-%d", i%4), 100),
				},
			})
			if err != nil || !out.Allowed {
				t.Errorf("charge beside an open write transaction: %+v, %v", out, err)
			}
		})
	}
	wg.Wait()
	release()
}

// testRequestBudgetUnderLoad charges the shared global budget from sixteen
// requests at once while every processor of this process spins, as on a
// loaded host, and an unrelated write transaction stays open. Each charge
// must finish within the default budget deadline. On PostgreSQL a charge used
// to hold one guard row across seven statements and its commit, so a client
// that the scheduler delayed between two statements kept every other charge
// waiting: 15 of the 16 missed the deadline (issue 2060).
func testRequestBudgetUnderLoad(t *testing.T, s Store) {
	ctx := t.Context()
	release := holdWriter(t, s)
	// A spinner yields only when the scheduler preempts it, about every 10ms,
	// so each wake-up of a charge waits about that long for a processor.
	spin := make(chan struct{})
	var spinners sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		spinners.Go(func() {
			for {
				select {
				case <-spin:
					return
				}
			}
		})
	}
	deadline := apilimit.Default().BudgetTimeout
	var mu sync.Mutex
	var slowest time.Duration
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, deadline)
			defer cancel()
			start := time.Now()
			out, err := s.RequestBudgets().Take(ctx, apilimit.BudgetRequest{
				Now:     storekit.Base,
				MaxKeys: 16,
				Budgets: []apilimit.RequestBudget{
					requestBudget("global", 1000),
					requestBudget(fmt.Sprintf("principal-%d", i%8), 1000),
				},
			})
			took := time.Since(start)
			mu.Lock()
			slowest = max(slowest, took)
			mu.Unlock()
			if err != nil || !out.Allowed {
				t.Errorf("charge %d under load after %v: %+v, %v", i, took, out, err)
			}
		})
	}
	wg.Wait()
	close(spin)
	spinners.Wait()
	release()
	t.Logf("slowest of 16 charges under load: %v", slowest)
	out := storekit.Get[apilimit.BudgetDecision](t)(s.RequestBudgets().Take(ctx, apilimit.BudgetRequest{
		Now: storekit.Base, MaxKeys: 16, Budgets: []apilimit.RequestBudget{requestBudget("global", 1000)},
	}))
	if out.Balances[0].Remaining != 1000-17 {
		t.Fatalf("16 concurrent charges left the global budget at %+v", out)
	}
}
