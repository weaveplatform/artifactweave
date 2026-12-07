package execute

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// TestUnitEngineSetActive: the sandbox is inactive with no enabled worker,
// becomes active when the first is enabled, and inactive again when the
// last is disabled or deleted; changes that move nothing call nothing.
func TestUnitEngineSetActive(t *testing.T) {
	ctx := t.Context()
	store := wrkinmem.New(memtx.New())
	sb := &fakeSandbox{}
	a := &Activation{Store: store, Sandbox: sb}
	ws := store.Workers()
	change := func(before, after *model.Worker) {
		t.Helper()
		switch {
		case after == nil:
			if err := ws.Delete(ctx, before.Key); err != nil {
				t.Fatal(err)
			}
		case before == nil:
			if err := ws.Create(ctx, *after); err != nil {
				t.Fatal(err)
			}
		default:
			if err := ws.Update(ctx, *after); err != nil {
				t.Fatal(err)
			}
		}
		a.Observe(ctx, before, after)
	}
	if err := a.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	w1 := model.Worker{Key: "w1", Action: "GENERIC_EVENT"}
	change(nil, &w1) // disabled: still none enabled
	on := w1
	on.Enabled = true
	change(&w1, &on) // the first enabled
	w2 := model.Worker{Key: "w2", Action: "GENERIC_EVENT", Enabled: true}
	change(nil, &w2) // a second: no change
	desc := w2
	desc.Description = "x"
	change(&w2, &desc) // enabled unchanged: not even counted
	change(&on, &w1)   // one left enabled
	change(&desc, nil) // the last deleted
	change(&w1, &on)   // enabled again
	off := on
	off.Enabled = false
	change(&on, &off) // the last disabled
	if want := []bool{false, true, false, true, false}; !slices.Equal(sb.active, want) {
		t.Fatalf("SetActive calls %v, want %v", sb.active, want)
	}
	// A store that cannot list is logged, not fatal.
	var logs bytes.Buffer
	a = &Activation{Store: brokenStore{store}, Sandbox: sb, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	if err := a.Sync(ctx); !errors.Is(err, errBroken) {
		t.Fatalf("Sync = %v", err)
	}
	a.Observe(context.Background(), nil, &w1)
	if !strings.Contains(logs.String(), "activation not updated") {
		t.Fatalf("not logged: %s", logs.String())
	}
}
