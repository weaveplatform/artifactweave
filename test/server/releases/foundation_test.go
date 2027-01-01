package releases_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// TestAccBundleV2Foundation is the integrated scenario of the foundation
// (epic #2825), on every store: a version's row and its signed statement's
// file are written in one transaction into a storing repository that
// Ensure created; a user with Read on the bundle reads the version and one
// without is refused; the file downloads; a client's deploy beside it is
// the captured 400; and a failure after the file is written, in the same
// transaction, leaves neither the row nor the file. The stores and the
// ports are the real ones: the failure is an error the transaction's own
// function returns after BundleItems.Put.
func TestAccBundleV2Foundation(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})

		// Ensure runs outside any transaction, which is its contract.
		if _, err := w.artifacts.ReleaseBundleRepositories.Find(ctx, ""); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("the storing repository before it is made: %v", err)
		}
		made, err := w.artifacts.ReleaseBundleRepositories.Ensure(ctx, "")
		if err != nil || made.Key != storing || made.PackageType != repo.ReleaseBundles || made.Class != repo.Local {
			t.Fatalf("Ensure made %+v, %v", made, err)
		}
		if again, err := w.artifacts.ReleaseBundleRepositories.Ensure(ctx, ""); err != nil || again.Key != made.Key {
			t.Fatalf("a second Ensure answered %+v, %v", again, err)
		}

		const signed = `{"payload":"e30=","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"k","sig":"c2ln"}]}`
		errAfter := errors.New("the write after the file failed")
		write := func(k model.VersionKey, after error) error {
			return w.rel.Tx(ctx, func(ctx context.Context) error {
				if err := w.rel.Versions().Create(ctx, model.Version{
					Key: k, Origin: model.BundleSource, Status: model.VersionCompleted, KeyName: model.DefaultKeyName,
					ServiceID: instanceID, CreatedBy: "admin", Created: tick(0), Updated: tick(0),
					ReleaseStatus: model.PreRelease,
				}); err != nil {
					return err
				}
				if err := w.artifacts.BundleItems.Put(ctx, artifactsapi.BundlePut{
					Repository: k.Repository, Path: k.ManifestPath(), Content: []byte(signed),
				}); err != nil {
					return err
				}
				return after
			})
		}
		base := global("base", "1.0.0")
		if err := write(base, nil); err != nil {
			t.Fatalf("the version and its file in one transaction: %v", err)
		}
		tree := []string{base.ManifestPath() + " " + sum(signed)}
		if got := w.tree(storing); !slices.Equal(got, tree) {
			t.Fatalf("the storing repository holds %q, want %q", got, tree)
		}

		// releaser holds Read on the bundles, reader nothing on them.
		status, signature := bundles+"/statuses/base/1.0.0", bundles+"/signatures/base/1.0.0"
		if doc := w.object("the status", w.get("releaser", status)); !reflect.DeepEqual(doc, map[string]any{"status": "COMPLETED"}) {
			t.Fatalf("the status is %v", doc)
		}
		if rec := w.must(w.get("releaser", signature), http.StatusOK); rec.Body.String() != signed {
			t.Fatalf("the signature read answered %q, want %q", rec.Body, signed)
		}
		for _, path := range []string{status, signature} {
			w.must(w.get("reader", path), http.StatusForbidden)
			w.must(w.get("", path), http.StatusUnauthorized)
		}

		file := "/artifactory/" + storing + "/" + base.ManifestPath()
		if rec := w.must(w.get("admin", file), http.StatusOK); rec.Body.String() != signed {
			t.Fatalf("the download answered %q, want %q", rec.Body, signed)
		}
		w.refused("a client's deploy beside the file",
			w.send(http.MethodPut, "/artifactory/"+storing+"/"+base.Folder()+"/extra.txt", "admin", "extra"),
			http.StatusBadRequest, item.StoringDeploy)
		w.refused("a client's deploy over the file", w.send(http.MethodPut, file, "admin", "other"),
			http.StatusBadRequest, item.StoringDeploy)

		// The failure comes after the file is written and inside the same
		// transaction: the row and the file go together.
		lost := global("lost", "1.0.0")
		if err := write(lost, errAfter); !errors.Is(err, errAfter) {
			t.Fatalf("the failing transaction answered %v", err)
		}
		if _, err := w.rel.Versions().Get(ctx, lost); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("the failed transaction left a version: %v", err)
		}
		if rc, err := w.artifacts.BundleItems.Open(ctx, storing, lost.ManifestPath()); !errors.Is(err, kernel.ErrNotFound) {
			if err == nil {
				_ = rc.Close()
			}
			t.Fatalf("the failed transaction left a file: %v", err)
		}
		if got := w.tree(storing); !slices.Equal(got, tree) {
			t.Fatalf("after the failed transaction the storing repository holds %q, want %q", got, tree)
		}
		w.must(w.get("admin", "/artifactory/"+storing+"/"+lost.ManifestPath()), http.StatusNotFound)
		w.must(w.get("admin", bundles+"/statuses/lost/1.0.0"), http.StatusNotFound)
		// What was there before is as it was, and the same write succeeds
		// once nothing fails.
		if got := w.stored(storing, base.ManifestPath()); got != signed {
			t.Fatalf("the first version's file is %q", got)
		}
		if err := write(lost, nil); err != nil {
			t.Fatalf("the write again, without the failure: %v", err)
		}
		w.wantState("after the second write", lost, "COMPLETED")
	})
}
