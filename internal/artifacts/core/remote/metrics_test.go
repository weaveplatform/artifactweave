package remote_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func recordPolicy(t *testing.T, p *remote.Policy) func() observetest.Families {
	t.Helper()
	tel := storekit.Get[*observe.Telemetry](t)(observe.New(observe.Options{Enabled: true}))
	t.Cleanup(func() { storekit.Must(t, tel.Shutdown(context.Background())) })
	m := tel.Meters().Meter("remote-policy-test")
	p.Recorder = &remote.Recorder{
		Reads:       storekit.Get[metric.Int64Counter](t)(m.Int64Counter("artifactweave.remote.cache.reads")),
		Transitions: storekit.Get[metric.Int64Counter](t)(m.Int64Counter("artifactweave.remote.offline.transitions")),
	}
	_, err := m.Int64ObservableGauge("artifactweave.remote.offline", metric.WithInt64Callback(p.Recorder.ObserveOffline))
	storekit.Must(t, err)
	return func() observetest.Families {
		t.Helper()
		var text strings.Builder
		storekit.Must(t, tel.WriteText(t.Context(), &text, nil))
		return observetest.Parse(t, text.String())
	}
}

func TestUnitCacheReadResults(t *testing.T) {
	w := policyFixture(t)
	scrape := recordPolicy(t, w.p)
	want := map[string]float64{"miss": 0, "hit": 0, "negative_hit": 0, "stale": 0, "error": 0}
	check := func(result string) {
		t.Helper()
		want[result]++
		f := scrape()
		for label, n := range want {
			if v, ok := f.Value("artifactweave_remote_cache_reads_total", map[string]string{"repo": w.c.Key, "result": label}); v != n || (!ok && n > 0) {
				t.Fatalf("after %s: %s=%v (present %t), want %v", result, label, v, ok, n)
			}
		}
	}
	q := w.request("index.json", source.ResourceKindMetadata)
	w.up.Set("/index.json", fakeupstream.Resource{Body: []byte("{}")})
	w.mustRead(q, "{}")
	check("miss")
	w.mustRead(q, "{}")
	check("hit")
	w.clock.Advance(time.Minute)
	w.up.Set("/index.json", fakeupstream.Resource{Status: http.StatusServiceUnavailable})
	w.mustRead(q, "{}")
	check("stale")
	q.Repo.Offline = ptr(true)
	w.mustRead(q, "{}")
	check("stale")
	missing := w.request("absent.txt", source.ResourceKindArtifact)
	for _, label := range []string{"error", "negative_hit"} {
		_, err := w.read(missing)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		check(label)
	}
	storekit.Same(t, "upstream misses", 1, w.up.Count("", "/absent.txt"))
}

type watchedStore struct {
	remote.Store
	cache *watchedCache
}

func (s watchedStore) RemoteCache() port.RemoteCacheStore { return s.cache }

type watchedCache struct {
	port.RemoteCacheStore
	t          *testing.T
	collecting bool
	afterRead  func()
}

func (c *watchedCache) State(ctx context.Context, key string) (model.RemoteSourceState, error) {
	if c.collecting {
		c.t.Fatal("scrape queried remote state")
	}
	state, err := c.RemoteCacheStore.State(ctx, key)
	if c.afterRead != nil {
		c.afterRead()
	}
	return state, err
}

func TestUnitOfflineGaugeDoesNotReviveDeletedRepository(t *testing.T) {
	for _, phase := range []string{"state read", "after commit"} {
		t.Run(phase, func(t *testing.T) {
			w := policyFixture(t)
			ctx := t.Context()
			scrape := recordPolicy(t, w.p)
			q := w.request("item", source.ResourceKindArtifact)
			forget := func() { w.p.Recorder.Forget(w.c.Key) }
			switch phase {
			case "state read":
				// Remove after the store has obtained the old row but
				// before the policy receives it, even on an initial read.
				cache := &watchedCache{RemoteCacheStore: w.db.RemoteCache(), t: t, afterRead: forget}
				w.p.Store = watchedStore{w.db, cache}
				_, err := w.p.State(ctx, q, "current")
				storekit.Must(t, err)
			case "after commit":
				// Callbacks run in registration order. A deletion can win
				// the race between a commit and its metric update.
				storekit.Must(t, w.db.Tx(ctx, func(tx context.Context) error {
					w.db.AfterCommit(tx, forget)
					return w.p.RecordResponse(tx, q, w.permit, "current", &http.Response{StatusCode: http.StatusOK})
				}))
			}
			if _, ok := scrape().Value("artifactweave_remote_offline", map[string]string{"repo": w.c.Key}); ok {
				t.Fatal("old observation revived deleted repository")
			}
			w.p.Store = w.db
			_, err := w.p.State(ctx, q, "current")
			storekit.Must(t, err)
			if v, ok := scrape().Value("artifactweave_remote_offline", map[string]string{"repo": w.c.Key}); !ok || v != 0 {
				t.Fatal("new observation missing")
			}
		})
	}
}

func TestUnitOfflineTransitionsAreCounted(t *testing.T) {
	w := policyFixture(t)
	ctx := t.Context()
	cache := &watchedCache{RemoteCacheStore: w.db.RemoteCache(), t: t}
	w.p.Store = watchedStore{w.db, cache}
	q := w.request("item", source.ResourceKindArtifact)
	const revision = "current"
	scrape := recordPolicy(t, w.p)
	check := func(offline, down, up float64) {
		t.Helper()
		cache.collecting = true
		f := scrape()
		cache.collecting = false
		for to, n := range map[string]float64{"": offline, "online": up, "offline": down} {
			labels := map[string]string{"repo": w.c.Key}
			name := "artifactweave_remote_offline"
			if to != "" {
				labels["to"] = to
				name += "_transitions_total"
			}
			if v, ok := f.Value(name, labels); !ok || v != n {
				t.Fatalf("%s %v = %v (present %t), want %v", name, labels, v, ok, n)
			}
		}
	}
	_, err := w.p.State(ctx, q, revision)
	storekit.Must(t, err)
	check(0, 0, 0)
	failure := &source.HTTPError{Status: 502, Kind: source.FailureKindConnectivity}
	for range 9 {
		storekit.Must(t, w.p.RecordFailure(ctx, q, w.permit, revision, failure))
	}
	check(0, 0, 0)
	err = w.db.Tx(ctx, func(tx context.Context) error {
		storekit.Must(t, w.p.RecordFailure(tx, q, w.permit, revision, failure))
		return kernel.ErrConflict
	})
	if !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
	check(0, 0, 0)
	storekit.Must(t, w.p.RecordFailure(ctx, q, w.permit, revision, failure))
	check(1, 1, 0)
	storekit.Must(t, w.p.RecordFailure(ctx, q, w.permit, revision, failure))
	check(1, 1, 0)
	// A fresh recorder sees the persisted cooldown without inventing a transition.
	old := w.p.Recorder
	initial := recordPolicy(t, w.p)
	_, err = w.p.State(ctx, q, revision)
	storekit.Must(t, err)
	if v, ok := initial().Value("artifactweave_remote_offline", map[string]string{"repo": w.c.Key}); !ok || v != 1 {
		t.Fatal("missing persisted offline state")
	}
	w.p.Recorder = old
	w.clock.Advance(301 * time.Second)
	check(0, 1, 0)
	for range 2 {
		storekit.Must(t, w.p.RecordResponse(ctx, q, w.permit, revision, &http.Response{StatusCode: http.StatusOK}))
		check(0, 1, 1)
	}
}
