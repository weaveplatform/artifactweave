package bundlev2

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// versionEvents is what s holds of the release_bundle_v2 domain, each as
// "<name>/<version> <what happened>", in order.
func versionEvents(t *testing.T, s port.Store) []string {
	t.Helper()
	var out []string
	for _, e := range storetest.ModuleEvents(t, s) {
		var p releasesapi.BundleV2Event
		must(t, json.Unmarshal(e.Payload, &p))
		out = append(out, p.Name+"/"+p.ReleaseVersion+" "+strings.TrimPrefix(e.Topic, "release_bundle_v2.release_bundle_v2_"))
	}
	return out
}

func (w *createWorld) announced(t *testing.T, step string, want ...string) {
	t.Helper()
	if got := versionEvents(t, w.store.Store); !slices.Equal(got, want) {
		t.Fatalf("%s: the events are %q, want %q", step, got, want)
	}
}

// TestUnitReleaseBundleV2Events: a create announces its start and its
// completion, and one left FAILED that alone. A draft is announced when it
// is made final. A delete and a restore announce nothing, whether the
// restore ends COMPLETED or FAILED, and nor does a write that fails.
func TestUnitReleaseBundleV2Events(t *testing.T) {
	ctx := caller(t)
	w, k := newDeleteWorld(t)
	want := []string{"app/1.0.0 started", "app/1.0.0 completed"}
	w.announced(t, "a create", want...)

	missing := artifacts("2.0.0", "libs-local/none.txt")
	if _, err := w.svc.Create(ctx, missing); err == nil || w.version(t, missing.Key).Status != model.VersionFailed {
		t.Fatalf("a create from a file that is missing = %v", err)
	}
	want = append(want, "app/2.0.0 failed")
	w.announced(t, "a create that fails", want...)
	if _, err := w.svc.Create(ctx, missing); err == nil {
		t.Fatal("a second create of a FAILED version passed")
	}
	w.announced(t, "a create refused for the version there", want...)

	draft := w.draft(t, "3.0.0", "libs-local/app/a.txt")
	must(t, w.svc.Snapshot.Run(ctx, draft))
	w.announced(t, "a draft whose files are copied", want...)
	_, err := w.svc.Finalize(ctx, draft, "")
	must(t, err)
	must(t, w.svc.Snapshot.Run(ctx, draft))
	want = append(want, "app/3.0.0 started", "app/3.0.0 completed")
	w.announced(t, "a finalize", want...)

	must(t, w.svc.DeleteVersion(ctx, k, true))
	_, err = w.svc.Restore(ctx, k)
	must(t, err)
	w.announced(t, "a delete and a restore", want...)

	// The content of a restored version is lost: it ends FAILED, silently.
	must(t, w.svc.DeleteVersion(ctx, k, true))
	w.items.gone = map[string]bool{}
	for _, f := range w.deleted(t, k).Files {
		w.items.gone[f.SHA256] = true
	}
	if _, err := w.svc.Restore(ctx, k); err == nil || w.version(t, k).Status != model.VersionFailed {
		t.Fatalf("a restore whose content is lost = %v, %s", err, w.version(t, k).Status)
	}
	w.announced(t, "a restore that fails", want...)

	w = newCreateWorld(t)
	w.work.err = errFault
	if _, err := w.svc.Create(ctx, artifacts("1.0.0", "libs-local/app/a.txt")); !errors.Is(err, errFault) {
		t.Fatalf("a create that cannot be queued = %v", err)
	}
	w.announced(t, "a create that is rolled back")
}

// TestUnitReleaseBundleV2WorkFailureEvent: a version whose copy fails for
// good announces it once, as its creator's; a draft's failure, and an
// attempt that is tried again, announce nothing.
func TestUnitReleaseBundleV2WorkFailureEvent(t *testing.T) {
	ctx := t.Context()
	broken := func(status model.VersionStatus) *snapshotWorld {
		w := newSnapshotWorld(t)
		v := w.version(t)
		v.Status, v.CreatedBy = status, "alice"
		must(t, w.store.Store.Versions().Update(ctx, v))
		w.store.fail["List"] = 1
		return w
	}
	w := broken(model.VersionStarted)
	if err := w.snap.Handle(ctx, w.item(false)); !errors.Is(err, errFault) || len(versionEvents(t, w.store.Store)) != 0 {
		t.Fatalf("an attempt with others left = %v, events %q", err, versionEvents(t, w.store.Store))
	}
	w = broken(model.VersionStarted)
	if err := w.snap.Handle(ctx, w.item(true)); !errors.Is(err, errFault) {
		t.Fatalf("the final attempt = %v", err)
	}
	all := storetest.ModuleEvents(t, w.store.Store)
	if len(all) != 1 || all[0].Topic != releasesapi.ReleaseBundleV2Failed || all[0].Key != "release_bundle_v2:"+w.key.String() {
		t.Fatalf("the final attempt announced %+v", all)
	}
	var p releasesapi.BundleV2Event
	must(t, json.Unmarshal(all[0].Payload, &p))
	if p.Actor.Name != "alice" || p.RepositoryKey != w.key.Repository || !p.Created.Equal(createdAt) || p.Stage != "" {
		t.Fatalf("the payload is %+v", p)
	}
	must(t, ignorePermanent(w.snap.Handle(ctx, w.item(true))))
	if got := versionEvents(t, w.store.Store); len(got) != 1 {
		t.Fatalf("a run for a FAILED version announced %q", got)
	}

	w = broken(model.VersionDraft)
	if err := w.snap.Handle(ctx, w.item(true)); err == nil || w.version(t).Status != model.VersionFailed {
		t.Fatalf("the final attempt for a draft = %v, %s", err, w.version(t).Status)
	}
	if got := versionEvents(t, w.store.Store); len(got) != 0 {
		t.Fatalf("a draft's failure announced %q", got)
	}

	// Whether the version is a restored one cannot be read: the failure is
	// not recorded, rather than announced wrongly.
	w = broken(model.VersionStarted)
	w.store.fail["DeletedGet"] = everyCall
	if err := w.snap.Handle(ctx, w.item(true)); !errors.Is(err, errFault) || w.version(t).Status != model.VersionStarted {
		t.Fatalf("a failure that cannot be told from a restore's = %v, %s", err, w.version(t).Status)
	}
}

// ignorePermanent is err without the mark that ends a work item.
func ignorePermanent(err error) error {
	if errors.Is(err, work.ErrPermanent) {
		return nil
	}
	return err
}
