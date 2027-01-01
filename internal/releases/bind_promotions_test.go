package releases

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
)

// TestUnitPromotionsBinding: the promotion service is built only over the
// release bundle v2 service, the stages and the repositories, and without
// any one of them the Lifecycle partial has none, so the promotion
// operations answer 501 rather than fail on a nil port. Its promoter is the
// one the queue runs, with the copy that finishes a draft. RegisterWork
// registers the placing of a promotion's files only for a module that can
// promote, and reports a queue that already has the kind.
func TestUnitPromotionsBinding(t *testing.T) {
	db := inmem.New()
	newQueue := func() *work.Queue {
		t.Helper()
		queue, err := work.New(db, work.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return queue
	}
	nothing := func(context.Context, work.WorkItem) error { return nil }
	queue := newQueue()
	access := accesstest.New(t).API()
	full := func() Deps {
		return Deps{
			Store: db, Access: access, BundleSources: noSources{}, BundleItems: noItems{},
			BundleRepositories: noStoring{}, Repositories: noRepositories{}, Work: queue, InstanceID: "jfrt@test",
		}
	}
	build := func(d Deps) *Module {
		t.Helper()
		m, err := New(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	m := build(full())
	svc := m.promotions()
	if svc == nil || svc.Store == nil || svc.Items == nil || svc.Stages == nil || svc.Repositories == nil ||
		svc.Finalizer == nil || svc.Work == nil || svc.Signer.Keys == nil || svc.InstanceID != "jfrt@test" {
		t.Fatalf("the service is %+v", svc)
	}
	if p := svc.Promoter; p.Store == nil || p.Items == nil || p.Stages == nil || p.Repositories == nil || p.Snapshot == nil {
		t.Fatalf("the promoter is %+v", p)
	}
	if _, _, l := m.HTTP(); l.Promotions == nil {
		t.Fatalf("the Lifecycle partial is %+v", l)
	}
	// The delete of a version takes its promotions with it, and the
	// artifacts module is told which files they hold.
	if d := m.deleter(); d.Promotions == nil {
		t.Fatalf("the deleter of a module that promotes is %+v", d)
	}
	if p, ok := m.Protector().(lifecycle.Protector); !ok || p.Store == nil || p.Items == nil {
		t.Fatalf("the protector is %+v", m.Protector())
	}
	var none *Module
	if none.Protector() != nil {
		t.Fatal("no module has a protector")
	}

	for name, strip := range map[string]func(*Deps){
		"the stages":               func(d *Deps) { d.Access.Stages = nil },
		"the repositories":         func(d *Deps) { d.Repositories = nil },
		"the content writes":       func(d *Deps) { d.BundleItems = nil },
		"the key pairs":            func(d *Deps) { d.Access.Keys = nil },
		"the storing repositories": func(d *Deps) { d.BundleRepositories = nil },
		"the work queue":           func(d *Deps) { d.Work = nil },
	} {
		d := full()
		strip(&d)
		m := build(d)
		if m.promotions() != nil {
			t.Errorf("a service is built without %s", name)
		}
		if _, _, l := m.HTTP(); l.Promotions != nil {
			t.Errorf("the Lifecycle partial has a promotion service without %s", name)
		}
		// Only the content writes decide what removes a deleted version's
		// promotions, and the protector: what was promoted before is still
		// there in a module that can promote no more.
		if got := m.deleter().Promotions != nil; got != (d.BundleItems != nil) {
			t.Errorf("without %s the deleter removes promotions: %v", name, got)
		}
		if got := m.Protector() != nil; got != (d.BundleItems != nil) {
			t.Errorf("without %s the module has a protector: %v", name, got)
		}
	}

	if err := m.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	if err := queue.Handle(lifecycle.PromoteKind, nothing); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("the placing of a promotion's files is not registered: %v", err)
	}
	taken := newQueue()
	if err := taken.Handle(lifecycle.PromoteKind, nothing); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(taken); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("RegisterWork on a queue that has the kind = %v", err)
	}

	// A module that cannot promote registers nothing for the kind.
	for name, strip := range map[string]func(*Deps){
		"the stages":       func(d *Deps) { d.Access.Stages = nil },
		"the repositories": func(d *Deps) { d.Repositories = nil },
	} {
		d := full()
		strip(&d)
		free := newQueue()
		if err := build(d).RegisterWork(free); err != nil {
			t.Fatalf("RegisterWork without %s: %v", name, err)
		}
		if err := free.Handle(lifecycle.PromoteKind, nothing); err != nil {
			t.Errorf("the kind is registered without %s: %v", name, err)
		}
	}
}
