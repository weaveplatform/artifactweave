package trash_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/trash"
)

// createGate refuses BEFORE_CREATE of one path and records the paths it
// was asked about.
type createGate struct {
	mu     sync.Mutex
	refuse string
	asked  []string
}

func (g *createGate) Wants(action, _, _ string) bool { return action == artapi.ActionBeforeCreate }

func (g *createGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, req.RepoKey+"/"+req.Path)
	if req.Path == g.refuse {
		return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "stays trashed", Worker: "w"}, nil
	}
	return artapi.GateDecision{}, nil
}

// A restore asks BEFORE_CREATE about every item at its destination before
// any batch's transaction (HOOK-03): a refusal of one restores nothing,
// whatever batch it falls in, and a restore it lets through asks about
// each item once.
func TestUnitRestoreAsksBeforeCreate(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	for _, p := range []string{"a/1.txt", "a/2.txt", "a/3.txt"} {
		w.deploy(t, w.libs, p, p, nil)
	}
	w.remove(t, w.libs, "a")
	g := &createGate{refuse: "a/3.txt"}
	w.items.Gate = g
	_, err := w.trash.Restore(ctx, "libs", "a", trash.Destination{Repo: w.libs}, "bob", nil)
	var refusal *artapi.GateRefusal
	if !errors.As(err, &refusal) || refusal.Message != "stays trashed" {
		t.Fatalf("restore: %v", err)
	}
	if w.exists(w.libs, "a") || w.exists(w.libs, "a/1.txt") {
		t.Fatal("a refused restore restored an item")
	}
	g.refuse, g.asked = "", nil
	n, err := w.trash.Restore(ctx, "libs", "a", trash.Destination{Repo: w.other}, "bob", nil)
	if err != nil || n != 4 {
		t.Fatalf("restored %d, %v", n, err)
	}
	if got := strings.Join(g.asked, ","); got != "other/a,other/a/1.txt,other/a/2.txt,other/a/3.txt" {
		t.Fatalf("asked %s", got)
	}
}
