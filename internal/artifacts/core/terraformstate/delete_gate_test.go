package terraformstate_test

import (
	"context"
	"errors"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// workspaceGate answers every BEFORE_DELETE with decision and counts the
// calls.
type workspaceGate struct {
	decision artapi.GateDecision
	calls    int
}

func (g *workspaceGate) Wants(action, _, _ string) bool { return action == artapi.ActionBeforeDelete }

func (g *workspaceGate) Before(context.Context, artapi.GateRequest) (artapi.GateDecision, error) {
	g.calls++
	return g.decision, nil
}

// A workspace's delete asks BEFORE_DELETE before its transaction (HOOK-04):
// a refusal keeps the workspace, a proceed deletes it.
func TestAccDeleteWorkspaceAsksTheDeleteGate(t *testing.T) {
	eachStore(t, func(t *testing.T, w *world) {
		w.workspace(w.c, "app")
		g := &workspaceGate{decision: artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "keep", Worker: "w"}}
		w.items.Gate = g
		if err := w.svc.DeleteWorkspace(w.ctx, w.c, "app", "alice"); !errors.Is(err, kernel.ErrForbidden) || g.calls == 0 {
			t.Fatalf("a refused delete: %v, %d calls", err, g.calls)
		}
		if _, err := w.svc.CreateWorkspace(w.ctx, w.c, "app", "1.16.6", "alice"); err == nil {
			t.Fatal("a refused delete removed the workspace")
		}
		g.decision = artapi.GateDecision{}
		if err := w.svc.DeleteWorkspace(w.ctx, w.c, "app", "alice"); err != nil {
			t.Fatal(err)
		}
		w.workspace(w.c, "app")
	})
}
