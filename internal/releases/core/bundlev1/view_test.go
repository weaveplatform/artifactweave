package bundlev1

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// fakeWork answers Get from its items by key; err fails every Get.
type fakeWork struct {
	work.WorkQueue
	items map[string]work.WorkItem
	err   error
}

func (f fakeWork) Get(_ context.Context, kind, key string) (work.WorkItem, error) {
	if f.err != nil {
		return work.WorkItem{}, f.err
	}
	it, ok := f.items[kind+" "+key]
	if !ok {
		return work.WorkItem{}, kernel.ErrNotFound
	}
	return it, nil
}

// fakeItems records the folders DeleteFolder is asked for; err fails it.
type fakeItems struct {
	folders []string
	err     error
}

func (*fakeItems) Put(context.Context, artifactsapi.BundlePut) error { return nil }

func (*fakeItems) Open(context.Context, string, string) (io.ReadCloser, error) {
	return nil, kernel.ErrNotFound
}

func (*fakeItems) Properties(context.Context, string, string) (map[string][]string, error) {
	return nil, kernel.ErrNotFound
}

func (*fakeItems) SHA256(context.Context, string, string) (string, error) {
	return "", kernel.ErrNotFound
}

func (*fakeItems) SetProperties(context.Context, string, string, map[string][]string) error {
	return kernel.ErrNotFound
}

func (*fakeItems) Delete(context.Context, string, string) error { return nil }

func (*fakeItems) Hold(context.Context, artifactsapi.BundleContent) error { return nil }

func (*fakeItems) Release(context.Context, string) error { return nil }

func (*fakeItems) PruneFolder(context.Context, string, string) error { return nil }

func (f *fakeItems) DeleteFolder(_ context.Context, repository, path string) error {
	if f.err != nil {
		return f.err
	}
	f.folders = append(f.folders, repository+"/"+path)
	return nil
}

// viewFixture seeds, oldest first: source app/1 STORED, app/2 SIGNED with
// a parked store job, app/3 SIGNED with a pending one, app/4 OPEN, app/5
// SIGNED with no job; lib/1 SIGNED into the default storing repository;
// received app/r1 and edge/1.
func viewFixture(t *testing.T) (View, *fakeItems, port.Store) {
	t.Helper()
	st := relinmem.New(memtx.New())
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	seeds := []model.ReleaseBundle{
		{
			Name: "app", Version: "1", State: model.BundleStored, Origin: model.BundleSource, StoringRepository: "rb",
			ManifestJWS: "h.p.s",
		},
		{Name: "app", Version: "2", State: model.BundleSigned, Origin: model.BundleSource, StoringRepository: "rb"},
		{Name: "app", Version: "3", State: model.BundleSigned, Origin: model.BundleSource, StoringRepository: "rb"},
		{Name: "app", Version: "4", State: model.BundleOpen, Origin: model.BundleSource},
		{Name: "app", Version: "5", State: model.BundleSigned, Origin: model.BundleSource, StoringRepository: "rb"},
		{Name: "lib", Version: "1", State: model.BundleSigned, Origin: model.BundleSource},
		{Name: "app", Version: "r1", State: model.BundleSigned, Origin: model.BundleReceived},
		{Name: "edge", Version: "1", State: model.BundleStored, Origin: model.BundleReceived},
	}
	for i, b := range seeds {
		b.Created = at.Add(time.Duration(i) * time.Minute)
		arts := []model.BundleArtifact{{SourcePath: "libs/a.jar", TargetPath: "prod/a.jar"}}
		if err := st.Bundles().Create(t.Context(), b, arts); err != nil {
			t.Fatal(err)
		}
	}
	items := &fakeItems{}
	wq := fakeWork{items: map[string]work.WorkItem{
		StoreKind + " app/2": {State: work.WorkParked},
		StoreKind + " app/3": {State: work.WorkPending, LastError: "retrying"},
	}}
	return View{Store: st, Work: wq, Items: items}, items, st
}

func versions(es []ViewEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Bundle.Name + "/" + e.Bundle.Version + " " + string(e.Status)
	}
	return out
}

// The source side lists signed and stored versions newest first with
// their status, never an OPEN one; the target side the received ones.
func TestUnitViewLists(t *testing.T) {
	v, _, _ := viewFixture(t)
	ctx := t.Context()
	src, err := v.List(ctx, model.BundleSource)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"lib/1 IN_PROGRESS", "app/5 IN_PROGRESS", "app/3 IN_PROGRESS", "app/2 FAILED", "app/1 COMPLETE"}
	if got := versions(src); !slices.Equal(got, want) {
		t.Fatalf("source = %q, want %q", got, want)
	}
	tgt, err := v.List(ctx, model.BundleReceived)
	if err != nil {
		t.Fatal(err)
	}
	if got := versions(tgt); !slices.Equal(got, []string{"edge/1 COMPLETE", "app/r1 COMPLETE"}) {
		t.Fatalf("target = %q", got)
	}
	byName, err := v.Versions(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}
	if got := versions(byName); !slices.Equal(got, []string{
		"app/r1 COMPLETE", "app/5 IN_PROGRESS", "app/3 IN_PROGRESS", "app/2 FAILED", "app/1 COMPLETE",
	}) {
		t.Fatalf("app = %q", got)
	}
	// Without the work queue a signed version reads IN_PROGRESS.
	v.Work = nil
	if src, err := v.List(ctx, model.BundleSource); err != nil || src[3].Status != ViewInProgress {
		t.Fatalf("source without work = %q, %v", versions(src), err)
	}
}

// A name whose only version is OPEN, or that has none, is not found.
func TestUnitViewVersionsNotFound(t *testing.T) {
	v, _, st := viewFixture(t)
	if err := st.Bundles().Create(t.Context(), model.ReleaseBundle{
		Name: "draft", Version: "1", State: model.BundleOpen, Origin: model.BundleSource,
	}, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"draft", "none"} {
		if _, err := v.Versions(t.Context(), name); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// The listing walks every store window, not only the first.
func TestUnitViewListsEveryWindow(t *testing.T) {
	st := relinmem.New(memtx.New())
	for i := range kernel.MaxLimit + 1 {
		b := model.ReleaseBundle{
			Name: "many", Version: fmt.Sprint(i), State: model.BundleStored, Origin: model.BundleSource,
			Created: time.Unix(int64(i), 0),
		}
		if err := st.Bundles().Create(t.Context(), b, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := View{Store: st}.List(t.Context(), model.BundleSource)
	if err != nil || len(got) != kernel.MaxLimit+1 {
		t.Fatalf("listed %d, %v", len(got), err)
	}
}

// Get answers a signed, stored or received version with its artifacts,
// and not found for an OPEN or unknown one.
func TestUnitViewGet(t *testing.T) {
	v, _, _ := viewFixture(t)
	ctx := t.Context()
	got, err := v.Get(ctx, "app", "1")
	if err != nil || got.Bundle.ManifestJWS != "h.p.s" || len(got.Artifacts) != 1 || got.Artifacts[0].TargetPath != "prod/a.jar" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if _, err := v.Get(ctx, "app", "r1"); err != nil {
		t.Fatalf("a received version: %v", err)
	}
	for _, version := range []string{"4", "9"} {
		if _, err := v.Get(ctx, "app", version); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("app/%s: %v", version, err)
		}
	}
}

// Delete removes a signed source version's folder in its storing
// repository, the default one when it names none, and its record; OPEN,
// received and unknown versions are not found and nothing is removed.
func TestUnitViewDelete(t *testing.T) {
	v, items, st := viewFixture(t)
	ctx := t.Context()
	for _, nv := range [][2]string{{"app", "1"}, {"lib", "1"}} {
		if err := v.Delete(ctx, nv[0], nv[1]); err != nil {
			t.Fatalf("%s/%s: %v", nv[0], nv[1], err)
		}
		if _, err := st.Bundles().Get(ctx, nv[0], nv[1]); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("%s/%s's record stayed: %v", nv[0], nv[1], err)
		}
	}
	if !slices.Equal(items.folders, []string{"rb/app/1", "release-bundles/lib/1"}) {
		t.Fatalf("folders = %q", items.folders)
	}
	for _, nv := range [][2]string{{"app", "4"}, {"app", "r1"}, {"app", "9"}, {"app", "1"}} {
		if err := v.Delete(ctx, nv[0], nv[1]); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("%s/%s: %v", nv[0], nv[1], err)
		}
	}
	if len(items.folders) != 2 {
		t.Fatalf("a refused delete removed %q", items.folders[2:])
	}
	if _, err := st.Bundles().Get(ctx, "app", "r1"); err != nil {
		t.Fatalf("the received version went: %v", err)
	}
}

// A storing repository that is gone does not keep the record; any other
// folder failure keeps it.
func TestUnitViewDeleteFolderFailures(t *testing.T) {
	v, items, st := viewFixture(t)
	ctx := t.Context()
	items.err = fmt.Errorf("bundle repository rb: %w", kernel.ErrNotFound)
	if err := v.Delete(ctx, "app", "2"); err != nil {
		t.Fatalf("a missing storing repository: %v", err)
	}
	boom := errors.New("boom")
	items.err = boom
	if err := v.Delete(ctx, "app", "3"); !errors.Is(err, boom) {
		t.Fatalf("a failing folder delete: %v", err)
	}
	if _, err := st.Bundles().Get(ctx, "app", "3"); err != nil {
		t.Fatalf("a failed folder delete removed the record: %v", err)
	}
}

// The Distribution deletes remove a signed source version's folder with
// its record, as the view's delete does: Delete one version, DeleteAll
// every signed source version of a name. An OPEN or received version has
// no folder to remove. A kept version refused while retention is enabled
// keeps its folder, and so do the versions DeleteAll would have taken with
// it.
func TestUnitServiceDeleteRemovesStored(t *testing.T) {
	v, items, st := viewFixture(t)
	ctx := t.Context()
	svc := Service{Store: st, Items: items}
	// Archiving a signed source version keeps its stored folder (#2146).
	if err := svc.Delete(ctx, "app", "1", true); err != nil || len(items.folders) != 0 {
		t.Fatalf("archiving removed folders %q: %v", items.folders, err)
	}
	if err := svc.Delete(ctx, "app", "1", false); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, "app", "4", false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(items.folders, []string{"rb/app/1"}) {
		t.Fatalf("after Delete folders = %q", items.folders)
	}
	if err := st.Bundles().SetKeep(ctx, "app", "5", true); err != nil {
		t.Fatal(err)
	}
	if err := st.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, "app", "5", false); !errors.Is(err, ErrKept) {
		t.Fatalf("a kept version: %v", err)
	}
	// The fake keeps what a rolled-back DeleteAll asked for; the store
	// keeps every version, which is what the answer rests on.
	items.folders = nil
	if err := svc.DeleteAll(ctx, "app", false); !errors.Is(err, ErrKept) {
		t.Fatalf("DeleteAll with a kept version: %v", err)
	}
	if _, err := st.Bundles().Get(ctx, "app", "2"); err != nil {
		t.Fatalf("a refused DeleteAll removed app/2: %v", err)
	}
	if err := st.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{}); err != nil {
		t.Fatal(err)
	}
	items.folders = nil
	if err := svc.DeleteAll(ctx, "app", false); err != nil {
		t.Fatal(err)
	}
	slices.Sort(items.folders)
	if !slices.Equal(items.folders, []string{"rb/app/2", "rb/app/3", "rb/app/5"}) {
		t.Fatalf("after DeleteAll folders = %q", items.folders)
	}
	if _, err := v.Versions(ctx, "app"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("app versions remain: %v", err)
	}
	// Without Items the record goes and no folder is touched.
	items.folders = nil
	if err := (Service{Store: st}).Delete(ctx, "lib", "1", false); err != nil || len(items.folders) != 0 {
		t.Fatalf("without Items = %v, folders %q", err, items.folders)
	}
}

// A failing locked read or folder delete keeps the record.
func TestUnitServiceDeleteStoredFailures(t *testing.T) {
	_, items, st := viewFixture(t)
	ctx := t.Context()
	boom := errors.New("boom")
	locked := Service{Store: failingStore{st, boom}, Items: items}
	if err := locked.Delete(ctx, "app", "1", false); !errors.Is(err, boom) {
		t.Fatalf("a failing locked read: %v", err)
	}
	items.err = boom
	if err := (Service{Store: st, Items: items}).Delete(ctx, "app", "1", false); !errors.Is(err, boom) {
		t.Fatalf("a failing folder delete: %v", err)
	}
	if _, err := st.Bundles().Get(ctx, "app", "1"); err != nil {
		t.Fatalf("a failed delete removed the record: %v", err)
	}
}

// failingStore fails its bundle reads with err.
type failingStore struct {
	port.Store
	err error
}

func (f failingStore) Bundles() port.BundleStore { return failingBundles{f.Store.Bundles(), f.err} }

type failingBundles struct {
	port.BundleStore
	err error
}

func (f failingBundles) List(context.Context, port.BundleFilter, port.BundlePage) ([]model.ReleaseBundle, bool, error) {
	return nil, false, f.err
}

func (f failingBundles) Get(context.Context, string, string) (model.ReleaseBundle, error) {
	return model.ReleaseBundle{}, f.err
}

func (f failingBundles) GetForUpdate(context.Context, string, string) (model.ReleaseBundle, error) {
	return model.ReleaseBundle{}, f.err
}

// Store and work queue failures come back to the caller.
func TestUnitViewFailures(t *testing.T) {
	v, _, st := viewFixture(t)
	ctx := t.Context()
	boom := errors.New("boom")
	v.Work = fakeWork{err: boom}
	if _, err := v.List(ctx, model.BundleSource); !errors.Is(err, boom) {
		t.Fatalf("a failing work queue: %v", err)
	}
	v.Work, v.Store = nil, failingStore{st, boom}
	if _, err := v.Versions(ctx, "app"); !errors.Is(err, boom) {
		t.Fatalf("a failing list: %v", err)
	}
	if _, err := v.Get(ctx, "app", "1"); !errors.Is(err, boom) {
		t.Fatalf("a failing get: %v", err)
	}
	if err := v.Delete(ctx, "app", "1"); !errors.Is(err, boom) {
		t.Fatalf("a failing delete: %v", err)
	}
}

// Window pages the view from both sides, newest first, skipping OPEN
// versions while counting them in the store offsets it returns; the last
// window reports no more. A zero limit reads the default window, and the
// store's and the work queue's failures come back.
func TestUnitViewWindow(t *testing.T) {
	v, _, st := viewFixture(t)
	ctx := t.Context()
	var got []string
	offset, windows := 0, 0
	for more := true; more; windows++ {
		var page []ViewEntry
		var err error
		page, offset, more, err = v.Window(ctx, offset, 2)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, versions(page)...)
	}
	want := []string{
		"edge/1 COMPLETE", "app/r1 COMPLETE", "lib/1 IN_PROGRESS", "app/5 IN_PROGRESS",
		"app/3 IN_PROGRESS", "app/2 FAILED", "app/1 COMPLETE",
	}
	if !slices.Equal(got, want) || windows != 4 || offset != 8 {
		t.Fatalf("windows %d to offset %d: %v", windows, offset, got)
	}
	all, next, more, err := v.Window(ctx, 0, 0)
	if err != nil || len(all) != 7 || next != 8 || more {
		t.Fatalf("default window: %v, %d, %v, %v", versions(all), next, more, err)
	}
	// Exactly the last visible version ends the listing.
	last, next, more, err := v.Window(ctx, 7, 1)
	if err != nil || !slices.Equal(versions(last), []string{"app/1 COMPLETE"}) || next != 8 || more {
		t.Fatalf("last window: %v, %d, %v, %v", versions(last), next, more, err)
	}
	boom := errors.New("boom")
	if _, _, _, err := (View{Store: failingStore{st, boom}}).Window(ctx, 0, 2); !errors.Is(err, boom) {
		t.Fatalf("a failing list: %v", err)
	}
	if _, _, _, err := (View{Store: st, Work: fakeWork{err: boom}}).Window(ctx, 0, 3); !errors.Is(err, boom) {
		t.Fatalf("a failing work queue: %v", err)
	}
}

// A version of an origin the view does not know is not part of it.
func TestUnitViewUnknownOrigin(t *testing.T) {
	if visible(model.ReleaseBundle{State: model.BundleStored}) {
		t.Fatal("a version without an origin is visible")
	}
}
