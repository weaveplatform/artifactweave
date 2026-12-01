package releasebundles_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/releasebundles"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

// world is an in-memory store with release-bundles, a releasebundles
// repository, and libs-local, a generic one, and the item service over them.
type world struct {
	t      *testing.T
	ctx    context.Context
	st     item.Store
	items  *item.Service
	rb     repo.Config
	libs   repo.Config
	marked context.Context
}

func newWorld(t *testing.T) *world {
	t.Helper()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, ctx: context.Background(), st: inmem.New()}
	w.marked = artifactevents.WithBundleWrite(w.ctx)
	w.items = &item.Service{
		Store: w.st, Blobs: blobs,
		Formats: func(t repo.PackageType) format.Handler {
			if releasebundles.Serves(t) {
				return releasebundles.Handler{}
			}
			return generic.Handler{}
		},
	}
	w.rb = w.repo("release-bundles", repo.ReleaseBundles)
	w.libs = w.repo("libs-local", repo.Generic)
	return w
}

func (w *world) repo(key string, t repo.PackageType) repo.Config {
	w.t.Helper()
	c := repo.Config{Key: key, Class: repo.Local, PackageType: t}
	if err := w.st.Repos().Create(w.ctx, *repo.Defaults(&c)); err != nil {
		w.t.Fatal(err)
	}
	stored, err := w.st.Repos().Get(w.ctx, key)
	if err != nil {
		w.t.Fatal(err)
	}
	return stored
}

func (w *world) put(ctx context.Context, c repo.Config, p, body string) (model.Item, error) {
	return w.items.Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: c, Path: p}, Body: strings.NewReader(body), By: "alice",
	})
}

func (w *world) mustPut(ctx context.Context, c repo.Config, p, body string) model.Item {
	w.t.Helper()
	it, err := w.put(ctx, c, p, body)
	if err != nil {
		w.t.Fatal(err)
	}
	return it
}

// refused checks err is the format's 403.
func refused(t *testing.T, what string, err error) {
	t.Helper()
	var r *format.RejectionError
	if !errors.As(err, &r) || r.Status != http.StatusForbidden || r.Message != releasebundles.Message {
		t.Errorf("%s = %v", what, err)
	}
}

func TestUnitServes(t *testing.T) {
	if !releasebundles.Serves(repo.ReleaseBundles) || releasebundles.Serves(repo.Generic) {
		t.Fatal("Serves names the wrong package type")
	}
	if releasebundles.Message != "Release bundle repositories accept content only from "+
		"release bundle signing and distribution" {
		t.Fatalf("the refusal changed: %q", releasebundles.Message)
	}
}

// No client write lands in a releasebundles repository: deploy, checksum
// deploy, checksum sidecar, folder create, copy or move in, property change,
// delete or move out. Each is refused before anything changes.
func TestUnitClientWritesAreRefused(t *testing.T) {
	w := newWorld(t)
	_, err := w.put(w.ctx, w.rb, "app/1.0/a.bin", "a")
	refused(t, "a deploy", err)
	src := w.mustPut(w.ctx, w.libs, "a.bin", "a")
	_, err = w.items.DeployByChecksum(w.ctx, item.Deploy{
		Target:   item.Target{Repo: w.rb, Path: "app/1.0/a.bin"},
		Declared: kernel.Checksums{SHA256: src.Actual.SHA256},
	})
	refused(t, "a checksum deploy", err)
	_, err = w.items.MakeFolder(w.ctx, item.Target{Repo: w.rb, Path: "app"}, nil, "alice")
	refused(t, "a folder create", err)
	for _, move := range []bool{false, true} {
		res, err := w.items.Transfer(w.ctx, item.Transfer{
			From: item.Target{Repo: w.libs, Path: "a.bin"},
			To:   item.Target{Repo: w.rb, Path: "app/1.0/a.bin"}, Move: move,
		})
		if err != nil || res.Failed != 1 || res.Files != 0 ||
			!strings.Contains(res.Messages[0].Text, releasebundles.Message) {
			t.Errorf("a copy or move (move %v) in = %+v, %v", move, res, err)
		}
	}
	if items, _, err := w.st.Items().Children(w.ctx, w.rb.Key, false, kernel.RootPath,
		kernel.Page{Limit: 10}); err != nil || len(items) != 0 {
		t.Fatalf("the refused writes left %v, %v", items, err)
	}

	// What a bundle write placed is readable, and refused to every other
	// change.
	placed := w.mustPut(w.marked, w.rb, "app/1.0/a.bin", "a")
	got, err := w.st.Items().Get(w.ctx, w.rb.Key, false, "app/1.0/a.bin")
	if err != nil || got.ID != placed.ID {
		t.Fatalf("read = %+v, %v", got, err)
	}
	_, err = w.items.RecordChecksum(w.ctx, item.Target{Repo: w.rb, Path: placed.FullPath()},
		item.SHA1, placed.Actual.SHA1)
	refused(t, "a checksum sidecar", err)
	err = w.items.Annotate(w.ctx, w.rb, placed, model.Properties{"k": {"v"}}, nil)
	refused(t, "a property set", err)
	err = w.items.Annotate(w.ctx, w.rb, placed, nil, []string{"k"})
	refused(t, "a property removal", err)
	for _, p := range []string{placed.FullPath(), "app", ""} {
		_, err = w.items.Delete(w.ctx, item.Target{Repo: w.rb, Path: p}, "alice")
		refused(t, "a delete of "+p, err)
	}
	res, err := w.items.Transfer(w.ctx, item.Transfer{
		From: item.Target{Repo: w.rb, Path: placed.FullPath()},
		To:   item.Target{Repo: w.libs, Path: "moved.bin"}, Move: true,
	})
	if err == nil && res.Failed == 0 {
		t.Errorf("a move out = %+v", res)
	}
	if _, err := w.st.Items().Get(w.ctx, w.rb.Key, false, placed.FullPath()); err != nil {
		t.Fatalf("a refused change removed the file: %v", err)
	}
	// A copy out only reads.
	res, err = w.items.Transfer(w.ctx, item.Transfer{
		From: item.Target{Repo: w.rb, Path: placed.FullPath()},
		To:   item.Target{Repo: w.libs, Path: "copied.bin"},
	})
	if err != nil || res.Files != 1 {
		t.Fatalf("a copy out = %+v, %v", res, err)
	}
}

// Marked writes pass every hook and still meet the generic policy.
func TestUnitBundleWritesPass(t *testing.T) {
	w := newWorld(t)
	it := w.mustPut(w.marked, w.rb, "app/1.0/a.bin", "a")
	if _, err := w.items.MakeFolder(w.marked, item.Target{Repo: w.rb, Path: "other"}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.items.Annotate(w.marked, w.rb, it, model.Properties{"k": {"v"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.items.Delete(w.marked, item.Target{Repo: w.rb, Path: it.FullPath()}, ""); err != nil {
		t.Fatal(err)
	}
	blackedOut := true
	w.rb.BlackedOut = &blackedOut
	_, err := w.put(w.marked, w.rb, "app/1.0/b.bin", "b")
	var r *format.RejectionError
	if !errors.As(err, &r) || r.Status != http.StatusNotFound {
		t.Fatalf("a bundle write into a blacked-out repository = %v", err)
	}
}

// A federated member's change passes Deleting, which the apply asks, so a
// bundle file removed on one member is removed on the others.
func TestUnitFederatedDeletePasses(t *testing.T) {
	h := releasebundles.Handler{}
	remote := artifactevents.WithRemote(context.Background())
	if err := h.Deleting(remote, format.Env{}, repo.Config{}, model.Item{}); err != nil {
		t.Fatal(err)
	}
	if err := h.AdmitFolder(remote, format.Env{}, repo.Config{}, "a"); err != nil {
		t.Fatal(err)
	}
	if err := h.AdmitAnnotation(remote, format.Env{}, repo.Config{}, model.Item{}, format.Annotation{}); err != nil {
		t.Fatal(err)
	}
	refused(t, "an unmarked Deleting", h.Deleting(context.Background(), format.Env{}, repo.Config{}, model.Item{}))
	// Reads stay the generic format's.
	if h.Classify(repo.Config{}, "a.bin") != format.ClassUnique {
		t.Fatal("bundle content is not unique content")
	}
}

// The content a bundle write stores is the content read back.
func TestUnitReadsAreUnchanged(t *testing.T) {
	w := newWorld(t)
	it := w.mustPut(w.marked, w.rb, "app/1.0/a.bin", "hello")
	rc, _, err := w.items.Blobs.Open(w.ctx, it.Actual.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil || !bytes.Equal(body, []byte("hello")) {
		t.Fatalf("read %q, %v", body, err)
	}
}
