package releases

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// inBeta is a repository port whose every repository belongs to beta.
type inBeta struct{ artifactsapi.Repositories }

func (inBeta) Get(_ context.Context, key string) (repo.Config, error) {
	return repo.Config{Key: key, ProjectKey: "beta"}, nil
}

// twoWeeks is a storage policy port that answers a retention of 14 days.
type twoWeeks struct{ artifactsapi.StoragePolicies }

func (twoWeeks) Current(context.Context) (artifactsapi.StoragePolicy, error) {
	return artifactsapi.StoragePolicy{TrashRetentionDays: 14}, nil
}

// TestUnitBundlesV2DeleteBinding: RegisterWork registers the handler of a
// delete that is not waited for, and the hourly purge with its one queued
// item only when the module can read the retention; a pass of the purge
// queues the next. The repository lifecycle forgets the records of a
// storing repository, gives its versions the project it has now and touches
// nothing for any other key.
func TestUnitBundlesV2DeleteBinding(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	newQueue := func() *work.Queue {
		t.Helper()
		queue, err := work.New(db, work.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return queue
	}
	nothing := func(context.Context, work.WorkItem) error { return nil }
	access := accesstest.New(t).API()
	deps := Deps{
		Store: db, Access: access, BundleSources: noSources{}, BundleItems: noItems{},
		BundleRepositories: noStoring{}, InstanceID: "jfrt@test",
	}

	// Without the retention: deletes are handled, nothing is purged.
	plain, err := New(ctx, deps)
	if err != nil {
		t.Fatal(err)
	}
	if d := plain.deleter(); d.Work != nil || d.Items == nil || d.Store == nil {
		t.Fatalf("the deleter of a module without a queue is %+v", d)
	}
	queue := newQueue()
	if err := plain.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	if err := queue.Handle(bundlev2.DeleteKind, nothing); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("the delete of a version is not registered: %v", err)
	}
	if err := queue.Handle(bundlev2.PurgeKind, nothing); err != nil {
		t.Fatalf("the purge is registered without the retention: %v", err)
	}
	if _, err := db.WorkQueue().Get(ctx, bundlev2.PurgeKind, purgeKey); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the purge is queued without the retention: %v", err)
	}
	if err := plain.PurgeDeletedBundles(ctx); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a purge without the retention = %v", err)
	}

	// With it: the purge is registered, queued once, and queues the next.
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	deps.StoragePolicies, deps.Now = twoWeeks{}, func() time.Time { return now }
	deps.Work = newQueue()
	m, err := New(ctx, deps)
	if err != nil {
		t.Fatal(err)
	}
	if d := m.deleter(); d.Work == nil || d.Now == nil {
		t.Fatalf("the deleter of a module with a queue is %+v", d)
	}
	if err := m.RegisterWork(deps.Work); err != nil {
		t.Fatal(err)
	}
	if err := deps.Work.Handle(bundlev2.PurgeKind, nothing); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("the purge is not registered: %v", err)
	}
	if _, err := db.WorkQueue().Get(ctx, bundlev2.PurgeKind, purgeKey); err != nil {
		t.Fatalf("the purge is not queued: %v", err)
	}
	old := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "1.0"}
	recent := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "2.0"}
	for k, age := range map[model.VersionKey]time.Duration{old: 15 * 24 * time.Hour, recent: 24 * time.Hour} {
		if err := db.DeletedVersions().Put(ctx, model.DeletedVersion{Version: model.Version{Key: k, Created: now}, DeletedAt: now.Add(-age)}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := deps.Work.RunDue(ctx, bundlev2.PurgeKind); err != nil || n != 1 {
		t.Fatalf("the purge's run = %d, %v", n, err)
	}
	if _, err := db.DeletedVersions().Get(ctx, old); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the old deleted version after the purge: %v", err)
	}
	if _, err := db.DeletedVersions().Get(ctx, recent); err != nil {
		t.Fatalf("the recent deleted version after the purge: %v", err)
	}
	if _, err := db.WorkQueue().Get(ctx, bundlev2.PurgeKind, purgeKey); err != nil {
		t.Fatalf("the purge did not queue the next pass: %v", err)
	}
	now = now.Add(14 * 24 * time.Hour)
	if err := m.PurgeDeletedBundles(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeletedVersions().Get(ctx, recent); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the deleted version after its retention: %v", err)
	}
	for _, kind := range []string{bundlev2.DeleteKind, bundlev2.PurgeKind} {
		taken := newQueue()
		if err := taken.Handle(kind, nothing); err != nil {
			t.Fatal(err)
		}
		if err := m.RegisterWork(taken); !errors.Is(err, work.ErrDuplicateHandler) {
			t.Fatalf("RegisterWork over a registered %s = %v", kind, err)
		}
	}

	// The lifecycle of a repository.
	lifecycle := m.RepositoryLifecycle()
	other := model.VersionKey{Repository: "alpha-release-bundles-v2", Name: "app", Version: "1.0"}
	for _, k := range []model.VersionKey{old, other} {
		if err := db.Versions().Create(ctx, model.Version{Key: k, Status: model.VersionCompleted, Created: now}); err != nil {
			t.Fatal(err)
		}
		gone := model.VersionKey{Repository: k.Repository, Name: "gone", Version: "1.0"}
		if err := db.DeletedVersions().Put(ctx, model.DeletedVersion{Version: model.Version{Key: gone, Created: now}, DeletedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"libs-local", "release-bundles-v2-local"} {
		if err := lifecycle.ResetRepository(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	// A refresh gives the versions the repository's project, and changes
	// nothing in a module that reads no repositories.
	if err := lifecycle.RefreshRepository(ctx, model.DefaultRepository); err != nil {
		t.Fatal(err)
	}
	if v, err := db.Versions().Get(ctx, old); err != nil || v.ProjectKey != "" {
		t.Fatalf("after another repository's reset, and a refresh, the version is in %q, %v", v.ProjectKey, err)
	}
	deps.Repositories = inBeta{}
	moving, err := New(ctx, deps)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"libs-local", model.DefaultRepository} {
		if err := moving.RepositoryLifecycle().RefreshRepository(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	for k, project := range map[model.VersionKey]string{old: "beta", other: ""} {
		if v, err := db.Versions().Get(ctx, k); err != nil || v.ProjectKey != project {
			t.Fatalf("after the refresh %s is in %q, %v; want %q", k, v.ProjectKey, err, project)
		}
	}
	if err := lifecycle.ResetRepository(ctx, model.DefaultRepository); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Versions().Get(ctx, old); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the version after its repository's reset: %v", err)
	}
	if _, total, err := db.DeletedVersions().List(ctx, model.DefaultRepository, "", false, port.Window{Limit: 10}); err != nil || total != 0 {
		t.Fatalf("the deleted versions after the repository's reset: %d, %v", total, err)
	}
	if _, err := db.Versions().Get(ctx, other); err != nil {
		t.Fatalf("the other repository's version after the reset: %v", err)
	}
	if _, total, err := db.DeletedVersions().List(ctx, other.Repository, "", false, port.Window{Limit: 10}); err != nil || total != 1 {
		t.Fatalf("the other repository's deleted versions after the reset: %d, %v", total, err)
	}
}
