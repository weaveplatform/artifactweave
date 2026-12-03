package bundlev1

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// ExportKind is the work queue kind that writes a version's export archive
// (RB-07), keyed by StoreKey. The string is in the queue table, so it
// never changes.
const ExportKind = "releases.export-bundle"

// ExportFile is the file name name/version's archive takes in the export
// directory [I]: Distribution does not document its export file's name.
// Each part is path-escaped, so a name holding a separator still names one
// file in that directory.
func ExportFile(name, version string) string {
	return url.PathEscape(name) + "-" + url.PathEscape(version) + ".zip"
}

// Exporter exports signed versions to archives in Dir, for carrying to an
// instance with no network path to this one (decision 0023, "Export and
// import"). A version's export runs as an ExportKind work item, outside any
// metadata transaction (baseline rule 11); its record says how far it got.
// Callers authorise before calling it.
type Exporter struct {
	Store port.Store
	// Dir is the export directory, which the application creates at start.
	Dir   string
	Blobs BlobOpener
	Work  Enqueuer
	Now   func() time.Time
	Log   *slog.Logger
}

func (e Exporter) now() time.Time {
	if e.Now == nil {
		return time.Now().UTC()
	}
	return e.Now().UTC()
}

func (e Exporter) log() *slog.Logger {
	if e.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return e.Log
}

// Start asks for name/version's export. kernel.ErrNotFound for an unknown
// version; an invalid error for an OPEN version, which has no signature to
// carry, and for one whose export is already running. An earlier archive
// stays until the new one replaces it.
func (e Exporter) Start(ctx context.Context, name, version string) error {
	return e.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		b, err := e.Store.Bundles().GetForUpdate(ctx, name, version)
		if err != nil {
			return fmt.Errorf("release bundle %s/%s: %w", name, version, err)
		}
		if b.State == model.BundleOpen {
			return invalidf("release bundle %s/%s is not signed", name, version)
		}
		cur, err := e.Store.Bundles().Export(ctx, name, version)
		switch {
		case err == nil && cur.Status == model.ExportInProgress:
			return invalidf("an export of release bundle %s/%s is already running", name, version)
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("export of %s/%s: %w", name, version, err)
		}
		rec := model.BundleExport{
			BundleName: name, BundleVersion: version, Status: model.ExportInProgress,
			ArchiveSHA256: cur.ArchiveSHA256, Created: e.now().Truncate(time.Microsecond),
		}
		if err := e.Store.Bundles().PutExport(ctx, rec); err != nil {
			return fmt.Errorf("record the export of %s/%s: %w", name, version, err)
		}
		payload, err := json.Marshal(storeRequest{Name: name, Version: version})
		if err != nil {
			return fmt.Errorf("encode the export of %s/%s: %w", name, version, err)
		}
		return e.Work.Enqueue(ctx, ExportKind, StoreKey(name, version), payload) //nolint:wrapcheck // the queue names the kind and key
	})
}

// Status is name/version's export status: NOT_EXPORTED without a record.
func (e Exporter) Status(ctx context.Context, name, version string) (model.ExportStatus, error) {
	got, err := e.Store.Bundles().Export(ctx, name, version)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.ExportNotExported, nil
	case err != nil:
		return "", fmt.Errorf("export of %s/%s: %w", name, version, err)
	}
	return got.Status, nil
}

// Delete removes name/version's archive and its export record; neither
// existing is not an error. A running export finds its record gone and
// discards what it wrote.
func (e Exporter) Delete(ctx context.Context, name, version string) error {
	return e.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		// Under the version's lock, which a finishing export takes before
		// it renames its archive into place: the two never interleave.
		if _, err := e.Store.Bundles().GetForUpdate(ctx, name, version); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("release bundle %s/%s: %w", name, version, err)
		}
		err := e.Store.Bundles().DeleteExport(ctx, name, version)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("forget the export of %s/%s: %w", name, version, err)
		}
		if err := os.Remove(filepath.Join(e.Dir, ExportFile(name, version))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove the export of %s/%s: %w", name, version, err)
		}
		return nil
	})
}

// Run is the ExportKind handler. It streams the archive to a temporary
// file in Dir and renames it into place in the transaction that records
// the export COMPLETED, so a reader never meets a partial archive under
// the export's name. Content collected since the version was signed, or a
// failure on the item's last attempt, records the export FAILED; any other
// failure is retried. An export deleted, or a version deleted, meanwhile
// leaves nothing behind.
func (e Exporter) Run(ctx context.Context, item work.WorkItem) error {
	var req storeRequest
	if err := json.Unmarshal(item.Payload, &req); err != nil || req.Name == "" || req.Version == "" {
		return fmt.Errorf("%w: export request %q is not a bundle version", work.ErrPermanent, item.Key)
	}
	if running, err := e.running(ctx, req.Name, req.Version); err != nil || !running {
		return err
	}
	tmp, sum, err := e.write(ctx, req.Name, req.Version)
	if err == nil {
		err = e.finish(ctx, req.Name, req.Version, tmp, sum)
	}
	if tmp != "" {
		// Renamed into place, it is gone already.
		_ = os.Remove(tmp)
	}
	if err == nil || errors.Is(err, errGone) {
		return nil
	}
	if !item.FinalAttempt && !errors.Is(err, blob.ErrNotFound) {
		return err
	}
	e.log().WarnContext(ctx, "release bundle export failed", "bundle", req.Name, "version", req.Version, "error", err)
	return e.fail(ctx, req.Name, req.Version)
}

// running reports whether name/version's export record still waits for
// this run.
func (e Exporter) running(ctx context.Context, name, version string) (bool, error) {
	cur, err := e.Store.Bundles().Export(ctx, name, version)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("export of %s/%s: %w", name, version, err)
	}
	return cur.Status == model.ExportInProgress, nil
}

// write streams the version's archive to a new temporary file in Dir and
// returns its path, set whenever the file was created, and its SHA-256.
func (e Exporter) write(ctx context.Context, name, version string) (string, string, error) {
	b, err := e.Store.Bundles().Get(ctx, name, version)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", "", errGone
	} else if err != nil {
		return "", "", fmt.Errorf("release bundle %s/%s: %w", name, version, err)
	}
	arts, err := e.Store.Bundles().Artifacts(ctx, name, version)
	if err != nil {
		return "", "", fmt.Errorf("release bundle %s/%s artifacts: %w", name, version, err)
	}
	f, err := os.CreateTemp(e.Dir, ".export-*.zip.tmp")
	if err != nil {
		return "", "", fmt.Errorf("create the export of %s/%s: %w", name, version, err)
	}
	h := sha256.New()
	err = WriteArchive(ctx, io.MultiWriter(f, h), Version{Bundle: b, Artifacts: arts}, e.Blobs)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return f.Name(), "", fmt.Errorf("write the export of %s/%s: %w", name, version, err)
	}
	return f.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

// finish renames tmp into place and records the export COMPLETED, under
// the record's lock, unless the export was deleted meanwhile.
func (e Exporter) finish(ctx context.Context, name, version, tmp, sum string) error {
	return e.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		cur, err := e.Store.Bundles().GetForUpdate(ctx, name, version)
		if errors.Is(err, kernel.ErrNotFound) {
			return errGone
		} else if err != nil {
			return fmt.Errorf("release bundle %s/%s: %w", name, version, err)
		}
		if running, err := e.running(ctx, cur.Name, cur.Version); err != nil {
			return err
		} else if !running {
			return errGone
		}
		if err := os.Rename(tmp, filepath.Join(e.Dir, ExportFile(name, version))); err != nil {
			return fmt.Errorf("place the export of %s/%s: %w", name, version, err)
		}
		return e.Store.Bundles().PutExport(ctx, model.BundleExport{ //nolint:wrapcheck // a store sentinel
			BundleName: name, BundleVersion: version, Status: model.ExportCompleted,
			ArchiveSHA256: sum, Created: e.now().Truncate(time.Microsecond),
		})
	})
}

// fail records a running export FAILED.
func (e Exporter) fail(ctx context.Context, name, version string) error {
	return e.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		if _, err := e.Store.Bundles().GetForUpdate(ctx, name, version); errors.Is(err, kernel.ErrNotFound) {
			return nil
		} else if err != nil {
			return fmt.Errorf("release bundle %s/%s: %w", name, version, err)
		}
		cur, err := e.Store.Bundles().Export(ctx, name, version)
		if errors.Is(err, kernel.ErrNotFound) || err == nil && cur.Status != model.ExportInProgress {
			return nil
		} else if err != nil {
			return fmt.Errorf("export of %s/%s: %w", name, version, err)
		}
		cur.Status = model.ExportFailed
		return e.Store.Bundles().PutExport(ctx, cur) //nolint:wrapcheck // a store sentinel
	})
}
