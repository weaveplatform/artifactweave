package repos

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func sourceWorld(t *testing.T) (*inmem.Store, *accessapitest.Projects) {
	t.Helper()
	db := inmem.New()
	for _, c := range []repo.Config{
		{Key: "alpha-npm", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "alpha"},
		{Key: "alpha-maven", Class: repo.Local, PackageType: repo.Maven, ProjectKey: "alpha"},
		{Key: "alpha-direct", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "alpha"},
		{Key: "beta-local", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "beta"},
	} {
		if err := db.Repos().Create(context.Background(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	projects := &accessapitest.Projects{
		Projects: map[string]accessapitest.Project{"alpha": {}, "beta": {}, "gamma": {}},
		Shares: map[string][]string{
			"alpha-npm": {"beta", "gamma"}, "alpha-maven": {"beta"}, "alpha-direct": {"beta"},
		},
		Modes: map[string]string{"alpha-npm": ShareReadOnlyProxied, "alpha-maven": ShareReadWriteProxied},
	}
	return db, projects
}

func scopedRemote(key, project, upstream string, t repo.PackageType) repo.Config {
	on := true
	c := repo.Config{
		Key: key, Class: repo.Remote, PackageType: t, ProjectKey: project,
		ProjectScopedReadUpstream: &on, UpstreamRepoKey: upstream,
	}
	return *repo.Defaults(&c)
}

func badRequest(t *testing.T, err error, want string) {
	t.Helper()
	var ae *apierror.Error
	if !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want a 400 containing %q", err, want)
	}
}

// TestUnitProjectScopedRemoteCreateRules holds the configuration rules of a
// project-scoped remote (#487): the upstream must be connectable for the
// remote's project, the HTTP settings are cleared (owner decision 4), the
// owner is derived and a different one refused (decision 3), and a cycle is
// refused (decision 12).
func TestUnitProjectScopedRemoteCreateRules(t *testing.T) {
	ctx := context.Background()
	db, projects := sourceWorld(t)
	r := NewRepositories(db, testKeys, projects)

	c := scopedRemote("beta-npm", "beta", "alpha-npm", repo.NPM)
	c.URL, c.Username, c.Password = "https://registry.npmjs.org", "u", "p"
	c.CustomHTTPHeaders = []repo.CustomHTTPHeader{{Name: "X-A", Value: "b"}}
	c.UpstreamProjectKey = "alpha"
	if err := r.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	stored, err := db.Repos().Get(ctx, "beta-npm")
	if err != nil {
		t.Fatal(err)
	}
	if stored.URL != "" || stored.Username != "" || stored.Password != "" || stored.CustomHTTPHeaders != nil ||
		stored.UpstreamProjectKey != "" || stored.UpstreamRepoKey != "alpha-npm" || !stored.ProjectScoped() {
		t.Fatalf("stored project-scoped remote: %+v", stored)
	}
	if err := UpstreamProject(ctx, db.Repos(), &stored); err != nil || stored.UpstreamProjectKey != "alpha" {
		t.Fatalf("derived upstreamProjectKey %q, %v; want alpha", stored.UpstreamProjectKey, err)
	}

	for name, c := range map[string]repo.Config{
		"direct share":       scopedRemote("beta-direct", "beta", "alpha-direct", repo.NPM),
		"other package type": scopedRemote("beta-npm2", "beta", "alpha-maven", repo.NPM),
		"own project":        scopedRemote("beta-own", "beta", "beta-local", repo.NPM),
		"not shared":         scopedRemote("gamma-maven", "gamma", "alpha-maven", repo.Maven),
		"missing upstream":   scopedRemote("beta-missing", "beta", "absent", repo.NPM),
	} {
		t.Run(name, func(t *testing.T) {
			badRequest(t, r.Create(ctx, c), "is not a connectable repository of project")
		})
	}
	badRequest(t, r.Create(ctx, scopedRemote("beta-self", "beta", "beta-self", repo.NPM)), "cannot read itself")
	badRequest(t, r.Create(ctx, scopedRemote("none-npm", "", "alpha-npm", repo.NPM)), "must belong to a project")
	wrongOwner := scopedRemote("gamma-npm", "gamma", "alpha-npm", repo.NPM)
	wrongOwner.UpstreamProjectKey = "beta"
	badRequest(t, r.Create(ctx, wrongOwner), "is not the project of repository")
	if _, err := db.Repos().Get(ctx, "gamma-npm"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a refused create was stored: %v", err)
	}

	// A remote turned ordinary keeps no connection.
	off := false
	plain := stored
	plain.ProjectScopedReadUpstream, plain.URL = &off, "https://registry.npmjs.org"
	if err := r.Update(ctx, plain); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.Repos().Get(ctx, "beta-npm"); got.UpstreamRepoKey != "" || got.ProjectScoped() || got.URL == "" {
		t.Fatalf("converted remote: %+v", got)
	}
	// It says so for as long as it lives, also when a full update leaves the
	// field out, since its cache may hold what it read through the share.
	plain.ProjectScopedReadUpstream = nil
	if err := r.Update(ctx, plain); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Repos().Get(ctx, "beta-npm"); err != nil || !got.LeftProjectSource() {
		t.Fatalf("the remote forgot that it was project-scoped: %+v %v", got, err)
	}
}

// TestUnitProjectScopedRemoteOutlivesWhatItConnects: a saved remote is
// updated, which is how a project's deletion and a detach take its project
// away and an attach gives it one, whatever has become of its project and of
// the repository it reads. Only a new connection needs both.
func TestUnitProjectScopedRemoteOutlivesWhatItConnects(t *testing.T) {
	ctx := context.Background()
	db, projects := sourceWorld(t)
	r := NewRepositories(db, testKeys, projects)
	if err := r.Create(ctx, scopedRemote("beta-npm", "beta", "alpha-npm", repo.NPM)); err != nil {
		t.Fatal(err)
	}
	update := func(name, project string) repo.Config {
		t.Helper()
		c, err := db.Repos().Get(ctx, "beta-npm")
		if err != nil {
			t.Fatal(err)
		}
		c.ProjectKey, c.Description = project, name
		if err := r.Update(ctx, c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := db.Repos().Get(ctx, "beta-npm")
		if err != nil || got.ProjectKey != project || got.Description != name || !got.ProjectScoped() || got.UpstreamRepoKey != "alpha-npm" {
			t.Fatalf("%s: stored %+v, %v", name, got, err)
		}
		return got
	}
	detached := update("detached", "")
	detached.UpstreamRepoKey = "alpha-direct"
	badRequest(t, r.Update(ctx, detached), "must belong to a project")
	update("attached again", "beta")
	if err := db.Repos().Delete(ctx, "alpha-npm"); err != nil {
		t.Fatal(err)
	}
	gone := update("the shared repository deleted", "beta")
	update("detached after that", "")
	gone.UpstreamProjectKey = "alpha"
	badRequest(t, r.Update(ctx, gone), "is not the project of repository 'alpha-npm'")
}

// TestUnitRemoteLeavingItsProjectSourceOwesItsCache: the update that gives a
// project-scoped remote a URL queues the emptying of its cache in its own
// transaction, and no other update does. A remote that never was
// project-scoped is not marked as one that was, whatever a client sends, so
// its readers look nothing up.
func TestUnitRemoteLeavingItsProjectSourceOwesItsCache(t *testing.T) {
	ctx := context.Background()
	db, projects := sourceWorld(t)
	r := NewRepositories(db, testKeys, projects)
	scoped := scopedRemote("beta-npm", "beta", "alpha-npm", repo.NPM)
	off := false
	plain := *repo.Defaults(&repo.Config{
		Key: "plain-npm", Class: repo.Remote, PackageType: repo.NPM, URL: "https://registry.npmjs.org", ProjectScopedReadUpstream: &off,
	})
	for _, c := range []repo.Config{scoped, plain} {
		if err := r.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := r.Update(ctx, c); err != nil {
			t.Fatal(err)
		}
		if _, err := db.WorkQueue().Get(ctx, item.KindCacheLeaving, c.Key); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s owes a renewal: %v", c.Key, err)
		}
	}
	if got, err := db.Repos().Get(ctx, plain.Key); err != nil || got.LeftProjectSource() {
		t.Errorf("a remote that never was project-scoped: %+v %v", got, err)
	}

	scoped.ProjectScopedReadUpstream, scoped.UpstreamRepoKey, scoped.URL = nil, "", "https://registry.npmjs.org"
	failed := errors.New("the rest of the save")
	if err := db.Tx(ctx, func(ctx context.Context) error {
		if err := r.Update(ctx, scoped); err != nil {
			return err
		}
		return failed
	}); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if _, err := db.WorkQueue().Get(ctx, item.KindCacheLeaving, scoped.Key); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an update that was rolled back left its work: %v", err)
	}
	if err := r.Update(ctx, scoped); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WorkQueue().Get(ctx, item.KindCacheLeaving, scoped.Key); err != nil {
		t.Errorf("no work is queued: %v", err)
	}
	if got, err := db.Repos().Get(ctx, scoped.Key); err != nil || !got.LeftProjectSource() {
		t.Errorf("the remote does not say that it was project-scoped: %+v %v", got, err)
	}
}

// TestUnitProjectScopedRemoteRefusesCycles holds owner decision 12: a chain
// of project-scoped remotes that would return to the one saved is refused.
func TestUnitProjectScopedRemoteRefusesCycles(t *testing.T) {
	ctx := context.Background()
	db, projects := sourceWorld(t)
	projects.Shares["beta-npm"] = []string{"alpha"}
	projects.Modes["beta-npm"] = ShareReadOnlyProxied
	r := NewRepositories(db, testKeys, projects)
	if err := r.Create(ctx, scopedRemote("beta-npm", "beta", "alpha-npm", repo.NPM)); err != nil {
		t.Fatal(err)
	}
	// alpha-npm, turned into a project-scoped remote of alpha reading
	// beta-npm, would read itself through beta-npm.
	if err := db.Repos().Delete(ctx, "alpha-npm"); err != nil {
		t.Fatal(err)
	}
	if err := db.Repos().
		Create(ctx, *repo.Defaults(&repo.Config{Key: "alpha-npm", Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "alpha", URL: "https://registry.npmjs.org"})); err != nil {
		t.Fatal(err)
	}
	loop := scopedRemote("alpha-npm", "alpha", "beta-npm", repo.NPM)
	badRequest(t, r.Update(ctx, loop), "would read itself through")
}

// TestUnitProjectSourceChainsAndDerivedOwner follows a chain of saved
// project-scoped remotes past a missing link and to its bound, and derives
// no owner for a shared repository that is gone.
func TestUnitProjectSourceChainsAndDerivedOwner(t *testing.T) {
	ctx := context.Background()
	db, _ := sourceWorld(t)
	// a reads b, b reads c, which no longer exists: no cycle.
	for _, c := range []repo.Config{
		scopedRemote("chain-a", "alpha", "chain-b", repo.Generic),
		scopedRemote("chain-b", "alpha", "chain-c", repo.Generic),
	} {
		if err := db.Repos().Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	producer, _ := db.Repos().Get(ctx, "chain-a")
	if err := checkSourceCycle(ctx, db.Repos(), "new", producer); err != nil {
		t.Fatalf("a chain ending at a missing repository: %v", err)
	}
	// A chain at the bound is refused even without a loop.
	for i := range MaxProjectSourceDepth {
		c := scopedRemote(fmt.Sprintf("deep-%d", i), "alpha", fmt.Sprintf("deep-%d", i+1), repo.Generic)
		if err := db.Repos().Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	producer, _ = db.Repos().Get(ctx, "deep-0")
	badRequest(t, checkSourceCycle(ctx, db.Repos(), "new", producer), "would read itself")

	gone := scopedRemote("beta-gone", "beta", "absent", repo.NPM)
	gone.UpstreamProjectKey = "stale"
	if err := UpstreamProject(ctx, db.Repos(), &gone); err != nil || gone.UpstreamProjectKey != "" {
		t.Fatalf("owner of a missing repository: %q %v", gone.UpstreamProjectKey, err)
	}
	plain := repo.Config{Key: "plain", Class: repo.Remote}
	if err := UpstreamProject(ctx, db.Repos(), &plain); err != nil {
		t.Fatal(err)
	}
	// Without the access module's projects nothing is connectable.
	r := NewRepositories(db, testKeys, nil)
	badRequest(t, r.Create(ctx, scopedRemote("beta-npm", "beta", "alpha-npm", repo.NPM)), "not a connectable repository")
}

// sourceFailRepos fails reading the repository named key, and every owner
// read, with err.
type sourceFailRepos struct {
	port.RepoStore
	key string
	err error
}

func (f sourceFailRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if strings.EqualFold(key, f.key) {
		return repo.Config{}, f.err
	}
	return f.RepoStore.Get(ctx, key) //nolint:wrapcheck // a test double
}

func (f sourceFailRepos) ProjectRepository(context.Context, string) (artifactsapi.ProjectRepository, error) {
	return artifactsapi.ProjectRepository{}, f.err
}

// sourceFailStore is a store whose repository store fails as sourceFailRepos.
type sourceFailStore struct {
	*inmem.Store
	key string
	err error
}

func (f sourceFailStore) Repos() port.RepoStore {
	return sourceFailRepos{RepoStore: f.Store.Repos(), key: f.key, err: f.err}
}

// TestUnitProjectSourceStoreFailures: a failed read of the shared
// repository, its share, a chain link or its owner is the caller's error,
// never a 400 that would blame the configuration.
func TestUnitProjectSourceStoreFailures(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	db, projects := sourceWorld(t)

	r := NewRepositories(sourceFailStore{Store: db, key: "alpha-npm", err: boom}, testKeys, projects)
	if err := r.Create(ctx, scopedRemote("beta-npm", "beta", "alpha-npm", repo.NPM)); !errors.Is(err, boom) {
		t.Fatalf("shared repository read: %v", err)
	}
	failing := &accessapitest.Projects{Projects: projects.Projects, Err: boom}
	r = NewRepositories(db, testKeys, failing)
	if err := r.Create(ctx, scopedRemote("beta-npm", "beta", "alpha-npm", repo.NPM)); !errors.Is(err, boom) {
		t.Fatalf("share read: %v", err)
	}

	link := scopedRemote("chain-x", "alpha", "chain-y", repo.Generic)
	repos := sourceFailRepos{RepoStore: db.Repos(), key: "chain-y", err: boom}
	if err := checkSourceCycle(ctx, repos, "new", link); !errors.Is(err, boom) {
		t.Fatalf("chain read: %v", err)
	}
	c := scopedRemote("beta-npm", "beta", "alpha-npm", repo.NPM)
	if err := UpstreamProject(ctx, repos, &c); !errors.Is(err, boom) {
		t.Fatalf("owner read: %v", err)
	}
}
