package projectsource

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// countedProjects counts the share reads of the projects contract.
type countedProjects struct {
	*accessapitest.Projects
	reads int
}

func (p *countedProjects) ProjectShare(ctx context.Context, key, project string) (accessapi.ProjectShare, error) {
	p.reads++
	return p.Projects.ProjectShare(ctx, key, project)
}

// gateWorld is alpha-npm, shared with beta, beta-npm, which reads it, and
// gamma-npm, which reads beta-npm, beside an ordinary remote.
func gateWorld(t *testing.T) (*inmem.Store, *countedProjects) {
	t.Helper()
	st, on := inmem.New(), true
	for _, c := range []repo.Config{
		{Key: "alpha-npm", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "alpha"},
		{Key: "beta-npm", Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "beta", ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-npm"},
		{Key: "gamma-npm", Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "gamma", ProjectScopedReadUpstream: &on, UpstreamRepoKey: "beta-npm"},
		{Key: "plain", Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "beta", URL: "https://upstream.example"},
	} {
		if err := st.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	return st, &countedProjects{Projects: &accessapitest.Projects{
		Projects: map[string]accessapitest.Project{"alpha": {Incarnation: "alpha-1"}, "beta": {Incarnation: "beta-1"}, "gamma": {Incarnation: "gamma-1"}},
		Shares:   map[string][]string{"alpha-npm": {"beta"}, "beta-npm": {"gamma"}},
		Modes:    map[string]string{"alpha-npm": "READ_ONLY_PROXIED", "beta-npm": "READ_ONLY_PROXIED"},
	}}
}

func withheldKeys(t *testing.T, ctx context.Context, rs port.RepoStore) map[string]bool {
	t.Helper()
	configs, err := rs.List(ctx, port.RepoFilter{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, c := range configs {
		got, err := rs.Get(ctx, c.Key)
		if err != nil || got.Withheld != c.Withheld {
			t.Fatalf("%s: Get says %v, List %v: %v", c.Key, got.Withheld, c.Withheld, err)
		}
		if c.Withheld {
			out[c.Key] = true
		}
	}
	return out
}

// TestUnitRepositoriesWithholdARemoteWhoseShareIsGone: the store the
// callers are answered from withholds a project-scoped remote, and every one
// that reads through it, as soon as the share goes, the shared repository
// changes its owner, its share mode or is deleted, and no longer once it is
// shared again; no other repository ever.
func TestUnitRepositoriesWithholdARemoteWhoseShareIsGone(t *testing.T) {
	ctx := t.Context()
	for name, c := range map[string]struct {
		change   func(*inmem.Store, *countedProjects) error
		withheld []string
	}{
		"shared": {func(*inmem.Store, *countedProjects) error { return nil }, nil},
		"unshared": {func(_ *inmem.Store, p *countedProjects) error {
			delete(p.Shares, "alpha-npm")
			return nil
		}, []string{"beta-npm", "gamma-npm"}},
		"unshared one step on": {func(_ *inmem.Store, p *countedProjects) error {
			delete(p.Shares, "beta-npm")
			return nil
		}, []string{"gamma-npm"}},
		"shared directly": {func(_ *inmem.Store, p *countedProjects) error {
			p.Modes["alpha-npm"] = "READ_ONLY"
			return nil
		}, []string{"beta-npm", "gamma-npm"}},
		"owned by the reading project": {func(st *inmem.Store, _ *countedProjects) error {
			return st.Repos().Update(ctx, *repo.Defaults(&repo.Config{Key: "alpha-npm", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "beta"}))
		}, []string{"beta-npm", "gamma-npm"}},
		"deleted": {func(st *inmem.Store, _ *countedProjects) error {
			return st.Repos().Delete(ctx, "alpha-npm")
		}, []string{"beta-npm", "gamma-npm"}},
	} {
		t.Run(name, func(t *testing.T) {
			st, projects := gateWorld(t)
			if err := c.change(st, projects); err != nil {
				t.Fatal(err)
			}
			got := withheldKeys(t, ctx, Repositories(st, projects))
			if len(got) != len(c.withheld) {
				t.Errorf("withheld %v, want %v", got, c.withheld)
			}
			for _, key := range c.withheld {
				if !got[key] {
					t.Errorf("%s is not withheld", key)
				}
			}
		})
	}
	// Without projects nothing can be shared.
	st, _ := gateWorld(t)
	if got := withheldKeys(t, ctx, Repositories(st, nil)); !got["beta-npm"] || got["plain"] {
		t.Errorf("without projects: %v", got)
	}
}

// TestUnitRepositoriesFollowALoopToItsEnd: project-scoped remotes that read
// each other, which no save allows but a restored store may hold, end the
// walk; the read through them answers the loop.
func TestUnitRepositoriesFollowALoopToItsEnd(t *testing.T) {
	st, projects := gateWorld(t)
	on := true
	loop := *repo.Defaults(&repo.Config{
		Key: "alpha-npm", Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "alpha",
		ProjectScopedReadUpstream: &on, UpstreamRepoKey: "gamma-npm",
	})
	if err := st.Repos().Update(t.Context(), loop); err != nil {
		t.Fatal(err)
	}
	projects.Shares["gamma-npm"], projects.Modes["gamma-npm"] = []string{"alpha"}, "READ_ONLY_PROXIED"
	if got := withheldKeys(t, t.Context(), Repositories(st, projects)); len(got) != 0 {
		t.Errorf("withheld %v", got)
	}
}

// TestUnitRepositoriesDecideOncePerRequest holds the cost: a repository that
// is not project-scoped reads no share, a request reads one remote's share
// once however often it reads the configuration, a new request reads it
// again, and a transaction always does.
func TestUnitRepositoriesDecideOncePerRequest(t *testing.T) {
	st, projects := gateWorld(t)
	rs := Repositories(st, projects)
	read := func(ctx context.Context, key string) repo.Config {
		t.Helper()
		c, err := rs.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	request := WithDecisions(t.Context())
	read(request, "plain")
	read(request, "alpha-npm")
	if projects.reads != 0 {
		t.Fatalf("%d share reads for repositories that read no share", projects.reads)
	}
	for range 3 {
		read(request, "beta-npm")
	}
	if projects.reads != 1 {
		t.Fatalf("%d share reads in one request, want 1", projects.reads)
	}
	delete(projects.Shares, "alpha-npm")
	if read(request, "beta-npm").Withheld {
		t.Error("the request's answer changed under it")
	}
	if err := st.Tx(request, func(ctx context.Context) error {
		if !read(ctx, "beta-npm").Withheld {
			t.Error("a transaction was given the request's answer")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if read(request, "beta-npm").Withheld {
		t.Error("a transaction's answer was kept for the request")
	}
	if !read(WithDecisions(t.Context()), "beta-npm").Withheld {
		t.Error("the next request reads the remote still")
	}
}

// TestUnitRepositoriesKeepNoAnswer: the answer about a share is never
// stored, so a reader of the store beneath is not given an old one.
func TestUnitRepositoriesKeepNoAnswer(t *testing.T) {
	ctx := t.Context()
	st, projects := gateWorld(t)
	rs := Repositories(st, projects)
	delete(projects.Shares, "alpha-npm")
	c, err := rs.Get(ctx, "beta-npm")
	if err != nil || !c.Withheld {
		t.Fatalf("withheld %v: %v", c.Withheld, err)
	}
	c.Description = "edited"
	if err := rs.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.Key = "beta-copy"
	if err := rs.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"beta-npm", "beta-copy"} {
		if raw, err := st.Repos().Get(ctx, key); err != nil || raw.Withheld || raw.Description != "edited" {
			t.Errorf("%s stored as %+v: %v", key, raw, err)
		}
	}
}

// bareRepos is a repository store with nothing beside port.RepoStore, which
// fails to list.
type bareRepos struct{ port.RepoStore }

func (bareRepos) List(context.Context, port.RepoFilter) ([]repo.Config, error) {
	return nil, errShareStore
}

type bareStore struct{ *inmem.Store }

func (s bareStore) Repos() port.RepoStore { return bareRepos{s.Store.Repos()} }

// TestUnitRepositoriesFailClosed: a share that cannot be read is the
// server's error, for one configuration and for the list, and a store's own
// answers pass through.
func TestUnitRepositoriesFailClosed(t *testing.T) {
	ctx := t.Context()
	st, projects := gateWorld(t)
	rs := Repositories(st, projects)
	if _, err := rs.Get(ctx, "absent"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing repository: %v", err)
	}
	projects.Err = errShareStore
	if c, err := rs.Get(ctx, "beta-npm"); !errors.Is(err, errShareStore) || c.Key != "" {
		t.Errorf("one repository: %+v %v", c, err)
	}
	if got, err := rs.List(ctx, port.RepoFilter{}); !errors.Is(err, errShareStore) || got != nil {
		t.Errorf("the list: %v %v", got, err)
	}
	if _, err := Repositories(bareStore{st}, projects).List(ctx, port.RepoFilter{}); !errors.Is(err, errShareStore) {
		t.Errorf("a store that cannot list: %v", err)
	}
}

// TestUnitRepositoriesKeepTheStoresOtherReaders: the readers the metadata
// stores hold beside port.RepoStore are still found by those who look for
// them, and a store without them does not seem to have them.
func TestUnitRepositoriesKeepTheStoresOtherReaders(t *testing.T) {
	st, projects := gateWorld(t)
	rs := Repositories(st, projects)
	if _, ok := rs.(port.RepositoryIndexPages); !ok {
		t.Error("no package index pages")
	}
	if _, ok := rs.(port.CleanupMemberReader); !ok {
		t.Error("no cleanup members")
	}
	if _, ok := rs.(api.StorageUsage); !ok {
		t.Error("no storage usage")
	}
	if _, ok := Repositories(bareStore{st}, projects).(port.RepositoryIndexPages); ok {
		t.Error("a store without package index pages seems to have them")
	}
}
