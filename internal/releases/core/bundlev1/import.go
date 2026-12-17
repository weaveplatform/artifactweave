package bundlev1

import (
	"context"
	"crypto/md5"  //nolint:gosec // MD5 is a checksum the archive states, not a security measure
	"crypto/sha1" //nolint:gosec // as MD5
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// ImportKind is the work queue kind that runs an Artifactory import
// (RB-07), keyed by ImportStream. The string is in the queue table, so it
// never changes.
const ImportKind = "releases.import-bundle"

// ImportOrigin is the origin under which an import's status is recorded
// beside the received distribution jobs' receipts: the archive's source is
// no peer, and no peer's instance id takes this form.
const ImportOrigin = "import"

// ImportStream is the stream name under which name/version's import status
// is recorded with ImportOrigin.
func ImportStream(name, version string) string { return "import:" + name + "/" + version }

// errConfined is the answer to a file_name that does not name a file
// inside the import directory (decision 0023: "Import never reads outside
// that directory").
const errConfined = "file_name must name a file in the import directory"

// errImportFailed is the status message of an import that failed for a
// reason that is not the archive's: the cause may name server paths, so it
// goes to the log only.
var errImportFailed = errors.New("the import failed; the server log has its cause")

// errNoArchive marks the refusal of an archive the import directory does
// not hold, which a replayed import may meet after its own success
// removed the file (Importer.Run).
var errNoArchive = errors.New("no such archive")

// uploadPattern names an archive spooled from a request body, which the
// import removes whatever its outcome: no client named it.
const uploadPattern = ".upload-*.zip"

// Applier completes an import as a received distribution job completes:
// the edge's receive service (releases/core/distribution.Receiver).
// CheckImport writes nothing; PlaceImport places and records the version
// and runs within in its transaction. A failed check is an error matching
// kernel.ErrInvalid whose text is the reason.
type Applier interface {
	CheckImport(ctx context.Context, b model.StagedBundle, arts []model.StagedArtifact) error
	PlaceImport(ctx context.Context, b model.StagedBundle, arts []model.StagedArtifact,
		within func(context.Context) error) error
}

// Importer imports export archives from Dir (decision 0023, "Export and
// import"): the archive is read within bounds, its signature verified
// against the trusted keys and every content's checksums checked, the
// contents written to the blob store, and then the version is placed and
// recorded as a received distribution is. Callers authorise before calling
// it.
type Importer struct {
	Store port.Store
	// Dir is the import directory, distribution.import_dir, which the
	// application creates at start. Nothing outside it is opened.
	Dir     string
	Blobs   blob.Store
	Applier Applier
	// Work runs the Artifactory import (ImportKind).
	Work   Enqueuer
	Limits ArchiveLimits
	Now    func() time.Time
	Log    *slog.Logger
}

// Imported is what an import placed, or validated in a dry run.
type Imported struct {
	Name, Version string
	Artifacts     int
	DryRun        bool
}

// Message is the import's summary for a client [I]: Distribution
// documents the answer's message field without an example.
func (i Imported) Message() string {
	if i.DryRun {
		return fmt.Sprintf("Release bundle %s/%s with %d artifacts was validated; nothing was imported",
			i.Name, i.Version, i.Artifacts)
	}
	return fmt.Sprintf("Release bundle %s/%s with %d artifacts was imported", i.Name, i.Version, i.Artifacts)
}

func (im Importer) now() time.Time {
	if im.Now == nil {
		return time.Now().UTC()
	}
	return im.Now().UTC()
}

func (im Importer) log() *slog.Logger {
	if im.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return im.Log
}

func (im Importer) limits() ArchiveLimits {
	if im.Limits == (ArchiveLimits{}) {
		return DefaultArchiveLimits
	}
	return im.Limits
}

// confined checks that name is a plain file name: no separator, no NUL,
// not . or .., and not absolute or a volume on any platform. Symbolic
// links are left to the os.Root open, which refuses one leading out.
func confined(name string) error {
	switch {
	case name == "":
		return invalidf("file_name is required")
	case name == "." || name == "..", strings.ContainsAny(name, "/\\\x00"),
		filepath.IsAbs(name), filepath.VolumeName(name) != "", !filepath.IsLocal(name):
		return invalidf("%s", errConfined)
	}
	return nil
}

// open opens name in Dir through an os.Root, which resolves every symbolic
// link inside the directory and refuses one that leads out of it before
// anything outside is opened. A file that is missing, not regular, or
// unreachable that way is an invalid error.
func (im Importer) open(name string) (*os.File, error) {
	if err := confined(name); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(im.Dir)
	if err != nil {
		return nil, fmt.Errorf("open the import directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, &invalidError{msg: fmt.Sprintf("file_name %q names no file in the import directory", name), cause: errNoArchive}
	case err != nil:
		return nil, invalidf("%s", errConfined)
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, invalidf("%s", errConfined)
	}
	return f, nil
}

// remove deletes name from Dir through an os.Root: a symbolic link is
// removed, never what it points at.
func (im Importer) remove(name string) error {
	root, err := os.OpenRoot(im.Dir)
	if err != nil {
		return fmt.Errorf("open the import directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s from the import directory: %w", name, err)
	}
	return nil
}

// openArchive opens name and reads its archive's metadata.
func (im Importer) openArchive(name string) (*os.File, *Archive, error) {
	f, err := im.open(name)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("stat %s: %w", name, err)
	}
	a, err := OpenArchive(f, st.Size(), im.limits())
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, a, nil
}

// Import imports the archive name in Dir synchronously, or with dryRun
// runs every check and writes nothing: the Distribution import. The file
// stays where it is.
func (im Importer) Import(ctx context.Context, name string, dryRun bool) (Imported, error) {
	f, a, err := im.openArchive(name)
	if err != nil {
		return Imported{}, err
	}
	defer func() { _ = f.Close() }()
	return im.apply(ctx, a, dryRun, func(ctx context.Context, got Imported) error {
		return im.record(ctx, got, nil)
	})
}

// apply checks the archive, writes its contents and places the version,
// running within in the placing transaction. A dry run checks the
// contents' checksums without writing them, and places nothing.
func (im Importer) apply(
	ctx context.Context, a *Archive, dryRun bool, within func(context.Context, Imported) error,
) (Imported, error) {
	b, arts, err := staged(a)
	if err != nil {
		return Imported{}, err
	}
	got := Imported{Name: b.Name, Version: b.Version, Artifacts: len(arts), DryRun: dryRun}
	if err := im.Applier.CheckImport(ctx, b, arts); err != nil {
		return got, err //nolint:wrapcheck // the applier's refusal is the client's message
	}
	// Every content is checked before any is written, so a fault in the
	// last leaves nothing behind (baseline rule 11: none of this runs in a
	// metadata transaction).
	for _, c := range a.Contents() {
		if err := im.content(ctx, a, c, arts, false); err != nil {
			return got, err
		}
	}
	if dryRun {
		return got, nil
	}
	for _, c := range a.Contents() {
		if err := im.content(ctx, a, c, arts, true); err != nil {
			return got, err
		}
	}
	err = im.Applier.PlaceImport(ctx, b, arts, func(ctx context.Context) error { return within(ctx, got) })
	return got, err //nolint:wrapcheck // the applier's refusal is the client's message
}

// staged is the archive's version as the receive service takes a job:
// the manifest, signature and JWS as signed, and each artifact from
// bundle.json, split into its repository and path.
func staged(a *Archive) (model.StagedBundle, []model.StagedArtifact, error) {
	i := a.Info
	b := model.StagedBundle{
		Origin: ImportOrigin, Stream: ImportStream(i.Name, i.Version), Name: i.Name, Version: i.Version,
		Manifest: a.Manifest, Signature: a.Signature, ManifestJWS: a.JWS, Description: i.Description,
		SourceArtifactoryID: i.SourceArtifactoryID,
	}
	if i.ReleaseNotes != nil {
		b.Notes = *i.ReleaseNotes
	}
	arts := make([]model.StagedArtifact, 0, len(i.Artifacts))
	for _, art := range i.Artifacts {
		repo, path, ok := strings.Cut(strings.Trim(art.TargetPath, "/"), "/")
		if !ok || repo == "" || strings.Trim(path, "/") == "" {
			return b, nil, invalidf("%s: target path %q names no repository and path", ArchiveBundle, art.TargetPath)
		}
		arts = append(arts, model.StagedArtifact{
			Origin: b.Origin, Stream: b.Stream, Repository: repo, Path: strings.Trim(path, "/"), Props: art.Props,
			Checksums: kernel.Checksums{SHA256: art.SHA256, SHA1: art.SHA1, MD5: art.MD5}, Size: art.Size, Held: true,
		})
	}
	return b, arts, nil
}

// content checks one content of the archive against its SHA-256, size and
// the other checksums bundle.json gives for it, and with write stores it in
// the blob store; content the store holds already is only checked.
func (im Importer) content(ctx context.Context, a *Archive, c ArchiveArtifact, arts []model.StagedArtifact, write bool) error {
	if write {
		if ok, err := im.Blobs.Exists(ctx, c.SHA256); err != nil {
			return fmt.Errorf("blob %s: %w", c.SHA256, err)
		} else if ok {
			return nil
		}
	}
	r, err := a.OpenContent(c.SHA256)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	sums := map[string]hash.Hash{"sha256": sha256.New(), "sha1": sha1.New(), "md5": md5.New()} //nolint:gosec // checksums
	w := io.MultiWriter(sums["sha256"], sums["sha1"], sums["md5"])
	var up blob.Upload
	if write {
		if up, err = im.Blobs.BeginUpload(ctx); err != nil {
			return fmt.Errorf("store the content %s: %w", c.SHA256, err)
		}
		_, err = up.Append(ctx, io.TeeReader(r, w))
	} else {
		_, err = io.Copy(w, r)
	}
	if err == nil {
		err = im.checksums(c, arts, sums)
	}
	if err != nil {
		if up != nil {
			_ = up.Abort(ctx)
		}
		return err
	}
	if up == nil {
		return nil
	}
	if _, err := up.Commit(ctx, blob.Digests{SHA256: c.SHA256}); err != nil {
		return fmt.Errorf("store the content %s: %w", c.SHA256, err)
	}
	return nil
}

// checksums compares what was read with what the archive states: the
// SHA-256 its name gives, and each artifact's SHA-1 and MD5 when stated.
func (im Importer) checksums(c ArchiveArtifact, arts []model.StagedArtifact, sums map[string]hash.Hash) error {
	got := func(k string) string { return hex.EncodeToString(sums[k].Sum(nil)) }
	if got("sha256") != c.SHA256 {
		return invalidf("checksum mismatch: the archive's content %s has SHA-256 %s", c.SHA256, got("sha256"))
	}
	for _, a := range arts {
		if a.Checksums.SHA256 != c.SHA256 {
			continue
		}
		if a.Checksums.SHA1 != "" && a.Checksums.SHA1 != got("sha1") ||
			a.Checksums.MD5 != "" && a.Checksums.MD5 != got("md5") {
			return invalidf("checksum mismatch: %s/%s does not match its stated SHA-1 or MD5", a.Repository, a.Path)
		}
	}
	return nil
}

// record stores the import's outcome as name/version's import status,
// COMPLETED when failure is nil and FAILED with its reason otherwise.
func (im Importer) record(ctx context.Context, got Imported, failure error) error {
	rc := model.BundleReceipt{
		Origin: ImportOrigin, Stream: ImportStream(got.Name, got.Version), Status: model.ImportCompleted,
		BundleName: got.Name, BundleVersion: got.Version, TotalFiles: int64(got.Artifacts), Finished: im.now(),
	}
	if failure != nil {
		rc.Status, rc.GeneralError = model.ImportFailed, failure.Error()
	} else {
		rc.DistributedFiles = rc.TotalFiles
	}
	if err := im.Store.Received().PutReceipt(ctx, rc); err != nil {
		return fmt.Errorf("record the import of %s/%s: %w", got.Name, got.Version, err)
	}
	return nil
}

// importRequest is an ImportKind item's payload: the file in Dir, whether
// the import spooled it from a request body (and so removes it whatever
// the outcome), and whether it is a dry run.
type importRequest struct {
	File     string `json:"file"`
	Uploaded bool   `json:"uploaded,omitempty"`
	DryRun   bool   `json:"dry_run,omitempty"`
}

// Start asks for the import of the archive name in Dir as a work item:
// the Artifactory import. The archive's metadata is read first, so a file
// outside the directory, a v2 archive or one that is not an archive is
// refused at once, and the version's import status reads IN_PROGRESS from
// here. A second import of a version whose import is running is refused.
func (im Importer) Start(ctx context.Context, name string, dryRun bool) (Imported, error) {
	return im.start(ctx, importRequest{File: name, DryRun: dryRun})
}

// StartUpload spools body, at most limit bytes, to a new file in Dir and
// starts its import as Start does. The spooled file is removed when the
// request is refused and once the import ends.
func (im Importer) StartUpload(ctx context.Context, body io.Reader, limit int64, dryRun bool) (Imported, error) {
	f, err := os.CreateTemp(im.Dir, uploadPattern)
	if err != nil {
		return Imported{}, fmt.Errorf("spool the archive: %w", err)
	}
	name := filepath.Base(f.Name())
	n, err := io.Copy(f, io.LimitReader(body, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		err = fmt.Errorf("spool the archive: %w", err)
	case n > limit:
		err = invalidf("the archive is larger than %d bytes", limit)
	case n == 0:
		err = invalidf("the request has neither an archive body nor file_name")
	}
	if err == nil {
		var got Imported
		if got, err = im.start(ctx, importRequest{File: name, Uploaded: true, DryRun: dryRun}); err == nil {
			return got, nil
		}
	}
	_ = im.remove(name)
	return Imported{}, err
}

func (im Importer) start(ctx context.Context, req importRequest) (Imported, error) {
	f, a, err := im.openArchive(req.File)
	if err != nil {
		return Imported{}, err
	}
	_ = f.Close()
	got := Imported{Name: a.Info.Name, Version: a.Info.Version, Artifacts: len(a.Info.Artifacts), DryRun: req.DryRun}
	payload, err := json.Marshal(req)
	if err != nil {
		return got, fmt.Errorf("encode the import of %s: %w", req.File, err)
	}
	stream := ImportStream(got.Name, got.Version)
	err = im.Store.Tx(ctx, func(ctx context.Context) error {
		cur, err := im.Store.Received().Receipt(ctx, ImportOrigin, stream)
		switch {
		case err == nil && cur.Status == model.ImportInProgress:
			return invalidf("an import of release bundle %s/%s is already running", got.Name, got.Version)
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("import status of %s/%s: %w", got.Name, got.Version, err)
		}
		if err := im.Store.Received().PutReceipt(ctx, model.BundleReceipt{
			Origin: ImportOrigin, Stream: stream, Status: model.ImportInProgress,
			BundleName: got.Name, BundleVersion: got.Version, TotalFiles: int64(got.Artifacts),
		}); err != nil {
			return fmt.Errorf("record the import of %s/%s: %w", got.Name, got.Version, err)
		}
		return im.Work.Enqueue(ctx, ImportKind, stream, payload) //nolint:wrapcheck // the queue names the kind and key
	})
	return got, err //nolint:wrapcheck // the callback names its failures
}

// Status is name/version's import status with its failure's reason:
// NOT_EXPORTED when no import of it has started (research 17 §5).
func (im Importer) Status(ctx context.Context, name, version string) (model.ImportStatus, string, error) {
	rc, err := im.Store.Received().Receipt(ctx, ImportOrigin, ImportStream(name, version))
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.ImportNotExported, "", nil
	case err != nil:
		return "", "", fmt.Errorf("import status of %s/%s: %w", name, version, err)
	}
	return rc.Status, rc.GeneralError, nil
}

// Run is the ImportKind handler. A refused import, or any failure on the
// item's last attempt, records FAILED with its reason; other failures are
// retried. A successful import removes its file, as Artifactory's does; a
// dry run keeps a file the client named, and a spooled file is removed
// whatever the outcome.
func (im Importer) Run(ctx context.Context, item work.WorkItem) error {
	var req importRequest
	if err := json.Unmarshal(item.Payload, &req); err != nil || req.File == "" {
		return fmt.Errorf("%w: import request %q names no file", work.ErrPermanent, item.Key)
	}
	name, version, _ := strings.Cut(strings.TrimPrefix(item.Key, "import:"), "/")
	got := Imported{Name: name, Version: version, DryRun: req.DryRun}
	err := im.runImport(ctx, req, &got)
	if errors.Is(err, errNoArchive) {
		// The queue delivers at least once (decision 0033): the run that
		// placed the version and recorded COMPLETED may have removed the
		// file before the queue settled the item, and the replay must not
		// record FAILED over it (#2396). A new request records IN_PROGRESS
		// in the transaction that enqueues it (start), so COMPLETED here is
		// this item's own outcome.
		done, cerr := im.completed(ctx, got, req.DryRun)
		if cerr != nil {
			return cerr
		}
		if done {
			im.log().InfoContext(ctx, "release bundle import already completed", "bundle", name, "version", version)
			return nil
		}
	}
	if err != nil && !errors.Is(err, kernel.ErrInvalid) && !item.FinalAttempt {
		return err
	}
	if err != nil {
		im.log().WarnContext(ctx, "release bundle import failed", "bundle", name, "version", version, "error", err)
		if !errors.Is(err, kernel.ErrInvalid) {
			err = errImportFailed
		}
		if rerr := im.Store.Tx(ctx, func(ctx context.Context) error { return im.record(ctx, got, err) }); rerr != nil {
			return rerr //nolint:wrapcheck // record names its failure
		}
	}
	if req.Uploaded || err == nil && !req.DryRun {
		return im.remove(req.File)
	}
	return nil
}

// completed reports whether got's import is recorded COMPLETED and, unless
// it was a dry run, which places nothing, its version is placed as a
// received one.
func (im Importer) completed(ctx context.Context, got Imported, dryRun bool) (bool, error) {
	rc, err := im.Store.Received().Receipt(ctx, ImportOrigin, ImportStream(got.Name, got.Version))
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("import status of %s/%s: %w", got.Name, got.Version, err)
	case rc.Status != model.ImportCompleted:
		return false, nil
	case dryRun:
		return true, nil
	}
	b, err := im.Store.Bundles().Get(ctx, got.Name, got.Version)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("release bundle %s/%s: %w", got.Name, got.Version, err)
	}
	return b.Origin == model.BundleReceived, nil
}

// runImport imports req's file and records COMPLETED with the placement.
// got takes the archive's own name and version: the key's are where the
// status was recorded, and they agree unless the file changed meanwhile,
// which the archive's check then refuses.
func (im Importer) runImport(ctx context.Context, req importRequest, got *Imported) error {
	f, a, err := im.openArchive(req.File)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if a.Info.Name != got.Name || a.Info.Version != got.Version {
		return invalidf("the archive %s no longer holds release bundle %s/%s", req.File, got.Name, got.Version)
	}
	got.Artifacts = len(a.Info.Artifacts)
	done := func(ctx context.Context, got Imported) error { return im.record(ctx, got, nil) }
	if _, err := im.apply(ctx, a, req.DryRun, done); err != nil {
		return err
	}
	if req.DryRun {
		return im.Store.Tx(ctx, func(ctx context.Context) error { return im.record(ctx, *got, nil) }) //nolint:wrapcheck // record names its failure
	}
	return nil
}
