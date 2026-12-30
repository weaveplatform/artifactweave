package item

import (
	"errors"
	"slices"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// TestUnitPutEntity: a placeholder holds its entity's id, is stored once as
// the caller's, asks no hook or gate and publishes nothing but the feed's
// change; and what a client left in its place is a conflict, never
// replaced.
func TestUnitPutEntity(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice"})
	w, f := feedWorld(t)
	read := watchEvents(t, w)
	hooks := &recorder{calls: map[string]bool{}}
	w.svc.Formats = func(repo.PackageType) format.Handler { return hooks }
	gate := &fakeGate{decide: map[string]artapi.GateDecision{artapi.ActionBeforeUpload: refuse, artapi.ActionBeforeCreate: refuse}}
	w.svc.Gate = gate
	p := artapi.EntityPlaceholder("sbom", "app-1")
	if want := ".entities/sbom/" + sums("app-1").SHA256[:2] + "/app-1"; p != want {
		t.Fatalf("EntityPlaceholder = %q, want %q", p, want)
	}
	want := artapi.EvidenceSubject{Repository: w.loc.Key, Class: w.loc.Class, Path: p, SHA256: sums("app-1").SHA256, Size: 5}
	for i := range 2 {
		got, err := w.svc.PutEntity(ctx, w.loc, "sbom", "app-1")
		if err != nil || got != want {
			t.Fatalf("call %d: %+v, %v; want %+v", i, got, err, want)
		}
	}
	it, ok := w.get(w.loc, p)
	if !ok || it.CreatedBy != "alice" || it.Actual != sums("app-1") || !it.Created.Equal(at) || w.refs(want.SHA256) != 1 {
		t.Errorf("stored %+v with %d references", it, w.refs(want.SHA256))
	}
	if len(f.got) != 1 || f.got[0].Operation != artapi.ItemCreate || f.got[0].Path != p || f.got[0].Actual.SHA256 != want.SHA256 {
		t.Errorf("the feed heard %+v, want one create", f.got)
	}
	if events := read(); len(events) != 0 || len(hooks.order) != 0 || len(gate.calls) != 0 {
		t.Errorf("published %+v, asked hooks %q and gates %q", events, hooks.order, gate.actions())
	}
	f.heard()

	// A folder at the path, a file where a folder above it must go, and
	// another id's content.
	for _, held := range []model.Item{
		{Name: artapi.EntityPlaceholder("scan", "a"), Folder: true},
		{Name: ".entities/note", Actual: sums("a")},
		{Name: artapi.EntityPlaceholder("team", "a"), Actual: sums("b")},
	} {
		held.RepoKey = w.loc.Key
		if _, err := w.db.Items().Put(ctx, held); err != nil {
			t.Fatal(err)
		}
	}
	before := w.tree(w.loc)
	for _, entityType := range []string{"scan", "note", "team"} {
		if _, err := w.svc.PutEntity(ctx, w.loc, entityType, "a"); !errors.Is(err, kernel.ErrConflict) {
			t.Errorf("%s a: %v, want kernel.ErrConflict", entityType, err)
		}
	}

	remote := w.addRepo(repo.Config{Key: "far", Class: repo.Remote, URL: "https://upstream.invalid/"})
	virt := w.addRepo(repo.Config{Key: "virt", Class: repo.Virtual, Repositories: []string{"libs"}})
	for name, call := range map[string]func() error{
		"a remote repository":  func() error { _, err := w.svc.PutEntity(ctx, remote, "sbom", "a"); return err },
		"a virtual repository": func() error { _, err := w.svc.PutEntity(ctx, virt, "sbom", "a"); return err },
		"an id of two segments": func() error {
			_, err := w.svc.PutEntity(ctx, w.loc, "sbom", "a/b")
			return err
		},
		"no id":           func() error { _, err := w.svc.PutEntity(ctx, w.loc, "sbom", ""); return err },
		"no type":         func() error { _, err := w.svc.PutEntity(ctx, w.loc, "", "a"); return err },
		"a parent folder": func() error { _, err := w.svc.PutEntity(ctx, w.loc, "..", "a"); return err },
	} {
		if err := call(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: %v, want kernel.ErrInvalid", name, err)
		}
	}

	blobs := w.svc.Blobs
	for _, tc := range []struct {
		name  string
		store Store
		blobs blob.Store
		feed  error
	}{
		{"get", faulty{w.db, "get"}, blobs, nil},
		{"content", w.db, writeFaultBlobs{Store: blobs, begin: errBoom}, nil},
		{"reference", faulty{w.db, "ref"}, blobs, nil},
		{"feed", w.db, blobs, errBoom},
	} {
		w.svc.Store, w.svc.Blobs = tc.store, tc.blobs
		w.db.SetItemFeed(&recordingFeed{err: tc.feed})
		if got, err := w.svc.PutEntity(ctx, w.loc, "sbom", "app-2"); !errors.Is(err, errBoom) || got != (artapi.EvidenceSubject{}) {
			t.Errorf("a failing %s: %+v, %v", tc.name, got, err)
		}
		w.svc.Store, w.svc.Blobs = w.db, blobs
	}
	if after := w.tree(w.loc); !slices.Equal(after, before) {
		t.Errorf("the refusals and failures changed the repository:\n%q, want\n%q", after, before)
	}
}
