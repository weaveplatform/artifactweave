package stages_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/access/core/roles"
	"github.com/weaveplatform/artifactweave/internal/access/core/stages"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

var errBoom = errors.New("boom")

// failing is a store and its repositories in which the named call fails.
type failing struct {
	*inmem.Store
	call string
}

func (f *failing) err(call string) error {
	if f.call == call {
		return errBoom
	}
	return nil
}

func (f *failing) Projects() port.ProjectStore {
	return failingProjects{ProjectStore: f.Store.Projects(), f: f}
}

type failingProjects struct {
	port.ProjectStore
	f *failing
}

func (p failingProjects) Environments(ctx context.Context, key string) ([]model.Environment, error) {
	if err := p.f.err("Environments"); err != nil {
		return nil, err
	}
	return p.ProjectStore.Environments(ctx, key) //nolint:wrapcheck // test double
}

func (p failingProjects) Get(ctx context.Context, key string) (model.Project, error) {
	if err := p.f.err("Get"); err != nil {
		return model.Project{}, err
	}
	return p.ProjectStore.Get(ctx, key) //nolint:wrapcheck // test double
}

func (p failingProjects) List(ctx context.Context) ([]model.Project, error) {
	if err := p.f.err("Projects.List"); err != nil {
		return nil, err
	}
	return p.ProjectStore.List(ctx) //nolint:wrapcheck // test double
}

func (p failingProjects) Lifecycle(ctx context.Context, key string) ([]string, bool, error) {
	if err := p.f.err("Lifecycle"); err != nil {
		return nil, false, err
	}
	return p.ProjectStore.Lifecycle(ctx, key) //nolint:wrapcheck // test double
}

func (p failingProjects) PutLifecycle(ctx context.Context, key string, names []string) error {
	if err := p.f.err("PutLifecycle"); err != nil {
		return err
	}
	return p.ProjectStore.PutLifecycle(ctx, key, names) //nolint:wrapcheck // test double
}

func (p failingProjects) StoredLifecycles(ctx context.Context) ([]string, error) {
	if err := p.f.err("StoredLifecycles"); err != nil {
		return nil, err
	}
	return p.ProjectStore.StoredLifecycles(ctx) //nolint:wrapcheck // test double
}

func (p failingProjects) LifecyclesNaming(ctx context.Context, stage string) ([]string, error) {
	if err := p.f.err("LifecyclesNaming"); err != nil {
		return nil, err
	}
	return p.ProjectStore.LifecyclesNaming(ctx, stage) //nolint:wrapcheck // test double
}

func (p failingProjects) UpdateEnvironment(ctx context.Context, e model.Environment) error {
	if err := p.f.err("UpdateEnvironment"); err != nil {
		return err
	}
	return p.ProjectStore.UpdateEnvironment(ctx, e) //nolint:wrapcheck // test double
}

type failingRepositories struct {
	artifactsapi.Repositories
	f *failing
}

func (r failingRepositories) List(ctx context.Context, filter artifactsapi.RepoFilter) ([]repo.Config, error) {
	if err := r.f.err("List"); err != nil {
		return nil, err
	}
	return r.Repositories.List(ctx, filter) //nolint:wrapcheck // test double
}

// world is a service over a seeded store with the project alpha.
func world(t *testing.T) (stages.Service, *failing) {
	t.Helper()
	db := inmem.New()
	support.Seed(t, db)
	must(t, db.Projects().Create(t.Context(), model.Project{Key: "alpha", DisplayName: "Alpha"}))
	f := &failing{Store: db}
	return stages.Service{
		Store: f, Repositories: failingRepositories{Repositories: support.Repositories(db), f: f},
	}, f
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func names(all []stages.Stage) []string {
	var out []string
	for _, s := range all {
		out = append(out, s.Name)
	}
	return out
}

func TestUnitStagesLifecycle(t *testing.T) {
	s, f := world(t)
	ctx := t.Context()
	qa, err := s.Create(ctx, "", "QA", accessapi.StageNone)
	must(t, err)
	if qa.Category != accessapi.StageNone || qa.Created.IsZero() || !qa.Created.Equal(qa.Modified) {
		t.Fatalf("created %+v", qa)
	}
	_, err = s.Create(ctx, "alpha", "alpha-QA", accessapi.StagePromote)
	must(t, err)
	must(t, f.Repos().Create(ctx, *repo.Defaults(&repo.Config{
		Key: "alpha-local", Class: repo.Local, PackageType: repo.Generic, ProjectKey: "alpha", Environments: []string{"alpha-QA"},
	})))

	for _, c := range []struct {
		project string
		filter  stages.Filter
		want    []string
	}{
		{"", stages.Filter{}, []string{"DEV", "PROD", "QA"}},
		{"alpha", stages.Filter{}, []string{"DEV", "PROD", "QA", "alpha-QA"}},
		{"alpha", stages.Filter{ProjectOnly: true}, []string{"alpha-QA"}},
		{"alpha", stages.Filter{GlobalOnly: true}, []string{"DEV", "PROD", "QA"}},
		{"alpha", stages.Filter{Category: accessapi.StagePromote}, []string{"DEV", "alpha-QA"}},
		{"", stages.Filter{ProjectOnly: true}, nil},
	} {
		all, err := s.List(ctx, c.project, c.filter)
		if err != nil || !slices.Equal(names(all), c.want) {
			t.Errorf("list %q %+v = %v, %v; want %v", c.project, c.filter, names(all), err, c.want)
		}
	}
	own, err := s.Stage(ctx, "alpha", "ALPHA-qa")
	if err != nil || own.ProjectKey != "alpha" || !slices.Equal(own.Repositories, []string{"alpha-local"}) {
		t.Fatalf("alpha-QA reads %+v, %v", own, err)
	}

	changed, err := s.Update(ctx, "", "qa", accessapi.StagePromote)
	if err != nil || changed.Category != accessapi.StagePromote || !changed.Modified.After(qa.Modified) || !changed.Created.Equal(qa.Created) {
		t.Fatalf("changed %+v to %+v, %v", qa, changed, err)
	}
	same, err := s.Update(ctx, "", "QA", "")
	if err != nil || !same.Modified.Equal(changed.Modified) {
		t.Fatalf("an update of nothing gave %+v, %v", same, err)
	}

	to, err := s.Rename(ctx, "", "QA", "UAT")
	must(t, err)
	renamed, err := s.Stage(ctx, "", "UAT")
	if err != nil || to != "UAT" || !renamed.Modified.After(changed.Modified) {
		t.Fatalf("renamed to %q %+v, %v", to, renamed, err)
	}
	_, err = s.Rename(ctx, "alpha", "alpha-QA", "alpha-UAT")
	must(t, err)
	var used *project.InUseError
	if err := s.Delete(ctx, "alpha", "alpha-UAT"); !errors.As(err, &used) || used.Repository != "alpha-local" {
		t.Fatalf("deleted a stage in use: %v", err)
	}
	must(t, s.Delete(ctx, "", "UAT"))
	if _, err := s.Stage(ctx, "", "UAT"); !errors.Is(err, stages.ErrNotFound) || !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a deleted stage reads %v", err)
	}
}

// TestUnitStagesRefuse checks what a caller of one scope cannot reach: a
// project administrator passes the project's key, so a global stage must be
// out of reach of every change made through it.
func TestUnitStagesRefuse(t *testing.T) {
	s, _ := world(t)
	ctx := t.Context()
	_, err := s.Create(ctx, "", "QA", accessapi.StagePromote)
	must(t, err)
	changes := func(projectKey, name string) map[string]error {
		_, update := s.Update(ctx, projectKey, name, accessapi.StageNone)
		_, rename := s.Rename(ctx, projectKey, name, "alpha-NEW")
		return map[string]error{
			"update": update, "rename": rename, "delete": s.Delete(ctx, projectKey, name),
		}
	}
	for _, c := range []struct {
		project, name string
		want          error
	}{
		{"alpha", "QA", stages.ErrNotFound},
		{"alpha", "nope", stages.ErrNotFound},
		{"", "nope", stages.ErrNotFound},
		{"", "dev", stages.ErrBuiltin},
		{"alpha", "PROD", stages.ErrBuiltin},
	} {
		for change, err := range changes(c.project, c.name) {
			if !errors.Is(err, c.want) {
				t.Errorf("%s of %q in %q = %v, want %v", change, c.name, c.project, err, c.want)
			}
		}
	}
	if _, err := s.Create(ctx, "", "qa", accessapi.StagePromote); !errors.Is(err, roles.ErrConflict) {
		t.Errorf("a taken name = %v", err)
	}
	if _, err := s.Create(ctx, "alpha", "QA2", accessapi.StagePromote); !errors.Is(err, project.ErrInvalid) {
		t.Errorf("a name without the prefix = %v", err)
	}
	var limit *roles.LimitError
	s.GlobalLimit = 3
	if _, err := s.Create(ctx, "", "UAT", accessapi.StagePromote); !errors.As(err, &limit) || limit.Limit != 3 {
		t.Errorf("one stage too many = %v", err)
	}
}

// TestUnitStagesStoreFailures fails each store call an operation makes; none
// may read as an absent stage or leave half a change behind.
func TestUnitStagesStoreFailures(t *testing.T) {
	ctx := t.Context()
	list := func(s stages.Service) error { _, err := s.List(ctx, "alpha", stages.Filter{}); return err }
	stage := func(s stages.Service) error { _, err := s.Stage(ctx, "", "QA"); return err }
	create := func(s stages.Service) error { _, err := s.Create(ctx, "", "NEW", accessapi.StageNone); return err }
	update := func(s stages.Service) error { _, err := s.Update(ctx, "", "QA", accessapi.StageNone); return err }
	remove := func(s stages.Service) error { return s.Delete(ctx, "", "QA") }
	dev := func(s stages.Service) error { _, err := s.Stage(ctx, "", "DEV"); return err }
	lifecycle := func(s stages.Service) error { _, err := s.Lifecycle(ctx, "alpha"); return err }
	set := func(s stages.Service) error { _, err := s.SetLifecycle(ctx, "alpha", []string{"QA"}); return err }
	for _, c := range []struct {
		call string
		op   func(stages.Service) error
	}{
		{"Environments", list},
		{"List", list},
		{"Environments", stage},
		{"List", stage},
		{"Environments", create},
		{"UpdateEnvironment", create},
		{"List", create},
		{"Environments", update},
		{"UpdateEnvironment", update},
		{"List", remove},
		{"LifecyclesNaming", update},
		{"LifecyclesNaming", dev},
		{"StoredLifecycles", dev},
		{"Projects.List", dev},
		{"Lifecycle", list},
		{"Get", lifecycle},
		{"Lifecycle", lifecycle},
		{"Environments", lifecycle},
		{"Get", set},
		{"Environments", set},
		{"PutLifecycle", set},
	} {
		s, f := world(t)
		_, err := s.Create(ctx, "", "QA", accessapi.StagePromote)
		must(t, err)
		f.call = c.call
		if err := c.op(s); !errors.Is(err, errBoom) || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("failing %s = %v, want the store's failure", c.call, err)
		}
		f.call = ""
		all, err := s.List(ctx, "", stages.Filter{})
		if err != nil || !slices.Equal(names(all), []string{"DEV", "PROD", "QA"}) ||
			all[2].Category != accessapi.StagePromote || len(all[2].Lifecycles) != 0 {
			t.Errorf("after failing %s the stages are %+v, %v", c.call, all, err)
		}
	}
}

// TestUnitStagesUnknownTimes checks the times of stages that have none
// stored, and that a store without a seed time says so rather than answering
// that there is no such stage.
func TestUnitStagesUnknownTimes(t *testing.T) {
	s, f := world(t)
	ctx := t.Context()
	must(t, f.Store.Projects().CreateEnvironment(ctx, model.Environment{Name: "OLD"}))
	seeded, err := authn.SeededAt(ctx, f)
	must(t, err)
	for _, name := range []string{"DEV", "PROD", "OLD"} {
		e, err := s.Find(ctx, "", name)
		if err != nil || !e.Created.Equal(seeded) || !e.Modified.Equal(seeded) {
			t.Errorf("%s = %+v, %v; want the seed time %s", name, e, err, seeded.Format(time.RFC3339Nano))
		}
	}
	unseeded := stages.Service{Store: inmem.New()}
	if _, err := unseeded.Find(ctx, "", "DEV"); !errors.Is(err, kernel.ErrStore) || errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a store never seeded = %v", err)
	}
}
