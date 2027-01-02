package sqlite_test

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// openSnapshotStore opens a store with ann, a member of devs, which holds the
// role dev in project alpha, the owner of alpha-libs; new users join starters.
func openSnapshotStore(t *testing.T) *appsql.Store {
	t.Helper()
	ctx := t.Context()
	s, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "aw.db"), sqlite.Options{BusyTimeout: queueTimeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, err := range []error{
		s.Groups().Create(ctx, accesstest.Group{Name: "devs"}),
		s.Groups().Create(ctx, accesstest.Group{Name: "starters", AutoJoin: true}),
		s.Users().Create(ctx, accesstest.User{Name: "ann", Groups: []string{"devs"}, Status: accesstest.UserEnabled}),
		s.Projects().Create(ctx, accesstest.Project{Key: "alpha", DisplayName: "Alpha"}),
		s.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "alpha-libs", Class: repo.Local, ProjectKey: "alpha"})),
		s.Projects().PutRole(ctx, devRole("READ_REPOSITORY")),
		s.Projects().PutMember(ctx, accesstest.ProjectMember{
			ProjectKey: "alpha", Type: accesstest.PrincipalGroup, Name: "devs", Roles: []string{"dev"},
		}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func devRole(action string) accesstest.Role {
	return accesstest.Role{
		ProjectKey: "alpha", Name: "dev", Type: accesstest.RoleCustom,
		Environments: []string{"DEV"}, Actions: []string{action},
	}
}

// holds reports whether d holds want on a file of alpha-libs, which only the
// role dev can grant.
func holds(d accessapi.Decider, want accessapi.Actions) bool {
	return d.Allows(accessapi.ResourceArtifact, accessapi.Repo{Key: "alpha-libs", Class: "local"}, "a.txt", want)
}

// Every authorized request evaluates permissions, which only reads, so an
// evaluation must not wait for SQLite's writer. As in
// TestAccAPIRestrictionLookupBesideTheWriter the proof is order, not a clock:
// every evaluation returns while the held writer is still inside its
// transaction and no queued writer has committed. One that waited for the
// writer could not return before the release, and the test would hang to its
// timeout. The transient caller takes the evaluation through the
// authenticator's auto-join groups.
func TestAccPermissionSnapshotBesideTheWriter(t *testing.T) {
	ctx := t.Context()
	s := openSnapshotStore(t)
	az := accesstest.Over(t, s, accesstest.WithProjectRepositories(repos.NewProjectRepositoryReader(s))).API().Authorizer
	w := holdWriter(t, s)
	defer w.release()

	stored := kernel.Principal{Name: "ann", Password: true}
	transient := kernel.Principal{Name: "gone", Password: true, Identity: kernel.IdentityTransient}
	var readers sync.WaitGroup
	for range 16 {
		readers.Go(func() {
			for _, c := range []struct {
				name, group string
				reads       bool
				evaluate    func() (accessapi.Decider, error)
			}{
				{"Authorize", "devs", true, func() (accessapi.Decider, error) {
					_, d, err := az.Authorize(ctx, stored, false)
					return d, err //nolint:wrapcheck // the test reports it
				}},
				{"Authorize transient", "starters", false, func() (accessapi.Decider, error) {
					_, d, err := az.Authorize(ctx, transient, false)
					return d, err //nolint:wrapcheck // the test reports it
				}},
				{"For", "devs", true, func() (accessapi.Decider, error) { return az.For(ctx, stored) }},
				{"Decide", "devs", true, func() (accessapi.Decider, error) {
					return az.Decide(ctx, accessapi.Subject{Name: "ann", Groups: []string{"devs"}}, false)
				}},
			} {
				d, err := c.evaluate()
				if err != nil {
					t.Errorf("%s beside the writer: %v", c.name, err)
				} else if got := d.Groups(); !slices.Equal(got, []string{c.group}) || holds(d, accessapi.ActionRead) != c.reads {
					t.Errorf("%s beside the writer: groups %v, reads %t; want %s, %t",
						c.name, got, holds(d, accessapi.ActionRead), c.group, c.reads)
				}
			}
		})
	}
	readers.Wait()
	if n := w.committed.Load(); n != 0 {
		t.Errorf("%d queued writers committed before the evaluations returned; want none, with the writer held throughout", n)
	}
	if n := s.DB().Stats().WaitCount; n != 0 {
		t.Errorf("evaluations waited %d times for a pool connection; want none", n)
	}
}

// changedAfterGuard is a store that commits change once, as soon as an
// evaluation has read the project guard, its first read.
type changedAfterGuard struct {
	*appsql.Store
	change func()
}

func (s changedAfterGuard) Projects() accesstest.ProjectStore {
	return changedProjects{s.Store.Projects(), s.change}
}

type changedProjects struct {
	accesstest.ProjectStore
	change func()
}

func (p changedProjects) Guard(ctx context.Context) error {
	if err := p.ProjectStore.Guard(ctx); err != nil {
		return err //nolint:wrapcheck // test double
	}
	p.change()
	return nil
}

// A change that commits between two reads of one evaluation reaches neither:
// the evaluation takes the group and the role as they were at its first read,
// although it reads both after the commit, and the next one sees both as the
// commit left them, so a right taken away is gone from the next request.
func TestAccPermissionSnapshotKeepsOneState(t *testing.T) {
	ctx := t.Context()
	s := openSnapshotStore(t)
	commits := 0
	var once sync.Once
	st := changedAfterGuard{s, func() {
		once.Do(func() {
			// The test's context, not the evaluation's, so this is a
			// transaction of its own.
			if err := s.Tx(ctx, func(ctx context.Context) error {
				if err := s.Projects().PutRole(ctx, devRole("ANNOTATE_REPOSITORY")); err != nil {
					return err //nolint:wrapcheck // the test reports it
				}
				//nolint:wrapcheck // the test reports it
				return s.Users().Update(ctx, accesstest.User{Name: "ann", Status: accesstest.UserEnabled})
			}); err != nil {
				t.Fatal(err)
			}
			commits++
		})
	}}
	az := accesstest.Over(t, st, accesstest.WithProjectRepositories(repos.NewProjectRepositoryReader(s))).API().Authorizer
	ann := kernel.Principal{Name: "ann", Password: true}
	want := func(when string, d accessapi.Decider, err error, groups []string, read, annotate bool) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if got := d.Groups(); !slices.Equal(got, groups) ||
			holds(d, accessapi.ActionRead) != read || holds(d, accessapi.ActionAnnotate) != annotate {
			t.Errorf("%s: groups %v, read %t, annotate %t; want %v, %t, %t", when, got,
				holds(d, accessapi.ActionRead), holds(d, accessapi.ActionAnnotate), groups, read, annotate)
		}
	}
	_, d, err := az.Authorize(ctx, ann, false)
	want("the evaluation the change commits in", d, err, []string{"devs"}, true, false)
	if commits != 1 {
		t.Fatalf("the change committed %d times during the evaluation; want once", commits)
	}
	_, d, err = az.Authorize(ctx, ann, false)
	want("the next evaluation", d, err, nil, false, false)
	// ann left devs, so the role's own change shows in an evaluation of devs.
	d, err = az.Decide(ctx, accessapi.Subject{Name: "ann", Groups: []string{"devs"}}, false)
	want("the next evaluation of devs", d, err, []string{"devs"}, false, true)
}
