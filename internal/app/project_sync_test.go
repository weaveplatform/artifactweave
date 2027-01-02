package app

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// TestAccSyncedProjectDeleteUnassignsRepositories: a project that another
// instance's change deletes, one at a time or through a full broadcast that
// no longer holds it, leaves its repositories here without an owner. It is not
// refused, as an administrator's delete of a project that holds repositories
// is. They keep their configuration and their global
// environments, a project of the same key made afterwards does not own them,
// and another project's repository stays assigned. It runs through the built
// application, where the access module is given the repositories after it is constructed.
func TestAccSyncedProjectDeleteUnassignsRepositories(t *testing.T) {
	const peer = "jfrt@peer-a"
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			rt, _ := releaseSigningRuntime(t, backend, "project-sync-password", slog.New(slog.DiscardHandler))
			ctx := t.Context()
			applier, repositories := rt.modules.access.API().IdentityApplier, rt.modules.artifacts.API().Repositories
			upsert := func(key string) {
				t.Helper()
				if err := applier.Apply(ctx, accessapi.IdentityApply{Origin: peer, Change: accessapi.IdentityChange{
					Entity: accessapi.IdentityProjects, Operation: accessapi.IdentityUpsert, Key: key,
					Payload: accessapi.IdentityPayload{Project: &accessapi.FederatedProject{Key: key, DisplayName: key}},
				}}); err != nil {
					t.Fatal(err)
				}
			}
			owner := func(key string) string {
				t.Helper()
				c, err := repositories.Get(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if c.Description != "kept" || !slices.Equal(c.Environments, []string{"DEV"}) {
					t.Errorf("%s has the description %q and the environments %q", key, c.Description, c.Environments)
				}
				return c.ProjectKey
			}
			upsert("web")
			upsert("other")
			for key, project := range map[string]string{"web-local": "web", "other-local": "other"} {
				c := repo.Config{
					Key: key, Class: repo.Local, PackageType: repo.Generic, ProjectKey: project,
					Environments: []string{"DEV"}, Description: "kept",
				}
				if err := repositories.Create(ctx, *repo.Defaults(&c)); err != nil {
					t.Fatal(err)
				}
			}
			deletes := []struct {
				name string
				run  func() error
			}{
				{"change", func() error {
					return applier.Apply(ctx, accessapi.IdentityApply{Origin: peer, Change: accessapi.IdentityChange{
						Entity: accessapi.IdentityProjects, Operation: accessapi.IdentityDelete, Key: "web",
					}})
				}},
				{"broadcast", func() error {
					removed, err := applier.Reconcile(ctx, accessapi.IdentityReconcile{
						Origin: peer, Entity: accessapi.IdentityProjects, Keep: []string{"other"},
					})
					if err == nil && !slices.Equal(removed, []string{"web"}) {
						t.Errorf("the broadcast removed %q", removed)
					}
					return err //nolint:wrapcheck // test
				}},
			}
			for _, d := range deletes {
				c, err := repositories.Get(ctx, "web-local")
				if err != nil {
					t.Fatal(err)
				}
				c.ProjectKey, c.Environments = "web", []string{"DEV"}
				if err := repositories.Update(ctx, c); err != nil {
					t.Fatal(err)
				}
				if err := d.run(); err != nil {
					t.Fatalf("%s: %v", d.name, err)
				}
				if _, err := rt.Store.Projects().Get(ctx, "web"); !errors.Is(err, kernel.ErrNotFound) {
					t.Fatalf("%s: the project is still here: %v", d.name, err)
				}
				upsert("web")
				if got := owner("web-local"); got != "" {
					t.Errorf("%s: the repository still belongs to %q", d.name, got)
				}
				if got := owner("other-local"); got != "other" {
					t.Errorf("%s: another project's repository belongs to %q", d.name, got)
				}
			}
		})
	}
}

// TestAccStartUnassignsRepositoriesOfMissingProjects: a server that starts
// over repositories whose project does not exist unassigns them, before any
// request, with the rest of their configuration and their shares kept. A
// project made afterwards under the key does not own them.
func TestAccStartUnassignsRepositoriesOfMissingProjects(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.Bootstrap.AdminPassword = "project-start-password"
			if backend == "postgres" {
				cfg.Database.Driver = "postgres"
				cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
			}
			ctx := t.Context()
			open := func() *Runtime {
				t.Helper()
				rt, err := OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
				if err != nil {
					t.Fatal(err)
				}
				return rt
			}
			shut := func(rt *Runtime) {
				t.Helper()
				if err := rt.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			project := func(key string) accesstest.Project {
				return accesstest.Project{Key: key, DisplayName: key, StorageQuotaBytes: -1}
			}
			rt := open()
			repositories := rt.modules.artifacts.API().Repositories
			for _, key := range []string{"web", "other"} {
				if err := rt.Store.Projects().Create(ctx, project(key)); err != nil {
					t.Fatal(err)
				}
				c := repo.Config{
					Key: key + "-local", Class: repo.Local, PackageType: repo.Generic, ProjectKey: key,
					Environments: []string{"DEV"}, Description: "kept",
				}
				if err := repositories.Create(ctx, *repo.Defaults(&c)); err != nil {
					t.Fatal(err)
				}
			}
			// The store's delete alone leaves the repository's configuration
			// naming the project. It takes the binding, and the store binds
			// nothing to a missing project, so the share that must survive is
			// on a binding without one.
			if err := rt.Store.Projects().Delete(ctx, "web"); err != nil {
				t.Fatal(err)
			}
			if err := rt.Store.Projects().PutAssignment(ctx, accesstest.RepositoryAssignment{
				RepoKey: "web-local", SharedWith: []string{"other"}, Updated: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			if c, err := repositories.Get(ctx, "web-local"); err != nil || c.ProjectKey != "web" {
				t.Fatalf("before the restart the repository belongs to %q: %v", c.ProjectKey, err)
			}
			shut(rt)
			for range 2 {
				rt = open()
				if err := rt.Store.Projects().Create(ctx, project("web")); err != nil && !errors.Is(err, kernel.ErrConflict) {
					t.Fatal(err)
				}
				for key, want := range map[string]string{"web-local": "", "other-local": "other"} {
					c, err := rt.modules.artifacts.API().Repositories.Get(ctx, key)
					if err != nil {
						t.Fatal(err)
					}
					if c.ProjectKey != want || !slices.Equal(c.Environments, []string{"DEV"}) || c.Description != "kept" {
						t.Errorf("%s: project %q, environments %v, description %q", key, c.ProjectKey, c.Environments, c.Description)
					}
				}
				a, err := rt.Store.Projects().Assignment(ctx, "web-local")
				if err != nil {
					t.Fatal(err)
				}
				if a.ProjectKey != "" || !slices.Equal(a.SharedWith, []string{"other"}) {
					t.Errorf("the binding is %+v", a)
				}
				shut(rt)
			}
		})
	}
}
