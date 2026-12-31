package releases

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relsql "github.com/weaveplatform/artifactweave/internal/releases/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

const (
	bundleCountMetric  = "jfds_total_number_of_release_bundles_total"
	deletedCountMetric = "jfds_number_of_deleted_release_bundle_versions_total"
	signedBytesMetric  = "jfds_size_of_release_bundle_versions_in_bytes_total"
)

type metricsQueries struct{}

func (metricsQueries) Resolve(context.Context, string) ([]artifactsapi.BundleItem, error) {
	return []artifactsapi.BundleItem{{Repository: "libs-local", Path: "file", Size: 17}}, nil
}

func metricsContent() bundlev1.Content {
	return bundlev1.Content{Spec: model.BundleSpec{Queries: []model.BundleQuery{{AQL: "fixture"}}}}
}

func metricsModule(t *testing.T, st Store) *Module {
	t.Helper()
	tel, err := observe.New(observe.Options{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tel.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
	})
	m, err := New(t.Context(), Deps{Store: st, BundleQueries: metricsQueries{}, Telemetry: tel, Meters: tel.Meters()})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func releaseMetricsScrape(t *testing.T, m *Module) observetest.Families {
	t.Helper()
	d, _, _ := m.HTTP()
	ctx := api.WithCaller(t.Context(), kernel.Principal{Name: "test-admin", Admin: true}, &accessapitest.Decider{Admin: true})
	response, err := d.GetOpenMetricsForDistribution(ctx, distributiongen.GetOpenMetricsForDistributionRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := response.VisitGetOpenMetricsForDistributionResponse(rec); err != nil {
		t.Fatal(err)
	}
	return observetest.Parse(t, rec.Body.String())
}

func checkReleaseMetric(t *testing.T, f observetest.Families, name string, want float64) {
	t.Helper()
	if got, ok := f.Value(name, nil); !ok || got != want {
		t.Errorf("%s = %v (present=%t), want %v", name, got, ok, want)
	}
}

type scrapeStore struct {
	Store
	bundleCalls int
}

func (s *scrapeStore) Bundles() port.BundleStore {
	s.bundleCalls++
	return s.Store.Bundles()
}

func TestUnitBundleTotalsFollowCommits(t *testing.T) {
	st := &scrapeStore{Store: inmem.New()}
	m := metricsModule(t, st)
	svc := m.bundles()
	ctx := t.Context()
	content := metricsContent()
	if err := st.Bundles().LockName(ctx, "app"); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("lock outside the memory transaction: %v", err)
	}
	check := func(created, deleted float64) {
		t.Helper()
		before := st.bundleCalls
		f := releaseMetricsScrape(t, m)
		if st.bundleCalls != before {
			t.Fatal("scraping queried the release-bundle store")
		}
		checkReleaseMetric(t, f, bundleCountMetric, created)
		checkReleaseMetric(t, f, deletedCountMetric, deleted)
		checkReleaseMetric(t, f, signedBytesMetric, 0)
	}
	check(0, 0)
	rollback := errors.New("abort outer transaction")
	err := st.Tx(ctx, func(ctx context.Context) error {
		if _, err := svc.Create(ctx, "app", "rolled-back", "", content); err != nil {
			return err
		}
		check(0, 0)
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rollback: %v", err)
	}
	check(0, 0)
	for _, version := range []string{"1", "2"} {
		if _, err := svc.Create(ctx, "app", version, "", content); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Delete(ctx, "app", "1", false); err != nil {
		t.Fatal(err)
	}
	check(1, 1)
	t.Log("two local versions counted as one bundle, rollback counted as zero, and scrapes did not open the bundle store")
}

func TestAccFirstSourceBundleMetricOverStores(t *testing.T) {
	// Exercise the release SQL adapter on its own so the application's
	// project-authority guard cannot serialize the PostgreSQL writers first.
	sqltest.RunModule(t, []dialect.Module{platsql.Module, relsql.Module}, openMetricsSQLStore,
		func(t *testing.T, open func(*testing.T) *metricsSQLStore) {
			testFirstSourceBundleMetric(t, open(t))
		}, sqltest.WithPostgres())
}

type metricsSQLStore struct {
	*relsql.Store
	platform *platsql.Store
}

func openMetricsSQLStore(s *dialect.Store) *metricsSQLStore {
	return &metricsSQLStore{Store: relsql.New(s), platform: platsql.New(s)}
}

func (s *metricsSQLStore) Settings() settings.SettingsStore { return s.platform.Settings() }
func (s *metricsSQLStore) Schedules() schedule.Store        { return s.platform.Schedules() }
func (s *metricsSQLStore) WorkQueue() work.WorkQueue        { return s.platform.WorkQueue() }

func testFirstSourceBundleMetric(t *testing.T, st *metricsSQLStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	m := metricsModule(t, st)
	const name = "metrics-bundle"
	if err := st.Bundles().LockName(ctx, name); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("lock outside the SQL transaction: %v", err)
	}
	b := model.ReleaseBundle{Name: name, Version: "received", Origin: model.BundleReceived, State: model.BundleStored}
	if err := st.Bundles().Create(ctx, b, nil); err != nil {
		t.Fatal(err)
	}
	svc := m.bundles()
	open, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		first <- st.Tx(ctx, func(ctx context.Context) error {
			if _, err := svc.Create(ctx, name, "local-1", "", metricsContent()); err != nil {
				return err
			}
			close(open)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-open:
	case err := <-first:
		t.Fatalf("first source transaction returned before it opened: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	entered := make(chan struct{})
	go func() {
		close(entered)
		_, err := svc.Create(ctx, name, "local-2", "", metricsContent())
		second <- err
	}()
	<-entered
	if st.Dialect().Name == "postgres" {
		waitForBundleNameLock(t, ctx, st, second)
	}
	unblock()
	for _, done := range []<-chan error{first, second} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	sources, _, err := st.Bundles().List(ctx, port.BundleFilter{Name: name, Origin: model.BundleSource}, port.BundlePage{})
	if err != nil || len(sources) != 2 {
		t.Fatalf("source versions = %d, err=%v, want two committed versions", len(sources), err)
	}
	if _, err := st.Bundles().Get(ctx, name, "received"); err != nil {
		t.Fatalf("received sibling: %v", err)
	}
	checkReleaseMetric(t, releaseMetricsScrape(t, m), bundleCountMetric, 1)
	t.Log("two competing local source versions committed beside the received sibling and the bundle counter increased once")
}

func waitForBundleNameLock(t *testing.T, ctx context.Context, st *metricsSQLStore, second <-chan error) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		err := st.DB().QueryRowContext(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_locks
				WHERE locktype = 'advisory' AND NOT granted
				AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
			)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			t.Log("the second PostgreSQL writer waited on the first transaction's bundle-name lock")
			return
		}
		select {
		case err := <-second:
			t.Fatalf("second source attempt returned without waiting on the bundle-name lock: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
}
