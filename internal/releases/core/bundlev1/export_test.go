package bundlev1

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// queued records what was enqueued; err fails Enqueue.
type queued struct {
	items []work.WorkItem
	err   error
}

func (q *queued) Enqueue(_ context.Context, kind, key string, payload []byte) error {
	if q.err != nil {
		return q.err
	}
	q.items = append(q.items, work.WorkItem{Kind: kind, Key: key, Payload: payload})
	return nil
}

// exportFixture is an exporter over a store holding the exportable app/1
// and the OPEN app/2.
func exportFixture(t *testing.T) (Exporter, *queued, port.Store, blob.Store) {
	t.Helper()
	v, blobs := exportable(t)
	st := relinmem.New(memtx.New())
	if err := st.Bundles().Create(t.Context(), v.Bundle, v.Artifacts); err != nil {
		t.Fatal(err)
	}
	if err := st.Bundles().Create(t.Context(), model.ReleaseBundle{Name: "app", Version: "2", State: model.BundleOpen}, nil); err != nil {
		t.Fatal(err)
	}
	q := &queued{}
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	return Exporter{Store: st, Dir: t.TempDir(), Blobs: blobs, Work: q, Now: func() time.Time { return at }}, q, st, blobs
}

func exportStatus(t *testing.T, e Exporter, name, version string) model.ExportStatus {
	t.Helper()
	st, err := e.Status(t.Context(), name, version)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// dirNames lists dir's entries.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// TestUnitExportFile: each part is path-escaped, so the archive is one
// file in the export directory whatever the name holds.
func TestUnitExportFile(t *testing.T) {
	for name, want := range map[[2]string]string{
		{"app", "1.0"}: "app-1.0.zip",
		{"a/b", "1"}:   "a%2Fb-1.zip",
		{"..", "../x"}: "..-..%2Fx.zip",
		{"app", "1 2"}: "app-1%202.zip",
	} {
		if got := ExportFile(name[0], name[1]); got != want || filepath.Base(got) != got {
			t.Errorf("ExportFile(%q, %q) = %q, want %q", name[0], name[1], got, want)
		}
	}
}

// TestUnitExportRuns: a signed version's export is asked for with its
// record IN_PROGRESS, and its run writes the archive under ExportFile,
// leaving no temporary file, and records it COMPLETED with the archive's
// SHA-256. An OPEN version, an unknown one and a second export while one
// runs are refused.
func TestUnitExportRuns(t *testing.T) {
	e, q, st, _ := exportFixture(t)
	ctx := t.Context()
	if got := exportStatus(t, e, "app", "1"); got != model.ExportNotExported {
		t.Fatalf("before = %s", got)
	}
	if err := e.Start(ctx, "app", "9"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if err := e.Start(ctx, "app", "2"); !errors.Is(err, kernel.ErrInvalid) || err.Error() != "release bundle app/2 is not signed" {
		t.Fatalf("OPEN: %v", err)
	}
	if err := e.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(ctx, "app", "1"); !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("a second export: %v", err)
	}
	if len(q.items) != 1 || q.items[0].Kind != ExportKind || q.items[0].Key != "app/1" {
		t.Fatalf("enqueued %+v", q.items)
	}
	if got := exportStatus(t, e, "app", "1"); got != model.ExportInProgress {
		t.Fatalf("started = %s", got)
	}
	if err := e.Run(ctx, q.items[0]); err != nil {
		t.Fatal(err)
	}
	if names := dirNames(t, e.Dir); len(names) != 1 || names[0] != "app-1.zip" {
		t.Fatalf("export directory %v", names)
	}
	raw, err := os.ReadFile(filepath.Join(e.Dir, "app-1.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(t, raw); err != nil {
		t.Fatalf("the archive does not read back: %v", err)
	}
	rec, err := st.Bundles().Export(ctx, "app", "1")
	sum := sha256.Sum256(raw)
	if err != nil || rec.Status != model.ExportCompleted || rec.ArchiveSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("record %+v, %v", rec, err)
	}
	// A completed export may run again.
	if err := e.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e.Run(ctx, q.items[1]); err != nil || exportStatus(t, e, "app", "1") != model.ExportCompleted {
		t.Fatalf("again: %v", err)
	}

	// Delete removes the archive and the record; again is no error.
	for range 2 {
		if err := e.Delete(ctx, "app", "1"); err != nil {
			t.Fatal(err)
		}
	}
	if names := dirNames(t, e.Dir); len(names) != 0 || exportStatus(t, e, "app", "1") != model.ExportNotExported {
		t.Fatalf("after delete %v", names)
	}
	if err := e.Delete(ctx, "gone", "1"); err != nil {
		t.Fatalf("delete of an unknown version: %v", err)
	}
}

// TestUnitExportGone: an export deleted, or a version deleted, before its
// run, or before it finishes, leaves nothing; an unreadable item is
// permanent.
func TestUnitExportGone(t *testing.T) {
	e, q, st, _ := exportFixture(t)
	ctx := t.Context()
	if err := e.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e.Run(ctx, q.items[0]); err != nil || len(dirNames(t, e.Dir)) != 0 {
		t.Fatalf("a deleted export ran: %v", err)
	}
	if err := e.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := st.Bundles().Delete(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e.Run(ctx, q.items[1]); err != nil || len(dirNames(t, e.Dir)) != 0 {
		t.Fatalf("a deleted version's export ran: %v", err)
	}
	// Deleted between the write and the finish.
	tmp, sum, err := e.write(ctx, "app", "1")
	if !errors.Is(err, errGone) || tmp != "" || sum != "" {
		t.Fatalf("write of a deleted version: %q %v", tmp, err)
	}
	for _, payload := range []string{"{", `{"name":"app"}`} {
		if err := e.Run(ctx, work.WorkItem{Key: "app/1", Payload: []byte(payload)}); !errors.Is(err, work.ErrPermanent) {
			t.Errorf("payload %s: %v", payload, err)
		}
	}
}

// TestUnitExportFinishAfterDelete: an export whose record went while it
// wrote discards its archive.
func TestUnitExportFinishAfterDelete(t *testing.T) {
	e, _, st, _ := exportFixture(t)
	ctx := t.Context()
	if err := e.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	tmp, sum, err := e.write(ctx, "app", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Bundles().DeleteExport(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e.finish(ctx, "app", "1", tmp, sum); !errors.Is(err, errGone) {
		t.Fatalf("finish = %v", err)
	}
	if err := st.Bundles().Delete(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e.finish(ctx, "app", "1", tmp, sum); !errors.Is(err, errGone) {
		t.Fatalf("finish of a deleted version = %v", err)
	}
}

// failingOpen fails every Open with err.
type failingOpen struct{ err error }

func (f failingOpen) Open(context.Context, string) (io.ReadSeekCloser, blob.Info, error) {
	return nil, blob.Info{}, f.err
}

// TestUnitExportFailures: content the blob store no longer holds fails the
// export at once; another failure is retried until the last attempt, which
// records FAILED. Neither leaves a temporary file.
func TestUnitExportFailures(t *testing.T) {
	ctx := t.Context()
	e, q, _, _ := exportFixture(t)
	e.Blobs = failingOpen{err: blob.ErrNotFound}
	if err := e.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e.Run(ctx, q.items[0]); err != nil || exportStatus(t, e, "app", "1") != model.ExportFailed {
		t.Fatalf("collected content: %v, %s", err, exportStatus(t, e, "app", "1"))
	}
	if names := dirNames(t, e.Dir); len(names) != 0 {
		t.Fatalf("left %v", names)
	}

	transient := errors.New("connection reset")
	e.Blobs = failingOpen{err: transient}
	if err := e.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	it := q.items[1]
	if err := e.Run(ctx, it); !errors.Is(err, transient) || exportStatus(t, e, "app", "1") != model.ExportInProgress {
		t.Fatalf("a retried failure: %v", err)
	}
	it.FinalAttempt = true
	if err := e.Run(ctx, it); err != nil || exportStatus(t, e, "app", "1") != model.ExportFailed {
		t.Fatalf("the last attempt: %v, %s", err, exportStatus(t, e, "app", "1"))
	}
	if names := dirNames(t, e.Dir); len(names) != 0 {
		t.Fatalf("left %v", names)
	}
	// A failure recorded for an export no longer running changes nothing.
	if err := e.fail(ctx, "app", "1"); err != nil || exportStatus(t, e, "app", "1") != model.ExportFailed {
		t.Fatalf("fail again: %v", err)
	}
	if err := e.fail(ctx, "app", "9"); err != nil {
		t.Fatalf("fail of an unknown version: %v", err)
	}

	// An export directory that cannot be written is retried.
	e2, q2, _, _ := exportFixture(t)
	e2.Dir = filepath.Join(e2.Dir, "missing")
	if err := e2.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if err := e2.Run(ctx, q2.items[0]); err == nil {
		t.Fatal("a missing export directory succeeded")
	}
	// The queue refusing the item refuses the export.
	e3, q3, _, _ := exportFixture(t)
	q3.err = errors.New("queue down")
	if err := e3.Start(ctx, "app", "1"); !errors.Is(err, q3.err) || exportStatus(t, e3, "app", "1") != model.ExportNotExported {
		t.Fatalf("a refused enqueue: %v", err)
	}
}

// brokenStore fails the export record's reads and deletes, the artifact
// list and the import status with err.
type brokenStore struct {
	port.Store
	err error
}

func (b brokenStore) Bundles() port.BundleStore { return brokenBundles{b.Store.Bundles(), b.err} }

func (b brokenStore) Received() port.ReceiveStore { return brokenReceived{b.Store.Received(), b.err} }

type brokenBundles struct {
	port.BundleStore
	err error
}

func (b brokenBundles) Export(context.Context, string, string) (model.BundleExport, error) {
	return model.BundleExport{}, b.err
}

func (b brokenBundles) DeleteExport(context.Context, string, string) error { return b.err }

func (b brokenBundles) Artifacts(context.Context, string, string) ([]model.BundleArtifact, error) {
	return nil, b.err
}

type brokenReceived struct {
	port.ReceiveStore
	err error
}

func (b brokenReceived) Receipt(context.Context, string, string) (model.BundleReceipt, error) {
	return model.BundleReceipt{}, b.err
}

// TestUnitExportImportStoreFailures: a store failure is returned, never
// read as a missing record.
func TestUnitExportImportStoreFailures(t *testing.T) {
	ctx := t.Context()
	down := errors.New("store down")
	e, q, st, _ := exportFixture(t)
	if err := e.Start(ctx, "app", "1"); err != nil {
		t.Fatal(err)
	}
	e.Store = brokenStore{Store: st, err: down}
	if err := e.Start(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("Start: %v", err)
	}
	if _, err := e.Status(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("Status: %v", err)
	}
	if err := e.Delete(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("Delete: %v", err)
	}
	if err := e.Run(ctx, q.items[0]); !errors.Is(err, down) {
		t.Errorf("Run: %v", err)
	}
	if _, _, err := e.write(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("write: %v", err)
	}
	if err := e.fail(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("fail: %v", err)
	}
	e.Store = failingStore{Store: st, err: down}
	if err := e.Delete(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("Delete under a failing lock: %v", err)
	}
	if err := e.fail(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("fail under a failing lock: %v", err)
	}
	if err := e.finish(ctx, "app", "1", "", ""); !errors.Is(err, down) {
		t.Errorf("finish under a failing lock: %v", err)
	}
	if _, _, err := e.write(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("write of an unreadable version: %v", err)
	}

	f := newImportFixture(t)
	f.im.Store = brokenStore{Store: f.store, err: down}
	if _, _, err := f.im.Status(ctx, "app", "1"); !errors.Is(err, down) {
		t.Errorf("import Status: %v", err)
	}
	if _, err := f.im.Start(ctx, "app-1.zip", false); !errors.Is(err, down) {
		t.Errorf("import Start: %v", err)
	}
}

// TestUnitExportImportDefaults: without a clock or a logger the services
// use the wall clock and discard their logs, and an importer without
// limits reads with DefaultArchiveLimits.
func TestUnitExportImportDefaults(t *testing.T) {
	before := time.Now().UTC().Add(-time.Second)
	if got := (Exporter{}).now(); got.Before(before) || (Exporter{}).log() == nil {
		t.Fatalf("exporter clock %v", got)
	}
	if got := (Importer{}).now(); got.Before(before) || (Importer{}).log() == nil {
		t.Fatalf("importer clock %v", got)
	}
	if (Importer{}).limits() != DefaultArchiveLimits {
		t.Fatal("default limits")
	}
	custom := ArchiveLimits{Entries: 1, Metadata: 1}
	if (Importer{Limits: custom}).limits() != custom {
		t.Fatal("custom limits")
	}
}

// TestUnitVersionDeleteRemovesExport: a version delete, through Delete,
// the view's Delete or DeleteAll, takes the export record with the row and
// removes the archive once it commits; a delete that rolls back keeps
// both, and without an export directory the archive is left alone.
func TestUnitVersionDeleteRemovesExport(t *testing.T) {
	ctx := t.Context()
	exported := func(t *testing.T) (Exporter, port.Store, string) {
		t.Helper()
		e, q, st, _ := exportFixture(t)
		if err := e.Start(ctx, "app", "1"); err != nil {
			t.Fatal(err)
		}
		if err := e.Run(ctx, q.items[0]); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(e.Dir, ExportFile("app", "1"))
		if _, err := os.Stat(file); err != nil || exportStatus(t, e, "app", "1") != model.ExportCompleted {
			t.Fatalf("not exported: %v", err)
		}
		return e, st, file
	}
	gone := func(t *testing.T, e Exporter, file string) {
		t.Helper()
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the archive stayed: %v", err)
		}
		if got := exportStatus(t, e, "app", "1"); got != model.ExportNotExported {
			t.Fatalf("the record stayed: %s", got)
		}
	}
	t.Run("delete", func(t *testing.T) {
		e, st, file := exported(t)
		svc := Service{Store: st, ExportDir: e.Dir}
		rollback := errors.New("rolled back")
		if err := st.Tx(ctx, func(ctx context.Context) error {
			if err := svc.Delete(ctx, "app", "1", false); err != nil {
				return err
			}
			return rollback
		}); !errors.Is(err, rollback) {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); err != nil || exportStatus(t, e, "app", "1") != model.ExportCompleted {
			t.Fatalf("a rolled back delete lost the export: %v", err)
		}
		if err := svc.Delete(ctx, "app", "1", false); err != nil {
			t.Fatal(err)
		}
		gone(t, e, file)
	})
	t.Run("view", func(t *testing.T) {
		e, st, file := exported(t)
		if err := (View{Store: st, ExportDir: e.Dir}).Delete(ctx, "app", "1"); err != nil {
			t.Fatal(err)
		}
		gone(t, e, file)
	})
	t.Run("delete all", func(t *testing.T) {
		e, st, file := exported(t)
		if err := (Service{Store: st, ExportDir: e.Dir}).DeleteAll(ctx, "app", false); err != nil {
			t.Fatal(err)
		}
		gone(t, e, file)
	})
	t.Run("no directory", func(t *testing.T) {
		_, st, file := exported(t)
		if err := (Service{Store: st}).Delete(ctx, "app", "1", false); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("an archive was removed without the directory: %v", err)
		}
	})
}
