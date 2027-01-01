package releasebundles_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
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
	rejected(t, what, err, http.StatusForbidden, releasebundles.Message)
}

// rejected checks err is the format's refusal with status and message.
func rejected(t *testing.T, what string, err error, status int, message string) {
	t.Helper()
	var r *format.RejectionError
	if !errors.As(err, &r) || r.Status != status || r.Message != message {
		t.Errorf("%s = %v", what, err)
	}
}

// notDeployed is 7.x's 404 for a deploy into release-bundles.
const notDeployed = "Could not find a local repository named release-bundles to deploy to."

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
// delete, or copy or move out. Each is refused before anything changes: a
// deploy, checksum deploy or folder create with 7.x's 404, a copy or move
// either way with its 400, the rest with the format's 403.
func TestUnitClientWritesAreRefused(t *testing.T) {
	w := newWorld(t)
	_, err := w.put(w.ctx, w.rb, "app/1.0/a.bin", "a")
	rejected(t, "a deploy", err, http.StatusNotFound, notDeployed)
	src := w.mustPut(w.ctx, w.libs, "a.bin", "a")
	_, err = w.items.DeployByChecksum(w.ctx, item.Deploy{
		Target:   item.Target{Repo: w.rb, Path: "app/1.0/a.bin"},
		Declared: kernel.Checksums{SHA256: src.Actual.SHA256},
	})
	rejected(t, "a checksum deploy", err, http.StatusNotFound, notDeployed)
	_, err = w.items.MakeFolder(w.ctx, item.Target{Repo: w.rb, Path: "app"}, nil, "alice")
	rejected(t, "a folder create", err, http.StatusNotFound, notDeployed)
	for _, move := range []bool{false, true} {
		for _, dry := range []bool{false, true} {
			_, err := w.items.Transfer(w.ctx, item.Transfer{
				From: item.Target{Repo: w.libs, Path: "a.bin"},
				To:   item.Target{Repo: w.rb, Path: "app/1.0/a.bin"}, Move: move, Dry: dry,
			})
			if !errors.Is(err, item.ErrInvalidTransfer) || !strings.HasSuffix(err.Error(), item.ReleaseBundlesTransfer) {
				t.Errorf("a copy or move (move %v, dry %v) in = %v", move, dry, err)
			}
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
	rejected(t, "a checksum sidecar", err, http.StatusNotFound, notDeployed)
	err = w.items.Annotate(w.ctx, w.rb, placed, model.Properties{"k": {"v"}}, nil)
	refused(t, "a property set", err)
	err = w.items.Annotate(w.ctx, w.rb, placed, nil, []string{"k"})
	refused(t, "a property removal", err)
	for _, p := range []string{placed.FullPath(), "app", ""} {
		_, err = w.items.Delete(w.ctx, item.Target{Repo: w.rb, Path: p}, "alice")
		refused(t, "a delete of "+p, err)
	}
	// A copy out only reads, yet 7.x refuses it as it refuses a move out.
	for _, move := range []bool{false, true} {
		_, err := w.items.Transfer(w.ctx, item.Transfer{
			From: item.Target{Repo: w.rb, Path: placed.FullPath()},
			To:   item.Target{Repo: w.libs, Path: "out.bin"}, Move: move,
		})
		if !errors.Is(err, item.ErrInvalidTransfer) || !strings.HasSuffix(err.Error(), item.ReleaseBundlesTransfer) {
			t.Errorf("a copy or move (move %v) out = %v", move, err)
		}
	}
	if _, err := w.st.Items().Get(w.ctx, w.rb.Key, false, placed.FullPath()); err != nil {
		t.Fatalf("a refused change removed the file: %v", err)
	}
	if _, err := w.st.Items().Get(w.ctx, w.libs.Key, false, "out.bin"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a refused copy out landed: %v", err)
	}
}

// Admit answers a copy or move landing that reaches it with the transfer's
// 400, not the deploy's 404; only a bundle write's transfer gets that far,
// and it passes.
func TestUnitAdmitCopyOrMove(t *testing.T) {
	h := releasebundles.Handler{}
	c := repo.Config{Key: "rb"}
	for _, op := range []format.Op{format.OpCopy, format.OpMove} {
		_, err := h.Admit(context.Background(), format.Env{}, c, format.Write{Op: op, Path: "a.bin"})
		rejected(t, "an unmarked copy or move", err, http.StatusBadRequest, item.ReleaseBundlesTransfer)
	}
	_, err := h.Admit(context.Background(), format.Env{}, c, format.Write{Op: format.OpDeploy, Path: "a.bin"})
	rejected(t, "an unmarked deploy", err, http.StatusNotFound, "Could not find a local repository named rb to deploy to.")
}

// A bundle write's transfer into or out of a releasebundles repository is
// not refused by the transfer's own check.
func TestUnitBundleTransferPasses(t *testing.T) {
	w := newWorld(t)
	w.mustPut(w.marked, w.rb, "app/1.0/a.bin", "a")
	res, err := w.items.Transfer(w.marked, item.Transfer{
		From: item.Target{Repo: w.rb, Path: "app/1.0/a.bin"},
		To:   item.Target{Repo: w.libs, Path: "out.bin"},
	})
	if err != nil || res.Files != 1 {
		t.Fatalf("a marked copy out = %+v, %v", res, err)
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

// The text of a v2 storing repository's delete refusal for p of key.
func v2Delete(key, p string) string {
	full := key + "/" + p
	return "Undeploy of path: '" + full + "' was canceled: " +
		"Forbidden to delete artifacts from Release Bundles repository " + full
}

// A release bundle v2 storing repository (a releasebundles repository
// whose key is release-bundles-v2 or ends in -release-bundles-v2) refuses
// the client writes release-bundles refuses, with the 400s captured from
// 7.x: the deploy's for a deploy, a checksum deploy, a sidecar and a
// folder create; the property's for a set and a removal; the delete's,
// naming the repository and the path asked, for a file, a folder, an empty
// folder and the root, before any item is visited; the transfer's for a
// copy or move either way, a move out included. Nothing changes. A generic
// repository under such a key is an ordinary one.
func TestUnitV2ClientWritesAreRefused(t *testing.T) {
	for _, key := range []string{"release-bundles-v2", "p-release-bundles-v2", "P-Release-Bundles-V2"} {
		t.Run(key, func(t *testing.T) {
			w := newWorld(t)
			v2 := w.repo(key, repo.ReleaseBundles)
			_, err := w.put(w.ctx, v2, "app/1.0/a.bin", "a")
			rejected(t, "a deploy", err, http.StatusBadRequest, item.StoringDeploy)
			src := w.mustPut(w.ctx, w.libs, "a.bin", "a")
			_, err = w.items.DeployByChecksum(w.ctx, item.Deploy{
				Target:   item.Target{Repo: v2, Path: "app/1.0/a.bin"},
				Declared: kernel.Checksums{SHA256: src.Actual.SHA256},
			})
			rejected(t, "a checksum deploy", err, http.StatusBadRequest, item.StoringDeploy)
			_, err = w.items.MakeFolder(w.ctx, item.Target{Repo: v2, Path: "app"}, nil, "alice")
			rejected(t, "a folder create", err, http.StatusBadRequest, item.StoringDeploy)
			for _, move := range []bool{false, true} {
				for _, dry := range []bool{false, true} {
					_, err := w.items.Transfer(w.ctx, item.Transfer{
						From: item.Target{Repo: w.libs, Path: "a.bin"},
						To:   item.Target{Repo: v2, Path: "app/1.0/a.bin"}, Move: move, Dry: dry,
					})
					if !errors.Is(err, item.ErrInvalidTransfer) || !strings.HasSuffix(err.Error(), ": "+item.StoringTransfer) {
						t.Errorf("a copy or move (move %v, dry %v) in = %v", move, dry, err)
					}
				}
			}
			if items, _, err := w.st.Items().Children(w.ctx, v2.Key, false, kernel.RootPath,
				kernel.Page{Limit: 10}); err != nil || len(items) != 0 {
				t.Fatalf("the refused writes left %v, %v", items, err)
			}

			placed := w.mustPut(w.marked, v2, "app/1.0/a.bin", "a")
			if _, err := w.items.MakeFolder(w.marked, item.Target{Repo: v2, Path: "empty"}, nil, ""); err != nil {
				t.Fatal(err)
			}
			_, err = w.items.RecordChecksum(w.ctx, item.Target{Repo: v2, Path: placed.FullPath()},
				item.SHA1, placed.Actual.SHA1)
			rejected(t, "a checksum sidecar", err, http.StatusBadRequest, item.StoringDeploy)
			err = w.items.Annotate(w.ctx, v2, placed, model.Properties{"k": {"v"}}, nil)
			rejected(t, "a property set", err, http.StatusBadRequest, item.StoringProperty)
			err = w.items.Annotate(w.ctx, v2, placed, nil, []string{"k"})
			rejected(t, "a property removal", err, http.StatusBadRequest, item.StoringProperty)
			// The path RB-04 opens to a caller who may annotate the bundle
			// is refused like any other until then.
			evd := w.mustPut(w.marked, v2, "app/1.0/release-bundle.json.evd", "{}")
			err = w.items.Annotate(w.ctx, v2, evd, model.Properties{"k": {"v"}}, nil)
			rejected(t, "a property set on the evidence file", err, http.StatusBadRequest, item.StoringProperty)
			for _, p := range []string{placed.FullPath(), "app", "empty", "missing/b.bin", ""} {
				_, err = w.items.Delete(w.ctx, item.Target{Repo: v2, Path: p}, "alice")
				rejected(t, "a delete of "+p, err, http.StatusBadRequest, v2Delete(v2.Key, p))
			}
			for _, move := range []bool{false, true} {
				_, err := w.items.Transfer(w.ctx, item.Transfer{
					From: item.Target{Repo: v2, Path: placed.FullPath()},
					To:   item.Target{Repo: w.libs, Path: "out.bin"}, Move: move,
				})
				if !errors.Is(err, item.ErrInvalidTransfer) || !strings.HasSuffix(err.Error(), ": "+item.StoringTransfer) {
					t.Errorf("a copy or move (move %v) out = %v", move, err)
				}
			}
			// Between the two kinds of releasebundles repository the v2
			// text is the one given.
			_, err = w.items.Transfer(w.ctx, item.Transfer{
				From: item.Target{Repo: w.rb, Path: "x.bin"}, To: item.Target{Repo: v2, Path: "x.bin"},
			})
			if !errors.Is(err, item.ErrInvalidTransfer) || !strings.HasSuffix(err.Error(), ": "+item.StoringTransfer) {
				t.Errorf("a copy from release-bundles = %v", err)
			}
			for _, p := range []string{placed.FullPath(), "empty", evd.FullPath()} {
				if _, err := w.st.Items().Get(w.ctx, v2.Key, false, p); err != nil {
					t.Fatalf("a refused change removed %s: %v", p, err)
				}
			}
			props, err := w.st.Items().Properties(w.ctx, placed.ID)
			if err != nil || len(props) != 0 {
				t.Fatalf("a refused property change left %v, %v", props, err)
			}
			if _, err := w.st.Items().Get(w.ctx, w.libs.Key, false, "out.bin"); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("a refused copy out landed: %v", err)
			}

			// A bundle write and a federated member's change still pass.
			if err := w.items.Annotate(w.marked, v2, placed, model.Properties{"k": {"v"}}, nil); err != nil {
				t.Fatal(err)
			}
			remote := artifactevents.WithRemote(w.ctx)
			if _, err := w.items.Delete(remote, item.Target{Repo: v2, Path: "empty"}, ""); err != nil {
				t.Fatalf("a federated member's delete: %v", err)
			}
			if err := w.items.DeleteBundle(w.ctx, v2, placed.FullPath()); err != nil {
				t.Fatalf("a bundle delete: %v", err)
			}
			if _, err := w.st.Items().Get(w.ctx, v2.Key, false, placed.FullPath()); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("after the bundle delete: %v", err)
			}
		})
	}

	t.Run("GenericKeyIsOrdinary", func(t *testing.T) {
		w := newWorld(t)
		plain := w.repo("x-release-bundles-v2", repo.Generic)
		it := w.mustPut(w.ctx, plain, "a.bin", "a")
		if err := w.items.Annotate(w.ctx, plain, it, model.Properties{"k": {"v"}}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := w.items.Transfer(w.ctx, item.Transfer{
			From: item.Target{Repo: plain, Path: "a.bin"}, To: item.Target{Repo: w.libs, Path: "copied.bin"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.items.Delete(w.ctx, item.Target{Repo: plain, Path: "a.bin"}, "alice"); err != nil {
			t.Fatal(err)
		}
	})

	// The hooks decide by the repository they are given, whichever road a
	// request takes to them.
	t.Run("Hooks", func(t *testing.T) {
		h := releasebundles.Handler{}
		ctx := context.Background()
		v2 := repo.Config{Key: "release-bundles-v2", PackageType: repo.ReleaseBundles}
		for _, op := range []format.Op{format.OpCopy, format.OpMove} {
			_, err := h.Admit(ctx, format.Env{}, v2, format.Write{Op: op, Path: "a.bin"})
			rejected(t, "an unmarked copy or move landing", err, http.StatusBadRequest, item.StoringTransfer)
		}
		it := model.Item{Path: "app/1.0", Name: "a.bin"}
		rejected(t, "an unmarked Deleting", h.Deleting(ctx, format.Env{}, v2, it),
			http.StatusBadRequest, v2Delete("release-bundles-v2", it.FullPath()))
		remote := artifactevents.WithRemote(ctx)
		if err := h.Deleting(remote, format.Env{}, v2, it); err != nil {
			t.Fatal(err)
		}
		if err := h.AdmitFolder(remote, format.Env{}, v2, "a"); err != nil {
			t.Fatal(err)
		}
		if err := h.AdmitAnnotation(remote, format.Env{}, v2, it, format.Annotation{}); err != nil {
			t.Fatal(err)
		}
	})
}

// TestUnitManifestAnnotationAdmitted: a client's property change on the
// signed statement of a release bundle v2 version is decided by the
// function the environment carries, and refused like every other path's
// when the environment carries none. No other path, and no other
// repository, asks the function.
func TestUnitManifestAnnotationAdmitted(t *testing.T) {
	h := releasebundles.Handler{}
	ctx := context.Background()
	v2 := repo.Config{Key: "alpha-release-bundles-v2", PackageType: repo.ReleaseBundles}
	manifest := model.Item{Path: "app/1.0.0", Name: "release-bundle.json.evd"}
	var asked []string
	deciding := func(answer error) format.Env {
		return format.Env{ManifestAnnotation: func(_ context.Context, repository, name, version string) error {
			asked = append(asked, repository+" "+name+" "+version)
			return answer
		}}
	}

	if err := h.AdmitAnnotation(ctx, deciding(nil), v2, manifest, format.Annotation{}); err != nil {
		t.Fatalf("a change the function allows: %v", err)
	}
	if err := h.AdmitAnnotation(ctx, deciding(kernel.ErrForbidden), v2, manifest, format.Annotation{}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a change the function refuses: %v", err)
	}
	if want := []string{"alpha-release-bundles-v2 app 1.0.0", "alpha-release-bundles-v2 app 1.0.0"}; !slices.Equal(asked, want) {
		t.Fatalf("the function was asked %q, want %q", asked, want)
	}
	rejected(t, "a change with no function", h.AdmitAnnotation(ctx, format.Env{}, v2, manifest, format.Annotation{}),
		http.StatusBadRequest, item.StoringProperty)

	asked = nil
	for what, it := range map[string]model.Item{
		"a file of the version":         {Path: "app/1.0.0/artifacts/generic", Name: "a.txt"},
		"the version's folder":          {Path: "app", Name: "1.0.0", Folder: true},
		"a folder named as a statement": {Path: "app/1.0.0", Name: "release-bundle.json.evd", Folder: true},
		"a statement one level down":    {Path: "app/1.0.0/artifacts", Name: "release-bundle.json.evd"},
	} {
		rejected(t, what, h.AdmitAnnotation(ctx, deciding(nil), v2, it, format.Annotation{}),
			http.StatusBadRequest, item.StoringProperty)
	}
	// The v1 repository keeps its own refusal for the same path.
	v1 := repo.Config{Key: "release-bundles", PackageType: repo.ReleaseBundles}
	var refusal *format.RejectionError
	if err := h.AdmitAnnotation(ctx, deciding(nil), v1, manifest, format.Annotation{}); !errors.As(err, &refusal) ||
		refusal.Message == item.StoringProperty {
		t.Fatalf("the path in the v1 repository: %v", err)
	}
	if len(asked) != 0 {
		t.Fatalf("the function was asked about %q", asked)
	}
	// A bundle write is no client's change and asks nobody.
	if err := h.AdmitAnnotation(artifactevents.WithRemote(ctx), deciding(kernel.ErrForbidden), v2, manifest, format.Annotation{}); err != nil ||
		len(asked) != 0 {
		t.Fatalf("a placed change: %v, asked %q", err, asked)
	}
}
