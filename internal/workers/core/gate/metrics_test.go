package gate

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

func TestUnitMetricsCountFinalGateDecision(t *testing.T) {
	tel := observetest.New(t)
	st := newStore()
	runner := &fakeRunner{answers: map[string]func() (model.Outcome, error){}}
	g := New(Deps{Store: st, Runner: runner, Meters: tel.Meters()})
	req := download("libs", "x.jar", repo.Local)
	if _, err := g.Before(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	filter := model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}
	save(t, st, "a", filter)
	save(t, st, "b", filter)
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"proceed", "warn", "stop", "error"} {
		switch want {
		case "warn":
			runner.answers["a"] = func() (model.Outcome, error) { return model.Outcome{Decision: model.Warn}, nil }
		case "stop":
			runner.answers["b"] = func() (model.Outcome, error) { return model.Outcome{Decision: model.Stop}, nil }
		case "error":
			req.Payload = make(chan int)
		}
		if _, err := g.Before(t.Context(), req); (err != nil) != (want == "error") {
			t.Fatalf("%s: %v", want, err)
		}
	}
	f := observetest.Collect(t, tel)
	for _, decision := range []string{"proceed", "warn", "stop", "error"} {
		f.CheckValue(t, "artifactweave_workers_before_action_duration_seconds_count", map[string]string{"action": req.Action, "decision": decision}, 1)
	}
}
