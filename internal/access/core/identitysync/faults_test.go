package identitysync_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/identitysync"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var errFault = errors.New("injected fault")

// faults fails the store call numbered at (from 1), counting every call the
// faulty store's wrapped methods take.
type faults struct{ at, calls int }

func (f *faults) hit() error {
	f.calls++
	if f.calls == f.at {
		return errFault
	}
	return nil
}

// faulty is a store whose reads and writes the applier makes can each be
// made to fail, so every failure path is shown to surface.
type faulty struct {
	port.Store
	f *faults
}

func (s faulty) Users() port.UserStore             { return fUsers{s.Store.Users(), s.f} }
func (s faulty) Groups() port.GroupStore           { return fGroups{s.Store.Groups(), s.f} }
func (s faulty) Permissions() port.PermissionStore { return fPerms{s.Store.Permissions(), s.f} }
func (s faulty) Tokens() port.TokenStore           { return fTokens{s.Store.Tokens(), s.f} }
func (s faulty) Projects() port.ProjectStore       { return fProjects{s.Store.Projects(), s.f} }
func (s faulty) Origins() port.OriginStore         { return fOrigins{s.Store.Origins(), s.f} }

type fUsers struct {
	port.UserStore
	f *faults
}

func (s fUsers) Get(ctx context.Context, n string) (model.User, error) {
	if err := s.f.hit(); err != nil {
		return model.User{}, err
	}
	return s.UserStore.Get(ctx, n) //nolint:wrapcheck // test double
}

func (s fUsers) Create(ctx context.Context, u model.User) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.UserStore.Create(ctx, u) //nolint:wrapcheck // test double
}

func (s fUsers) Update(ctx context.Context, u model.User) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.UserStore.Update(ctx, u) //nolint:wrapcheck // test double
}

func (s fUsers) Delete(ctx context.Context, n string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.UserStore.Delete(ctx, n) //nolint:wrapcheck // test double
}

func (s fUsers) List(ctx context.Context, p kernel.Page) ([]model.User, string, error) {
	if err := s.f.hit(); err != nil {
		return nil, "", err
	}
	return s.UserStore.List(ctx, p) //nolint:wrapcheck // test double
}

type fGroups struct {
	port.GroupStore
	f *faults
}

func (s fGroups) Get(ctx context.Context, n string) (model.Group, error) {
	if err := s.f.hit(); err != nil {
		return model.Group{}, err
	}
	return s.GroupStore.Get(ctx, n) //nolint:wrapcheck // test double
}

func (s fGroups) Create(ctx context.Context, g model.Group) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.GroupStore.Create(ctx, g) //nolint:wrapcheck // test double
}

func (s fGroups) Update(ctx context.Context, g model.Group) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.GroupStore.Update(ctx, g) //nolint:wrapcheck // test double
}

func (s fGroups) Delete(ctx context.Context, n string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.GroupStore.Delete(ctx, n) //nolint:wrapcheck // test double
}

func (s fGroups) List(ctx context.Context, p kernel.Page) ([]model.Group, string, error) {
	if err := s.f.hit(); err != nil {
		return nil, "", err
	}
	return s.GroupStore.List(ctx, p) //nolint:wrapcheck // test double
}

type fPerms struct {
	port.PermissionStore
	f *faults
}

func (s fPerms) Get(ctx context.Context, n string) (model.Permission, error) {
	if err := s.f.hit(); err != nil {
		return model.Permission{}, err
	}
	return s.PermissionStore.Get(ctx, n) //nolint:wrapcheck // test double
}

func (s fPerms) Create(ctx context.Context, p model.Permission) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.PermissionStore.Create(ctx, p) //nolint:wrapcheck // test double
}

func (s fPerms) Update(ctx context.Context, p model.Permission) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.PermissionStore.Update(ctx, p) //nolint:wrapcheck // test double
}

func (s fPerms) Delete(ctx context.Context, n string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.PermissionStore.Delete(ctx, n) //nolint:wrapcheck // test double
}

func (s fPerms) List(ctx context.Context, p kernel.Page) ([]model.Permission, string, error) {
	if err := s.f.hit(); err != nil {
		return nil, "", err
	}
	return s.PermissionStore.List(ctx, p) //nolint:wrapcheck // test double
}

type fTokens struct {
	port.TokenStore
	f *faults
}

func (s fTokens) Get(ctx context.Context, id string) (model.Token, error) {
	if err := s.f.hit(); err != nil {
		return model.Token{}, err
	}
	return s.TokenStore.Get(ctx, id) //nolint:wrapcheck // test double
}

func (s fTokens) Create(ctx context.Context, t model.Token) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.TokenStore.Create(ctx, t) //nolint:wrapcheck // test double
}

func (s fTokens) Delete(ctx context.Context, id string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.TokenStore.Delete(ctx, id) //nolint:wrapcheck // test double
}

func (s fTokens) List(ctx context.Context, f port.TokenFilter, p kernel.Page) ([]model.Token, string, error) {
	if err := s.f.hit(); err != nil {
		return nil, "", err
	}
	return s.TokenStore.List(ctx, f, p) //nolint:wrapcheck // test double
}

type fProjects struct {
	port.ProjectStore
	f *faults
}

func (s fProjects) Get(ctx context.Context, k string) (model.Project, error) {
	if err := s.f.hit(); err != nil {
		return model.Project{}, err
	}
	return s.ProjectStore.Get(ctx, k) //nolint:wrapcheck // test double
}

func (s fProjects) List(ctx context.Context) ([]model.Project, error) {
	if err := s.f.hit(); err != nil {
		return nil, err
	}
	return s.ProjectStore.List(ctx) //nolint:wrapcheck // test double
}

func (s fProjects) Create(ctx context.Context, p model.Project) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.Create(ctx, p) //nolint:wrapcheck // test double
}

func (s fProjects) Update(ctx context.Context, p model.Project) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.Update(ctx, p) //nolint:wrapcheck // test double
}

func (s fProjects) Delete(ctx context.Context, k string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.Delete(ctx, k) //nolint:wrapcheck // test double
}

func (s fProjects) Environments(ctx context.Context, k string) ([]model.Environment, error) {
	if err := s.f.hit(); err != nil {
		return nil, err
	}
	return s.ProjectStore.Environments(ctx, k) //nolint:wrapcheck // test double
}

func (s fProjects) CreateEnvironment(ctx context.Context, e model.Environment) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.CreateEnvironment(ctx, e) //nolint:wrapcheck // test double
}

func (s fProjects) DeleteEnvironment(ctx context.Context, k, n string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.DeleteEnvironment(ctx, k, n) //nolint:wrapcheck // test double
}

func (s fProjects) Roles(ctx context.Context, k string) ([]model.Role, error) {
	if err := s.f.hit(); err != nil {
		return nil, err
	}
	return s.ProjectStore.Roles(ctx, k) //nolint:wrapcheck // test double
}

func (s fProjects) PutRole(ctx context.Context, r model.Role) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.PutRole(ctx, r) //nolint:wrapcheck // test double
}

func (s fProjects) DeleteRole(ctx context.Context, k, n string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.DeleteRole(ctx, k, n) //nolint:wrapcheck // test double
}

func (s fProjects) Members(ctx context.Context, k string, typ model.PrincipalType) ([]model.ProjectMember, error) {
	if err := s.f.hit(); err != nil {
		return nil, err
	}
	return s.ProjectStore.Members(ctx, k, typ) //nolint:wrapcheck // test double
}

func (s fProjects) PutMember(ctx context.Context, m model.ProjectMember) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.PutMember(ctx, m) //nolint:wrapcheck // test double
}

func (s fProjects) DeleteMember(ctx context.Context, k string, typ model.PrincipalType, n string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.ProjectStore.DeleteMember(ctx, k, typ, n) //nolint:wrapcheck // test double
}

type fOrigins struct {
	port.OriginStore
	f *faults
}

func (s fOrigins) Put(ctx context.Context, r port.IdentityRef, o string) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.OriginStore.Put(ctx, r, o) //nolint:wrapcheck // test double
}

func (s fOrigins) Get(ctx context.Context, r port.IdentityRef) (string, error) {
	if err := s.f.hit(); err != nil {
		return "", err
	}
	return s.OriginStore.Get(ctx, r) //nolint:wrapcheck // test double
}

func (s fOrigins) Delete(ctx context.Context, r port.IdentityRef) error {
	if err := s.f.hit(); err != nil {
		return err
	}
	return s.OriginStore.Delete(ctx, r) //nolint:wrapcheck // test double
}

func (s fOrigins) Keys(ctx context.Context, e api.IdentityEntity, o string) ([]string, error) {
	if err := s.f.hit(); err != nil {
		return nil, err
	}
	return s.OriginStore.Keys(ctx, e, o) //nolint:wrapcheck // test double
}

// syncScenario copies a populated source to target, changes the source's
// project and copies again, publishes the source's changes the way the
// middleware would, then reconciles everything away; it returns the first
// error.
func syncScenario(ctx context.Context, source, target identitysync.Applier, pub func() error) error {
	apply := func() error {
		for range len(api.IdentityEntities()) {
			for _, e := range api.IdentityEntities() {
				page, _, err := source.Snapshot(ctx, e, "", 0)
				if err != nil {
					return err //nolint:wrapcheck // test
				}
				for _, c := range page {
					err := target.Apply(ctx, api.IdentityApply{Origin: peer, Change: c})
					if err != nil && !errors.Is(err, api.ErrIdentityPending) {
						return err //nolint:wrapcheck // test
					}
				}
			}
		}
		return nil
	}
	if err := apply(); err != nil {
		return err
	}
	if err := pub(); err != nil {
		return err
	}
	if err := apply(); err != nil {
		return err
	}
	for _, e := range []api.IdentityEntity{
		api.IdentityTokens, api.IdentityProjects, api.IdentityPermissions,
		api.IdentityUsers, api.IdentityGroups, api.IdentityEnvironments,
	} {
		if _, err := target.Reconcile(ctx, api.IdentityReconcile{Origin: peer, Entity: e}); err != nil {
			return err //nolint:wrapcheck // test
		}
	}
	return nil
}

// runFaulty runs the scenario over fresh stores with the store call
// numbered at failing (none for -1), returning the calls made and the error.
func runFaulty(t *testing.T, at int) (int, error) {
	t.Helper()
	ctx := context.Background()
	f := &faults{at: -1}
	src, _ := newStore(t)
	populate(t, src)
	dst, _ := newStore(t)
	source := identitysync.Applier{Store: faulty{src, f}}
	target := identitysync.Applier{Store: faulty{dst, f}}
	change := func() error {
		projects := src.Projects()
		must(t, projects.DeleteMember(ctx, "web", model.PrincipalGroup, "devs"))
		must(t, projects.DeleteRole(ctx, "web", "tester"))
		must(t, projects.DeleteEnvironment(ctx, "web", "QA"))
		must(t, projects.CreateEnvironment(ctx, model.Environment{ProjectKey: "web", Name: "UAT"}))
		u, err := src.Users().Get(ctx, "alice")
		must(t, err)
		u.Email = "new@example.com"
		// Disabled, so the second copy deletes the target's tokens for
		// alice and the token store's failures there are numbered too.
		u.Status = model.UserDisabled
		must(t, src.Users().Update(ctx, u))
		must(t, src.Groups().Update(ctx, model.Group{Name: "devs", Description: "x", Members: []string{"alice"}}))
		refs := []port.IdentityRef{
			{Entity: api.IdentityUsers, Key: "alice"},
			{Entity: api.IdentityGroups, Key: "devs"},
			{Entity: api.IdentityProjects, Key: "web"},
			{Entity: api.IdentityPermissions, Key: "gone"},
		}
		return identitysync.Publish(ctx, faulty{src, f}, &recorder{}, refs) //nolint:wrapcheck // test
	}
	// Counting starts after populate, so the numbering is the scenario's.
	f.at, f.calls = at, 0
	err := syncScenario(ctx, source, target, change)
	return f.calls, err
}

func TestUnitApplierSurfacesEveryStoreFailure(t *testing.T) {
	calls, err := runFaulty(t, -1)
	if err != nil {
		t.Fatalf("scenario without a fault: %v", err)
	}
	if calls < 50 {
		t.Fatalf("only %d store calls: the scenario is too small", calls)
	}
	for at := 1; at <= calls; at++ {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			if _, err := runFaulty(t, at); !errors.Is(err, errFault) {
				t.Fatalf("fault at call %d surfaced as %v", at, err)
			}
		})
	}
}
