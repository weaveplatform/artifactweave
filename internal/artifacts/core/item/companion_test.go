package item

import (
	"errors"
	"slices"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// uploaded commits body for path in the world's local repository and
// returns its deploy.
func (w *world) uploaded(path, body string) CommittedDeploy {
	w.t.Helper()
	d := Deploy{Target: Target{Repo: w.loc, Path: path}, Body: strings.NewReader(body), By: "alice"}
	info, err := w.svc.Upload(w.t.Context(), d)
	if err != nil {
		w.t.Fatal(err)
	}
	return CommittedDeploy{Deploy: d, Info: info}
}

// neither fails when the file or its companion is stored.
func (w *world) neither(what string, paths ...string) {
	w.t.Helper()
	for _, p := range paths {
		if _, ok := w.get(w.loc, p); ok {
			w.t.Fatalf("%s: %s is stored", what, p)
		}
	}
}

// A file and its companion are inspected before one transaction and written
// in it, the file first.
func TestUnitDeployWithCompanion(t *testing.T) {
	w, hooks := recording(t)
	file, companion := w.uploaded("p/a.tgz", "tarball"), w.uploaded("p/a.sigstore", "bundle")
	file.IfAbsent = true
	hooks.reset()
	it, err := w.svc.DeployWithCompanion(t.Context(), file, companion)
	if err != nil || it.FullPath() != "p/a.tgz" {
		t.Fatalf("%+v %v", it, err)
	}
	var order []string
	for _, call := range hooks.order {
		if strings.HasPrefix(call, "inspect ") || strings.HasPrefix(call, "deployed ") {
			order = append(order, call)
		}
	}
	if len(order) != 4 || !strings.HasPrefix(order[1], "inspect ") ||
		!strings.Contains(order[2], "p/a.tgz") || !strings.Contains(order[3], "p/a.sigstore") {
		t.Fatalf("hooks ran %q", hooks.order)
	}
	for p, body := range map[string]string{"p/a.tgz": "tarball", "p/a.sigstore": "bundle"} {
		if got, ok := w.get(w.loc, p); !ok || got.Actual != sums(body) || w.refs(got.Actual.SHA256) != 1 {
			t.Fatalf("%s: %+v", p, got)
		}
	}
}

// Whatever refuses the file or its companion leaves neither behind.
func TestUnitDeployWithCompanionStoresBothOrNeither(t *testing.T) {
	const tgz, bundle = "p/a.tgz", "p/a.sigstore"
	for _, c := range []struct {
		name    string
		arrange func(t *testing.T, w *world, file, companion *CommittedDeploy)
		want    error
	}{
		{"companion path is a folder", func(t *testing.T, w *world, _, _ *CommittedDeploy) {
			t.Helper()
			if _, err := w.svc.MakeFolder(t.Context(), Target{Repo: w.loc, Path: bundle}, nil, "alice"); err != nil {
				t.Fatal(err)
			}
		}, ErrConflict},
		{"malformed checksum", func(_ *testing.T, _ *world, _, companion *CommittedDeploy) {
			companion.Declared = kernel.Checksums{SHA1: "zz"}
		}, ErrBadChecksum},
		{"unreadable content", func(_ *testing.T, w *world, _, _ *CommittedDeploy) {
			w.svc.Formats = func(repo.PackageType) format.Handler { return &recorder{calls: map[string]bool{}, inspectErr: errBoom} }
		}, errBoom},
		{"failed write", func(_ *testing.T, w *world, _, _ *CommittedDeploy) {
			w.svc.Store = faulty{w.db, "put:" + bundle}
		}, errBoom},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			file, companion := w.uploaded(tgz, "tarball"), w.uploaded(bundle, "bundle")
			c.arrange(t, w, &file, &companion)
			if _, err := w.svc.DeployWithCompanion(t.Context(), file, companion); !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			w.neither(c.name, tgz)
			if got, ok := w.get(w.loc, bundle); ok && !got.Folder {
				t.Fatalf("companion stored: %+v", got)
			}
			if _, err := w.db.Blobs().Get(t.Context(), sums("tarball").SHA256); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("the refused file left a reference: %v", err)
			}
		})
	}
}

// A file already published keeps its content and its companion.
func TestUnitDeployWithCompanionIfAbsent(t *testing.T) {
	w := newWorld(t)
	w.must("p/a.tgz", "first")
	w.must("p/a.sigstore", "first bundle")
	file, companion := w.uploaded("p/a.tgz", "second"), w.uploaded("p/a.sigstore", "second bundle")
	file.IfAbsent = true
	if _, err := w.svc.DeployWithCompanion(t.Context(), file, companion); !errors.Is(err, ErrExists) {
		t.Fatalf("%v, want ErrExists", err)
	}
	for p, body := range map[string]string{"p/a.tgz": "first", "p/a.sigstore": "first bundle"} {
		if got, _ := w.get(w.loc, p); got.Actual != sums(body) {
			t.Fatalf("%s replaced: %+v", p, got)
		}
	}
}

// BEFORE_CREATE is asked for each path before the transaction, and a refusal
// of the companion stores no file; an edge refuses both unasked.
func TestUnitDeployWithCompanionGates(t *testing.T) {
	w, g, _ := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeCreate: {}})
	file, companion := w.uploaded("p/a.tgz", "tarball"), w.uploaded("p/a.sigstore", "bundle")
	w.svc.Gate = &refusePath{fakeGate: g, path: "p/a.sigstore"}
	_, err := w.svc.DeployWithCompanion(t.Context(), file, companion)
	wantRefused(t, "companion", artapi.ActionBeforeCreate, err)
	want := []string{"BEFORE_CREATE libs/p/a.tgz", "BEFORE_CREATE libs/p/a.sigstore"}
	if got := g.actions(); !slices.Equal(got, want) {
		t.Fatalf("asked %q", got)
	}
	w.neither("refused companion", "p/a.tgz", "p/a.sigstore")

	w.svc.EdgeRole = true
	_, err = w.svc.DeployWithCompanion(t.Context(), file, companion)
	wantEdgeRefusal(t, "companion", w.loc.Key, err)
	w.neither("edge", "p/a.tgz", "p/a.sigstore")
}

// Content garbage collection is removing refuses both files, and the
// removal of that content alone is finished, so a repeated publish succeeds.
func TestUnitDeployWithCompanionCollected(t *testing.T) {
	w := newWorld(t)
	file, companion := w.uploaded("p/a.tgz", "tarball"), w.uploaded("p/a.sigstore", "bundle")
	if _, err := w.db.Blobs().MarkDeleting(t.Context(), blob.Blob{
		Checksums: sums("bundle"), Size: int64(len("bundle")),
	}, at); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.DeployWithCompanion(t.Context(), file, companion); !errors.Is(err, ErrCollected) {
		t.Fatalf("%v, want ErrCollected", err)
	}
	w.neither("collected", "p/a.tgz", "p/a.sigstore")
	for body, want := range map[string]bool{"tarball": true, "bundle": false} {
		if ok, err := w.svc.Blobs.Exists(t.Context(), sums(body).SHA256); err != nil || ok != want {
			t.Fatalf("%s: kept %v, want %v (%v)", body, ok, want, err)
		}
	}
	file, companion = w.uploaded("p/a.tgz", "tarball"), w.uploaded("p/a.sigstore", "bundle")
	if _, err := w.svc.DeployWithCompanion(t.Context(), file, companion); err != nil {
		t.Fatal(err)
	}
}
