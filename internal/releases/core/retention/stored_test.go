package retention_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

// folders records the folders DeleteFolder is asked for; err fails it.
type folders struct {
	artifactsapi.BundleItems
	deleted []string
	err     error
}

func (f *folders) DeleteFolder(_ context.Context, repository, path string) error {
	if f.err != nil {
		return f.err
	}
	f.deleted = append(f.deleted, repository+"/"+path)
	return nil
}

// signed stores name/version as a source version in state, created days
// before start, with storing as its storing repository.
func signed(t *testing.T, svc retention.Service, name, version string, state model.BundleState, storing string) {
	t.Helper()
	must(t, svc.Store.Bundles().Create(t.Context(), model.ReleaseBundle{
		Name: name, Version: version, State: state, Origin: model.BundleSource, StoringRepository: storing,
		Created: start.AddDate(0, 0, -5),
	}, nil))
}

// TestUnitRetentionDeleteRemovesStoredFolder: deleting a signed or stored
// source version removes its folder in its storing repository with the
// record, as the bundle view's delete does; an OPEN version has none. A
// folder already gone does not keep the record, and a failing delete
// keeps both.
func TestUnitRetentionDeleteRemovesStoredFolder(t *testing.T) {
	svc, _, _, ctx := world(t)
	items := &folders{}
	svc.Items = items
	signed(t, svc, "app", "1", model.BundleStored, "rb")
	signed(t, svc, "app", "2", model.BundleSigned, "")
	signed(t, svc, "app", "3", model.BundleOpen, "")
	must(t, svc.SetEnabled(ctx, true))
	n, err := svc.Delete(ctx, []retention.Ref{{"app", "1"}, {"app", "2"}, {"app", "3"}}, false)
	must(t, err)
	if want := []string{"rb/app/1", "release-bundles/app/2"}; n != 3 || !slices.Equal(items.deleted, want) {
		t.Fatalf("deleted %d, folders %v; want 3, %v", n, items.deleted, want)
	}

	signed(t, svc, "app", "4", model.BundleStored, "gone")
	items.err = kernel.ErrNotFound
	if n, err := svc.Delete(ctx, []retention.Ref{{"app", "4"}}, false); err != nil || n != 1 {
		t.Fatalf("delete with the storing repository gone = %d, %v", n, err)
	}

	signed(t, svc, "app", "5", model.BundleStored, "rb")
	failing := errors.New("items unavailable")
	items.err = failing
	if _, err := svc.Delete(ctx, []retention.Ref{{"app", "5"}}, false); !errors.Is(err, failing) {
		t.Fatalf("delete with a failing folder delete = %v", err)
	}
	if _, err := svc.Store.Bundles().Get(ctx, "app", "5"); err != nil {
		t.Fatalf("a failed folder delete removed the record: %v", err)
	}
}

// TestUnitRetentionDeleteLeavesReceivedContent: a version an edge received
// (DIST-03) is SIGNED but was never stored here, so retention deletes its
// record and no folder in any storing repository.
func TestUnitRetentionDeleteLeavesReceivedContent(t *testing.T) {
	svc, _, _, ctx := world(t)
	items := &folders{}
	svc.Items = items
	must(t, svc.Store.Bundles().Create(ctx, model.ReleaseBundle{
		Name: "app", Version: "1", State: model.BundleSigned, Origin: model.BundleReceived,
		Created: start.AddDate(0, 0, -5),
	}, nil))
	must(t, svc.SetEnabled(ctx, true))
	n, err := svc.Delete(ctx, []retention.Ref{{"app", "1"}}, false)
	if err != nil || n != 1 || len(items.deleted) != 0 {
		t.Fatalf("deleted %d, folders %v, %v; want 1, none", n, items.deleted, err)
	}
	if _, err := svc.Store.Bundles().Get(ctx, "app", "1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the received record stayed: %v", err)
	}
}

// TestUnitRetentionDeleteRemovesExportArchive: deleting a version removes
// its export archive from the export directory with the record, as every
// version delete does; another version's archive stays.
func TestUnitRetentionDeleteRemovesExportArchive(t *testing.T) {
	svc, _, _, ctx := world(t)
	svc.ExportDir = t.TempDir()
	signed(t, svc, "app", "1", model.BundleStored, "rb")
	signed(t, svc, "app", "2", model.BundleStored, "rb")
	for _, v := range []string{"1", "2"} {
		must(t, os.WriteFile(filepath.Join(svc.ExportDir, bundlev1.ExportFile("app", v)), []byte("zip"), 0o600))
	}
	must(t, svc.SetEnabled(ctx, true))
	if n, err := svc.Delete(ctx, []retention.Ref{{"app", "1"}}, false); err != nil || n != 1 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(svc.ExportDir, "app-1.zip")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the deleted version's archive stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(svc.ExportDir, "app-2.zip")); err != nil {
		t.Fatalf("another version's archive went: %v", err)
	}
}
