package bundlev1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	blobfs "github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// fakeApplier records what an import checks and places; checkErr and
// placeErr refuse.
type fakeApplier struct {
	store              port.Store
	checkErr, placeErr error
	checked, placed    []model.StagedArtifact
	bundle             model.StagedBundle
}

func (f *fakeApplier) CheckImport(_ context.Context, b model.StagedBundle, arts []model.StagedArtifact) error {
	f.bundle, f.checked = b, arts
	return f.checkErr
}

func (f *fakeApplier) PlaceImport(
	ctx context.Context, b model.StagedBundle, arts []model.StagedArtifact, within func(context.Context) error,
) error {
	if f.placeErr != nil {
		return f.placeErr
	}
	return f.store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the test double passes through
		f.placed = arts
		return within(ctx)
	})
}

// importFixture is an importer over an empty store and blob store, with the
// exportable app/1's archive as app-1.zip in its directory.
type importFixture struct {
	im      Importer
	applier *fakeApplier
	work    *queued
	store   port.Store
	blobs   blob.Store
	raw     []byte
}

func newImportFixture(t *testing.T) importFixture {
	t.Helper()
	v, src := exportable(t)
	raw := writeArchive(t, v, src)
	blobs, err := blobfs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := relinmem.New(memtx.New())
	f := importFixture{applier: &fakeApplier{store: st}, work: &queued{}, store: st, blobs: blobs, raw: raw}
	f.im = Importer{Store: st, Dir: t.TempDir(), Blobs: blobs, Applier: f.applier, Work: f.work}
	f.place(t, "app-1.zip", raw)
	return f
}

func (f importFixture) place(t *testing.T, name string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.im.Dir, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f importFixture) held(t *testing.T, content string) bool {
	t.Helper()
	ok, err := f.blobs.Exists(t.Context(), sums(content).SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func (f importFixture) status(t *testing.T) (model.ImportStatus, string) {
	t.Helper()
	st, msg, err := f.im.Status(t.Context(), "app", "1")
	if err != nil {
		t.Fatal(err)
	}
	return st, msg
}

func wantInvalid(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v, want an invalid error containing %q", err, want)
	}
}

// TestUnitImportConfined: a file name that is not a plain name in the
// import directory, or a link that leads out of it, is refused, and the
// valid archive outside it is never imported; a link to a file inside it
// is followed.
func TestUnitImportConfined(t *testing.T) {
	f := newImportFixture(t)
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "sentinel.zip")
	if err := os.WriteFile(sentinel, f.raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"out.zip": sentinel, "rel.zip": ".." + string(filepath.Separator) + filepath.Base(outside) + string(filepath.Separator) + "sentinel.zip"} {
		if err := os.Symlink(target, filepath.Join(f.im.Dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(f.im.Dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	rel, _ := filepath.Rel(f.im.Dir, sentinel)
	for _, name := range []string{".", "..", rel, sentinel, "sub/app-1.zip", `sub\app-1.zip`, "app-1.zip\x00", "out.zip", "rel.zip", "sub"} {
		_, err := f.im.Import(t.Context(), name, false)
		wantInvalid(t, err, errConfined)
	}
	_, err := f.im.Import(t.Context(), "", false)
	wantInvalid(t, err, "file_name is required")
	_, err = f.im.Import(t.Context(), "missing.zip", false)
	wantInvalid(t, err, `"missing.zip" names no file`)
	if len(f.applier.checked) != 0 || f.held(t, "content A") {
		t.Fatal("a refused name was imported")
	}
	if err := os.Symlink("app-1.zip", filepath.Join(f.im.Dir, "in.zip")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.im.Import(t.Context(), "in.zip", true); err != nil {
		t.Fatalf("a link inside the directory: %v", err)
	}
	f.im.Dir = filepath.Join(f.im.Dir, "gone")
	if _, err := f.im.Import(t.Context(), "app-1.zip", false); err == nil || errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("a missing import directory: %v", err)
	}
}

// TestUnitImport: the archive's version is checked and placed through the
// applier, each artifact split into its repository and path, its contents
// written to the blob store first and its status recorded COMPLETED in the
// placing transaction. The file stays.
func TestUnitImport(t *testing.T) {
	f := newImportFixture(t)
	got, err := f.im.Import(t.Context(), "app-1.zip", false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Message() != "Release bundle app/1 with 3 artifacts was imported" {
		t.Fatalf("message %q", got.Message())
	}
	b := f.applier.bundle
	if b.Origin != ImportOrigin || b.Stream != "import:app/1" || b.Name != "app" || b.Description != "d" ||
		b.Notes.Content != "n" || string(b.Signature) != "sig" || b.ManifestJWS != "h.p.s" || b.SourceArtifactoryID != "jfrt@src" {
		t.Fatalf("bundle %+v", b)
	}
	a := f.applier.placed
	if len(a) != 3 || a[0].Repository != "prod" || a[0].Path != "a.jar" || a[0].Checksums != sums("content A") ||
		a[0].Size != 9 || a[0].Props[0].Key != "k" || !a[0].Held {
		t.Fatalf("placed %+v", a)
	}
	if !f.held(t, "content A") || !f.held(t, "content B") {
		t.Fatal("the contents were not written")
	}
	if st, _ := f.status(t); st != model.ImportCompleted {
		t.Fatalf("status %s", st)
	}
	if _, err := os.Stat(filepath.Join(f.im.Dir, "app-1.zip")); err != nil {
		t.Fatalf("the file went: %v", err)
	}
	// Content already held is only checked.
	if _, err := f.im.Import(t.Context(), "app-1.zip", false); err != nil {
		t.Fatal(err)
	}
}

// TestUnitImportWritesNothing: a dry run, a refused check, an altered
// content (even after one that matches) and a target path without a
// repository write no content and place nothing.
func TestUnitImportWritesNothing(t *testing.T) {
	nothing := func(t *testing.T, f importFixture) {
		t.Helper()
		if f.applier.placed != nil || f.held(t, "content A") || f.held(t, "content B") {
			t.Fatal("something was written")
		}
		if st, _ := f.status(t); st != model.ImportNotExported {
			t.Fatalf("status %s", st)
		}
	}
	t.Run("dry run", func(t *testing.T) {
		f := newImportFixture(t)
		got, err := f.im.Import(t.Context(), "app-1.zip", true)
		if err != nil || got.Message() != "Release bundle app/1 with 3 artifacts was validated; nothing was imported" {
			t.Fatalf("%q %v", got.Message(), err)
		}
		nothing(t, f)
	})
	t.Run("refused", func(t *testing.T) {
		f := newImportFixture(t)
		f.applier.checkErr = invalidf("Signature verification failed")
		_, err := f.im.Import(t.Context(), "app-1.zip", false)
		wantInvalid(t, err, "Signature verification failed")
		nothing(t, f)
	})
	shaA, shaB := sums("content A").SHA256, sums("content B").SHA256
	for name, edit := range map[string]func(e [2]string) [2]string{
		"altered first": func(e [2]string) [2]string {
			if e[0] == ArchiveBlobs+min(shaA, shaB) {
				e[1] = strings.Replace(e[1], "content", "CONTENT", 1)
			}
			return e
		},
		"altered last": func(e [2]string) [2]string {
			if e[0] == ArchiveBlobs+max(shaA, shaB) {
				e[1] = strings.Replace(e[1], "content", "CONTENT", 1)
			}
			return e
		},
		"sha1": func(e [2]string) [2]string {
			if e[0] == ArchiveBundle {
				e[1] = strings.Replace(e[1], sums("content B").SHA1, strings.Repeat("0", 40), 1)
			}
			return e
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newImportFixture(t)
			f.place(t, "x.zip", edited(t, f.raw, func(e [2]string) ([2]string, bool) { return edit(e), true }))
			for _, dry := range []bool{true, false} {
				_, err := f.im.Import(t.Context(), "x.zip", dry)
				wantInvalid(t, err, "checksum mismatch")
			}
			nothing(t, f)
		})
	}
	t.Run("no repository", func(t *testing.T) {
		f := newImportFixture(t)
		f.place(t, "x.zip", edited(t, f.raw, func(e [2]string) ([2]string, bool) {
			if e[0] == ArchiveBundle {
				e[1] = strings.Replace(e[1], "prod/a.jar", "a.jar", 1)
			}
			return e, true
		}))
		_, err := f.im.Import(t.Context(), "x.zip", false)
		wantInvalid(t, err, `target path "a.jar" names no repository`)
		nothing(t, f)
	})
	t.Run("placement refused", func(t *testing.T) {
		f := newImportFixture(t)
		f.applier.placeErr = invalidf("Missing repository prod")
		_, err := f.im.Import(t.Context(), "app-1.zip", false)
		wantInvalid(t, err, "Missing repository prod")
		if st, _ := f.status(t); st != model.ImportNotExported {
			t.Fatalf("status %s", st)
		}
	})
}

// failingUploads fails BeginUpload.
type failingUploads struct {
	blob.Store
	err error
}

func (f failingUploads) BeginUpload(context.Context, ...blob.UploadOption) (blob.Upload, error) {
	return nil, f.err
}

// TestUnitImportBlobFailures: the blob store failing is an error that is
// not the archive's.
func TestUnitImportBlobFailures(t *testing.T) {
	f := newImportFixture(t)
	down := errors.New("store down")
	f.im.Blobs = failingUploads{Store: f.blobs, err: down}
	if _, err := f.im.Import(t.Context(), "app-1.zip", false); !errors.Is(err, down) || errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("a failing upload: %v", err)
	}
}

// itemOf is the work item f's importer last enqueued.
func (f importFixture) itemOf(t *testing.T) work.WorkItem {
	t.Helper()
	if len(f.work.items) == 0 {
		t.Fatal("nothing was enqueued")
	}
	it := f.work.items[len(f.work.items)-1]
	if it.Kind != ImportKind || it.Key != "import:app/1" {
		t.Fatalf("enqueued %+v", it)
	}
	return it
}

// TestUnitImportStartAndRun: the Artifactory import reads the archive's
// metadata at once, refusing a v2 archive, records IN_PROGRESS and asks for
// its run, refusing a second while one runs; the run imports, records
// COMPLETED and removes the file. A dry run keeps it.
func TestUnitImportStartAndRun(t *testing.T) {
	f := newImportFixture(t)
	ctx := t.Context()
	if st, _ := f.status(t); st != model.ImportNotExported {
		t.Fatalf("before %s", st)
	}
	f.place(t, "v2.zip", edited(t, f.raw, func(e [2]string) ([2]string, bool) {
		if e[0] == ArchiveBundle {
			e[1] = strings.Replace(e[1], ArchiveTypeV1, ArchiveTypeV2, 1)
		}
		return e, true
	}))
	_, err := f.im.Start(ctx, "v2.zip", false)
	wantInvalid(t, err, "release bundle v2")
	_, err = f.im.Start(ctx, "../app-1.zip", false)
	wantInvalid(t, err, errConfined)

	if _, err := f.im.Start(ctx, "app-1.zip", true); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.status(t); st != model.ImportInProgress {
		t.Fatalf("started %s", st)
	}
	_, err = f.im.Start(ctx, "app-1.zip", false)
	wantInvalid(t, err, "already running")
	if err := f.im.Run(ctx, f.itemOf(t)); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.status(t); st != model.ImportCompleted || f.held(t, "content A") {
		t.Fatalf("dry run: %s", st)
	}
	if _, err := os.Stat(filepath.Join(f.im.Dir, "app-1.zip")); err != nil {
		t.Fatalf("a dry run removed the file: %v", err)
	}

	if _, err := f.im.Start(ctx, "app-1.zip", false); err != nil {
		t.Fatal(err)
	}
	if err := f.im.Run(ctx, f.itemOf(t)); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.status(t); st != model.ImportCompleted || !f.held(t, "content A") {
		t.Fatalf("import: %s", st)
	}
	if _, err := os.Stat(filepath.Join(f.im.Dir, "app-1.zip")); !os.IsNotExist(err) {
		t.Fatalf("the imported file stayed: %v", err)
	}
	for _, payload := range []string{"{", `{"dry_run":true}`} {
		if err := f.im.Run(ctx, work.WorkItem{Key: "import:app/1", Payload: []byte(payload)}); !errors.Is(err, work.ErrPermanent) {
			t.Errorf("payload %s: %v", payload, err)
		}
	}
}

// TestUnitImportRunFailures: a refused import records FAILED with its
// reason and keeps a named file; another failure is retried and on the
// last attempt records FAILED with a generic reason; a file gone, or
// replaced by another version's archive, fails.
func TestUnitImportRunFailures(t *testing.T) {
	ctx := t.Context()
	f := newImportFixture(t)
	f.applier.checkErr = invalidf("Signature verification failed")
	if _, err := f.im.Start(ctx, "app-1.zip", false); err != nil {
		t.Fatal(err)
	}
	if err := f.im.Run(ctx, f.itemOf(t)); err != nil {
		t.Fatal(err)
	}
	if st, msg := f.status(t); st != model.ImportFailed || msg != "Signature verification failed" {
		t.Fatalf("refused: %s %q", st, msg)
	}
	if _, err := os.Stat(filepath.Join(f.im.Dir, "app-1.zip")); err != nil {
		t.Fatalf("a refused import removed the file: %v", err)
	}

	f.applier.checkErr = nil
	down := errors.New("store down")
	f.im.Blobs = failingUploads{Store: f.blobs, err: down}
	if _, err := f.im.Start(ctx, "app-1.zip", false); err != nil {
		t.Fatal(err)
	}
	it := f.itemOf(t)
	if err := f.im.Run(ctx, it); !errors.Is(err, down) {
		t.Fatalf("a retried failure: %v", err)
	}
	if st, _ := f.status(t); st != model.ImportInProgress {
		t.Fatalf("after a retried failure %s", st)
	}
	it.FinalAttempt = true
	if err := f.im.Run(ctx, it); err != nil {
		t.Fatal(err)
	}
	if st, msg := f.status(t); st != model.ImportFailed || msg != "the import failed; the server log has its cause" {
		t.Fatalf("last attempt: %s %q", st, msg)
	}

	// The file replaced by another version's archive, then gone.
	other := edited(t, f.raw, func(e [2]string) ([2]string, bool) {
		if e[0] == ArchiveBundle {
			e[1] = strings.Replace(e[1], `"version":"1"`, `"version":"2"`, 1)
		}
		return e, true
	})
	payload, _ := json.Marshal(importRequest{File: "app-1.zip"})
	f.place(t, "app-1.zip", other)
	if err := f.im.Run(ctx, work.WorkItem{Key: "import:app/1", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if st, msg := f.status(t); st != model.ImportFailed || !strings.Contains(msg, "no longer holds release bundle app/1") {
		t.Fatalf("replaced: %s %q", st, msg)
	}
	if err := os.Remove(filepath.Join(f.im.Dir, "app-1.zip")); err != nil {
		t.Fatal(err)
	}
	if err := f.im.Run(ctx, work.WorkItem{Key: "import:app/1", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if st, msg := f.status(t); st != model.ImportFailed || !strings.Contains(msg, "names no file") {
		t.Fatalf("gone: %s %q", st, msg)
	}
}

// TestUnitImportUpload: an archive sent as the body is spooled into the
// import directory and imported from there; the spooled file is removed
// once the import ends, and at once when the request is refused.
func TestUnitImportUpload(t *testing.T) {
	ctx := t.Context()
	f := newImportFixture(t)
	if err := os.Remove(filepath.Join(f.im.Dir, "app-1.zip")); err != nil {
		t.Fatal(err)
	}
	empty := func() {
		t.Helper()
		if names := dirNames(t, f.im.Dir); len(names) != 0 {
			t.Fatalf("left %v", names)
		}
	}
	_, err := f.im.StartUpload(ctx, bytes.NewReader(nil), 1<<20, false)
	wantInvalid(t, err, "neither an archive body nor file_name")
	empty()
	_, err = f.im.StartUpload(ctx, bytes.NewReader(f.raw), int64(len(f.raw)-1), false)
	wantInvalid(t, err, "larger than")
	empty()
	_, err = f.im.StartUpload(ctx, strings.NewReader("not a zip"), 1<<20, false)
	wantInvalid(t, err, "not a release bundle archive")
	empty()

	f.applier.checkErr = invalidf("Signature verification failed")
	if _, err := f.im.StartUpload(ctx, bytes.NewReader(f.raw), 1<<20, true); err != nil {
		t.Fatal(err)
	}
	if names := dirNames(t, f.im.Dir); len(names) != 1 || !strings.HasPrefix(names[0], ".upload-") {
		t.Fatalf("spooled %v", names)
	}
	if err := f.im.Run(ctx, f.itemOf(t)); err != nil {
		t.Fatal(err)
	}
	empty()
	f.applier.checkErr = nil
	if _, err := f.im.StartUpload(ctx, bytes.NewReader(f.raw), 1<<20, false); err != nil {
		t.Fatal(err)
	}
	if err := f.im.Run(ctx, f.itemOf(t)); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.status(t); st != model.ImportCompleted {
		t.Fatalf("status %s", st)
	}
	empty()

	f.im.Dir = filepath.Join(f.im.Dir, "gone")
	if _, err := f.im.StartUpload(ctx, bytes.NewReader(f.raw), 1<<20, false); err == nil {
		t.Fatal("spooling into a missing directory succeeded")
	}
	f.work.err = errors.New("queue down")
	f.im.Dir = filepath.Dir(f.im.Dir)
	if _, err := f.im.StartUpload(ctx, bytes.NewReader(f.raw), 1<<20, false); !errors.Is(err, f.work.err) {
		t.Fatalf("a refused enqueue: %v", err)
	}
	empty()
}

// faultyLookups is a store whose receipt or bundle reads fail with err.
type faultyLookups struct {
	port.Store
	receipts, bundles bool
	err               error
}

type faultyReceipts struct {
	port.ReceiveStore
	err error
}

func (f faultyReceipts) Receipt(context.Context, string, string) (model.BundleReceipt, error) {
	return model.BundleReceipt{}, f.err
}

type faultyBundles struct {
	port.BundleStore
	err error
}

func (f faultyBundles) Get(context.Context, string, string) (model.ReleaseBundle, error) {
	return model.ReleaseBundle{}, f.err
}

func (f faultyLookups) Received() port.ReceiveStore {
	if f.receipts {
		return faultyReceipts{ReceiveStore: f.Store.Received(), err: f.err}
	}
	return f.Store.Received()
}

func (f faultyLookups) Bundles() port.BundleStore {
	if f.bundles {
		return faultyBundles{BundleStore: f.Store.Bundles(), err: f.err}
	}
	return f.Store.Bundles()
}

// TestUnitImportReplayKeepsCompletion (#2396): a replayed item whose file
// its own success removed keeps COMPLETED when the version is placed as
// received, or when it was a dry run; a COMPLETED receipt without that
// placement, and an import still IN_PROGRESS, record the missing file's
// FAILED as before; a store failure while checking is retried.
func TestUnitImportReplayKeepsCompletion(t *testing.T) {
	ctx := t.Context()
	gone := func(dryRun bool) work.WorkItem {
		payload, _ := json.Marshal(importRequest{File: "gone.zip", DryRun: dryRun})
		return work.WorkItem{Kind: ImportKind, Key: "import:app/1", Payload: payload}
	}
	completed := func(t *testing.T, f importFixture) {
		t.Helper()
		if err := f.im.record(ctx, Imported{Name: "app", Version: "1", Artifacts: 3}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		origin model.BundleOrigin
		dryRun bool
		want   model.ImportStatus
	}{
		{"placed", model.BundleReceived, false, model.ImportCompleted},
		{"dry run", "", true, model.ImportCompleted},
		{"not placed", "", false, model.ImportFailed},
		{"placed as a source", model.BundleSource, false, model.ImportFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newImportFixture(t)
			completed(t, f)
			if tc.origin != "" {
				if err := f.store.Bundles().Create(ctx, model.ReleaseBundle{Name: "app", Version: "1", Origin: tc.origin}, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.im.Run(ctx, gone(tc.dryRun)); err != nil {
				t.Fatal(err)
			}
			if st, msg := f.status(t); st != tc.want || st == model.ImportFailed && !strings.Contains(msg, "names no file") {
				t.Fatalf("replayed: %s %q", st, msg)
			}
		})
	}
	t.Run("in progress", func(t *testing.T) {
		f := newImportFixture(t)
		if _, err := f.im.Start(ctx, "app-1.zip", false); err != nil {
			t.Fatal(err)
		}
		if err := f.im.Run(ctx, gone(false)); err != nil {
			t.Fatal(err)
		}
		if st, msg := f.status(t); st != model.ImportFailed || !strings.Contains(msg, "names no file") {
			t.Fatalf("in progress: %s %q", st, msg)
		}
	})
	down := errors.New("store down")
	for _, which := range []string{"receipts", "bundles"} {
		t.Run(which+" down", func(t *testing.T) {
			f := newImportFixture(t)
			completed(t, f)
			f.im.Store = faultyLookups{Store: f.store, receipts: which == "receipts", bundles: which == "bundles", err: down}
			if err := f.im.Run(ctx, gone(false)); !errors.Is(err, down) {
				t.Fatalf("a failed check: %v", err)
			}
			f.im.Store = f.store
			if st, _ := f.status(t); st != model.ImportCompleted {
				t.Fatalf("after a failed check: %s", st)
			}
		})
	}
	t.Run("never started", func(t *testing.T) {
		f := newImportFixture(t)
		if err := f.im.Run(ctx, gone(false)); err != nil {
			t.Fatal(err)
		}
		if st, _ := f.status(t); st != model.ImportFailed {
			t.Fatalf("never started: %s", st)
		}
	})
}
