package sqlite_test

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/authz"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// openSnapshotStore opens a store with ann, a member of devs, which holds the
// role dev in project alpha; new users join starters.
func openSnapshotStore(t *testing.T) *appsql.Store {
	t.Helper()
	ctx := t.Context()
	s, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "aw.db"), sqlite.Options{BusyTimeout: queueTimeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, err := range []error{
		s.Groups().Create(ctx, model.Group{Name: "devs"}),
		s.Groups().Create(ctx, model.Group{Name: "starters", AutoJoin: true}),
		s.Users().Create(ctx, model.User{Name: "ann", Groups: []string{"devs"}, Status: model.UserEnabled}),
		s.Projects().Create(ctx, model.Project{Key: "alpha", DisplayName: "Alpha"}),
		s.Projects().PutRole(ctx, devRole("READ_REPOSITORY")),
		s.Projects().PutMember(ctx, model.ProjectMember{
			ProjectKey: "alpha", Type: model.PrincipalGroup, Name: "devs", Roles: []string{"dev"},
		}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func devRole(action string) model.Role {
	return model.Role{
		ProjectKey: "alpha", Name: "dev", Type: model.RoleCustom,
		Environments: []string{"DEV"}, Actions: []string{action},
	}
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
	a, err := authn.NewAuthenticator(s.Users(), s.Settings(), authn.Options{Groups: s.Groups()})
	if err != nil {
		t.Fatal(err)
	}
	m, err := access.New(access.Deps{
		Store: s, ProjectRepositories: repos.NewProjectRepositoryReader(s), Authenticator: a,
	})
	if err != nil {
		t.Fatal(err)
	}
	az := m.API().Authorizer
	w := holdWriter(t, s)
	defer w.release()

	stored := kernel.Principal{Name: "ann", Password: true}
	transient := kernel.Principal{Name: "gone", Password: true, Identity: kernel.IdentityTransient}
	var readers sync.WaitGroup
	for range 16 {
		readers.Go(func() {
			for _, c := range []struct {
				name, group string
				evaluate    func() (accessapi.Decider, error)
			}{
				{"Authorize", "devs", func() (accessapi.Decider, error) {
					_, d, err := az.Authorize(ctx, stored, false)
					return d, err //nolint:wrapcheck // the test reports it
				}},
				{"Authorize transient", "starters", func() (accessapi.Decider, error) {
					_, d, err := az.Authorize(ctx, transient, false)
					return d, err //nolint:wrapcheck // the test reports it
				}},
				{"For", "devs", func() (accessapi.Decider, error) { return az.For(ctx, stored) }},
				{"Decide", "devs", func() (accessapi.Decider, error) {
					return az.Decide(ctx, accessapi.Subject{Name: "ann", Groups: []string{"devs"}}, false)
				}},
			} {
				d, err := c.evaluate()
				if err != nil {
					t.Errorf("%s beside the writer: %v", c.name, err)
				} else if got := d.Groups(); !slices.Equal(got, []string{c.group}) {
					t.Errorf("%s beside the writer: groups %v, want %s", c.name, got, c.group)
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

// A change that commits between two reads of one evaluation reaches neither:
// the evaluation sees the role and the group as they were, and the next one
// sees both as the commit left them, so a right taken away is gone from the
// next request.
func TestAccPermissionSnapshotKeepsOneState(t *testing.T) {
	ctx := t.Context()
	s := openSnapshotStore(t)
	type state struct{ groups, actions []string }
	read := func(ctx context.Context) state {
		t.Helper()
		u, err := s.Users().Get(ctx, "ann")
		if err != nil {
			t.Fatal(err)
		}
		roles, err := project.Service{Store: s}.AssignedRoles(ctx, "alpha", "ann", []string{"devs"})
		if err != nil || len(roles) != 1 {
			t.Fatalf("assigned roles = %v, %v; want one", roles, err)
		}
		return state{u.Groups, roles[0].Actions}
	}
	want := func(when string, got state, groups, actions []string) {
		t.Helper()
		if !slices.Equal(got.groups, groups) || !slices.Equal(got.actions, actions) {
			t.Errorf("%s: groups %v, role actions %v; want %v, %v", when, got.groups, got.actions, groups, actions)
		}
	}
	before, after := []string{"READ_REPOSITORY"}, []string{"ANNOTATE_REPOSITORY"}
	identities := authz.Identities{Store: s}
	if err := identities.Snapshot(ctx, func(snapshot context.Context) error {
		want("before the change", read(snapshot), []string{"devs"}, before)
		if err := s.Tx(ctx, func(ctx context.Context) error {
			if err := s.Projects().PutRole(ctx, devRole(after[0])); err != nil {
				return err //nolint:wrapcheck // the test reports it
			}
			//nolint:wrapcheck // the test reports it
			return s.Users().Update(ctx, model.User{Name: "ann", Status: model.UserEnabled})
		}); err != nil {
			t.Fatal(err)
		}
		want("after the change, in the same evaluation", read(snapshot), []string{"devs"}, before)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := identities.Snapshot(ctx, func(ctx context.Context) error {
		want("in the next evaluation", read(ctx), nil, after)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
