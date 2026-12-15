package usage_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/usage"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
)

type sampleStore struct {
	*inmem.Store
	calls    atomic.Int64
	fail     atomic.Bool
	failures atomic.Int64
}

func (s *sampleStore) Blobs() port.BlobIndex {
	return sampleBlobs{BlobIndex: s.Store.Blobs(), store: s}
}

type sampleBlobs struct {
	port.BlobIndex
	store *sampleStore
}

func (b sampleBlobs) Totals(context.Context) (int64, int64, error) {
	call := b.store.calls.Add(1)
	if b.store.fail.Load() {
		b.store.failures.Add(1)
		return 0, 0, errors.New("sample store unavailable")
	}
	return call, call * 17, nil
}

func sampleFixture(t *testing.T) (*sampleStore, *usage.Sampler, func() observetest.Families) {
	t.Helper()
	store := &sampleStore{Store: inmem.New()}
	sampler := usage.NewSampler(store, usage.Location{}, slog.New(slog.DiscardHandler))
	telemetry, err := observe.New(observe.Options{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := telemetry.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	sampler.RegisterMetrics(telemetry.Meters().Meter("github.com/weaveplatform/artifactweave/internal/artifacts"))
	return store, sampler, func() observetest.Families {
		t.Helper()
		var text strings.Builder
		if err := telemetry.WriteText(t.Context(), &text, nil); err != nil {
			t.Fatal(err)
		}
		return observetest.Parse(t, text.String())
	}
}

func startSampleLoop(t *testing.T, s *usage.Sampler, interval time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx, interval)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func awaitSample(t *testing.T, condition func() bool) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for !condition() {
		select {
		case <-poll.C:
		case <-timeout.C:
			t.Fatal("storage sample did not arrive")
		}
	}
}

const (
	sampledBinaries = "jfrt_stg_summary_checkpoint_binaries_total"
	sampledAge      = "artifactweave_storage_sample_age_seconds"
)

func TestUnitSamplerDoesNotRecomputePerScrape(t *testing.T) {
	store, sampler, scrape := sampleFixture(t)
	if f := scrape(); f.Has(sampledBinaries) || f.Has(sampledAge) || store.calls.Load() != 0 {
		t.Fatalf("before starting the sampler: %v, calls %d", f.Names(), store.calls.Load())
	}
	startSampleLoop(t, sampler, 3*time.Second)
	awaitSample(t, func() bool {
		_, _, ok := sampler.Latest()
		return ok
	})
	before := store.calls.Load()
	if before != 1 {
		t.Fatalf("initial sample made %d calls, want 1", before)
	}
	for i := range 2 {
		if i > 0 {
			time.Sleep(time.Second)
		}
		if value, ok := scrape().Value(sampledBinaries, nil); !ok || value != 1 {
			t.Fatalf("scrape %d: binaries %v, present %t", i+1, value, ok)
		}
	}
	if calls := store.calls.Load(); calls != before {
		t.Fatalf("scrapes recomputed usage: %d calls before, %d after", before, calls)
	}
	awaitSample(t, func() bool {
		snapshot, _, _ := sampler.Latest()
		return snapshot.BinariesCount == 2
	})
	if calls := store.calls.Load(); calls != 2 {
		t.Fatalf("two sampling periods made %d calls, want 2", calls)
	}
}

func TestUnitSamplerKeepsLastOnFailure(t *testing.T) {
	store, sampler, scrape := sampleFixture(t)
	startSampleLoop(t, sampler, 100*time.Millisecond)
	awaitSample(t, func() bool {
		_, _, ok := sampler.Latest()
		return ok
	})
	store.fail.Store(true)
	before := scrape()
	awaitSample(t, func() bool { return store.failures.Load() != 0 })
	after := scrape()
	beforeCount, countOK := before.Value(sampledBinaries, nil)
	afterCount, afterCountOK := after.Value(sampledBinaries, nil)
	beforeAge, ageOK := before.Value(sampledAge, nil)
	afterAge, afterAgeOK := after.Value(sampledAge, nil)
	if !countOK || !afterCountOK || beforeCount <= 0 || afterCount != beforeCount {
		t.Errorf("binaries changed after failed sample: %v (%t), %v (%t)", beforeCount, countOK, afterCount, afterCountOK)
	}
	if !ageOK || !afterAgeOK || afterAge <= beforeAge {
		t.Errorf("sample age did not grow: %v (%t), %v (%t)", beforeAge, ageOK, afterAge, afterAgeOK)
	}
}
