package project_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// missingRepositories runs before ahead of each read of one repository, and
// fails what it is told to.
type missingRepositories struct {
	lifecycleRepositories
	before  func(ctx context.Context, key string)
	failGet string
	listErr error
}

func (r missingRepositories) List(ctx context.Context, f artifactsapi.RepoFilter) ([]repo.Config, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.lifecycleRepositories.List(ctx, f)
}

func (r missingRepositories) Get(ctx context.Context, key string) (repo.Config, error) {
	if r.before != nil {
		r.before(ctx, key)
	}
	if key == r.failGet {
		return repo.Config{}, errStoreFailure
	}
	return r.db.Repos().Get(ctx, key)
}

func missingWorld(t *testing.T) *inmem.Store {
	t.Helper()
	db := inmem.New()
	must(t, db.Projects().Create(t.Context(), model.Project{Key: "alpha", DisplayName: "Alpha", StorageQuotaBytes: -1}))
	for key, owner := range map[string]string{
		"alpha-local": "alpha", "gone-release-bundles-v2": "gone", "gone-b": "gone", "gone-build-info": "gone", "gone-d": "gone", "shared": "",
	} {
		c := repo.Config{
			Key: key, Class: repo.Local, PackageType: repo.Generic, ProjectKey: owner, Description: "kept",
		}
		if owner != "" {
			c.Environments = []string{owner + "-stage", "DEV"}
		}
		switch key {
		case "gone-release-bundles-v2", "gone-d":
			c.PackageType = repo.ReleaseBundles
		case "gone-build-info":
			c.PackageType = repo.BuildInfo
		}
		must(t, db.Repos().Create(t.Context(), *repo.Defaults(&c)))
	}
	return db
}

func owners(t *testing.T, db *inmem.Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, key := range []string{"alpha-local", "gone-release-bundles-v2", "gone-b", "gone-build-info", "gone-d", "shared"} {
		c, err := db.Repos().Get(t.Context(), key)
		must(t, err)
		want := []string{"DEV"}
		switch {
		case c.ProjectKey != "":
			want = []string{c.ProjectKey + "-stage", "DEV"}
		case key != "gone-b" && key != "gone-d":
			// In no project from the start, or kept by the server for it.
			want = nil
		}
		if c.Description != "kept" || !slices.Equal(c.Environments, want) {
			t.Errorf("%s: environments %v, want %v, in %+v", key, c.Environments, want, c)
		}
		out[key] = c.ProjectKey
	}
	return out
}

// A repository of a project that does not exist loses its project, that
// project's environments and nothing else, and the two the server kept for it
// every environment, with a line in the log for each. A release bundle
// repository under another key is an ordinary one. One that cannot be updated
// keeps both and stops no other, and a second run finds only that one.
func TestUnitUnassignMissingProjects(t *testing.T) {
	db := missingWorld(t)
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	run := func(r missingRepositories) {
		t.Helper()
		out.Reset()
		r.db = db
		must(t, project.Service{Store: db, Repositories: r}.UnassignMissingProjects(t.Context(), log))
	}
	check := func(b string, lines int) {
		t.Helper()
		got := owners(t, db)
		if got["alpha-local"] != "alpha" || got["gone-release-bundles-v2"] != "" || got["gone-b"] != b || got["gone-build-info"] != "" || got["gone-d"] != "" {
			t.Errorf("the repositories belong to %v", got)
		}
		if n := strings.Count(out.String(), "\n"); n != lines {
			t.Errorf("%d lines, want %d: %s", n, lines, out.String())
		}
	}
	run(missingRepositories{lifecycleRepositories: lifecycleRepositories{failUpdate: "gone-b"}})
	check("gone", 4)
	run(missingRepositories{failGet: "gone-b"})
	check("gone", 1)
	run(missingRepositories{})
	check("", 1)
	run(missingRepositories{})
	check("", 0)
}

// What changed since the repositories were listed decides: one that another
// server unassigned meanwhile is left as it is, without a line.
func TestUnitUnassignMissingProjectsReadsAgain(t *testing.T) {
	db := missingWorld(t)
	var out bytes.Buffer
	r := missingRepositories{lifecycleRepositories: lifecycleRepositories{db: db}}
	r.before = func(ctx context.Context, key string) {
		c, err := db.Repos().Get(ctx, key)
		must(t, err)
		c.ProjectKey, c.Environments = "", []string{"DEV"}
		if key == "gone-release-bundles-v2" || key == "gone-build-info" {
			c.Environments = nil
		}
		must(t, db.Repos().Update(ctx, c))
	}
	s := project.Service{Store: db, Repositories: r}
	must(t, s.UnassignMissingProjects(t.Context(), slog.New(slog.NewTextHandler(&out, nil))))
	if out.Len() != 0 {
		t.Errorf("logged %s", out.String())
	}
	owners(t, db)
}

// A list that fails is the caller's error, a cancelled context too, and a
// service without repositories has nothing to do.
func TestUnitUnassignMissingProjectsFailures(t *testing.T) {
	db := missingWorld(t)
	log := slog.New(slog.DiscardHandler)
	r := missingRepositories{lifecycleRepositories: lifecycleRepositories{db: db}, listErr: errStoreFailure}
	if err := (project.Service{Store: db, Repositories: r}).UnassignMissingProjects(t.Context(), log); !errors.Is(err, errStoreFailure) {
		t.Errorf("list: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	r.listErr, r.before = nil, func(context.Context, string) { cancel() }
	if err := (project.Service{Store: db, Repositories: r}).UnassignMissingProjects(ctx, log); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	must(t, project.Service{Store: db}.UnassignMissingProjects(t.Context(), log))
}
