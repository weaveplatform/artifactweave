package item_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// renewalWorld is a project-scoped remote, scoped, whose source is origin,
// and the service that fills and renews its cache.
type renewalWorld struct {
	t      *testing.T
	db     *inmem.Store
	svc    *item.Service
	queue  *work.Queue
	config repo.Config
	origin string
	fail   error
}

func newRenewalWorld(t *testing.T) *renewalWorld {
	t.Helper()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	on := true
	w := &renewalWorld{t: t, db: inmem.New(), origin: "first", config: *repo.Defaults(&repo.Config{
		Key: "scoped", Class: repo.Remote, PackageType: repo.Generic, ProjectKey: "beta",
		ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-generic",
	})}
	w.svc = &item.Service{
		Store: w.db, Blobs: blobs, Now: func() time.Time { return item.At },
		CacheOrigin: func(context.Context, repo.Config) (string, error) { return w.origin, w.fail },
	}
	if err := w.db.Repos().Create(t.Context(), w.config); err != nil {
		t.Fatal(err)
	}
	w.queue = item.NewQueue(t, w.db, work.Options{Now: w.svc.Now})
	if err := w.svc.RegisterCacheMaintenance(t.Context(), w.queue); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *renewalWorld) cache(path string, kind model.RemoteKind) error {
	w.t.Helper()
	token, err := w.db.RemoteCache().Begin(w.t.Context(), model.RemoteCacheKey{RepoKey: w.config.Key, Path: path})
	if err != nil {
		w.t.Fatal(err)
	}
	body := "bytes of " + w.origin
	_, err = w.svc.Cache(w.t.Context(), item.CacheUpload{
		Token: token, Repo: w.config, Body: strings.NewReader(body), Length: int64(len(body)), Kind: kind,
	})
	return err //nolint:wrapcheck // the test reads the service's own error
}

func (w *renewalWorld) mustCache(path string, kind model.RemoteKind) {
	w.t.Helper()
	if err := w.cache(path, kind); err != nil {
		w.t.Fatalf("cache %s: %v", path, err)
	}
}

// bound is the recorded origin and whether the cache holds anything.
func (w *renewalWorld) bound() (string, bool) {
	w.t.Helper()
	state, err := w.db.RemoteCache().PeekState(w.t.Context(), w.config.Key)
	if err != nil {
		w.t.Fatal(err)
	}
	holds, err := item.CacheHolds(w.t.Context(), w.db, w.config.Key)
	if err != nil {
		w.t.Fatal(err)
	}
	return state.CacheOrigin, holds
}

// renew queues a renewal and runs it to its end, and says how many runs it
// took.
func (w *renewalWorld) renew() int {
	w.t.Helper()
	ctx := w.t.Context()
	if err := item.QueueCacheRenewal(ctx, w.db.WorkQueue(), item.KindCacheRenewal, w.config.Key, item.At); err != nil {
		w.t.Fatal(err)
	}
	return w.run(item.KindCacheRenewal)
}

// run runs the queued renewal of kind to its end.
func (w *renewalWorld) run(kind string) int {
	w.t.Helper()
	ctx := w.t.Context()
	for runs := 1; runs < 20; runs++ {
		if _, err := w.queue.RunDue(ctx, kind); err != nil {
			w.t.Fatal(err)
		}
		it, err := w.db.WorkQueue().Get(ctx, kind, w.config.Key)
		if errors.Is(err, kernel.ErrNotFound) {
			return runs
		}
		if err != nil || it.LastError != "" {
			w.t.Fatalf("renewal: %+v %v", it, err)
		}
	}
	w.t.Fatal("the renewal does not end")
	return 0
}

// TestUnitCacheIsOfOneSource: the first file binds an empty cache to the
// source it came from. A cache of a former source takes nothing of the next
// until its renewal has emptied it, over several runs for a large one, and
// keeps its evidence; the next file is then of the new source alone.
func TestUnitCacheIsOfOneSource(t *testing.T) {
	w := newRenewalWorld(t)
	w.mustCache("metadata/list", model.RemoteMetadata)
	w.mustCache("top.txt", model.RemoteUnique)
	for n := range item.CacheCleanupBatch + 2 {
		w.mustCache(fmt.Sprintf("deep/many/%03d.txt", n), model.RemoteUnique)
	}
	evidence := artapi.EvidenceFolder + "/kept.json"
	if _, err := w.db.Items().Put(t.Context(), model.Item{RepoKey: w.config.Key, Cached: true, Name: evidence}); err != nil {
		t.Fatal(err)
	}
	if origin, holds := w.bound(); origin != "first" || !holds {
		t.Fatalf("after the first fills: %q %v", origin, holds)
	}
	if runs := w.renew(); runs != 1 {
		t.Errorf("%d runs with nothing owed", runs)
	}

	// Disconnected, the cache takes nothing and loses nothing.
	w.origin = ""
	if err := w.cache("other.txt", model.RemoteUnique); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("a file while disconnected: %v", err)
	}
	w.renew()
	if origin, holds := w.bound(); origin != "first" || !holds {
		t.Fatalf("a renewal while disconnected left %q %v", origin, holds)
	}

	w.origin = "second"
	if err := w.cache("other.txt", model.RemoteUnique); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("a file beside a former source's: %v", err)
	}
	if runs := w.renew(); runs < 2 {
		t.Errorf("%d items went in %d run", item.CacheCleanupBatch+3, runs)
	}
	if origin, holds := w.bound(); origin != "second" || holds {
		t.Fatalf("after the renewal: %q %v", origin, holds)
	}
	if _, err := w.db.Items().Get(t.Context(), w.config.Key, true, evidence); err != nil {
		t.Errorf("the evidence: %v", err)
	}
	for _, sha := range []string{item.Sums("bytes of first").SHA256, item.Sums("bytes of second").SHA256} {
		if b, err := w.db.Blobs().Get(t.Context(), sha); err == nil && b.Refs != 0 || err != nil && !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("blob %s: %+v %v", sha, b, err)
		}
	}
	w.mustCache("top.txt", model.RemoteUnique)

	// An empty cache changes its source with its first file, without a
	// renewal.
	if _, err := w.svc.Delete(t.Context(), item.Target{Repo: w.config, Cached: true, Path: "top.txt"}, "admin"); err != nil {
		t.Fatal(err)
	}
	w.origin = "third"
	w.mustCache("top.txt", model.RemoteUnique)
	if origin, holds := w.bound(); origin != "third" || !holds {
		t.Errorf("an empty cache's next file: %q %v", origin, holds)
	}
}

// TestUnitCacheOfDocumentsAloneIsHeld: upstream documents are no items, and
// a cache with nothing else is a former source's all the same: it takes no
// file of the next source until its renewal has let the documents go.
func TestUnitCacheOfDocumentsAloneIsHeld(t *testing.T) {
	w := newRenewalWorld(t)
	w.mustCache("org/acme/maven-metadata.xml", model.RemoteMetadata)
	if items, _, err := w.db.Items().Children(t.Context(), w.config.Key, true, "", kernel.Page{}); err != nil || len(items) != 0 {
		t.Fatalf("the document is an item: %v %v", items, err)
	}
	if origin, holds := w.bound(); origin != "first" || !holds {
		t.Fatalf("after the document: %q %v", origin, holds)
	}
	w.origin = "second"
	if err := w.cache("file.txt", model.RemoteUnique); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("a file beside a former source's document: %v", err)
	}
	w.renew()
	if origin, holds := w.bound(); origin != "second" || holds {
		t.Fatalf("after the renewal: %q %v", origin, holds)
	}
	w.mustCache("file.txt", model.RemoteUnique)
}

// leave gives the remote a URL, as an update does; queued says whether the
// update queues the emptying of the cache, as one by an older version does
// not.
func (w *renewalWorld) leave(queued bool) {
	w.t.Helper()
	w.config.ProjectScopedReadUpstream, w.config.UpstreamRepoKey, w.config.URL = new(bool), "", "https://upstream.example"
	if err := w.db.Repos().Update(w.t.Context(), w.config); err != nil {
		w.t.Fatal(err)
	}
	if !queued {
		return
	}
	if err := item.QueueCacheLeaving(w.t.Context(), w.db, w.config.Key, item.At); err != nil {
		w.t.Fatal(err)
	}
}

// forget drops the recorded origin, as a node of an older version that writes
// the state does, and as a cache from before it was recorded has none.
func (w *renewalWorld) forget() {
	w.t.Helper()
	state, err := w.db.RemoteCache().State(w.t.Context(), w.config.Key)
	if err != nil {
		w.t.Fatal(err)
	}
	state.CacheOrigin = ""
	if err := w.db.RemoteCache().PutState(w.t.Context(), w.config.Key, state); err != nil {
		w.t.Fatal(err)
	}
}

// TestUnitCacheOfARemoteThatLeftItsSource: a remote given a URL of its own
// takes no file of it until what it read through a share is gone, whether
// the cache's origin was recorded, never was or was lost, and then fills its
// cache as any remote does, which no later renewal empties.
func TestUnitCacheOfARemoteThatLeftItsSource(t *testing.T) {
	for name, c := range map[string]struct {
		queued, recorded bool
		kind             string
	}{
		"recorded":                       {true, true, item.KindCacheLeaving},
		"no origin recorded":             {true, false, item.KindCacheLeaving},
		"recorded, and left unannounced": {false, true, item.KindCacheRenewal},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRenewalWorld(t)
			w.mustCache("old.txt", model.RemoteUnique)
			w.mustCache("old/list", model.RemoteMetadata)
			w.renew() // the start's own
			if !c.recorded {
				w.forget()
			}
			w.leave(c.queued)
			if err := w.cache("new.txt", model.RemoteUnique); !errors.Is(err, kernel.ErrConflict) {
				t.Errorf("a file beside the former source's: %v", err)
			}
			// The start of a server asks for what is owed, and no more.
			if err := w.svc.RegisterCacheMaintenance(t.Context(), item.NewQueue(t, w.db, work.Options{Now: w.svc.Now})); err != nil {
				t.Fatal(err)
			}
			w.run(c.kind)
			if origin, holds := w.bound(); origin != "" || holds {
				t.Fatalf("after the renewal: %q %v", origin, holds)
			}
			w.mustCache("new.txt", model.RemoteUnique)
			w.renew()
			if err := item.QueueCacheRenewal(t.Context(), w.db.WorkQueue(), item.KindCacheLeaving, w.config.Key, item.At); err != nil {
				t.Fatal(err)
			}
			w.run(item.KindCacheLeaving)
			if _, holds := w.bound(); !holds {
				t.Error("a renewal took the remote's own file")
			}
		})
	}
}

// TestUnitCacheLeavingOutlivesTheConfiguration: the work an update queued
// empties the cache of a remote whose configuration has since lost that it was
// project-scoped, and leaves one that is project-scoped again to its
// recorded origin, and a remote that is gone alone.
func TestUnitCacheLeavingOutlivesTheConfiguration(t *testing.T) {
	w := newRenewalWorld(t)
	w.mustCache("old.txt", model.RemoteUnique)
	scoped := w.config
	w.leave(true)
	w.config = scoped
	if err := w.db.Repos().Update(t.Context(), w.config); err != nil {
		t.Fatal(err)
	}
	w.run(item.KindCacheLeaving)
	if origin, holds := w.bound(); origin != "first" || !holds {
		t.Fatalf("project-scoped again: %q %v", origin, holds)
	}
	w.leave(true)
	w.config.ProjectScopedReadUpstream = nil
	if err := w.db.Repos().Update(t.Context(), w.config); err != nil {
		t.Fatal(err)
	}
	w.run(item.KindCacheLeaving)
	if origin, holds := w.bound(); origin != "" || holds {
		t.Errorf("without the mark: %q %v", origin, holds)
	}
	w.leave(true)
	if err := w.db.Repos().Delete(t.Context(), w.config.Key); err != nil {
		t.Fatal(err)
	}
	w.run(item.KindCacheLeaving)
}

// TestUnitCacheLeavingIsOfOneRepository: the work outlives the repository it
// was queued for, here between two of its runs, and then neither empties nor
// withholds the cache of an ordinary remote created under the same key.
func TestUnitCacheLeavingIsOfOneRepository(t *testing.T) {
	w := newRenewalWorld(t)
	ctx := t.Context()
	for n := range item.CacheCleanupBatch + 2 {
		w.mustCache(fmt.Sprintf("many/%03d.txt", n), model.RemoteUnique)
	}
	w.leave(true)
	if _, err := w.queue.RunDue(ctx, item.KindCacheLeaving); err != nil {
		t.Fatal(err)
	}
	if _, holds := w.bound(); !holds {
		t.Fatal("one run emptied the cache, so none is left to outlive the repository")
	}
	if _, err := w.svc.Delete(ctx, item.Target{Repo: w.config, Cached: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Repos().Delete(ctx, w.config.Key); err != nil {
		t.Fatal(err)
	}

	w.config.ProjectScopedReadUpstream = nil
	if err := w.db.Repos().Create(ctx, w.config); err != nil {
		t.Fatal(err)
	}
	w.mustCache("own.txt", model.RemoteUnique)
	if _, err := w.db.WorkQueue().Get(ctx, item.KindCacheLeaving, w.config.Key); err != nil {
		t.Fatalf("the former repository's work: %v", err)
	}
	state, err := w.db.RemoteCache().PeekState(ctx, w.config.Key)
	if err != nil {
		t.Fatal(err)
	}
	if owes, err := item.LeftCacheOwes(ctx, w.db, w.config.Key, state); err != nil || owes != "" {
		t.Errorf("the new remote owes %q: %v", owes, err)
	}
	w.run(item.KindCacheLeaving)
	if _, holds := w.bound(); !holds {
		t.Error("the former repository's work emptied the new remote's cache")
	}
}

// TestUnitCacheLeavingParkedIsAskedForAgain: the hourly scan finds parked work
// by the work itself, for a remote whose configuration has lost that it was
// project-scoped is one that no reader asks about.
func TestUnitCacheLeavingParkedIsAskedForAgain(t *testing.T) {
	w := newRenewalWorld(t)
	ctx, q := t.Context(), w.db.WorkQueue()
	w.mustCache("old.txt", model.RemoteUnique)
	w.leave(true)
	w.config.ProjectScopedReadUpstream = nil
	if err := w.db.Repos().Update(ctx, w.config); err != nil {
		t.Fatal(err)
	}
	it, ok, err := q.LeaseKey(ctx, item.KindCacheLeaving, w.config.Key, work.WorkLease{Holder: "w", Until: item.At.Add(time.Hour), Now: item.At})
	if err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	if err := q.Fail(ctx, it.Kind, it.Key, it.Generation, work.WorkFailure{Error: "no storage", Park: true, Now: item.At}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.queue.RunDue(ctx, item.KindCacheCleanupSchedule); err != nil {
		t.Fatal(err)
	}
	after, err := q.Get(ctx, it.Kind, it.Key)
	if err != nil || after.State != work.WorkPending || string(after.Payload) != string(it.Payload) {
		t.Fatalf("after the scan: %+v, was %+v: %v", after, it, err)
	}
	w.run(item.KindCacheLeaving)
	if origin, holds := w.bound(); origin != "" || holds {
		t.Errorf("after the work: %q %v", origin, holds)
	}
}

// TestUnitCacheOriginFailures: a source that cannot be read stops a fill and
// fails a renewal, and a service that knows no sources leaves the cache
// unbound, which the readers withhold.
func TestUnitCacheOriginFailures(t *testing.T) {
	w := newRenewalWorld(t)
	w.fail = errors.New("no projects")
	if err := w.cache("file.txt", model.RemoteUnique); !errors.Is(err, w.fail) {
		t.Errorf("a fill: %v", err)
	}
	ctx := t.Context()
	if err := item.QueueCacheRenewal(ctx, w.db.WorkQueue(), item.KindCacheRenewal, w.config.Key, item.At); err != nil {
		t.Fatal(err)
	}
	if _, err := w.queue.RunDue(ctx, item.KindCacheRenewal); err != nil {
		t.Fatal(err)
	}
	if it, err := w.db.WorkQueue().Get(ctx, item.KindCacheRenewal, w.config.Key); err != nil || !strings.Contains(it.LastError, "no projects") {
		t.Errorf("a renewal: %+v %v", it, err)
	}
	// It waits to be tried again, and nobody waits with it: the test would
	// run into its time limit.
	if err := item.AwaitCacheRenewal(ctx, w.db.WorkQueue(), item.KindCacheRenewal, w.config.Key, time.Hour); err != nil {
		t.Errorf("a wait for a renewal that failed: %v", err)
	}

	w.svc.CacheOrigin = nil
	w.mustCache("file.txt", model.RemoteUnique)
	if origin, holds := w.bound(); origin != "" || !holds {
		t.Errorf("without sources: %q %v", origin, holds)
	}
}

// TestUnitCacheRenewalIsAwaited: a start and the hourly scan queue one for a
// project-scoped remote only, queueing again changes nothing, and the wait
// ends with the renewal, the limit or the caller.
func TestUnitCacheRenewalIsAwaited(t *testing.T) {
	w := newRenewalWorld(t)
	ctx, q := t.Context(), w.db.WorkQueue()
	plain := *repo.Defaults(&repo.Config{Key: "plain", Class: repo.Remote, PackageType: repo.Generic, URL: "https://upstream.example"})
	if err := w.db.Repos().Create(ctx, plain); err != nil {
		t.Fatal(err)
	}
	again := item.NewQueue(t, w.db, work.Options{Now: w.svc.Now})
	if err := w.svc.RegisterCacheMaintenance(ctx, again); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Get(ctx, item.KindCacheRenewal, "plain"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an ordinary remote's renewal: %v", err)
	}
	before, err := q.Get(ctx, item.KindCacheRenewal, "scoped")
	if err != nil {
		t.Fatalf("no renewal at the start: %v", err)
	}
	if err := item.QueueCacheRenewal(ctx, q, item.KindCacheRenewal, "scoped", item.At.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if after, err := q.Get(ctx, item.KindCacheRenewal, "scoped"); err != nil || after.Generation != before.Generation || !after.NotBefore.Equal(before.NotBefore) {
		t.Errorf("queued again: %+v, was %+v: %v", after, before, err)
	}

	if err := item.AwaitCacheRenewal(ctx, q, item.KindCacheRenewal, "scoped", 20*time.Millisecond); err != nil {
		t.Errorf("the limit: %v", err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := item.AwaitCacheRenewal(ended, q, item.KindCacheRenewal, "scoped", time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("a caller that left: %v", err)
	}
	if err := item.AwaitCacheRenewal(ctx, q, item.KindCacheRenewal, "none", time.Minute); err != nil {
		t.Errorf("nothing waiting: %v", err)
	}
}
