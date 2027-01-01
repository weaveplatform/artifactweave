package projectsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

func originOf(t *testing.T, s Shares, key string) string {
	t.Helper()
	c, err := s.Store.Repos().Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := s.Origin(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return origin
}

// recreate deletes key and creates it again as it was.
func recreate(t *testing.T, st *inmem.Store, key string) {
	t.Helper()
	c, err := st.Repos().Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Repos().Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if err := st.Repos().Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

// TestUnitOriginChangesWithEachIncarnation: what a remote reads through has
// one name while it lasts, whatever becomes of the share, and another once the
// shared repository or either project is another, at any step of a chain. The
// revision the remote's own route checks changes with it.
func TestUnitOriginChangesWithEachIncarnation(t *testing.T) {
	for name, c := range map[string]struct {
		change      func(*inmem.Store, *countedProjects)
		beta, gamma bool
	}{
		"shared anew": {func(_ *inmem.Store, p *countedProjects) {
			delete(p.Shares, "alpha-npm")
			p.Shares["alpha-npm"] = []string{"beta"}
		}, false, false},
		"repository recreated":   {func(st *inmem.Store, _ *countedProjects) { recreate(t, st, "alpha-npm") }, true, true},
		"step between recreated": {func(st *inmem.Store, _ *countedProjects) { recreate(t, st, "beta-npm") }, false, true},
		"owning project recreated": {func(_ *inmem.Store, p *countedProjects) {
			p.Projects.Projects["alpha"] = accessapitest.Project{Incarnation: "alpha-2"}
		}, true, true},
		"reading project recreated": {func(_ *inmem.Store, p *countedProjects) {
			p.Projects.Projects["beta"] = accessapitest.Project{Incarnation: "beta-2"}
		}, true, true},
		"last reader's one recreated": {func(_ *inmem.Store, p *countedProjects) {
			p.Projects.Projects["gamma"] = accessapitest.Project{Incarnation: "gamma-2"}
		}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			st, projects := gateWorld(t)
			s := newSource(st, accessapi.API{Projects: projects})
			state := func(key string) (string, string) {
				t.Helper()
				config, err := st.Repos().Get(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				_, revision, err := s.Transport(t.Context(), config)
				if err != nil {
					t.Fatal(err)
				}
				return originOf(t, s.Shares, key), revision
			}
			betaOrigin, betaRevision := state("beta-npm")
			gammaOrigin, gammaRevision := state("gamma-npm")
			if betaOrigin == "" || gammaOrigin == "" || betaOrigin == gammaOrigin {
				t.Fatalf("origins %q and %q", betaOrigin, gammaOrigin)
			}
			c.change(st, projects)
			origin, revision := state("beta-npm")
			if (origin != betaOrigin) != c.beta || (revision != betaRevision) != c.beta {
				t.Errorf("beta-npm: origin %q to %q, revision %q to %q", betaOrigin, origin, betaRevision, revision)
			}
			origin, revision = state("gamma-npm")
			if (origin != gammaOrigin) != c.gamma || (revision != gammaRevision) != c.gamma {
				t.Errorf("gamma-npm: origin %q to %q, revision %q to %q", gammaOrigin, origin, gammaRevision, revision)
			}
		})
	}
}

// TestUnitOriginOfADisconnectedRemote: it has none, at any step, and a store
// that cannot answer is an error, not a disconnection.
func TestUnitOriginOfADisconnectedRemote(t *testing.T) {
	st, projects := gateWorld(t)
	s := Shares{Projects: projects, Store: st}
	delete(projects.Projects.Projects, "alpha")
	if got := originOf(t, s, "beta-npm"); got != "" {
		t.Errorf("without the owning project: %q", got)
	}
	delete(projects.Shares, "alpha-npm")
	for _, key := range []string{"beta-npm", "gamma-npm"} {
		if got := originOf(t, s, key); got != "" {
			t.Errorf("%s has the origin %q", key, got)
		}
	}
	gamma, err := st.Repos().Get(t.Context(), "gamma-npm")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := newSource(st, accessapi.API{Projects: projects}).Transport(t.Context(), gamma); err != nil {
		t.Errorf("the revision of a chain cut further on: %v", err)
	}

	st, projects = gateWorld(t)
	beta, err := st.Repos().Get(t.Context(), "beta-npm")
	if err != nil {
		t.Fatal(err)
	}
	failing := shareFailStore{Store: st, source: true}
	if got, err := (Shares{Projects: projects, Store: failing}).Origin(t.Context(), beta); !errors.Is(err, errShareStore) || got != "" {
		t.Errorf("a store that fails: %q %v", got, err)
	}
	if _, err := Repositories(failing, projects).Get(t.Context(), "beta-npm"); !errors.Is(err, errShareStore) {
		t.Errorf("the gate over it: %v", err)
	}
	projects.Err = errShareStore
	if _, err := (Shares{Projects: projects, Store: st}).Origin(t.Context(), beta); !errors.Is(err, errShareStore) {
		t.Errorf("projects that fail: %v", err)
	}
}

// heldCache puts a file into key's cache, bound to what key reads now.
func heldCache(t *testing.T, st *inmem.Store, projects accessapi.Projects, key string) {
	t.Helper()
	if _, err := st.Items().Put(t.Context(), model.Item{RepoKey: key, Cached: true, Name: "left.tgz"}); err != nil {
		t.Fatal(err)
	}
	state, err := st.RemoteCache().State(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	state.CacheOrigin = originOf(t, Shares{Projects: projects, Store: st}, key)
	if err := st.RemoteCache().PutState(t.Context(), key, state); err != nil {
		t.Fatal(err)
	}
}

func impatient(t *testing.T, st GateStore, projects accessapi.Projects, patience time.Duration) port.RepoStore {
	t.Helper()
	rs, ok := Repositories(st, projects).(indexedRepositories)
	if !ok {
		t.Fatal("the store lost its other readers")
	}
	rs.patience = patience
	return rs
}

// TestUnitRepositoriesWithholdAFormerSourcesCache: sharing a repository
// created anew does not give back what was cached from the one before. The
// files stay withheld, and the work that removes them is queued, until they
// are gone; a transaction sees the same and queues nothing.
func TestUnitRepositoriesWithholdAFormerSourcesCache(t *testing.T) {
	ctx := t.Context()
	st, projects := gateWorld(t)
	heldCache(t, st, projects, "beta-npm")
	rs := impatient(t, st, projects, 10*time.Millisecond)
	if got := withheldKeys(t, ctx, rs); len(got) != 0 {
		t.Fatalf("withheld %v at first", got)
	}
	recreate(t, st, "alpha-npm")
	if err := st.Tx(ctx, func(ctx context.Context) error {
		c, err := rs.Get(ctx, "beta-npm")
		if err != nil || !c.Withheld {
			t.Errorf("in a transaction: %v %v", c.Withheld, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.WorkQueue().Get(ctx, item.KindCacheRenewal, "beta-npm"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a transaction queued a renewal: %v", err)
	}
	request := WithDecisions(ctx)
	if got := withheldKeys(t, request, rs); len(got) != 1 || !got["beta-npm"] {
		t.Errorf("withheld %v, want beta-npm", got)
	}
	if _, err := st.WorkQueue().Get(ctx, item.KindCacheRenewal, "beta-npm"); err != nil {
		t.Errorf("no renewal is queued: %v", err)
	}
	// Nothing held, nothing to withhold.
	if _, err := st.Items().Delete(ctx, "beta-npm", true, "left.tgz"); err != nil {
		t.Fatal(err)
	}
	if got := withheldKeys(t, WithDecisions(ctx), rs); len(got) != 0 {
		t.Errorf("withheld %v with an empty cache", got)
	}
}

// leave gives key a URL in the store, as an update does.
func leave(t *testing.T, st *inmem.Store, key string) {
	t.Helper()
	c, err := st.Repos().Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	c.ProjectScopedReadUpstream, c.UpstreamRepoKey, c.URL = new(bool), "", "https://upstream.example"
	if err := st.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

// TestUnitRepositoriesWithholdTheCacheOfARemoteThatLeft: a remote given a
// URL does not open what it read through a share: not with an origin recorded
// and the work of emptying it unasked for, and not with that work asked for
// and no origin recorded. With neither, its files are its own.
func TestUnitRepositoriesWithholdTheCacheOfARemoteThatLeft(t *testing.T) {
	ctx := t.Context()
	for name, c := range map[string]struct{ recorded, queued, withheld bool }{
		"recorded": {true, false, true},
		"queued":   {false, true, true},
		"its own":  {false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			st, projects := gateWorld(t)
			if c.recorded {
				heldCache(t, st, projects, "beta-npm")
			} else if _, err := st.Items().Put(ctx, model.Item{RepoKey: "beta-npm", Cached: true, Name: "left.tgz"}); err != nil {
				t.Fatal(err)
			}
			leave(t, st, "beta-npm")
			if c.queued {
				if err := st.WorkQueue().Enqueue(ctx, item.KindCacheLeaving, "beta-npm", nil, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			projects.reads = 0
			got, err := impatient(t, st, projects, 0).Get(ctx, "beta-npm")
			if err != nil || got.Withheld != c.withheld || projects.reads != 0 {
				t.Errorf("withheld %v after %d share reads: %v", got.Withheld, projects.reads, err)
			}
		})
	}
}

// TestUnitRepositoriesWithholdAFormerSourcesDocuments: an upstream document
// is no item, and a cache of nothing else is withheld all the same.
func TestUnitRepositoriesWithholdAFormerSourcesDocuments(t *testing.T) {
	ctx := t.Context()
	st, projects := gateWorld(t)
	token, err := st.RemoteCache().Begin(ctx, model.RemoteCacheKey{RepoKey: "beta-npm", Path: "left"})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("old packument"))
	if _, err := st.RemoteCache().Put(ctx, token, model.RemoteCacheEntry{
		Kind: model.RemoteMetadata, Blob: blob.Blob{Checksums: kernel.Checksums{SHA256: hex.EncodeToString(sum[:])}, Size: 13},
	}); err != nil {
		t.Fatal(err)
	}
	if got := withheldKeys(t, ctx, impatient(t, st, projects, 0)); len(got) != 1 || !got["beta-npm"] {
		t.Errorf("withheld %v, want beta-npm", got)
	}
}

// reader is ctx with a caller who may read everything.
func reader(ctx context.Context) context.Context {
	return accessapi.WithCaller(ctx, kernel.Principal{Name: "bob"}, &accessapitest.Decider{Admin: true})
}

// TestUnitRepositoriesWaitForNobodyElse: a wait of an hour, which would run
// into the test's time limit, is not entered outside a request, for a caller
// who may read nothing in the remote, or for work that has failed and waits
// to be tried again.
func TestUnitRepositoriesWaitForNobodyElse(t *testing.T) {
	st, projects := gateWorld(t)
	heldCache(t, st, projects, "beta-npm")
	recreate(t, st, "alpha-npm")
	rs := impatient(t, st, projects, time.Hour)
	stranger := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "eve"}, &accessapitest.Decider{})
	withheld := func(name string, ctx context.Context) {
		t.Helper()
		if c, err := rs.Get(ctx, "beta-npm"); err != nil || !c.Withheld {
			t.Errorf("%s: withheld %v, %v", name, c.Withheld, err)
		}
	}
	withheld("no request", reader(t.Context()))
	withheld("no caller", WithDecisions(t.Context()))
	withheld("no permission", WithDecisions(stranger))

	now := time.Now()
	q := st.WorkQueue()
	it, ok, err := q.LeaseKey(t.Context(), item.KindCacheRenewal, "beta-npm", work.WorkLease{Holder: "w", Until: now.Add(time.Hour), Now: now})
	if err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	if err := q.Fail(t.Context(), it.Kind, it.Key, it.Generation, work.WorkFailure{Error: "no store", RetryAt: now.Add(time.Hour), Now: now}); err != nil {
		t.Fatal(err)
	}
	withheld("work that failed", WithDecisions(reader(t.Context())))
}

// TestUnitRepositoriesWaitOnceForAllRemotes: the limit is the request's, over
// every remote it reads and every in-process request it makes.
func TestUnitRepositoriesWaitOnceForAllRemotes(t *testing.T) {
	st, projects := gateWorld(t)
	heldCache(t, st, projects, "beta-npm")
	heldCache(t, st, projects, "gamma-npm")
	recreate(t, st, "alpha-npm")
	request := WithDecisions(reader(t.Context()))
	rs := impatient(t, st, projects, 30*time.Millisecond)
	limits := map[time.Time]bool{}
	for _, key := range []string{"beta-npm", "gamma-npm", "beta-npm"} {
		if c, err := rs.Get(request, key); err != nil || !c.Withheld {
			t.Errorf("%s: withheld %v, %v", key, c.Withheld, err)
		}
		limits[decisionsOf(request).waits.until] = true
	}
	if len(limits) != 1 || limits[time.Time{}] {
		t.Errorf("limits %v, want one", limits)
	}
	// As Transport's in-process request and the middleware make them.
	inner := WithDecisions(withWaitsOf(context.Background(), request))
	if decisionsOf(inner).waits != decisionsOf(request).waits || decisionsOf(inner) == decisionsOf(request) {
		t.Error("an in-process request has not the outer one's limit and answers of its own")
	}
	if left := decisionsOf(inner).patience(time.Hour); left > 30*time.Millisecond {
		t.Errorf("an in-process request may wait %s more", left)
	}
}

// vanishing deletes gone once the configurations are listed.
type vanishing struct {
	port.RepoStore
	gone string
}

func (v vanishing) List(ctx context.Context, f port.RepoFilter) ([]repo.Config, error) {
	configs, err := v.RepoStore.List(ctx, f)
	if err != nil {
		return nil, err //nolint:wrapcheck // a test double
	}
	return configs, v.Delete(ctx, v.gone) //nolint:wrapcheck // a test double
}

type vanishingStore struct {
	*inmem.Store
	gone string
}

func (s vanishingStore) Repos() port.RepoStore { return vanishing{s.Store.Repos(), s.gone} }

// TestUnitRepositoriesListWithoutARemoteThatIsGone: one remote deleted while
// a list is decided does not fail the list, which a search reads.
func TestUnitRepositoriesListWithoutARemoteThatIsGone(t *testing.T) {
	st, projects := gateWorld(t)
	configs, err := Repositories(vanishingStore{st, "beta-npm"}, projects).List(t.Context(), port.RepoFilter{})
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, c := range configs {
		keys[c.Key] = true
	}
	if len(keys) != 3 || keys["beta-npm"] {
		t.Errorf("listed %v, want all but beta-npm", keys)
	}
}

// TestUnitCacheOfNamesTheSource: what a document built from a remote is kept
// under changes with the remote's source and when it is withheld, is the same
// for another request while neither does, and is unknown to a request that
// was told nothing. A remote that never had a share has no such name.
func TestUnitCacheOfNamesTheSource(t *testing.T) {
	st, projects := gateWorld(t)
	rs := impatient(t, st, projects, 0)
	name := func(key string) string {
		t.Helper()
		ctx := WithDecisions(t.Context())
		c, err := rs.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		of, ok := CacheOf(ctx, c)
		if !ok {
			t.Fatalf("%s: unknown to the request that read it", key)
		}
		if _, ok := CacheOf(t.Context(), c); ok != (key == "plain") {
			t.Errorf("%s: known %v outside a request", key, ok)
		}
		return of
	}
	if of := name("plain"); of != "" {
		t.Errorf("an ordinary remote's is %q", of)
	}
	first := name("beta-npm")
	if first == "" || name("beta-npm") != first {
		t.Errorf("%q, and then another", first)
	}
	recreate(t, st, "alpha-npm")
	second := name("beta-npm")
	if second == first {
		t.Error("the same after the shared repository was created again")
	}
	delete(projects.Shares, "alpha-npm")
	if of := name("beta-npm"); of == second || of == first || of == "" {
		t.Errorf("%q while withheld", of)
	}
	leave(t, st, "beta-npm")
	if of := name("beta-npm"); of == second || of == first || of == "" {
		t.Errorf("%q once it has a URL", of)
	}
}

// TestUnitRepositoriesAwaitTheRenewal: with workers running, the read that
// meets a former source's cache goes on once it is empty, though a list in the
// same request did not wait.
func TestUnitRepositoriesAwaitTheRenewal(t *testing.T) {
	st, projects := gateWorld(t)
	heldCache(t, st, projects, "beta-npm")
	shares := Shares{Projects: projects, Store: st}
	svc := &item.Service{Store: st, CacheOrigin: shares.Origin}
	queue, err := work.New(st, work.Options{Poll: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	recreate(t, st, "alpha-npm")
	// Before the workers run, so that the list meets the old files.
	request, rs := WithDecisions(reader(t.Context())), impatient(t, st, projects, time.Minute)
	configs, err := rs.List(request, port.RepoFilter{Class: repo.Remote})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range configs {
		if c.Withheld != (c.Key == "beta-npm") {
			t.Errorf("the list says %v of %s", c.Withheld, c.Key)
		}
	}
	if err := svc.RegisterCacheMaintenance(t.Context(), queue); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- queue.Run(ctx) }()
	defer func() { stop(); <-done }()
	if c, err := rs.Get(request, "beta-npm"); err != nil || c.Withheld {
		t.Errorf("after the renewal: %v %v", c.Withheld, err)
	}
	if holds, err := item.CacheHolds(t.Context(), st, "beta-npm"); err != nil || holds {
		t.Errorf("the cache holds files still: %v %v", holds, err)
	}
}
