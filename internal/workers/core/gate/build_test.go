package gate

import (
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// TestUnitGateBuildInfoSave: every enabled BEFORE_BUILD_INFO_SAVE worker
// runs for every published build, in key order; a filter, which the
// action accepts, is ignored [I] (HOOK-07).
func TestUnitGateBuildInfoSave(t *testing.T) {
	st := newStore()
	buildInfo := func(w *model.Worker) { w.Action = artapi.ActionBeforeBuildInfoSave }
	save(t, st, "b-unfiltered", model.WorkerFilter{}, buildInfo)
	save(t, st, "a-elsewhere", model.WorkerFilter{Present: true, RepoKeys: []string{"libs-release"}, IncludePatterns: []string{"**/*.jar"}}, buildInfo)
	runner := &fakeRunner{}
	g := New(Deps{Store: st, Runner: runner})
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !g.Wants(artapi.ActionBeforeBuildInfoSave, "artifactory-build-info", "") ||
		!g.Wants(artapi.ActionBeforeBuildInfoSave, "pay-build-info", "") {
		t.Fatal("Wants honours a build-info worker's filter")
	}
	if _, err := g.Before(t.Context(), artapi.GateRequest{
		Action: artapi.ActionBeforeBuildInfoSave, RepoKey: "pay-build-info", Principal: kernel.Principal{Name: "ci"},
		Payload: artapi.BuildInfoPayload{Build: &artapi.DetailedBuildRun{Name: "app"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(runner.ran, ","); got != "a-elsewhere,b-unfiltered" {
		t.Fatalf("ran %q", got)
	}
}
