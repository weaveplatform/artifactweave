package project_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

func TestUnitRepositoryBindingIsSynchronousAndDetachKeepsShares(t *testing.T) {
	db := inmem.New()
	ctx := t.Context()
	for _, key := range []string{"alpha", "beta", "gamma"} {
		must(t, db.Projects().Create(ctx, model.Project{Key: key}))
	}
	c := *repo.Defaults(&repo.Config{Key: "existing-local", Class: repo.Local, PackageType: repo.Generic})
	must(t, db.Repos().Create(ctx, c))
	s := project.Service{Store: db, Repositories: support.Repositories(db)}
	initial, err := s.RepositoryStatus(ctx, c.Key)
	must(t, err)
	if initial.RepoKey != c.Key || initial.ProjectKey != "" {
		t.Fatalf("unassigned repository missing from status: %+v", initial)
	}
	must(t, s.AttachRepository(ctx, c.Key, "alpha", false))
	stored, err := db.Repos().Get(ctx, c.Key)
	must(t, err)
	if stored.Key != "existing-local" || stored.ProjectKey != "alpha" || !reflect.DeepEqual(stored.Environments, []string{"DEV"}) {
		t.Fatalf("attach must publish canonical configuration without renaming: %+v", stored)
	}
	a, err := s.RepositoryStatus(ctx, c.Key)
	must(t, err)
	if a.ProjectKey != stored.ProjectKey || !reflect.DeepEqual(a.Environments, stored.Environments) {
		t.Fatalf("configuration and assignment differ: %+v, %+v", stored, a)
	}
	a.SharedWith, a.SharedWithAll, a.SharedReadOnly = []string{"gamma"}, true, true
	must(t, db.Projects().PutAssignment(ctx, a))
	if err := s.AttachRepository(ctx, c.Key, "beta", false); !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("reassignment requires force: %v", err)
	}
	after, err := db.Repos().Get(ctx, c.Key)
	must(t, err)
	if !reflect.DeepEqual(after, stored) {
		t.Fatal("refused force changed repository configuration")
	}
	must(t, s.AttachRepository(ctx, c.Key, "beta", true))
	must(t, s.DetachRepository(ctx, c.Key))
	after, err = db.Repos().Get(ctx, c.Key)
	must(t, err)
	a, err = s.RepositoryStatus(ctx, c.Key)
	must(t, err)
	// DEV, which the attach gave it, is global, so it outlives the project.
	if after.Key != c.Key || after.ProjectKey != "" || !reflect.DeepEqual(after.Environments, []string{"DEV"}) || a.ProjectKey != "" ||
		!a.SharedWithAll || !a.SharedReadOnly || !reflect.DeepEqual(a.SharedWith, []string{"gamma"}) {
		t.Fatalf("detach must clear owner and keep standard shares: config=%+v status=%+v", after, a)
	}
	// A project's own environment does not: it names nothing outside it.
	must(t, db.Projects().CreateEnvironment(ctx, model.Environment{Name: "QA"}))
	must(t, db.Projects().CreateEnvironment(ctx, model.Environment{ProjectKey: "alpha", Name: "alpha-stage"}))
	must(t, s.AttachRepository(ctx, c.Key, "alpha", false))
	owned, err := db.Repos().Get(ctx, c.Key)
	must(t, err)
	owned.Environments = []string{"alpha-stage", "QA", "PROD"}
	must(t, support.Repositories(db).Update(ctx, owned))
	must(t, s.DetachRepository(ctx, c.Key))
	after, err = db.Repos().Get(ctx, c.Key)
	must(t, err)
	if after.ProjectKey != "" || !reflect.DeepEqual(after.Environments, []string{"QA", "PROD"}) {
		t.Fatalf("detach must keep the global environments alone: %+v", after)
	}
}

// TestUnitForcedAttachLeavesTheOldProjectsStages: a repository that force
// gives to another project keeps its global environments and loses the old
// project's own, as captured on JFrog 7.184.0. Its shares stay. One with no
// global environment gets DEV in the new project, and an attach to the project
// it is in already keeps both.
func TestUnitForcedAttachLeavesTheOldProjectsStages(t *testing.T) {
	db, ctx := inmem.New(), t.Context()
	for _, key := range []string{"alpha", "beta", "gamma"} {
		must(t, db.Projects().Create(ctx, model.Project{Key: key}))
	}
	must(t, db.Projects().CreateEnvironment(ctx, model.Environment{Name: "QA"}))
	must(t, db.Projects().CreateEnvironment(ctx, model.Environment{ProjectKey: "alpha", Name: "alpha-stage"}))
	s := project.Service{Store: db, Repositories: support.Repositories(db)}
	for _, tc := range []struct {
		name, to  string
		had, want []string
	}{
		{"alpha-both", "beta", []string{"alpha-stage", "QA", "PROD"}, []string{"QA", "PROD"}},
		{"alpha-own-only", "beta", []string{"alpha-stage"}, []string{"DEV"}},
		{"alpha-global-only", "beta", []string{"PROD"}, []string{"PROD"}},
		{"alpha-same-project", "alpha", []string{"alpha-stage", "PROD"}, []string{"alpha-stage", "PROD"}},
	} {
		c := *repo.Defaults(&repo.Config{
			Key: tc.name, Class: repo.Local, PackageType: repo.Generic, ProjectKey: "alpha", Environments: tc.had,
		})
		must(t, support.Repositories(db).Create(ctx, c))
		must(t, s.ShareRepository(ctx, c.Key, "gamma", false, project.ShareReadOnly))
		must(t, s.AttachRepository(ctx, c.Key, tc.to, true))
		stored, err := db.Repos().Get(ctx, c.Key)
		must(t, err)
		a, err := s.RepositoryStatus(ctx, c.Key)
		must(t, err)
		if stored.ProjectKey != tc.to || !reflect.DeepEqual(stored.Environments, tc.want) ||
			a.ProjectKey != tc.to || !reflect.DeepEqual(a.Environments, tc.want) ||
			!a.SharedReadOnly || !reflect.DeepEqual(a.SharedWith, []string{"gamma"}) {
			t.Errorf("%s: the repository is in %q with %v, shared as %+v; want %q and %v",
				tc.name, stored.ProjectKey, stored.Environments, a, tc.to, tc.want)
		}
	}
}

type assignmentFailure struct{ *inmem.Store }

func (s assignmentFailure) Projects() port.ProjectStore {
	return assignmentWriteFailure{s.Store.Projects()}
}

type assignmentWriteFailure struct{ port.ProjectStore }

func (s assignmentWriteFailure) PutAssignment(ctx context.Context, a model.RepositoryAssignment) error {
	if err := s.ProjectStore.PutAssignment(ctx, a); err != nil {
		return err
	}
	return errStoreFailure
}

func TestUnitRepositoryBindingRollsBackBothRepresentations(t *testing.T) {
	db := inmem.New()
	ctx := t.Context()
	must(t, db.Projects().Create(ctx, model.Project{Key: "alpha"}))
	c := *repo.Defaults(&repo.Config{Key: "existing-local", Class: repo.Local, PackageType: repo.Generic})
	must(t, db.Repos().Create(ctx, c))
	failing := assignmentFailure{db}
	s := project.Service{Store: failing, Repositories: support.Repositories(failing)}
	if err := s.AttachRepository(ctx, c.Key, "alpha", false); !errors.Is(err, errStoreFailure) {
		t.Fatalf("expected failure after both writes: %v", err)
	}
	stored, err := db.Repos().Get(ctx, c.Key)
	must(t, err)
	if stored.ProjectKey != "" || len(stored.Environments) != 0 {
		t.Fatalf("failed assignment left published repository binding: %+v", stored)
	}
	if _, err := db.Projects().Assignment(ctx, c.Key); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("failed assignment left access state: %v", err)
	}
}

func TestUnitRepositoryStandardSharesDoNotRequireAnOwner(t *testing.T) {
	db := inmem.New()
	ctx := t.Context()
	for _, key := range []string{"alpha", "beta"} {
		must(t, db.Projects().Create(ctx, model.Project{Key: key}))
	}
	c := *repo.Defaults(&repo.Config{Key: "shared-local", Class: repo.Local, PackageType: repo.Generic})
	must(t, db.Repos().Create(ctx, c))
	s := project.Service{Store: db, Repositories: support.Repositories(db)}
	must(t, s.ShareRepository(ctx, c.Key, "alpha", false, project.ShareReadOnly))
	must(t, s.ShareRepository(ctx, c.Key, "beta", false, project.ShareReadOnly))
	must(t, s.ShareRepository(ctx, c.Key, "", true, project.ShareReadOnly))
	a, err := s.RepositoryStatus(ctx, c.Key)
	must(t, err)
	if a.ProjectKey != "" || !a.SharedWithAll || !a.SharedReadOnly || !reflect.DeepEqual(a.SharedWith, []string{"alpha", "beta"}) {
		t.Fatalf("unowned explicit/all-project shares: %+v", a)
	}
	must(t, s.UnshareRepository(ctx, c.Key, "", true))
	a, err = s.RepositoryStatus(ctx, c.Key)
	must(t, err)
	if a.SharedWithAll || !reflect.DeepEqual(a.SharedWith, []string{"alpha", "beta"}) {
		t.Fatalf("removing all-project sharing lost explicit targets: %+v", a)
	}
	must(t, s.UnshareRepository(ctx, c.Key, "alpha", false))
	a, err = s.RepositoryStatus(ctx, c.Key)
	must(t, err)
	if !reflect.DeepEqual(a.SharedWith, []string{"beta"}) || !a.SharedReadOnly {
		t.Fatalf("removing one target changed another target/ceiling: %+v", a)
	}
	after, err := db.Repos().Get(ctx, c.Key)
	must(t, err)
	if !reflect.DeepEqual(after, c) {
		t.Fatal("standard sharing changed repository configuration or activated a source mode")
	}
}

type repositoryFailureStore struct {
	support.SeedStore
	fail string
}

func (s repositoryFailureStore) Projects() port.ProjectStore {
	return failingProjects{ProjectStore: s.SeedStore.Projects(), fail: "binding " + s.fail}
}

type repositoryFailureAPI struct {
	artifactsapi.Repositories
	fail string
}

func (r repositoryFailureAPI) ProjectRepository(ctx context.Context, key string) (artifactsapi.ProjectRepository, error) {
	if r.fail == "metadata" {
		return artifactsapi.ProjectRepository{}, errStoreFailure
	}
	return r.Repositories.ProjectRepository(ctx, key)
}

func (r repositoryFailureAPI) Get(ctx context.Context, key string) (repo.Config, error) {
	if r.fail == "configuration" {
		return repo.Config{}, errStoreFailure
	}
	return r.Repositories.Get(ctx, key)
}

func (r repositoryFailureAPI) CheckEnvironments(ctx context.Context, c *repo.Config) error {
	if r.fail == "environment" {
		return errStoreFailure
	}
	return r.Repositories.CheckEnvironments(ctx, c)
}

func (r repositoryFailureAPI) Update(ctx context.Context, c repo.Config) error {
	if err := r.Repositories.Update(ctx, c); err != nil {
		return err
	}
	if r.fail == "publish" {
		return errStoreFailure
	}
	return nil
}

func TestUnitRepositoryBindingFailuresPreserveCanonicalAndAccessState(t *testing.T) {
	for _, stage := range []string{"guard", "metadata", "configuration", "assignment", "environment", "publish"} {
		t.Run(stage, func(t *testing.T) {
			db, ctx := inmem.New(), t.Context()
			for _, key := range []string{"alpha", "beta"} {
				must(t, db.Projects().Create(ctx, model.Project{Key: key}))
			}
			c := *repo.Defaults(&repo.Config{Key: "existing", Class: repo.Local, PackageType: repo.Generic})
			must(t, db.Repos().Create(ctx, c))
			initial := project.Service{Store: db, Repositories: support.Repositories(db)}
			must(t, initial.AttachRepository(ctx, c.Key, "alpha", false))
			must(t, initial.ShareRepository(ctx, c.Key, "beta", false, project.ShareReadOnly))
			configuration, err := db.Repos().Get(ctx, c.Key)
			must(t, err)
			assignment, err := db.Projects().Assignment(ctx, c.Key)
			must(t, err)
			authority, err := db.Projects().SharingAuthority(ctx, c.Key)
			must(t, err)
			failing := repositoryFailureStore{SeedStore: db, fail: stage}
			s := project.Service{Store: failing, Repositories: repositoryFailureAPI{Repositories: support.Repositories(failing), fail: stage}}
			if err := s.AttachRepository(ctx, c.Key, "beta", true); !errors.Is(err, errStoreFailure) {
				t.Fatalf("binding %s failure was hidden: %v", stage, err)
			}
			after, err := db.Repos().Get(ctx, c.Key)
			must(t, err)
			stored, err := db.Projects().Assignment(ctx, c.Key)
			must(t, err)
			revision, err := db.Projects().SharingAuthority(ctx, c.Key)
			must(t, err)
			if !reflect.DeepEqual(configuration, after) || !reflect.DeepEqual(assignment, stored) || revision != authority {
				t.Fatalf("binding %s failure changed owner, shares or authority", stage)
			}
		})
	}
}

func TestUnitRepositoryBindingRequiresAvailableRepositoryService(t *testing.T) {
	s := project.Service{Store: inmem.New()}
	if _, err := s.RepositoryStatus(t.Context(), "existing"); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("missing repository service returned %v, want store failure", err)
	}
}

func TestUnitRepositorySharingRejectsUnsupportedClassAndUnknownTarget(t *testing.T) {
	db, ctx := inmem.New(), t.Context()
	must(t, db.Projects().Create(ctx, model.Project{Key: "alpha"}))
	must(t, db.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "virtual", Class: repo.Virtual, PackageType: repo.Generic})))
	must(t, db.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "local", Class: repo.Local, PackageType: repo.Generic})))
	s := project.Service{Store: db, Repositories: support.Repositories(db)}
	if err := s.ShareRepository(ctx, "virtual", "alpha", false, project.ShareReadOnly); !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("virtual repository was shared: %v", err)
	}
	if err := s.UnshareRepository(ctx, "local", "missing", false); !errors.Is(err, project.ErrNotFound) {
		t.Fatalf("unknown target was silently accepted: %v", err)
	}
	for _, key := range []string{"local", "virtual"} {
		if _, err := db.Projects().Assignment(ctx, key); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("refused share changed binding for %s: %v", key, err)
		}
	}
}

func TestUnitParseShareModeFollowsModePrecedence(t *testing.T) {
	str := func(s string) *string { return &s }
	yes, no := new(bool), new(bool)
	*yes = true
	cases := []struct {
		mode     *string
		readOnly *bool
		want     project.ShareMode
		invalid  bool
	}{
		{nil, nil, project.ShareReadWrite, false},
		{nil, no, project.ShareReadWrite, false},
		{nil, yes, project.ShareReadOnly, false},
		{str("read_only"), nil, project.ShareReadOnly, false},
		{str("Read_Write"), no, project.ShareReadWrite, false},
		{str("READ_ONLY"), yes, project.ShareReadOnly, false},
		{str("READ_ONLY_PROXIED"), no, project.ShareReadOnlyProxied, false},
		{str("read_write_proxied"), yes, project.ShareReadWriteProxied, false},
		{str("READ_WRITE"), yes, "", true},
		{str("READ_ONLY"), no, "", true},
		{str("FULL_ACCESS"), nil, "", true},
		{str(""), nil, "", true},
	}
	for _, c := range cases {
		got, err := project.ParseShareMode(c.mode, c.readOnly)
		if c.invalid != errors.Is(err, project.ErrInvalid) || got != c.want {
			t.Errorf("ParseShareMode(%v, %v) = %q, %v; want %q, invalid %t", c.mode, c.readOnly, got, err, c.want, c.invalid)
		}
	}
	if project.ShareReadWrite.Proxied() || project.ShareReadOnly.Proxied() || !project.ShareReadOnlyProxied.Proxied() || !project.ShareReadWriteProxied.Proxied() {
		t.Fatal("Proxied misclassifies a mode")
	}
}

func TestUnitRepositorySharingRefusesRepeatsAndReadOnlySwitches(t *testing.T) {
	db, ctx := inmem.New(), t.Context()
	must(t, db.Projects().Create(ctx, model.Project{Key: "alpha"}))
	for _, key := range []string{"target", "all"} {
		must(t, db.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic})))
	}
	s := project.Service{Store: db, Repositories: support.Repositories(db)}
	expect := func(err, want error, what string) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", what, err, want)
		}
	}
	expect(s.ShareRepository(ctx, "absent", "", true, project.ShareReadWrite), project.ErrInvalid, "missing repository, all projects")
	expect(s.ShareRepository(ctx, "absent", "alpha", false, project.ShareReadWrite), project.ErrInvalid, "missing repository, target")
	expect(s.ShareRepository(ctx, "target", "missing", false, project.ShareReadWrite), project.ErrNotFound, "missing target project")

	must(t, s.ShareRepository(ctx, "target", "alpha", false, project.ShareReadOnly))
	expect(s.ShareRepository(ctx, "target", "alpha", false, project.ShareReadOnly), project.ErrConflict, "repeated target")
	expect(s.ShareRepository(ctx, "target", "alpha", false, project.ShareReadWrite), project.ErrConflict, "repeated target, new mode")

	must(t, s.ShareRepository(ctx, "all", "", true, project.ShareReadWrite))
	must(t, s.ShareRepository(ctx, "all", "", true, project.ShareReadWrite))
	expect(s.ShareRepository(ctx, "all", "", true, project.ShareReadOnly), project.ErrInvalid, "switch to READ_ONLY")
	expect(s.ShareRepository(ctx, "all", "alpha", false, project.ShareReadWrite), project.ErrInvalid, "target after all projects")
	a, err := s.RepositoryStatus(ctx, "all")
	must(t, err)
	if project.SharedMode(a) != project.ShareReadWrite || len(a.SharedWith) != 0 || !a.SharedWithAll {
		t.Fatalf("a refused share changed the all-project share: %+v", a)
	}
	a, err = s.RepositoryStatus(ctx, "target")
	must(t, err)
	if project.SharedMode(a) != project.ShareReadOnly || !reflect.DeepEqual(a.SharedWith, []string{"alpha"}) {
		t.Fatalf("a refused share changed the target share: %+v", a)
	}
}

// TestUnitRepositorySharingAcceptsProxiedModesAndRefusesMixedModes holds
// owner decisions 2 and 6 (#487): both proxied modes share as the direct
// ones do, and a share whose mode differs from the repository's existing
// shares is refused with 400 rather than switching them.
func TestUnitRepositorySharingAcceptsProxiedModesAndRefusesMixedModes(t *testing.T) {
	db, ctx := inmem.New(), t.Context()
	for _, key := range []string{"alpha", "beta", "gamma"} {
		must(t, db.Projects().Create(ctx, model.Project{Key: key}))
	}
	for _, key := range []string{"target", "all", "direct"} {
		must(t, db.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic})))
	}
	s := project.Service{Store: db, Repositories: support.Repositories(db)}
	expect := func(err, want error, what string) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", what, err, want)
		}
	}
	must(t, s.ShareRepository(ctx, "target", "alpha", false, project.ShareReadOnlyProxied))
	must(t, s.ShareRepository(ctx, "target", "beta", false, project.ShareReadOnlyProxied))
	expect(s.ShareRepository(ctx, "target", "gamma", false, project.ShareReadWriteProxied), project.ErrInvalid, "mixed proxied target")
	expect(s.ShareRepository(ctx, "target", "gamma", false, project.ShareReadOnly), project.ErrInvalid, "direct after proxied")
	must(t, s.ShareRepository(ctx, "all", "", true, project.ShareReadWriteProxied))
	must(t, s.ShareRepository(ctx, "direct", "alpha", false, project.ShareReadWrite))
	expect(s.ShareRepository(ctx, "direct", "beta", false, project.ShareReadOnly), project.ErrInvalid, "mixed direct target")
	for key, want := range map[string]project.ShareMode{
		"target": project.ShareReadOnlyProxied, "all": project.ShareReadWriteProxied, "direct": project.ShareReadWrite,
	} {
		a, err := s.RepositoryStatus(ctx, key)
		must(t, err)
		if project.SharedMode(a) != want {
			t.Errorf("%s: shared mode %q, want %q", key, project.SharedMode(a), want)
		}
	}
	a, err := s.RepositoryStatus(ctx, "target")
	must(t, err)
	if !reflect.DeepEqual(a.SharedWith, []string{"alpha", "beta"}) || a.SharedAt["alpha"].IsZero() || a.SharedAt["beta"].IsZero() {
		t.Fatalf("proxied target shares: %+v", a)
	}
	must(t, s.UnshareRepository(ctx, "target", "alpha", false))
	must(t, s.UnshareRepository(ctx, "target", "beta", false))
	must(t, s.ShareRepository(ctx, "target", "gamma", false, project.ShareReadWriteProxied))
	a, err = s.RepositoryStatus(ctx, "target")
	must(t, err)
	if project.SharedMode(a) != project.ShareReadWriteProxied {
		t.Fatalf("a repository unshared from every project took mode %q, want READ_WRITE_PROXIED", project.SharedMode(a))
	}
}
