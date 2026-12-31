package stages_test

import (
	"errors"
	"slices"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/access/core/roles"
	"github.com/weaveplatform/artifactweave/internal/access/core/stages"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func promotes(l stages.Lifecycle) []string {
	var out []string
	for _, e := range l.Promote {
		out = append(out, e.Name)
	}
	return out
}

// TestUnitStagesContract checks what access/api.Stages answers from: the
// lifecycle of a project, of the installation and of no project, and which
// names each holds. TestUnitStagesBinding holds the binding to it.
func TestUnitStagesContract(t *testing.T) {
	s, _ := world(t)
	ctx := t.Context()
	for _, stage := range []struct{ project, name string }{{"", "QA"}, {"alpha", "alpha-QA"}} {
		_, err := s.Create(ctx, stage.project, stage.name, accessapi.StagePromote)
		must(t, err)
	}
	check := func(project string, want ...string) {
		t.Helper()
		l, err := s.Lifecycle(ctx, project)
		if err != nil || l.ProjectKey != project || l.Release.Name != "PROD" || !slices.Equal(promotes(l), want) {
			t.Fatalf("lifecycle of %q = %+v, %v; want %v", project, l, err, want)
		}
		for _, name := range []string{"DEV", "QA", "alpha-QA", "PROD", "nope"} {
			if in := name == "PROD" || slices.Contains(want, name); l.Has(name) != in {
				t.Errorf("the lifecycle of %q has %s: %v, want %v", project, name, l.Has(name), in)
			}
		}
		if !l.Has("prod") {
			t.Errorf("the lifecycle of %q tells prod from PROD", project)
		}
	}
	check("", "DEV")
	check("alpha", "DEV")

	set, err := s.SetLifecycle(ctx, "alpha", []string{"ALPHA-qa", "dev", "QA"})
	if err != nil || !slices.Equal(promotes(set), []string{"alpha-QA", "DEV", "QA"}) {
		t.Fatalf("set %v, %v", promotes(set), err)
	}
	check("alpha", "alpha-QA", "DEV", "QA")
	check("", "DEV")

	// Set to nothing is not the default.
	_, err = s.SetLifecycle(ctx, "", nil)
	must(t, err)
	check("")

	if _, err := s.Lifecycle(ctx, "nope"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the lifecycle of an unknown project = %v", err)
	}
	if _, err := s.SetLifecycle(ctx, "nope", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("setting the lifecycle of an unknown project = %v", err)
	}
}

func TestUnitSetLifecycleRefuses(t *testing.T) {
	s, _ := world(t)
	ctx := t.Context()
	for _, stage := range []struct {
		project, name string
		category      accessapi.StageCategory
	}{{"alpha", "alpha-QA", accessapi.StagePromote}, {"", "SANDBOX", accessapi.StageNone}} {
		_, err := s.Create(ctx, stage.project, stage.name, stage.category)
		must(t, err)
	}
	var (
		unknown  *stages.UnknownStageError
		category *stages.CategoryError
	)
	if _, err := s.SetLifecycle(ctx, "", []string{"DEV", "alpha-QA"}); !errors.As(err, &unknown) ||
		unknown.Name != "alpha-QA" || err.Error() != `lifecycle stage "alpha-QA": no such stage: store: not found` {
		t.Errorf("a project's stage in the global lifecycle = %v", err)
	}
	for name, want := range map[string]accessapi.StageCategory{"PROD": accessapi.StageRelease, "SANDBOX": accessapi.StageNone} {
		if _, err := s.SetLifecycle(ctx, "alpha", []string{name}); !errors.As(err, &category) ||
			category.Name != name || category.Category != want || err.Error() == "" {
			t.Errorf("a %s stage in a lifecycle = %v", want, err)
		}
	}
	if _, err := s.SetLifecycle(ctx, "alpha", []string{"alpha-QA", "ALPHA-QA"}); !errors.Is(err, stages.ErrRepeated) {
		t.Errorf("a stage listed twice = %v", err)
	}
	if l, err := s.Lifecycle(ctx, "alpha"); err != nil || !slices.Equal(promotes(l), []string{"DEV"}) {
		t.Errorf("a refused change left %v, %v", promotes(l), err)
	}
}

// TestUnitStageInLifecycleStays checks the three changes a lifecycle holds
// back, through the services the environment operations call too, and that
// taking the stage out frees it.
func TestUnitStageInLifecycleStays(t *testing.T) {
	s, _ := world(t)
	ctx := t.Context()
	for _, c := range []struct{ project, name, to string }{{"", "QA", "UAT"}, {"alpha", "alpha-QA", "alpha-UAT"}} {
		_, err := s.Create(ctx, c.project, c.name, accessapi.StagePromote)
		must(t, err)
		_, err = s.SetLifecycle(ctx, "alpha", []string{"DEV", c.name})
		must(t, err)
		_, update := s.Update(ctx, c.project, c.name, accessapi.StageNone)
		_, rename := s.Rename(ctx, c.project, c.name, c.to)
		for change, err := range map[string]error{
			"update": update, "rename": rename, "delete": s.Delete(ctx, c.project, c.name),
		} {
			var global *roles.InLifecycleError
			var own *project.InLifecycleError
			if !errors.As(err, &global) && !errors.As(err, &own) {
				t.Errorf("%s of %s in a lifecycle = %v", change, c.name, err)
			}
		}
		// Not a change of category.
		if _, err := s.Update(ctx, c.project, c.name, accessapi.StagePromote); err != nil {
			t.Errorf("%s given its own category = %v", c.name, err)
		}
		_, err = s.SetLifecycle(ctx, "alpha", nil)
		must(t, err)
		_, err = s.Update(ctx, c.project, c.name, accessapi.StageNone)
		must(t, err)
		_, err = s.Rename(ctx, c.project, c.name, c.to)
		must(t, err)
		must(t, s.Delete(ctx, c.project, c.to))
	}
}

// TestUnitStageLifecycles checks the projects a stage is shown in, the ones
// with a default lifecycle among them.
func TestUnitStageLifecycles(t *testing.T) {
	s, f := world(t)
	ctx := t.Context()
	for _, key := range []string{"gamma", "beta"} {
		must(t, f.Projects().Create(ctx, model.Project{Key: key, DisplayName: key}))
	}
	_, err := s.Create(ctx, "", "QA", accessapi.StagePromote)
	must(t, err)
	for key, names := range map[string][]string{"": {"QA"}, "beta": {"QA"}, "gamma": {"QA", "DEV"}} {
		_, err := s.SetLifecycle(ctx, key, names)
		must(t, err)
	}
	for _, c := range []struct {
		project, stage string
		want           []string
	}{
		{"", "DEV", []string{"alpha", "gamma"}},
		{"", "PROD", []string{"alpha", "beta", "gamma"}},
		{"", "QA", []string{"beta", "gamma"}},
		{"alpha", "DEV", []string{"alpha"}},
		{"alpha", "PROD", []string{"alpha"}},
		{"alpha", "QA", nil},
		{"beta", "DEV", nil},
		{"beta", "QA", []string{"beta"}},
	} {
		got, err := s.Stage(ctx, c.project, c.stage)
		if err != nil || !slices.Equal(got.Lifecycles, c.want) {
			t.Errorf("%s read for %q is in %v, %v; want %v", c.stage, c.project, got.Lifecycles, err, c.want)
		}
	}
}
