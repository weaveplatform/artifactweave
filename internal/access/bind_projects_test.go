package access

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/adapters/inmem"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// TestUnitRemoveRepositoryForgetsTargets: the access module's part of a
// repository delete removes the key from permission targets whether or not
// the repository had a project binding, and leaves them alone when the
// delete found no repository (#2509).
func TestUnitRemoveRepositoryForgetsTargets(t *testing.T) {
	ctx := context.Background()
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
		st := inmem.New(memtx.New())
		if err := st.Permissions().Create(ctx, model.Permission{Name: "p", Resources: map[accessapi.ResourceType]model.Resource{
			accessapi.ResourceArtifact: {
				Actions: model.Grants{Users: map[string]accessapi.Actions{"bob": accessapi.ActionRead}},
				Targets: map[string]model.Target{"lib": {}},
			},
		}}); err != nil {
			t.Fatal(err)
		}
		if c.bound {
			if err := st.Projects().Create(ctx, model.Project{Key: "proj", DisplayName: "Proj"}); err != nil {
				t.Fatal(err)
			}
			if err := st.Projects().PutAssignment(ctx, model.RepositoryAssignment{RepoKey: "lib", ProjectKey: "proj"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := ProjectsOf(st).RemoveRepository(ctx, "lib", c.removed); err != nil {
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
}

// failingProjects fails every project store call it overrides with err.
type failingProjects struct {
	port.ProjectStore
	err error
	// guard grants Guard, so a later read is the call that fails.
	guard bool
}

func (p failingProjects) Guard(context.Context) error {
	if p.guard {
		return nil
	}
	return p.err
}

func (p failingProjects) Assignment(context.Context, string) (model.RepositoryAssignment, error) {
	return model.RepositoryAssignment{}, p.err
}

func (p failingProjects) Assignments(context.Context, string) ([]model.RepositoryAssignment, error) {
	return nil, p.err
}

func (p failingProjects) Environments(context.Context, string) ([]model.Environment, error) {
	return nil, p.err
}

func (p failingProjects) Get(context.Context, string) (model.Project, error) {
	return model.Project{}, p.err
}

func (p failingProjects) Authority(context.Context, string) (model.ProjectAuthority, error) {
	return model.ProjectAuthority{}, p.err
}

func (p failingProjects) SharingAuthority(context.Context, string) (model.SharingAuthority, error) {
	return model.SharingAuthority{}, p.err
}

// failingStore is a store whose project store fails.
type failingStore struct {
	port.Store
	err   error
	guard bool
}

func (s failingStore) Projects() port.ProjectStore {
	return failingProjects{ProjectStore: s.Store.Projects(), err: s.err, guard: s.guard}
}

// TestUnitProjectsReadsAndShares holds the project reads the artifacts
// module asks for a project-scoped remote (#487): the share of one
// repository with one project, by target or with every project, its mode,
// time and revision, the shares a project receives, and the project's
// names, environments and incarnation; and that a store failure reaches
// the caller.
func TestUnitProjectsReadsAndShares(t *testing.T) {
	ctx := context.Background()
	st := inmem.New(memtx.New())
	for _, p := range []model.Project{{Key: "alpha", DisplayName: "Alpha"}, {Key: "beta", DisplayName: "Beta"}} {
		if err := st.Projects().Create(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Projects().CreateEnvironment(ctx, model.Environment{ProjectKey: "beta", Name: "beta-dev"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Projects().PutMember(ctx, model.ProjectMember{ProjectKey: "beta", Type: model.PrincipalUser, Name: "bob"}); err != nil {
		t.Fatal(err)
	}
	named, all := time.UnixMilli(1000).UTC(), time.UnixMilli(2000).UTC()
	for _, a := range []model.RepositoryAssignment{
		{RepoKey: "alpha-npm", ProjectKey: "alpha", SharedWith: []string{"beta"}, ShareMode: "READ_ONLY_PROXIED", SharedAt: map[string]time.Time{"beta": named}},
		{RepoKey: "alpha-all", ProjectKey: "alpha", SharedWithAll: true, ShareMode: "READ_WRITE_PROXIED", SharedWithAllAt: all},
		{RepoKey: "alpha-own", ProjectKey: "alpha"},
	} {
		if err := st.Projects().PutAssignment(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	p := ProjectsOf(st)
	if err := p.BindRepository(ctx, "alpha-own", "alpha", []string{"DEV"}, false); err != nil {
		t.Fatal(err)
	}
	share, err := p.ProjectShare(ctx, "alpha-npm", "beta")
	if err != nil || share.Mode != "READ_ONLY_PROXIED" || !share.SharedAt.Equal(named) || share.Revision == "" {
		t.Fatalf("target share %+v, %v", share, err)
	}
	if share, err = p.ProjectShare(ctx, "alpha-all", "beta"); err != nil || !share.SharedAt.Equal(all) {
		t.Fatalf("all-project share %+v, %v", share, err)
	}
	if _, err = p.ProjectShare(ctx, "alpha-own", "beta"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an unshared repository: %v", err)
	}
	if _, err = p.ProjectShare(ctx, "absent", "beta"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a missing repository: %v", err)
	}
	shares, err := p.ProjectShares(ctx, "beta")
	if err != nil || len(shares) != 2 {
		t.Fatalf("shares with beta %+v, %v", shares, err)
	}
	if ok, err := p.Shared(ctx, "alpha-npm", "beta"); !ok || err != nil {
		t.Fatalf("shared %v %v", ok, err)
	}
	if ok, err := p.Shared(ctx, "absent", "beta"); ok || err != nil {
		t.Fatalf("shared absent %v %v", ok, err)
	}
	if envs, err := p.Environments(ctx, "beta"); err != nil || len(envs) != 1 || envs[0] != "beta-dev" {
		t.Fatalf("environments %v %v", envs, err)
	}
	if err := p.Member(ctx, "beta", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := p.Exists(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	if name, err := p.DisplayName(ctx, "beta"); err != nil || name != "Beta" {
		t.Fatalf("display name %q %v", name, err)
	}
	if inc, err := p.Incarnation(ctx, "beta"); err != nil || inc == "" {
		t.Fatalf("incarnation %q %v", inc, err)
	}

	boom := errors.New("boom")
	f := ProjectsOf(failingStore{Store: st, err: boom})
	for name, err := range map[string]error{
		"bind":          f.BindRepository(ctx, "alpha-own", "alpha", nil, false),
		"remove":        f.RemoveRepository(ctx, "alpha-own", accessapi.RemovedNone),
		"shared":        second(f.Shared(ctx, "alpha-npm", "beta")),
		"share":         second(f.ProjectShare(ctx, "alpha-npm", "beta")),
		"shares":        second(f.ProjectShares(ctx, "beta")),
		"environments":  second(f.Environments(ctx, "beta")),
		"display name":  second(f.DisplayName(ctx, "beta")),
		"incarnation":   second(f.Incarnation(ctx, "beta")),
		"project check": f.Exists(ctx, "beta"),
	} {
		if !errors.Is(err, boom) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A binding read that fails, behind a guard that holds, keeps its cause.
	reads := ProjectsOf(failingStore{Store: st, err: boom, guard: true})
	if err := reads.BindRepository(ctx, "alpha-own", "alpha", nil, false); !errors.Is(err, boom) {
		t.Errorf("bind read: %v", err)
	}
	if err := reads.RemoveRepository(ctx, "alpha-own", accessapi.RemovedNone); !errors.Is(err, boom) {
		t.Errorf("remove read: %v", err)
	}
}

func second[T any](_ T, err error) error { return err }
