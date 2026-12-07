package registry_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

// pushGate answers each action with its decision and records the calls.
type pushGate struct {
	mu     sync.Mutex
	decide map[string]artapi.GateDecision
	asked  []string
}

func (g *pushGate) Wants(action, _, _ string) bool { _, ok := g.decide[action]; return ok }

func (g *pushGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, req.Action+" "+req.Path)
	return g.decide[req.Action], nil
}

// A manifest push asks BEFORE_UPLOAD once and BEFORE_CREATE for the
// manifest file of each folder it is stored in, before its transaction,
// on every store (HOOK-03); the files the push links beside it are the
// push's own and ask nothing. A refusal stores nothing.
func TestAccPushAsksTheItemGates(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		w.upload(imageConfig, layerA)
		body, digest := manifestOf(layerA)
		refuse := artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "no pushes", Worker: "w"}
		g := &pushGate{decide: map[string]artapi.GateDecision{artapi.ActionBeforeCreate: refuse}}
		w.svc.Gate = g
		err := w.push(body, digest, "v1")
		var refusal *artapi.GateRefusal
		if !errors.As(err, &refusal) || refusal.Action != artapi.ActionBeforeCreate {
			t.Fatalf("refused push: %v", err)
		}
		if w.exists("app/v1/manifest.json") {
			t.Fatal("a refused push stored its manifest")
		}
		g.decide = map[string]artapi.GateDecision{artapi.ActionBeforeUpload: {}, artapi.ActionBeforeCreate: {}}
		g.asked = nil
		if err := w.push(body, digest, layout.DigestFolder(digest), "v1"); err != nil {
			t.Fatal(err)
		}
		want := "BEFORE_UPLOAD app/" + layout.DigestFolder(digest) + "/manifest.json," +
			"BEFORE_CREATE app/" + layout.DigestFolder(digest) + "/manifest.json," +
			"BEFORE_CREATE app/v1/manifest.json"
		if got := strings.Join(g.asked, ","); got != want {
			t.Fatalf("asked %s", got)
		}
	})
}
