package bundlev2

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// snapshotWorld is a Snapshotter over a memory store that can be armed to
// fail and a fake of the storing repository, with the version app/1.0.0
// recorded STARTED over five files, as a create leaves it.
type snapshotWorld struct {
	snap  Snapshotter
	store *faultyStore
	items *fakeItems
	key   model.VersionKey
}

func newSnapshotWorld(t *testing.T) *snapshotWorld {
	t.Helper()
	w := &snapshotWorld{
		store: &faultyStore{Store: relinmem.New(memtx.New()), fail: map[string]int{}},
		items: &fakeItems{}, key: bundleKey("1.0.0"),
	}
	w.snap = Snapshotter{Store: w.store, Items: w.items, Batch: 2}
	ctx := t.Context()
	must(t, w.store.Store.Versions().Create(ctx, model.Version{
		Key: w.key, Origin: model.BundleSource, Status: model.VersionStarted, KeyName: model.DefaultKeyName,
		ManifestSHA256: "manifest-sha", Created: createdAt, Updated: createdAt, ArtifactCount: 5,
	}))
	files := make([]model.VersionFile, 0, 5)
	for i := range 5 {
		files = append(files, model.VersionFile{
			PackageType: "generic", Path: fmt.Sprintf("f%d.txt", i), SourceRepository: "libs-local",
			SHA256: fmt.Sprintf("sha%d", i), Size: 1, Role: RoleStandalone, SourceIDs: []int{1}, Position: i,
			Properties: []model.Property{{Key: "k", Values: []string{fmt.Sprint(i)}}},
		})
	}
	must(t, w.store.Store.VersionFiles().Add(ctx, w.key, files))
	statement, err := NewStatement(w.version(t), files, nil, Filters{}).Encode()
	must(t, err)
	signed, err := json.Marshal(envelope{Payload: base64.StdEncoding.EncodeToString(statement), PayloadType: PayloadType})
	must(t, err)
	w.items.put = map[string]artifactsapi.BundlePut{
		w.key.Repository + "/" + w.key.ManifestPath(): {Content: signed},
	}
	return w
}

func (w *snapshotWorld) version(t *testing.T) model.Version {
	t.Helper()
	v, err := w.store.Store.Versions().Get(t.Context(), w.key)
	must(t, err)
	return v
}

// item is the work item a create queues for the world's version.
func (w *snapshotWorld) item(final bool) work.WorkItem {
	return work.WorkItem{
		Kind: SnapshotKind, Key: w.key.String(), FinalAttempt: final,
		Payload: []byte(`{"repository":"release-bundles-v2","name":"app","version":"1.0.0"}`),
	}
}

// stored is where the version keeps its i-th file.
func stored(i int) string {
	return fmt.Sprintf("release-bundles-v2/app/1.0.0/artifacts/generic/f%d.txt", i)
}

var allStored = []string{stored(0), stored(1), stored(2), stored(3), stored(4)}

// TestUnitBundleV2SnapshotResumes: the copy puts each file by SHA-256 with
// its source's properties at its stored path, in transactions of Batch,
// and then marks the version COMPLETED. A copy interrupted at any file
// leaves the version STARTED, and the next run puts every file again and
// completes it. A run for a version that is COMPLETED, FAILED or gone
// copies nothing, and so does one whose version stopped being STARTED
// between two batches.
func TestUnitBundleV2SnapshotResumes(t *testing.T) {
	ctx := t.Context()
	for interrupted := 1; interrupted <= 5; interrupted++ {
		w := newSnapshotWorld(t)
		w.items.failAt = interrupted
		if err := w.snap.Run(ctx, w.key); !errors.Is(err, errFault) {
			t.Fatalf("a copy interrupted at file %d = %v", interrupted, err)
		}
		if v := w.version(t); v.Status != model.VersionStarted {
			t.Fatalf("after an interruption at file %d the version is %s", interrupted, v.Status)
		}
		w.items.failAt, w.items.order = 0, nil
		must(t, w.snap.Handle(ctx, w.item(false)))
		if !slices.Equal(w.items.order, allStored) {
			t.Fatalf("the second run put %q", w.items.order)
		}
		p := w.items.put[stored(3)]
		if p.SHA256 != "sha3" || p.Content != nil || !slices.Equal(p.Properties["k"], []string{"3"}) || len(p.Properties) != 1 {
			t.Fatalf("put %+v", p)
		}
		v := w.version(t)
		if v.Status != model.VersionCompleted || v.Updated.Before(createdAt) || v.KeyName != model.DefaultKeyName ||
			v.ManifestSHA256 != "manifest-sha" || len(v.Messages) != 0 {
			t.Fatalf("after the second run the version is %+v", v)
		}
		w.items.order = nil
		must(t, w.snap.Run(ctx, w.key))
		if len(w.items.order) != 0 {
			t.Fatalf("a run for a completed version put %q", w.items.order)
		}
	}

	w := newSnapshotWorld(t)
	w.snap.Batch = 0
	must(t, w.snap.Run(ctx, w.key))
	if !slices.Equal(w.items.order, allStored) || w.version(t).Status != model.VersionCompleted {
		t.Fatalf("with the default batch: put %q", w.items.order)
	}
	must(t, w.snap.Run(ctx, bundleKey("9")))

	// The version is deleted, or leaves STARTED, after the first batch.
	for name, change := range map[string]func(ctx context.Context, w *snapshotWorld){
		"deleted": func(ctx context.Context, w *snapshotWorld) {
			must(t, w.store.Store.Versions().Delete(ctx, w.key))
		},
		"being deleted": func(ctx context.Context, w *snapshotWorld) {
			v, err := w.store.Store.Versions().Get(ctx, w.key)
			must(t, err)
			v.Status = model.VersionDeleting
			must(t, w.store.Store.Versions().Update(ctx, v))
		},
	} {
		w := newSnapshotWorld(t)
		w.items.onPut = func(ctx context.Context, calls int) {
			if calls == 2 {
				change(ctx, w)
			}
		}
		must(t, w.snap.Run(ctx, w.key))
		if !slices.Equal(w.items.order, allStored[:2]) {
			t.Fatalf("a version %s after the first batch: put %q", name, w.items.order)
		}
		if v, err := w.store.Store.Versions().Get(ctx, w.key); err == nil && v.Status == model.VersionCompleted {
			t.Fatalf("a version %s after the first batch was completed", name)
		}
	}

	// The version is deleted, or settled, after the last batch.
	for name, change := range map[string]func(ctx context.Context, w *snapshotWorld){
		"deleted": func(ctx context.Context, w *snapshotWorld) {
			must(t, w.store.Store.Versions().Delete(ctx, w.key))
		},
		"failed": func(ctx context.Context, w *snapshotWorld) {
			v, err := w.store.Store.Versions().Get(ctx, w.key)
			must(t, err)
			v.Status = model.VersionFailed
			must(t, w.store.Store.Versions().Update(ctx, v))
		},
	} {
		w := newSnapshotWorld(t)
		w.items.onPut = func(ctx context.Context, calls int) {
			if calls == 5 {
				change(ctx, w)
			}
		}
		must(t, w.snap.Run(ctx, w.key))
		if v, err := w.store.Store.Versions().Get(ctx, w.key); err == nil && v.Status == model.VersionCompleted {
			t.Fatalf("a version %s after the last batch was completed", name)
		}
	}
}

// TestUnitBundleV2SnapshotContentGone: a file whose content the blob store
// no longer holds marks the version FAILED with the file named, removes the
// version's folder, and fails the work item for good. The record keeps its
// files, key name and digest. A later run does nothing. A fault while
// recording the failure is retried, not permanent.
func TestUnitBundleV2SnapshotContentGone(t *testing.T) {
	ctx := t.Context()
	const text = "Release Bundle source artifact content is no longer stored: libs-local/f2.txt"
	w := newSnapshotWorld(t)
	w.items.gone = map[string]bool{"sha2": true}
	err := w.snap.Handle(ctx, w.item(false))
	if !errors.Is(err, work.ErrPermanent) || !strings.Contains(err.Error(), text) {
		t.Fatalf("a copy of collected content = %v", err)
	}
	v := w.version(t)
	if v.Status != model.VersionFailed || !slices.Equal(v.Messages, []string{text}) || v.KeyName != model.DefaultKeyName ||
		v.ManifestSHA256 != "manifest-sha" {
		t.Fatalf("the version is %+v", v)
	}
	if _, total, err := w.store.Store.VersionFiles().List(ctx, w.key, port.Window{Limit: 10}); err != nil || total != 5 {
		t.Fatalf("the version has %d files, %v", total, err)
	}
	if !slices.Equal(w.items.removed, []string{"release-bundles-v2/app/1.0.0"}) {
		t.Fatalf("removed %q", w.items.removed)
	}
	w.items.order, w.items.removed = nil, nil
	must(t, w.snap.Run(ctx, w.key))
	if len(w.items.order) != 0 || len(w.items.removed) != 0 {
		t.Fatalf("a run for a failed version put %q and removed %q", w.items.order, w.items.removed)
	}

	for name, arm := range map[string]func(w *snapshotWorld){
		// GetForUpdate is called once for each batch before the failure's.
		"the version's lock fails":   func(w *snapshotWorld) { w.store.fail["GetForUpdate"] = 3 },
		"the version's write fails":  func(w *snapshotWorld) { w.store.fail["Update"] = 1 },
		"the folder's removal fails": func(w *snapshotWorld) { w.items.folderErr = errFault },
	} {
		w := newSnapshotWorld(t)
		w.items.gone = map[string]bool{"sha2": true}
		arm(w)
		err := w.snap.Run(ctx, w.key)
		if !errors.Is(err, errFault) || errors.Is(err, work.ErrPermanent) {
			t.Fatalf("%s: %v, want a fault that is retried", name, err)
		}
		if v := w.version(t); v.Status != model.VersionStarted {
			t.Fatalf("%s: the version is %s", name, v.Status)
		}
	}

	// The version is deleted while the failure is recorded.
	w = newSnapshotWorld(t)
	w.items.gone = map[string]bool{"sha0": true}
	must(t, w.store.Store.Versions().Delete(ctx, w.key))
	if err := w.snap.collected(ctx, w.key, &contentGone{file: model.VersionFile{SourceRepository: "libs-local", Path: "f0.txt"}}); err != nil {
		t.Fatalf("a failure recorded for a deleted version = %v", err)
	}
	if len(w.items.removed) != 0 {
		t.Fatalf("removed %q for a deleted version", w.items.removed)
	}
}

// TestUnitBundleV2SnapshotFinalAttempt: a copy that fails for another
// reason is retried while the queue has attempts left, the version staying
// STARTED; on the final attempt the version is marked FAILED with the
// reason, since the queue never runs the item again. A final attempt that
// cannot record the failure returns both errors. An item that names no
// version fails for good.
func TestUnitBundleV2SnapshotFinalAttempt(t *testing.T) {
	ctx := t.Context()
	for name, arm := range map[string]func(w *snapshotWorld){
		"the first read fails":   func(w *snapshotWorld) { w.store.fail["Get"] = 1 },
		"a batch's lock fails":   func(w *snapshotWorld) { w.store.fail["GetForUpdate"] = 2 },
		"a batch's list fails":   func(w *snapshotWorld) { w.store.fail["List"] = 2 },
		"a put fails":            func(w *snapshotWorld) { w.items.failAt = 4 },
		"the completion's lock":  func(w *snapshotWorld) { w.store.fail["GetForUpdate"] = 4 },
		"the completion's write": func(w *snapshotWorld) { w.store.fail["Update"] = 1 },
	} {
		w := newSnapshotWorld(t)
		arm(w)
		err := w.snap.Handle(ctx, w.item(false))
		if !errors.Is(err, errFault) || errors.Is(err, work.ErrPermanent) {
			t.Fatalf("%s, with attempts left: %v", name, err)
		}
		if v := w.version(t); v.Status != model.VersionStarted || len(v.Messages) != 0 {
			t.Fatalf("%s, with attempts left: the version is %+v", name, v)
		}

		w = newSnapshotWorld(t)
		arm(w)
		err = w.snap.Handle(ctx, w.item(true))
		if !errors.Is(err, errFault) {
			t.Fatalf("%s, on the final attempt: %v", name, err)
		}
		v := w.version(t)
		if v.Status != model.VersionFailed || len(v.Messages) != 1 || v.Messages[0] != err.Error() ||
			v.KeyName != model.DefaultKeyName || v.ManifestSHA256 != "manifest-sha" {
			t.Fatalf("%s, on the final attempt: the version is %+v after %v", name, v, err)
		}
	}

	w := newSnapshotWorld(t)
	w.store.fail["GetForUpdate"] = everyCall
	err := w.snap.Handle(ctx, w.item(true))
	if !errors.Is(err, errFault) || strings.Count(err.Error(), errFault.Error()) != 2 {
		t.Fatalf("a final attempt that cannot record its failure = %v", err)
	}
	if v := w.version(t); v.Status != model.VersionStarted {
		t.Fatalf("the version is %s", v.Status)
	}

	// Collected content on the final attempt is recorded once, by Run.
	w = newSnapshotWorld(t)
	w.items.gone = map[string]bool{"sha4": true}
	err = w.snap.Handle(ctx, w.item(true))
	if v := w.version(t); !errors.Is(err, work.ErrPermanent) || v.Status != model.VersionFailed ||
		!slices.Equal(v.Messages, []string{"Release Bundle source artifact content is no longer stored: libs-local/f4.txt"}) {
		t.Fatalf("collected content on the final attempt = %v, version %+v", err, v)
	}

	// A version that is no longer STARTED is left as it is, whatever failed.
	w = newSnapshotWorld(t)
	settled := w.version(t)
	settled.Status = model.VersionDeleting
	must(t, w.store.Store.Versions().Update(ctx, settled))
	w.store.fail["Get"] = 1
	if err := w.snap.Handle(ctx, w.item(true)); !errors.Is(err, errFault) {
		t.Fatalf("a final attempt for a version that settled = %v", err)
	}
	if v := w.version(t); v.Status != model.VersionDeleting || len(v.Messages) != 0 {
		t.Fatalf("the settled version is %+v", v)
	}

	for _, payload := range []string{``, `{`, `{"repository":"release-bundles-v2","name":"app"}`, `{"name":"app","version":"1"}`} {
		w := newSnapshotWorld(t)
		it := w.item(true)
		it.Payload = []byte(payload)
		if err := w.snap.Handle(ctx, it); !errors.Is(err, work.ErrPermanent) {
			t.Fatalf("an item with the payload %q = %v", payload, err)
		}
		if v := w.version(t); v.Status != model.VersionStarted || len(w.items.order) != 0 {
			t.Fatalf("an item with the payload %q changed the version to %+v", payload, v)
		}
	}
}
