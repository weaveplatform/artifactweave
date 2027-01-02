package project_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

func TestUnitProjectEnvironmentRenameAndDeleteReferences(t *testing.T) {
	s, db := lifecycleWorld()
	ctx := t.Context()
	must(t, s.CreateProject(ctx, model.Project{Key: "alpha", DisplayName: "Alpha"}))
	e, err := s.CreateEnvironment(ctx, "alpha", "alpha-stage")
	must(t, err)
	r := custom("tester")
	r.Environments = []string{e.Name}
	must(t, s.CreateRole(ctx, "alpha", r))
	c := repo.Config{
		Key: "alpha-local", Class: repo.Local, PackageType: repo.Generic,
		ProjectKey: "alpha", Environments: []string{e.Name},
	}
	must(t, db.Repos().Create(ctx, c))
	must(t, db.Projects().PutAssignment(ctx, model.RepositoryAssignment{
		RepoKey: c.Key, ProjectKey: "alpha", Environments: []string{e.Name},
	}))
	if err := s.DeleteEnvironment(ctx, "alpha", e.Name); !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("deleted referenced environment: %v", err)
	}
	renamed, err := s.RenameEnvironment(ctx, "alpha", "ALPHA-STAGE", "alpha-Test")
	must(t, err)
	if renamed.Name != "alpha-Test" {
		t.Fatalf("renamed spelling: %+v", renamed)
	}
	role, err := s.Role(ctx, "alpha", "tester")
	must(t, err)
	if !slices.Equal(role.Environments, []string{"alpha-Test"}) {
		t.Fatalf("role still names old environment: %+v", role)
	}
	stored, err := db.Repos().Get(ctx, c.Key)
	must(t, err)
	if !slices.Equal(stored.Environments, []string{"alpha-Test"}) {
		t.Fatalf("repository still names old environment: %+v", stored)
	}
	assigned, err := db.Projects().Assignment(ctx, c.Key)
	must(t, err)
	if !slices.Equal(assigned.Environments, []string{"alpha-Test"}) {
		t.Fatalf("assignment still names old environment: %+v", assigned)
	}
	stored.Environments = []string{"DEV"}
	must(t, db.Repos().Update(ctx, stored))
	if err := s.DeleteEnvironment(ctx, "alpha", renamed.Name); !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("deleted role-referenced environment: %v", err)
	}
	must(t, s.DeleteRole(ctx, "alpha", "tester"))
	if err := s.DeleteEnvironment(ctx, "alpha", renamed.Name); !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("deleted assignment-referenced environment: %v", err)
	}
	assigned.Environments = []string{"DEV"}
	must(t, db.Projects().PutAssignment(ctx, assigned))
	must(t, s.DeleteEnvironment(ctx, "alpha", "ALPHA-test"))
	all, err := s.Environments(ctx, "alpha")
	must(t, err)
	if len(all) != 0 {
		t.Fatalf("project environment survived delete: %+v", all)
	}
}

func TestUnitProjectEnvironmentRejectsCollisionPrefixAndLimit(t *testing.T) {
	s, db := lifecycleWorld()
	ctx := t.Context()
	must(t, s.CreateProject(ctx, model.Project{Key: "alpha", DisplayName: "Alpha"}))
	for _, name := range []string{"stage", "beta-stage", "alpha-", "alpha-" + strings.Repeat("x", 27)} {
		if _, err := s.CreateEnvironment(ctx, "alpha", name); !errors.Is(err, project.ErrInvalid) {
			t.Errorf("invalid project environment %q: %v", name, err)
		}
	}
	must(t, db.Projects().CreateEnvironment(ctx, model.Environment{Name: "alpha-collision"}))
	if _, err := s.CreateEnvironment(ctx, "alpha", "ALPHA-COLLISION"); !errors.Is(err, project.ErrConflict) {
		t.Fatalf("global environment collision: %v", err)
	}
	// Global environments do not count: with these a project still has 30 of
	// its own, the limit of JFrog 7.184.0, written here and not read from the
	// constant.
	for n := range 5 {
		must(t, db.Projects().CreateEnvironment(ctx, model.Environment{Name: fmt.Sprintf("GLOBAL%d", n)}))
	}
	for n := range 30 {
		_, err := s.CreateEnvironment(ctx, "alpha", fmt.Sprintf("alpha-e%d", n))
		must(t, err)
	}
	if _, err := s.CreateEnvironment(ctx, "alpha", "alpha-over"); !errors.Is(err, project.ErrInvalid) ||
		err.Error() != "at most 30 project environments may exist: invalid" {
		t.Fatalf("project environment limit: %v", err)
	}
	if _, err := s.RenameEnvironment(ctx, "alpha", "alpha-e0", "alpha-e1"); !errors.Is(err, project.ErrConflict) {
		t.Fatalf("rename into existing environment: %v", err)
	}
	if _, err := s.RenameEnvironment(ctx, "alpha", "alpha-e0", "alpha-E0"); err != nil {
		t.Fatalf("case-only rename: %v", err)
	}
	if _, err := s.Environments(ctx, "missing"); !errors.Is(err, project.ErrNotFound) {
		t.Fatalf("missing project environments: %v", err)
	}
	if err := s.DeleteEnvironment(ctx, "alpha", "DEV"); !errors.Is(err, project.ErrNotFound) {
		t.Fatalf("project delete reached global environment: %v", err)
	}
}

// TestUnitProjectDeletionNamesWhatItHolds: the repositories a user gave the
// project are named in alphabetical order, whatever their class and package
// type: a build-info or release bundle repository under another key than the
// server's for this project is one of them, also another project's moved in.
// The project's own two, and those of other projects and of none, are not. A
// removal that a synchronised project's source asks for releases them all.
func TestUnitProjectDeletionNamesWhatItHolds(t *testing.T) {
	s, db := lifecycleWorld()
	ctx := t.Context()
	for _, key := range []string{"alpha", "beta"} {
		must(t, s.CreateProject(ctx, model.Project{Key: key, DisplayName: key}))
	}
	held := []string{"a-virtual", "b-local", "beta-release-bundles-v2", "c-remote", "d-federated", "e-builds", "f-bundles"}
	for _, c := range []repo.Config{
		{Key: "c-remote", Class: repo.Remote, PackageType: repo.Generic, ProjectKey: "alpha", URL: "https://upstream.example"},
		{Key: "beta-release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: "alpha"},
		{Key: "d-federated", Class: repo.Federated, PackageType: repo.Generic, ProjectKey: "alpha"},
		{Key: "e-builds", Class: repo.Federated, PackageType: repo.BuildInfo, ProjectKey: "alpha"},
		{Key: "f-bundles", Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: "alpha"},
		{Key: "a-virtual", Class: repo.Virtual, PackageType: repo.Generic, ProjectKey: "alpha"},
		{Key: "b-local", Class: repo.Local, PackageType: repo.Generic, ProjectKey: "alpha"},
		{Key: "alpha-release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: "alpha"},
		{Key: "alpha-elsewhere", Class: repo.Local, PackageType: repo.Generic, ProjectKey: "beta"},
		{Key: "alpha-nowhere", Class: repo.Local, PackageType: repo.Generic},
	} {
		if c.ProjectKey != "" {
			c.Environments = []string{"PROD"}
		}
		must(t, db.Repos().Create(ctx, *repo.Defaults(&c)))
	}
	err := s.DeleteProject(ctx, "alpha")
	var holds *project.HoldsRepositoriesError
	if !errors.As(err, &holds) || !slices.Equal(holds.Repositories, held) {
		t.Fatalf("refusal: %v", err)
	}
	must(t, s.RemoveProject(ctx, "alpha"))
	if _, err := s.Project(ctx, "alpha"); !errors.Is(err, project.ErrNotFound) {
		t.Fatalf("project survived its removal: %v", err)
	}
	for key, want := range map[string]struct {
		owner        string
		environments []string
	}{
		"a-virtual": {"", []string{"PROD"}}, "b-local": {"", []string{"PROD"}}, "c-remote": {"", []string{"PROD"}},
		"beta-release-bundles-v2": {"", []string{"PROD"}}, "d-federated": {"", []string{"PROD"}},
		"e-builds": {"", []string{"PROD"}}, "f-bundles": {"", []string{"PROD"}},
		"alpha-build-info": {}, "alpha-release-bundles-v2": {}, "alpha-nowhere": {},
		"alpha-elsewhere": {"beta", []string{"PROD"}},
	} {
		got, err := db.Repos().Get(ctx, key)
		must(t, err)
		if got.ProjectKey != want.owner || !slices.Equal(got.Environments, want.environments) {
			t.Errorf("%s belongs to %q in %v, want %+v", key, got.ProjectKey, got.Environments, want)
		}
	}
}

func TestUnitProjectRenameAndDeletionRollBackRepositoryUpdates(t *testing.T) {
	s, db := lifecycleWorld()
	ctx := t.Context()
	must(t, s.CreateProject(ctx, model.Project{Key: "alpha", DisplayName: "Alpha"}))
	_, err := s.CreateEnvironment(ctx, "alpha", "alpha-stage")
	must(t, err)
	c := repo.Config{
		Key: "alpha-local", Class: repo.Local, PackageType: repo.Generic,
		ProjectKey: "alpha", Environments: []string{"alpha-stage", "PROD"},
	}
	must(t, db.Repos().Create(ctx, c))
	must(t, db.Repos().Create(ctx, repo.Config{
		Key: "alpha-release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles,
		ProjectKey: "alpha", Environments: []string{"DEV"},
	}))
	s.Repositories = lifecycleRepositories{db: db, failUpdate: c.Key}
	if _, err := s.RenameEnvironment(ctx, "alpha", "alpha-stage", "alpha-new"); !errors.Is(err, errStoreFailure) {
		t.Fatalf("rename repository failure: %v", err)
	}
	all, err := s.Environments(ctx, "alpha")
	must(t, err)
	if len(all) != 1 || all[0].Name != "alpha-stage" {
		t.Fatalf("environment rename survived rollback: %+v", all)
	}
	unchanged := func(when string, want map[string][]string) {
		t.Helper()
		_, err := s.Project(ctx, "alpha")
		must(t, err)
		for key, environments := range want {
			got, err := db.Repos().Get(ctx, key)
			must(t, err)
			if got.ProjectKey != "alpha" || !slices.Equal(got.Environments, environments) {
				t.Fatalf("%s: the repository did not stay in the project: %+v", when, got)
			}
		}
	}
	storing := map[string][]string{"alpha-build-info": {"DEV"}, "alpha-release-bundles-v2": {"DEV"}}
	// The project holds a repository, so nothing is released and no update
	// is tried. What the source of a synchronised project deleted is not
	// refused, and fails whole.
	var holds *project.HoldsRepositoriesError
	if err := s.DeleteProject(ctx, "alpha"); !errors.As(err, &holds) || !slices.Equal(holds.Repositories, []string{c.Key}) {
		t.Fatalf("deletion of a project that holds a repository: %v", err)
	}
	unchanged("refused", map[string][]string{c.Key: c.Environments})
	unchanged("refused", storing)
	if err := s.RemoveProject(ctx, "alpha"); !errors.Is(err, errStoreFailure) {
		t.Fatalf("unassignment failure: %v", err)
	}
	unchanged("failed removal", map[string][]string{c.Key: c.Environments})
	unchanged("failed removal", storing)

	must(t, project.Service{Store: db, Repositories: support.Repositories(db)}.DetachRepository(ctx, c.Key))
	s.Repositories = lifecycleRepositories{db: db, failUpdate: "alpha-build-info"}
	if err := s.DeleteProject(ctx, "alpha"); !errors.Is(err, errStoreFailure) {
		t.Fatalf("release of the build-info repository: %v", err)
	}
	unchanged("failed deletion", storing)
	s.Repositories = lifecycleRepositories{db: db}
	must(t, s.DeleteProject(ctx, "alpha"))
	if _, err := s.Project(ctx, "alpha"); !errors.Is(err, project.ErrNotFound) {
		t.Fatalf("project survived deletion: %v", err)
	}
	// The global environments stay and the project's own go; a build-info or
	// release bundle repository keeps none (decision 0013).
	for key, want := range map[string][]string{
		c.Key: {"PROD"}, "alpha-build-info": nil, "alpha-release-bundles-v2": nil,
	} {
		got, err := db.Repos().Get(ctx, key)
		must(t, err)
		if got.ProjectKey != "" || !slices.Equal(got.Environments, want) {
			t.Fatalf("retained repository still assigned, or not in %v: %+v", want, got)
		}
	}
	if _, err := db.Projects().Authority(ctx, "alpha"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("project lifetime survived deletion: %v", err)
	}
}
