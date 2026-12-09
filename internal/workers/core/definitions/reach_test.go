package definitions_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// owners is a ProjectRepositoryLookup over a map of repositories; err,
// when set, answers every read.
type owners struct {
	repos map[string]artifactsapi.ProjectRepository
	err   error
}

func (o owners) ProjectRepository(_ context.Context, key string) (artifactsapi.ProjectRepository, error) {
	if o.err != nil {
		return artifactsapi.ProjectRepository{}, o.err
	}
	r, ok := o.repos[key]
	if !ok {
		return artifactsapi.ProjectRepository{}, fmt.Errorf("repository %q: %w", key, kernel.ErrNotFound)
	}
	return r, nil
}

// reachRepos: p1 owns p1-libs, p2 owns p2-libs, p2-shared (shared with
// p1), p2-all (shared with every project) and p2-fed (a federated
// repository shared with p1), and plat-libs belongs to no project.
func reachRepos() owners {
	return owners{repos: map[string]artifactsapi.ProjectRepository{
		"p1-libs":   {Key: "p1-libs", Class: repo.Local, ProjectKey: "p1"},
		"p2-libs":   {Key: "p2-libs", Class: repo.Local, ProjectKey: "p2"},
		"p2-shared": {Key: "p2-shared", Class: repo.Remote, ProjectKey: "p2"},
		"p2-all":    {Key: "p2-all", Class: repo.Local, ProjectKey: "p2"},
		"p2-fed":    {Key: "p2-fed", Class: repo.Federated, ProjectKey: "p2"},
		"plat-libs": {Key: "plat-libs", Class: repo.Local},
	}}
}

func reachProjects() *accessapitest.Projects {
	return &accessapitest.Projects{
		Projects:      map[string]accessapitest.Project{"p1": {}, "p2": {}},
		Shares:        map[string][]string{"p2-shared": {"p1"}, "p2-fed": {"p1"}},
		SharedWithAll: []string{"p2-all"},
	}
}

// TestUnitReachIncludes: a project reaches its own repositories and the
// local and remote repositories shared with it, by name or with every
// project, as access's project roles count them; not a platform
// repository, another project's unshared one or a shared federated one.
func TestUnitReachIncludes(t *testing.T) {
	r := definitions.Reach{Repositories: reachRepos(), Projects: reachProjects()}
	for key, want := range map[string]bool{
		"p1-libs": true, "p2-shared": true, "p2-all": true,
		"p2-libs": false, "plat-libs": false, "p2-fed": false,
	} {
		if got, err := r.Includes(t.Context(), "p1", key); err != nil || got != want {
			t.Errorf("Includes(p1, %s) = %v, %v; want %v", key, got, err, want)
		}
	}
	if _, err := r.Includes(t.Context(), "p1", "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing repository: %v", err)
	}

	errDown := errors.New("down")
	broken := definitions.Reach{Repositories: owners{err: errDown}, Projects: reachProjects()}
	if _, err := broken.Includes(t.Context(), "p1", "p1-libs"); !errors.Is(err, errDown) {
		t.Errorf("an owner read failure: %v", err)
	}
	unshared := definitions.Reach{Repositories: reachRepos(), Projects: &accessapitest.Projects{Err: errDown}}
	if _, err := unshared.Includes(t.Context(), "p1", "p2-libs"); !errors.Is(err, errDown) {
		t.Errorf("a share read failure: %v", err)
	}
	for _, r := range []definitions.Reach{{Repositories: reachRepos()}, {Projects: reachProjects()}} {
		if _, err := r.Includes(t.Context(), "p1", "p1-libs"); !errors.Is(err, kernel.ErrStore) {
			t.Errorf("a Reach without its readers: %v", err)
		}
	}
}

// TestUnitCreateRefusesReposOutsideProject: a project worker whose
// repoKeys name a repository outside its project is refused as invalid,
// which the API answers 400, on create and on update; its own, a shared
// one and a key no repository has are accepted. A platform worker may
// name any repository, and without Reach a project worker may name none.
func TestUnitCreateRefusesReposOutsideProject(t *testing.T) {
	st := wrkinmem.New(memtx.New())
	svc := definitions.New(definitions.Deps{
		Store: st, Compiler: &fakeCompiler{}, Projects: reachProjects(),
		Reach: definitions.Reach{Repositories: reachRepos(), Projects: reachProjects()},
		Now:   func() time.Time { return now },
	})
	ctx := admin(t.Context())
	named := func(key, project string, repos ...string) definitions.Save {
		s := valid(key)
		s.Filter.Artifact = model.WorkerFilter{Present: true, RepoKeys: repos}
		if project != "" {
			s.ProjectKey = ptr(project)
		}
		return s
	}
	for _, outside := range []string{"p2-libs", "plat-libs", "p2-fed"} {
		wantInvalid(t, svc.Create(ctx, named("out-"+outside, "p1", "p1-libs", outside)), `repository "`+outside+`"`)
	}
	if err := svc.Create(ctx, named("inside", "p1", "p1-libs", "p2-shared", "p2-all", "not-yet")); err != nil {
		t.Fatalf("a project worker naming its own, shared and unknown repositories: %v", err)
	}
	if err := svc.Create(ctx, named("platform", "", "p1-libs", "p2-libs", "plat-libs")); err != nil {
		t.Fatalf("a platform worker: %v", err)
	}
	wantInvalid(t, svc.Update(ctx, definitions.Save{
		Key: "inside", Filter: &definitions.Filter{Artifact: model.WorkerFilter{Present: true, RepoKeys: []string{"p2-libs"}}},
	}), `repository "p2-libs"`)

	bare := definitions.New(definitions.Deps{Store: st, Compiler: &fakeCompiler{}, Projects: reachProjects()})
	if err := bare.Create(ctx, named("bare", "p1", "p1-libs")); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a project worker naming repositories without Reach: %v", err)
	}
	broken := definitions.New(definitions.Deps{
		Store: st, Compiler: &fakeCompiler{}, Projects: reachProjects(),
		Reach: definitions.Reach{Repositories: owners{err: errors.New("down")}, Projects: reachProjects()},
	})
	if err := broken.Create(ctx, named("broken", "p1", "p1-libs")); err == nil || errors.Is(err, model.ErrInvalidWorker) {
		t.Fatalf("an owner read failure: %v", err)
	}
}
