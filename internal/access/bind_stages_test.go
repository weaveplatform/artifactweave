package access_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestUnitStagesBinding checks which stages a project sees through the
// published contract, the global ones and its own and never another
// project's, and which lifecycles hold them.
func TestUnitStagesBinding(t *testing.T) {
	st := inmem.New()
	ctx := t.Context()
	support.Seed(t, st)
	must(t, st.Projects().Create(ctx, model.Project{Key: "alpha", DisplayName: "Alpha"}))
	must(t, st.Projects().CreateEnvironment(ctx, model.Environment{
		ProjectKey: "alpha", Name: "alpha-QA", Category: accessapi.StageNone, Created: now, Modified: now,
	}))
	m, err := access.New(access.Deps{Store: st})
	must(t, err)
	want := accessapi.Stage{
		Name: "alpha-QA", ProjectKey: "alpha", Category: accessapi.StageNone, Created: now, Modified: now,
	}
	if got, err := m.API().Stages.Stage(ctx, "alpha", "ALPHA-qa"); err != nil || got != want {
		t.Errorf("Stage = %+v, %v; want %+v", got, err, want)
	}
	if got, err := m.API().Stages.Stage(ctx, "alpha", "prod"); err != nil ||
		got.Name != "PROD" || got.ProjectKey != "" || got.Category != accessapi.StageRelease {
		t.Errorf("Stage of a built-in one = %+v, %v", got, err)
	}
	if got, err := m.API().Stages.Lifecycle(ctx, "alpha"); err != nil || got.ProjectKey != "alpha" ||
		got.ReleaseStage != "PROD" || !slices.Equal(got.PromoteStages, []string{"DEV"}) {
		t.Errorf("Lifecycle = %+v, %v; want DEV then PROD", got, err)
	}
	must(t, st.Projects().PutLifecycle(ctx, "", []string{}))
	if got, err := m.API().Stages.Lifecycle(ctx, ""); err != nil || got.ProjectKey != "" || got.ReleaseStage != "PROD" || len(got.PromoteStages) != 0 {
		t.Errorf("the global Lifecycle set to empty = %+v, %v", got, err)
	}
	for _, c := range []struct {
		project, name string
		want          bool
	}{{"alpha", "dev", true}, {"alpha", "PROD", true}, {"alpha", "alpha-QA", false}, {"", "DEV", false}, {"", "prod", true}} {
		if in, err := m.API().Stages.InLifecycle(ctx, c.project, c.name); err != nil || in != c.want {
			t.Errorf("InLifecycle(%q, %q) = %v, %v; want %v", c.project, c.name, in, err, c.want)
		}
	}
	if got, err := m.API().Stages.Lifecycle(ctx, "nope"); !errors.Is(err, kernel.ErrNotFound) || got.ReleaseStage != "" {
		t.Errorf("Lifecycle of an unknown project = %+v, %v", got, err)
	}
	if in, err := m.API().Stages.InLifecycle(ctx, "nope", "PROD"); in || !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("InLifecycle of an unknown project = %v, %v", in, err)
	}
	for _, project := range []string{"", "beta"} {
		if got, err := m.API().Stages.Stage(ctx, project, "alpha-QA"); !errors.Is(err, kernel.ErrNotFound) || got != (accessapi.Stage{}) {
			t.Errorf("alpha-QA for %q = %+v, %v; want ErrNotFound", project, got, err)
		}
	}
}
