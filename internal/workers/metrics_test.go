package workers

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

type sampleStore struct {
	Store
	t                *testing.T
	reads            atomic.Int64
	collecting, fail atomic.Bool
}

type sampleReader struct {
	port.WorkerStore
	store *sampleStore
}

func (s *sampleStore) Workers() port.WorkerStore {
	return sampleReader{s.Store.Workers(), s}
}

func (r sampleReader) List(ctx context.Context, f port.WorkerFilter) ([]model.Worker, error) {
	if r.store.collecting.Load() {
		r.store.t.Error("scrape queried the workers store")
	}
	r.store.reads.Add(1)
	if r.store.fail.Load() {
		return nil, errDown
	}
	return r.WorkerStore.List(ctx, f)
}

func TestUnitSavedWorkersAreSampled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tel := observetest.New(t)
		st := &sampleStore{Store: inmem.New(), t: t}
		create := func(w model.Worker) {
			t.Helper()
			if err := st.Workers().Create(t.Context(), w); err != nil {
				t.Fatal(err)
			}
		}
		create(model.Worker{Key: "enabled", Enabled: true})
		create(model.Worker{Key: "disabled"})
		create(model.Worker{Key: "blocked", Enabled: true, BlockedUntil: time.Now().Add(time.Minute)})
		m, err := New(Deps{Store: st, Compiler: compiler, Meters: tel.Meters()})
		if err != nil {
			t.Fatal(err)
		}
		m.StartMetrics(t.Context(), time.Minute)
		synctest.Wait()
		check := func(enabled, disabled, blocked float64) {
			t.Helper()
			st.collecting.Store(true)
			f := observetest.Collect(t, tel)
			st.collecting.Store(false)
			for state, n := range map[string]float64{"enabled": enabled, "disabled": disabled, "blocked": blocked} {
				f.CheckValue(t, "artifactweave_workers_saved", map[string]string{"state": state}, n)
			}
			f.CheckValue(t, "jfwks_workers_count_total", nil, enabled+disabled+blocked)
			if f.Type("jfwks_workers_count_total") != "gauge" {
				t.Error("saved count is not a gauge")
			}
		}
		check(1, 1, 1)
		create(model.Worker{Key: "next"})
		check(1, 1, 1)
		time.Sleep(time.Minute)
		synctest.Wait()
		check(2, 2, 0)
		st.fail.Store(true)
		time.Sleep(time.Minute)
		synctest.Wait()
		check(2, 2, 0)
		m.Close()
		time.Sleep(time.Minute)
		if reads := st.reads.Load(); reads != 3 {
			t.Fatalf("read saved workers %d times", reads)
		}
		disabled, err := New(Deps{Store: nothingStore{}, Compiler: compiler})
		if err != nil {
			t.Fatal(err)
		}
		disabled.StartMetrics(t.Context(), time.Minute)
		disabled.Close()
	})
}
