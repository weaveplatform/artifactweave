package project_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var errBinding = errors.New("binding store failed")

// bindingFaults names the project store calls that fail with errBinding.
type bindingFaults struct {
	guard, read, put, remove, authority bool
}

// faultyBindings is a binding store whose project store fails as f says.
type faultyBindings struct {
	project.BindingStore
	f bindingFaults
}

func (s faultyBindings) Projects() port.ProjectStore {
	return faultyBindingProjects{ProjectStore: s.BindingStore.Projects(), f: s.f}
}

// joinedBindings keeps the error that would fail an enclosing SQL
// transaction, which the in-memory store does not fail.
type joinedBindings struct {
	project.BindingStore
	failed error
}

func (s *joinedBindings) ReadTx(ctx context.Context, fn func(context.Context) error) error {
	s.failed = s.BindingStore.ReadTx(ctx, fn)
	return s.failed
}

type faultyBindingProjects struct {
	port.ProjectStore
	f bindingFaults
}

func (p faultyBindingProjects) Guard(ctx context.Context) error {
	if p.f.guard {
		return errBinding
	}
	return p.ProjectStore.Guard(ctx) //nolint:wrapcheck // a pass-through test double
}

func (p faultyBindingProjects) Assignment(ctx context.Context, key string) (model.RepositoryAssignment, error) {
	if p.f.read {
		return model.RepositoryAssignment{}, errBinding
	}
	return p.ProjectStore.Assignment(ctx, key) //nolint:wrapcheck // a pass-through test double
}

func (p faultyBindingProjects) PutAssignment(ctx context.Context, a model.RepositoryAssignment) error {
	if p.f.put {
		return errBinding
	}
	return p.ProjectStore.PutAssignment(ctx, a) //nolint:wrapcheck // a pass-through test double
}

func (p faultyBindingProjects) DeleteAssignment(ctx context.Context, key string) error {
	if p.f.remove {
		return errBinding
	}
	return p.ProjectStore.DeleteAssignment(ctx, key) //nolint:wrapcheck // a pass-through test double
}

func (p faultyBindingProjects) SharingAuthority(ctx context.Context, key string) (model.SharingAuthority, error) {
	if p.f.authority {
		return model.SharingAuthority{}, errBinding
	}
	return p.ProjectStore.SharingAuthority(ctx, key) //nolint:wrapcheck // a pass-through test double
}

func bindingWorld(t *testing.T) *inmem.Store {
	t.Helper()
	st := inmem.New()
	for _, p := range []model.Project{{Key: "alpha", DisplayName: "Alpha"}, {Key: "beta", DisplayName: "Beta"}} {
		if err := st.Projects().Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// TestUnitBindRepository: a binding keeps what the repository shared unless
// the key is fresh, the environments are the caller's copy, and each failing
// step names itself while the guard's failure is the store's own.
func TestUnitBindRepository(t *testing.T) {
	ctx := t.Context()
	st := bindingWorld(t)
	shared := model.RepositoryAssignment{RepoKey: "lib", ProjectKey: "alpha", SharedWith: []string{"beta"}, ShareMode: "READ_ONLY"}
	if err := st.Projects().PutAssignment(ctx, shared); err != nil {
		t.Fatal(err)
	}
	envs := []string{"DEV"}
	if err := project.BindRepository(ctx, st, "lib", "beta", envs, false); err != nil {
		t.Fatal(err)
	}
	envs[0] = "changed"
	a, err := st.Projects().Assignment(ctx, "lib")
	if err != nil || a.ProjectKey != "beta" || !slices.Equal(a.Environments, []string{"DEV"}) ||
		!slices.Equal(a.SharedWith, []string{"beta"}) || a.Updated.IsZero() {
		t.Fatalf("a rebound repository = %+v, %v; want its shares kept", a, err)
	}
	// A fresh key reads nothing, so what an earlier repository of the same
	// key shared does not pass to the new one.
	if err := project.BindRepository(ctx, st, "lib", "alpha", nil, true); err != nil {
		t.Fatal(err)
	}
	if a, err = st.Projects().Assignment(ctx, "lib"); err != nil || a.ProjectKey != "alpha" || len(a.SharedWith) != 0 {
		t.Fatalf("a fresh binding = %+v, %v; want no shares", a, err)
	}
	if err := project.BindRepository(ctx, st, "new", "alpha", nil, false); err != nil {
		t.Fatalf("binding a repository with no binding = %v", err)
	}

	for _, c := range []struct {
		name  string
		f     bindingFaults
		fresh bool
		want  string
	}{
		{"guard", bindingFaults{guard: true}, false, errBinding.Error()},
		{"read", bindingFaults{read: true}, false, "read repository binding: " + errBinding.Error()},
		{"publish", bindingFaults{put: true}, false, "publish repository binding: " + errBinding.Error()},
		{"publish of a fresh key", bindingFaults{read: true, put: true}, true, "publish repository binding: " + errBinding.Error()},
	} {
		err := project.BindRepository(ctx, faultyBindings{BindingStore: st, f: c.f}, "lib", "beta", nil, c.fresh)
		if !errors.Is(err, errBinding) || err.Error() != c.want {
			t.Errorf("%s: BindRepository = %v, want %q", c.name, err, c.want)
		}
	}
	// A fresh key never reads the binding, so a failing read does not stop it.
	if err := project.BindRepository(ctx, faultyBindings{BindingStore: st, f: bindingFaults{read: true}}, "lib", "beta", nil, true); err != nil {
		t.Errorf("a fresh binding behind a failing read = %v", err)
	}
}

// TestUnitRemoveRepository: the access part of a repository delete removes
// the key from permission targets whether or not the repository had a
// binding, leaves them alone when the delete found no repository (#2509),
// and names each failing step.
func TestUnitRemoveRepository(t *testing.T) {
	ctx := t.Context()
	world := func(t *testing.T, bound bool) *inmem.Store {
		t.Helper()
		st := bindingWorld(t)
		if err := st.Permissions().Create(ctx, model.Permission{Name: "p", Resources: map[accessapi.ResourceType]model.Resource{
			accessapi.ResourceArtifact: {
				Actions: model.Grants{Users: map[string]accessapi.Actions{"bob": accessapi.ActionRead}},
				Targets: map[string]model.Target{"lib": {}},
			},
		}}); err != nil {
			t.Fatal(err)
		}
		if bound {
			if err := st.Projects().PutAssignment(ctx, model.RepositoryAssignment{RepoKey: "lib", ProjectKey: "alpha"}); err != nil {
				t.Fatal(err)
			}
		}
		return st
	}
	for _, c := range []struct {
		name    string
		bound   bool
		removed accessapi.RemovedRepository
		want    int
	}{
		{"bound", true, accessapi.RemovedArtifacts, 0},
		{"unbound", false, accessapi.RemovedArtifacts, 0},
		{"release bundles", false, accessapi.RemovedReleaseBundles, 0},
		{"no repository", true, accessapi.RemovedNone, 1},
	} {
		st := world(t, c.bound)
		if err := project.RemoveRepository(ctx, st, "lib", c.removed); err != nil {
			t.Fatalf("%s: RemoveRepository = %v", c.name, err)
		}
		p, err := st.Permissions().Get(ctx, "p")
		if err != nil || len(p.Resources[accessapi.ResourceArtifact].Targets) != c.want {
			t.Errorf("%s: permission after the delete %+v, %v; want %d targets", c.name, p, err, c.want)
		}
		if _, err := st.Projects().Assignment(ctx, "lib"); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: the binding survived: %v", c.name, err)
		}
	}

	for _, c := range []struct {
		name string
		f    bindingFaults
		want string
	}{
		{"guard", bindingFaults{guard: true}, errBinding.Error()},
		{"read", bindingFaults{read: true}, "read repository binding: " + errBinding.Error()},
		{"remove", bindingFaults{remove: true}, "remove repository binding: " + errBinding.Error()},
	} {
		st := world(t, true)
		err := project.RemoveRepository(ctx, faultyBindings{BindingStore: st, f: c.f}, "lib", accessapi.RemovedNone)
		if !errors.Is(err, errBinding) || err.Error() != c.want {
			t.Errorf("%s: RemoveRepository = %v, want %q", c.name, err, c.want)
		}
		if _, err := st.Projects().Assignment(ctx, "lib"); err != nil {
			t.Errorf("%s: a failed removal lost the binding: %v", c.name, err)
		}
	}

	// A guard that refuses stops the delete before a permission is touched.
	st := world(t, true)
	err := project.RemoveRepository(ctx, faultyBindings{BindingStore: st, f: bindingFaults{guard: true}}, "lib", accessapi.RemovedArtifacts)
	if !errors.Is(err, errBinding) {
		t.Fatalf("RemoveRepository behind a refusing guard = %v", err)
	}
	if p, err := st.Permissions().Get(ctx, "p"); err != nil || len(p.Resources[accessapi.ResourceArtifact].Targets) != 1 {
		t.Errorf("a refused delete changed the permission: %+v, %v", p, err)
	}
	// A context already canceled fails the delete with the store's cause.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := project.RemoveRepository(canceled, st, "lib", accessapi.RemovedArtifacts); !errors.Is(err, context.Canceled) {
		t.Errorf("RemoveRepository with a canceled context = %v", err)
	}
}

// TestUnitRepositoryShare holds the share of one repository with one
// project (#487): by target or with every project, its mode, its time, the
// target's own time winning, and the sharing revision; a repository that
// does not share with the project is not found.
func TestUnitRepositoryShare(t *testing.T) {
	ctx := t.Context()
	st := bindingWorld(t)
	named, all := time.UnixMilli(1000).UTC(), time.UnixMilli(2000).UTC()
	for _, a := range []model.RepositoryAssignment{
		{RepoKey: "alpha-npm", ProjectKey: "alpha", SharedWith: []string{"beta"}, ShareMode: "READ_ONLY_PROXIED", SharedAt: map[string]time.Time{"beta": named}},
		{RepoKey: "alpha-all", ProjectKey: "alpha", SharedWithAll: true, ShareMode: "READ_WRITE_PROXIED", SharedWithAllAt: all},
		{RepoKey: "alpha-both", ProjectKey: "alpha", SharedWith: []string{"beta"}, SharedWithAll: true, SharedAt: map[string]time.Time{"beta": named}, SharedWithAllAt: all},
		{RepoKey: "alpha-untimed", ProjectKey: "alpha", SharedWith: []string{"beta"}},
		{RepoKey: "alpha-own", ProjectKey: "alpha"},
	} {
		if err := st.Projects().PutAssignment(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	share, err := project.RepositoryShare(ctx, st, "alpha-npm", "beta")
	if err != nil || share.RepoKey != "alpha-npm" || share.Mode != "READ_ONLY_PROXIED" || !share.SharedAt.Equal(named) || share.Revision == "" {
		t.Fatalf("target share %+v, %v", share, err)
	}
	if share, err = project.RepositoryShare(ctx, st, "alpha-all", "beta"); err != nil || share.Mode != "READ_WRITE_PROXIED" || !share.SharedAt.Equal(all) {
		t.Fatalf("all-project share %+v, %v", share, err)
	}
	if share, err = project.RepositoryShare(ctx, st, "alpha-both", "beta"); err != nil || !share.SharedAt.Equal(named) {
		t.Fatalf("a target share beside the all-project share %+v, %v; want the target's time", share, err)
	}
	if share, err = project.RepositoryShare(ctx, st, "alpha-untimed", "beta"); err != nil || !share.SharedAt.IsZero() {
		t.Fatalf("a target share stored before times were %+v, %v", share, err)
	}
	_, err = project.RepositoryShare(ctx, st, "alpha-own", "beta")
	if !errors.Is(err, kernel.ErrNotFound) || err.Error() != `repository "alpha-own" is not shared with project "beta": `+kernel.ErrNotFound.Error() {
		t.Fatalf("an unshared repository: %v", err)
	}
	if _, err = project.RepositoryShare(ctx, st, "absent", "beta"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a missing repository: %v", err)
	}
	// Neither fails the transaction of a caller that goes on without a share.
	for _, key := range []string{"alpha-own", "absent"} {
		joined := &joinedBindings{BindingStore: st}
		if _, err := project.RepositoryShare(ctx, joined, key, "beta"); !errors.Is(err, kernel.ErrNotFound) || joined.failed != nil {
			t.Errorf("%s: RepositoryShare = %v, and failed the transaction it joined with %v", key, err, joined.failed)
		}
	}
	for name, f := range map[string]bindingFaults{"read": {read: true}, "authority": {authority: true}} {
		got, err := project.RepositoryShare(ctx, faultyBindings{BindingStore: st, f: f}, "alpha-npm", "beta")
		if err != errBinding || got != (accessapi.ProjectShare{}) { //nolint:errorlint // the store's error, returned as it is
			t.Errorf("%s: RepositoryShare = %+v, %v; want the store's error unwrapped and no share", name, got, err)
		}
	}

	if _, ok := project.ShareOf(model.RepositoryAssignment{RepoKey: "r", SharedWith: []string{"gamma"}}, "beta"); ok {
		t.Error("ShareOf found a share with a project the repository does not name")
	}
}
