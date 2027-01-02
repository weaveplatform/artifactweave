package releases

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
)

type noSources struct{ artifactsapi.BundleSources }

type noStoring struct {
	artifactsapi.ReleaseBundleRepositories
}

// TestUnitBundlesV2Binding: the release bundle v2 service is built only
// with the key pairs, the source reads, the content writes, the storing
// repositories and the work queue, and without any one of them the
// Lifecycle partial has none, so the create and the status read answer 501
// rather than fail on a nil port, and no version reader is published. The signer takes the store's own probe
// for a transaction when the store has one. RegisterWork registers the
// copy of a version's files, and reports a queue that already has it.
func TestUnitBundlesV2Binding(t *testing.T) {
	db := inmem.New()
	queue, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	access := accesstest.New(t).API()
	full := func() Deps {
		return Deps{
			Store: db, Access: access, BundleSources: noSources{}, BundleItems: noItems{},
			BundleRepositories: noStoring{}, Work: queue, InstanceID: "jfrt@test",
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
	svc := m.bundlesV2()
	if svc == nil || svc.Store == nil || svc.Sources == nil || svc.Items == nil || svc.Storing == nil || svc.Work == nil ||
		svc.Signer.Keys == nil || svc.Signer.Ensurer == nil || svc.InstanceID != "jfrt@test" || svc.Snapshot.Items == nil {
		t.Fatalf("the service is %+v", svc)
	}
	if svc.Repositories != nil {
		t.Fatal("the service reads repositories the module was not given")
	}
	if m.API().Versions == nil {
		t.Fatal("the module publishes no version reader")
	}
	if _, _, l := m.HTTP(); l.Bundles == nil || l.Items == nil {
		t.Fatalf("the Lifecycle partial is %+v", l)
	}
	if svc.Signer.InTx == nil || svc.Signer.InTx(t.Context()) {
		t.Fatal("the signer has no probe for a transaction, or sees one outside any")
	}
	if err := db.Tx(t.Context(), func(ctx context.Context) error {
		if !svc.Signer.InTx(ctx) {
			t.Error("the signer does not see the store's transaction")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	withRepositories := full()
	withRepositories.Repositories = noRepositories{}
	if svc := build(withRepositories).bundlesV2(); svc == nil || svc.Repositories == nil {
		t.Fatalf("the service with repositories is %+v", svc)
	}

	for name, strip := range map[string]func(*Deps){
		"the key pairs":            func(d *Deps) { d.Access.Keys = nil },
		"the source reads":         func(d *Deps) { d.BundleSources = nil },
		"the content writes":       func(d *Deps) { d.BundleItems = nil },
		"the storing repositories": func(d *Deps) { d.BundleRepositories = nil },
		"the work queue":           func(d *Deps) { d.Work = nil },
	} {
		d := full()
		strip(&d)
		m := build(d)
		if m.API().Versions != nil {
			t.Errorf("a version reader is published without %s", name)
		}
		if m.bundlesV2() != nil {
			t.Errorf("a service is built without %s", name)
		}
		if _, _, l := m.HTTP(); l.Bundles != nil {
			t.Errorf("the Lifecycle partial has a service without %s", name)
		}
	}

	// A store without the probe: the signer cannot tell, and does not try. The
	// wrapper hides the probe and keeps the readers, which the module takes
	// when it is built.
	bare := full()
	bare.Store = nothingStore{Store: db}
	if s := build(bare).signer(); s.InTx != nil || s.Keys == nil {
		t.Fatalf("the signer over a store without a probe is %+v", s)
	}

	if err := m.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	if err := queue.Handle(bundlev2.SnapshotKind, func(context.Context, work.WorkItem) error { return nil }); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("the copy of a version's files is not registered: %v", err)
	}
	taken, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := taken.Handle(bundlev2.SnapshotKind, func(context.Context, work.WorkItem) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(taken); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("RegisterWork on a queue that has the kind = %v", err)
	}
}
