package bundlev2

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// versionEvents is what s holds of the release_bundle_v2 domain, each as
// "<name>/<version> <what happened>", in order, followed by " draft" and by
// the message of a failure when it has them.
func versionEvents(t *testing.T, s port.Store) []string {
	t.Helper()
	var out []string
	for _, e := range storetest.ModuleEvents(t, s) {
		var p releasesapi.BundleV2Event
		must(t, json.Unmarshal(e.Payload, &p))
		line := p.Name + "/" + p.ReleaseVersion + " " + strings.TrimPrefix(e.Topic, "release_bundle_v2.release_bundle_v2_")
		if p.Draft {
			line += " draft"
		}
		if p.Message != "" {
			line += ": " + p.Message
		}
		out = append(out, line)
	}
	return out
}

func (w *createWorld) announced(t *testing.T, step string, want ...string) {
	t.Helper()
	if got := versionEvents(t, w.store.Store); !slices.Equal(got, want) {
		t.Fatalf("%s: the events are %q, want %q", step, got, want)
	}
}

// at sets the clock a version's change is timed by.
func (w *createWorld) at(now time.Time) { w.svc.Now = func() time.Time { return now } }

// reported is the creation time each event of the version k reports.
func (w *createWorld) reported(t *testing.T, k model.VersionKey) []time.Time {
	t.Helper()
	var out []time.Time
	for _, e := range storetest.ModuleEvents(t, w.store.Store) {
		var p releasesapi.BundleV2Event
		must(t, json.Unmarshal(e.Payload, &p))
		if p.ReleaseVersion == k.Version {
			out = append(out, p.Created)
		}
	}
	return out
}

// TestUnitReleaseBundleV2Events: a create announces its start and its end,
// also when it ends FAILED at once. A draft announces its start, its
// failure, and when it is made final a start and a completion that report
// the time of that, while its record keeps the time it was drafted at. An
// update announces nothing, a restore its completion alone, with the
// creation time the version had, and a delete, a restore that fails and a
// write that fails nothing.
func TestUnitReleaseBundleV2Events(t *testing.T) {
	ctx := caller(t)
	w, k := newDeleteWorld(t)
	want := []string{"app/1.0.0 started", "app/1.0.0 completed"}
	w.announced(t, "a create", want...)

	missing := artifacts("2.0.0", "libs-local/none.txt")
	if _, err := w.svc.Create(ctx, missing); err == nil || w.version(t, missing.Key).Status != model.VersionFailed {
		t.Fatalf("a create from a file that is missing = %v", err)
	}
	const notFound = ": Release Bundle source artifact not found: libs-local:none.txt"
	want = append(want, "app/2.0.0 started", "app/2.0.0 failed"+notFound)
	w.announced(t, "a create that fails", want...)
	if _, err := w.svc.Create(ctx, missing); err == nil {
		t.Fatal("a second create of a FAILED version passed")
	}
	w.announced(t, "a create refused for the version there", want...)

	missing = artifacts("2.1.0", "libs-local/none.txt")
	missing.Draft = true
	if _, err := w.svc.Create(ctx, missing); err == nil {
		t.Fatal("a draft from a file that is missing passed")
	}
	want = append(want, "app/2.1.0 started draft", "app/2.1.0 failed draft"+notFound)
	w.announced(t, "a draft that fails", want...)

	drafted := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	final := drafted.Add(time.Hour)
	w.at(drafted)
	draft := w.draft(t, "3.0.0", "libs-local/app/a.txt")
	must(t, w.svc.Snapshot.Run(ctx, draft))
	want = append(want, "app/3.0.0 started draft")
	w.announced(t, "a draft whose files are copied", want...)
	w.at(drafted.Add(time.Minute))
	_, _, err := w.svc.Update(ctx, adding("3.0.0", "libs-local/app/b.txt"))
	must(t, err)
	w.announced(t, "an update of a draft", want...)
	w.at(final)
	_, err = w.svc.Finalize(ctx, draft, "")
	must(t, err)
	w.at(final.Add(time.Minute))
	must(t, w.svc.Snapshot.Run(ctx, draft))
	want = append(want, "app/3.0.0 started", "app/3.0.0 completed")
	w.announced(t, "a finalize", want...)
	if got := w.reported(t, draft); !slices.EqualFunc(got, []time.Time{drafted, final, final}, time.Time.Equal) ||
		!w.version(t, draft).Created.Equal(drafted) {
		t.Fatalf("the draft's events report %v, its record %v", got, w.version(t, draft).Created)
	}

	created := w.version(t, k).Created
	must(t, w.svc.DeleteVersion(ctx, k, true))
	w.announced(t, "a delete", want...)
	_, err = w.svc.Restore(ctx, k)
	must(t, err)
	want = append(want, "app/1.0.0 completed")
	w.announced(t, "a restore", want...)
	if got := w.reported(t, k); !slices.EqualFunc(got, []time.Time{created, created, created}, time.Time.Equal) {
		t.Fatalf("the restored version's events report %v, want %v", got, created)
	}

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
// good announces it once, as its creator's and without the fault's own
// text, which the record keeps; a draft's says it is one, and an attempt
// that is tried again announces nothing.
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
	general := "Release Bundle " + w.key.String() + " could not be created"
	if p.Actor.Name != "alice" || p.CreatedBy != "alice" || p.RepositoryKey != w.key.Repository || !p.Created.Equal(createdAt) ||
		p.Stage != "" || p.Message != general {
		t.Fatalf("the payload is %+v", p)
	}
	if got := w.version(t).Messages; len(got) != 1 || !strings.Contains(got[0], errFault.Error()) {
		t.Fatalf("the record says %q", got)
	}
	must(t, ignorePermanent(w.snap.Handle(ctx, w.item(true))))
	if got := versionEvents(t, w.store.Store); len(got) != 1 {
		t.Fatalf("a run for a FAILED version announced %q", got)
	}

	w = broken(model.VersionDraft)
	if err := w.snap.Handle(ctx, w.item(true)); err == nil || w.version(t).Status != model.VersionFailed {
		t.Fatalf("the final attempt for a draft = %v, %s", err, w.version(t).Status)
	}
	if got := versionEvents(t, w.store.Store); !slices.Equal(got, []string{"app/1.0.0 failed draft: " + general}) {
		t.Fatalf("a draft's failure announced %q", got)
	}

	// Content that was collected is named, as the record names it.
	w = newSnapshotWorld(t)
	w.items.gone = map[string]bool{"sha0": true}
	must(t, ignorePermanent(w.snap.Handle(ctx, w.item(false))))
	if got := versionEvents(t, w.store.Store); !slices.Equal(got, []string{
		"app/1.0.0 failed: Release Bundle source artifact content is no longer stored: libs-local/f0.txt",
	}) {
		t.Fatalf("collected content announced %q", got)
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
