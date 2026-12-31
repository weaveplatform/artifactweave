package artifacts

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// storingModule is the module over st with the projects given.
func storingModule(t *testing.T, st evidenceStore, projects ...string) *Module {
	t.Helper()
	m := evidenceModule(t, st)
	for _, key := range projects {
		if err := st.Projects().Create(t.Context(), accesstest.Project{Key: key}); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

// wantStoring fails unless c is the storing repository Ensure creates for
// project: local, releasebundles, the simple layout, not indexed by Xray,
// and in the project's DEV environment or, without a project, in none.
func wantStoring(t *testing.T, c repo.Config, key, project string) {
	t.Helper()
	if c.Key != key || c.Class != repo.Local || c.PackageType != repo.ReleaseBundles ||
		c.RepoLayoutRef != "simple-default" || c.XrayIndex == nil || *c.XrayIndex || c.ProjectKey != project {
		t.Fatalf("the storing repository of %q is %+v", project, c)
	}
	want := []string{"DEV"}
	if project == "" {
		want = nil
	}
	if !slices.Equal(c.Environments, want) {
		t.Fatalf("the storing repository of %q is in %q, want %q", project, c.Environments, want)
	}
}

// repositoryKeys lists the repositories of st by key.
func repositoryKeys(t *testing.T, st evidenceStore) []string {
	t.Helper()
	all, err := st.Repos().List(t.Context(), port.RepoFilter{})
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(all))
	for _, c := range all {
		keys = append(keys, c.Key)
	}
	slices.Sort(keys)
	return keys
}

// TestAccReleaseBundleRepositoriesEnsure: on every store, Find answers
// not found until Ensure has created the storing repository, which it
// creates once with the settings 7.x gives a project's: release-bundles-v2
// for no project ("" and "default"), <project>-release-bundles-v2 in the
// project's DEV environment for a project, whose key may hold a hyphen.
// An unknown project is not found and creates nothing. A key another kind
// of repository holds is a conflict that changes nothing: a generic
// repository, a releasebundles repository of another project and, for a
// project, one of none. A federated releasebundles repository of the key
// and project is used as it is.
func TestAccReleaseBundleRepositoriesEnsure(t *testing.T) {
	for name, open := range evidenceStores {
		t.Run(name, func(t *testing.T) {
			t.Run("Creates", func(t *testing.T) {
				st := open(t)
				rb := storingModule(t, st, "p", "my-proj").API().ReleaseBundleRepositories
				ctx := t.Context()
				for _, c := range []struct{ project, stored, key string }{
					{"", "", "release-bundles-v2"},
					{"default", "", "release-bundles-v2"},
					{"p", "p", "p-release-bundles-v2"},
					{"my-proj", "my-proj", "my-proj-release-bundles-v2"},
				} {
					if c.project != "default" {
						if _, err := rb.Find(ctx, c.project); !errors.Is(err, kernel.ErrNotFound) {
							t.Fatalf("Find(%q) before any Ensure: %v", c.project, err)
						}
					}
					first, err := rb.Ensure(ctx, c.project)
					if err != nil {
						t.Fatalf("Ensure(%q): %v", c.project, err)
					}
					wantStoring(t, first, c.key, c.stored)
					again, err := rb.Ensure(ctx, c.project)
					if err != nil {
						t.Fatalf("a second Ensure(%q): %v", c.project, err)
					}
					wantStoring(t, again, c.key, c.stored)
					found, err := rb.Find(ctx, c.project)
					if err != nil {
						t.Fatalf("Find(%q): %v", c.project, err)
					}
					wantStoring(t, found, c.key, c.stored)
				}
				want := []string{"my-proj-release-bundles-v2", "p-release-bundles-v2", "release-bundles-v2"}
				if got := repositoryKeys(t, st); !slices.Equal(got, want) {
					t.Fatalf("the repositories are %q, want %q", got, want)
				}
				// The project's repository is bound to the project as a
				// repository a client created is.
				bound, err := st.Projects().Assignment(ctx, "p-release-bundles-v2")
				if err != nil || bound.ProjectKey != "p" || !slices.Equal(bound.Environments, []string{"DEV"}) {
					t.Fatalf("the binding of project p's repository is %+v, %v", bound, err)
				}
			})

			t.Run("UnknownProject", func(t *testing.T) {
				st := open(t)
				rb := storingModule(t, st).API().ReleaseBundleRepositories
				if _, err := rb.Ensure(t.Context(), "ghost"); !errors.Is(err, kernel.ErrNotFound) {
					t.Fatalf("Ensure of an unknown project: %v", err)
				}
				if _, err := rb.Find(t.Context(), "ghost"); !errors.Is(err, kernel.ErrNotFound) {
					t.Fatalf("Find of an unknown project: %v", err)
				}
				if got := repositoryKeys(t, st); len(got) != 0 {
					t.Fatalf("an unknown project left %q", got)
				}
			})

			// held is a repository a client or Terraform created under a
			// storing repository's key; Ensure and Find answer it alike.
			held := func(t *testing.T, c repo.Config) (artifactsapi.ReleaseBundleRepositories, evidenceStore) {
				t.Helper()
				st := open(t)
				m := storingModule(t, st, "p", "q")
				if err := st.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
					t.Fatal(err)
				}
				rb := m.API().ReleaseBundleRepositories
				return rb, st
			}
			conflicts := func(t *testing.T, project string, c repo.Config) {
				t.Helper()
				rb, st := held(t, c)
				if _, err := rb.Ensure(t.Context(), project); !errors.Is(err, kernel.ErrConflict) {
					t.Fatalf("Ensure(%q) over %+v: %v", project, c, err)
				}
				if _, err := rb.Find(t.Context(), project); !errors.Is(err, kernel.ErrConflict) {
					t.Fatalf("Find(%q) over %+v: %v", project, c, err)
				}
				got, err := st.Repos().Get(t.Context(), c.Key)
				if err != nil || got.PackageType != c.PackageType || got.ProjectKey != c.ProjectKey || got.Class != c.Class {
					t.Fatalf("the holder became %+v, %v", got, err)
				}
				if keys := repositoryKeys(t, st); !slices.Equal(keys, []string{c.Key}) {
					t.Fatalf("the conflict left %q", keys)
				}
			}
			t.Run("KeyHeldByGeneric", func(t *testing.T) {
				conflicts(t, "", repo.Config{Key: "release-bundles-v2", Class: repo.Local, PackageType: repo.Generic})
				conflicts(t, "p", repo.Config{
					Key: "p-release-bundles-v2", Class: repo.Local, PackageType: repo.Generic, ProjectKey: "p",
				})
				// The right package type in a class that stores nothing of
				// its own is no storing repository either.
				conflicts(t, "", repo.Config{Key: "release-bundles-v2", Class: repo.Virtual, PackageType: repo.ReleaseBundles})
			})
			t.Run("OtherProject", func(t *testing.T) {
				conflicts(t, "p", repo.Config{
					Key: "p-release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: "q",
				})
				conflicts(t, "", repo.Config{
					Key: "release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: "q",
				})
			})
			t.Run("NoProject", func(t *testing.T) {
				conflicts(t, "p", repo.Config{
					Key: "p-release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles,
				})
			})
			t.Run("FederatedIsUsed", func(t *testing.T) {
				for _, project := range []string{"", "p"} {
					c := repo.Config{
						Key: repo.StoringRepositoryKey(project), Class: repo.Federated,
						PackageType: repo.ReleaseBundles, ProjectKey: project, Description: "made by Terraform",
					}
					rb, st := held(t, c)
					for name, read := range map[string]func(context.Context, string) (repo.Config, error){
						"Ensure": rb.Ensure, "Find": rb.Find,
					} {
						got, err := read(t.Context(), project)
						if err != nil || got.Key != c.Key || got.Class != repo.Federated ||
							got.ProjectKey != project || got.Description != "made by Terraform" {
							t.Fatalf("%s(%q) = %+v, %v", name, project, got, err)
						}
					}
					if keys := repositoryKeys(t, st); !slices.Equal(keys, []string{c.Key}) {
						t.Fatalf("using the federated repository left %q", keys)
					}
				}
			})

			// Ensure cannot keep its promise of a read in a new transaction
			// inside one, so there it refuses and creates nothing.
			t.Run("InsideATransaction", func(t *testing.T) {
				st := open(t)
				rb := storingModule(t, st).API().ReleaseBundleRepositories
				err := st.Tx(t.Context(), func(ctx context.Context) error {
					_, err := rb.Ensure(ctx, "")
					return err
				})
				if !errors.Is(err, kernel.ErrStore) {
					t.Fatalf("Ensure inside a transaction: %v", err)
				}
				if got := repositoryKeys(t, st); len(got) != 0 {
					t.Fatalf("the refused Ensure left %q", got)
				}
			})
		})
	}
}

// TestAccReleaseBundleRepositoriesEnsureConcurrently: first calls that race
// for one storing repository all return it, and one repository of each key
// is left, on every store. A caller that loses the create reads the
// winner's repository in a new transaction: on PostgreSQL the transaction
// its insert failed in can read nothing more.
func TestAccReleaseBundleRepositoriesEnsureConcurrently(t *testing.T) {
	for name, open := range evidenceStores {
		t.Run(name, func(t *testing.T) {
			st := open(t)
			rb := storingModule(t, st, "p").API().ReleaseBundleRepositories
			const callers = 8
			type result struct {
				project string
				c       repo.Config
				err     error
			}
			results := make([]result, 2*callers)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range results {
				results[i].project = []string{"", "p"}[i%2]
				wg.Go(func() {
					<-start
					results[i].c, results[i].err = rb.Ensure(t.Context(), results[i].project)
				})
			}
			close(start)
			wg.Wait()
			for _, r := range results {
				if r.err != nil {
					t.Fatalf("a concurrent Ensure(%q): %v", r.project, r.err)
				}
				wantStoring(t, r.c, repo.StoringRepositoryKey(r.project), r.project)
			}
			if got := repositoryKeys(t, st); !slices.Equal(got, []string{"p-release-bundles-v2", "release-bundles-v2"}) {
				t.Fatalf("the concurrent calls left %q", got)
			}
			bound, err := st.Projects().Assignment(t.Context(), "p-release-bundles-v2")
			if err != nil || bound.ProjectKey != "p" {
				t.Fatalf("the binding of project p's repository is %+v, %v", bound, err)
			}
		})
	}
}

// losingRepositories is a Repositories whose first read of a key finds
// nothing and whose create then meets the key, as a caller that lost the
// race to create it does.
type losingRepositories struct {
	artifactsapi.Repositories
	missed  bool
	created []repo.Config
	// gone makes every later read miss too.
	gone bool
}

func (l *losingRepositories) Get(ctx context.Context, key string) (repo.Config, error) {
	if !l.missed || l.gone {
		l.missed = true
		return repo.Config{}, kernel.ErrNotFound
	}
	return l.Repositories.Get(ctx, key) //nolint:wrapcheck // the double passes the binding's answer on
}

func (l *losingRepositories) Create(_ context.Context, c repo.Config) error {
	l.created = append(l.created, c)
	return kernel.ErrConflict
}

// A caller whose create meets the key reads the winner's repository after
// its own transaction is over and returns it; the create it attempted was
// the system's. When that read finds no repository either, the answer is
// the conflict, not that the repository is absent. Without a project
// reader no project is known.
func TestUnitEnsureAfterLosingTheCreate(t *testing.T) {
	st := evidenceStores["inmem"](t)
	m := storingModule(t, st, "p")
	ctx := t.Context()
	winner, err := m.API().ReleaseBundleRepositories.Ensure(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	lost := &losingRepositories{Repositories: m.API().Repositories}
	projects := accesstest.Over(t, st).API().Projects
	rb := repos.NewReleaseBundleRepositories(st, lost, projects)
	got, err := rb.Ensure(ctx, "p")
	if err != nil || got.Key != winner.Key || got.ProjectKey != "p" {
		t.Fatalf("Ensure after losing the create = %+v, %v", got, err)
	}
	if len(lost.created) != 1 {
		t.Fatalf("created %+v", lost.created)
	}
	wantStoring(t, lost.created[0], "p-release-bundles-v2", "p")

	rb = repos.NewReleaseBundleRepositories(st, &losingRepositories{Repositories: m.API().Repositories, gone: true}, projects)
	if _, err := rb.Ensure(ctx, "p"); !errors.Is(err, kernel.ErrConflict) || errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Ensure after a create that met an unreadable holder: %v", err)
	}

	var none accessapi.Projects
	rb = repos.NewReleaseBundleRepositories(st, m.API().Repositories, none)
	if _, err := rb.Ensure(ctx, "p"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Ensure of a project without a project reader: %v", err)
	}
	if _, err := rb.Find(ctx, ""); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Find of the absent global repository: %v", err)
	}
}
