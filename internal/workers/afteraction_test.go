package workers

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
)

// TestUnitModuleAfterActions: the module subscribes the after-actions
// consumer and registers its work kind only with a sandbox; without a work
// queue it refuses to subscribe and binds no Workers contract.
func TestUnitModuleAfterActions(t *testing.T) {
	db := inmem.New()
	queue, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	bus, err := events.New(db, queue, events.Options{Origin: "origin"})
	if err != nil {
		t.Fatal(err)
	}
	repos := struct{ artifactsapi.Repositories }{}

	bare, err := New(Deps{Store: db, Compiler: compiler})
	if err != nil {
		t.Fatal(err)
	}
	if err := bare.Subscribe(bus); err != nil || bare.API().Workers != nil {
		t.Fatalf("without a sandbox: %v, %v", err, bare.API().Workers)
	}
	noQueue, err := New(Deps{Store: db, Compiler: compiler, Sandbox: &recordingSandbox{}, Repositories: repos})
	if err != nil {
		t.Fatal(err)
	}
	if err := noQueue.Subscribe(bus); !errors.Is(err, errNoQueue) || noQueue.API().Workers != nil {
		t.Fatalf("without a queue: %v, %v", err, noQueue.API().Workers)
	}

	m, err := New(Deps{Store: db, Compiler: compiler, Sandbox: &recordingSandbox{}, Work: queue, Repositories: repos})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Subscribe(bus); err != nil {
		t.Fatal(err)
	}
	if err := m.Subscribe(bus); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("a second subscription = %v", err)
	}
	if m.API().Workers == nil {
		t.Fatal("no Workers contract")
	}
	if err := m.RegisterWork(t.Context(), queue); err != nil {
		t.Fatal(err)
	}
	noop := func(context.Context, work.WorkItem) error { return nil }
	if err := queue.Handle(afteraction.Kind, noop); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("the after-action kind was not registered: %v", err)
	}

	// A queue whose after-action kind is taken refuses the registration.
	other, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Handle(afteraction.Kind, noop); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(t.Context(), other); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("a taken after-action kind = %v", err)
	}
}
