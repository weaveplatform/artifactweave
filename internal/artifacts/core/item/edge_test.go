package item

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// wantEdgeRefusal fails unless err is the edge's 403 for key.
func wantEdgeRefusal(t *testing.T, what, key string, err error) {
	t.Helper()
	var rejected *format.RejectionError
	if !errors.As(err, &rejected) || rejected.Status != http.StatusForbidden ||
		!strings.Contains(rejected.Message, "'"+key+"' is read-only on an edge") {
		t.Fatalf("%s: %v", what, err)
	}
}

// On an edge every client write path into a local or federated repository
// other than artifactory-edge-uploads answers 403 before it stores
// anything, and leaves what was there.
func TestUnitEdgeGateRefusesClientWrites(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	held := w.must("held.txt", "held")
	fed := w.addRepo(repo.Config{Key: "fed", Class: repo.Federated})
	w.svc.EdgeRole = true
	for _, c := range []repo.Config{w.loc, fed} {
		target := Target{Repo: c, Path: "a/new.txt"}
		checksum := Deploy{Target: target, Declared: kernel.Checksums{SHA256: held.Actual.SHA256}}
		paths := map[string]func() error{
			"deploy": func() error {
				_, err := w.svc.Deploy(ctx, Deploy{Target: target, Body: strings.NewReader("x")})
				return err
			},
			"committed deploy": func() error {
				_, err := w.svc.DeployCommitted(ctx, Deploy{Target: target}, blob.Info{Size: held.Size})
				return err
			},
			"checksum deploy": func() error { _, err := w.svc.DeployByChecksum(ctx, checksum); return err },
			"explode": func() error {
				_, err := w.svc.Explode(ctx, Explode{Deploy: Deploy{Target: target, Body: bytes.NewReader(nil)}})
				return err
			},
			"folder": func() error { _, err := w.svc.MakeFolder(ctx, Target{Repo: c, Path: "dir"}, nil, "alice"); return err },
			"sidecar": func() error {
				_, err := w.svc.RecordChecksum(ctx, Target{Repo: c, Path: "held.txt"}, SHA1, held.Actual.SHA1)
				return err
			},
			"properties": func() error {
				return w.svc.Annotate(ctx, c, model.Item{RepoKey: c.Key, Name: "held.txt"}, model.Properties{"k": {"v"}}, nil)
			},
			"delete": func() error { _, err := w.svc.Delete(ctx, Target{Repo: c, Path: "held.txt"}, "alice"); return err },
			"restore": func() error {
				_, err := w.svc.Restore(ctx, target, model.TrashRecord{}, "alice")
				return err
			},
			"copy into": func() error {
				_, err := w.svc.Transfer(ctx, Transfer{From: Target{Repo: w.loc, Path: "held.txt"}, To: target})
				return err
			},
		}
		for name, write := range paths {
			wantEdgeRefusal(t, c.Key+" "+name, c.Key, write())
		}
	}
	if it, ok := w.get(w.loc, "held.txt"); !ok || it.Actual != held.Actual {
		t.Fatal("a refused write changed the repository")
	}
	if _, ok := w.get(w.loc, "a/new.txt"); ok {
		t.Fatal("a refused write stored a file")
	}

	// A move out of a read-only repository removes from it, so it is
	// refused too, even into the uploads repository.
	uploads := w.addRepo(artapi.EdgeUploads())
	_, err := w.svc.Transfer(ctx, Transfer{
		From: Target{Repo: w.loc, Path: "held.txt"}, To: Target{Repo: uploads, Path: "held.txt"}, Move: true,
	})
	wantEdgeRefusal(t, "move out", w.loc.Key, err)
}

// What passes on an edge: every write into artifactory-edge-uploads, the
// writes that carry the bundle-write or federated marker into any
// repository, a remote cache's writes, the system repositories' and every
// write of a service without the role.
func TestUnitEdgeGateAdmits(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	held := w.must("held.txt", "held")
	uploads := w.addRepo(artapi.EdgeUploads())
	buildInfo := w.addRepo(repo.Config{Key: accessapi.BuildInfoRepository, Class: repo.Local, PackageType: repo.BuildInfo})
	w.svc.EdgeRole = true

	for _, c := range []repo.Config{uploads, buildInfo} {
		if _, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: c, Path: "a.txt"}, Body: strings.NewReader("a")}); err != nil {
			t.Fatalf("deploy into %s: %v", c.Key, err)
		}
		if _, err := w.svc.Delete(ctx, Target{Repo: c, Path: "a.txt"}, "alice"); err != nil {
			t.Fatalf("delete from %s: %v", c.Key, err)
		}
	}
	if _, err := w.svc.Transfer(ctx, Transfer{
		From: Target{Repo: w.loc, Path: "held.txt"}, To: Target{Repo: uploads, Path: "copied.txt"},
	}); err != nil {
		t.Fatalf("copy out of a read-only repository: %v", err)
	}
	if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: "bundle/a.txt", SHA256: held.Actual.SHA256}); err != nil {
		t.Fatalf("bundle write: %v", err)
	}
	if err := w.svc.DeleteBundle(ctx, w.loc, "bundle/a.txt"); err != nil {
		t.Fatalf("bundle delete: %v", err)
	}
	remote := artifactevents.WithRemote(context.Background())
	if _, err := w.svc.Deploy(remote, Deploy{Target: Target{Repo: w.loc, Path: "fed.txt"}, Body: strings.NewReader("f")}); err != nil {
		t.Fatalf("federated member's write: %v", err)
	}

	w.svc.EdgeRole = false
	if _, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: w.loc, Path: "plain.txt"}, Body: strings.NewReader("p")}); err != nil {
		t.Fatalf("a write without the role: %v", err)
	}
}

// On an edge the gate lets a client's write into a release bundle v2
// storing repository through, local or federated, so the answer is the
// repository's own: its format's for a write, the storing gate's 400 for a
// delete, not the edge's 403. The exemption is by package type and key
// together: a generic repository under such a key and a releasebundles
// repository under another are read-only like any other.
func TestUnitEdgeGateExemptsStoringRepositories(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	w.svc.EdgeRole = true
	for _, c := range []repo.Config{
		{Key: "release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles},
		{Key: "p-release-bundles-v2", Class: repo.Federated, PackageType: repo.ReleaseBundles},
	} {
		c = w.addRepo(c)
		if err := w.svc.EdgeGate(ctx, c, false); err != nil {
			t.Fatalf("the gate on %s: %v", c.Key, err)
		}
		// The world's service has no releasebundles format, so what the
		// gate lets through lands: the format's refusal is its own test's.
		it, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: c, Path: "app/1/a.txt"}, Body: strings.NewReader("a")})
		if err != nil {
			t.Fatalf("deploy into %s: %v", c.Key, err)
		}
		if err := w.svc.Annotate(ctx, c, it, model.Properties{"k": {"v"}}, nil); err != nil {
			t.Fatalf("annotate in %s: %v", c.Key, err)
		}
		_, err = w.svc.Delete(ctx, Target{Repo: c, Path: "app/1/a.txt"}, "alice")
		var rejected *format.RejectionError
		if !errors.As(err, &rejected) || rejected.Status != http.StatusBadRequest ||
			rejected.Message != "Undeploy of path: '"+c.Key+"/app/1/a.txt' was canceled: "+
				"Forbidden to delete artifacts from Release Bundles repository "+c.Key+"/app/1/a.txt" {
			t.Fatalf("delete from %s: %v", c.Key, err)
		}
		if _, ok := w.get(c, "app/1/a.txt"); !ok {
			t.Fatalf("the refused delete removed the file of %s", c.Key)
		}
	}
	for _, c := range []repo.Config{
		{Key: "x-release-bundles-v2", Class: repo.Local, PackageType: repo.Generic},
		{Key: "other-bundles", Class: repo.Local, PackageType: repo.ReleaseBundles},
	} {
		c = w.addRepo(c)
		_, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: c, Path: "a.txt"}, Body: strings.NewReader("a")})
		wantEdgeRefusal(t, "deploy into "+c.Key, c.Key, err)
	}
}

// A Smart Remote's cache fill passes the gate on an edge.
func TestUnitEdgeGateAdmitsRemoteCache(t *testing.T) {
	w, u := remoteWorld(t)
	w.svc.EdgeRole = true
	if _, err := w.svc.Cache(t.Context(), u); err != nil {
		t.Fatal(err)
	}
}
