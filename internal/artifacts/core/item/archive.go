package item

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/archive"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// Limits on exploding an archive. Entry sizes in an archive's headers are
// the uploader's claim, so the extracted bytes are counted as they are
// written, which is what stops a zip bomb.
const (
	// MaxExplodeBytes bounds both the uploaded archive and the total of its
	// extracted entries.
	MaxExplodeBytes = 4 << 30
	// MaxExplodeEntries bounds the entries of one archive.
	MaxExplodeEntries = 10_000
)

// The limits in force; variables so tests need not build gigabyte archives.
var (
	maxExplodeBytes   int64 = MaxExplodeBytes
	maxExplodeEntries       = MaxExplodeEntries
)

// ErrBadArchive is an upload that is not a usable archive: an unknown or
// corrupt format, an entry escaping its folder, or limits exceeded (400).
var ErrBadArchive = archive.ErrUnusable

// ErrOverwriteDenied is a deploy or an explode that would replace existing
// files the caller may not delete (403). The service returns it as an
// *OverwriteDeniedError, which names the file and the caller.
var ErrOverwriteDenied = errors.New("item: no permission to overwrite")

// OverwriteDeniedError is a write refused because it would replace a file
// the caller may not delete. Its text is 7.161.26's REQUIRES_DELETE_PERMISSION
// (ArtifactDeleteFailStatus 12-14), which assertNonRootPathDelete records for
// a deploy over a file since 7.111 (#1916). Earlier 7.x wrote "delete/overwrite
// artifact '<repo>:<path>'", which twine up to 6.1 and Poetry 2.5.1 match for
// --skip-existing; 7.x's own text no longer matches it (pypa/twine#1251).
type OverwriteDeniedError struct {
	// Repo is the key of the repository that holds the file.
	Repo string
	// Path is the file's path in it, where the format stored the write,
	// which for a Maven unique snapshot is not the path sent.
	Path string
	// User is the caller's name: kernel.AnonymousUser for an anonymous one.
	User string
}

// Error returns 7.161.26's text for the refusal, which names the file as
// RepoPath.toPrettyPath does, '<repo>/<path>', and the user. Clients show
// and match it, so it stays byte-identical.
func (e *OverwriteDeniedError) Error() string {
	return fmt.Sprintf(
		"Artifact deletion error: Not enough permissions to delete/overwrite all artifacts under "+
			"'%s/%s' (user: '%s' needs DELETE permission).",
		e.Repo,
		e.Path,
		e.User,
	)
}

// NotFound is the text 7.161.26 answers in place of Error while the global
// hideUnauthorizedResources is on: ARTIFACT_NOT_FOUND, naming the same
// file (assertNonRootPathDelete 3428-3444).
func (e *OverwriteDeniedError) NotFound() string {
	return ArtifactNotFound(e.Repo, e.Path)
}

// ArtifactNotFound is 7.161.26's ARTIFACT_NOT_FOUND text for path in the
// repository whose key is storing, a remote's cache for a remote's file.
// assertNonRootPathDelete gives it for a deletion and for an overwrite the
// global hideUnauthorizedResources hides.
func ArtifactNotFound(storing, path string) string {
	return fmt.Sprintf("Artifact deletion error: Could not locate artifact. Path: '%s/%s'", storing, path)
}

// Unwrap returns ErrOverwriteDenied, so errors.Is matches every overwrite
// refusal whatever its repository, path and user.
func (e *OverwriteDeniedError) Unwrap() error { return ErrOverwriteDenied }

// errFound ends an archive walk once the wanted entry is served.
var errFound = errors.New("item: archive entry found")

// ArchiveKind is an archive container format.
type ArchiveKind = archive.Kind

// Archive kinds; NotArchive is a file none of them.
const (
	NotArchive = archive.KindNone
	Zip        = archive.KindZip
	Tar        = archive.KindTar
	TarGz      = archive.KindTarGz
)

// ParseArchiveKind reads an archiveType parameter (zip, tar, tar.gz, tgz).
func ParseArchiveKind(s string) (ArchiveKind, bool) { return archive.ParseKind(s) }

// Explode is a deploy whose body is an archive: its entries are deployed
// into the folder of Path, and the archive itself is not stored.
type Explode struct {
	Deploy
	// Atomic stores every entry or none.
	Atomic bool
	// CheckWrite, when set, refuses an entry the caller may not deploy: a
	// file, or a folder the archive lists. The entries name their own paths,
	// so a check of the archive's path does not cover them, as
	// Deploy.CanOverwritePath, asked for each file in the way, does not.
	CheckWrite func(path string, folder bool) error
}

// explodeFile is a validated entry to deploy, with the environment of its
// hooks once the format inspected it.
type explodeFile struct {
	path string
	info blob.Info
	env  format.Env
}

// Explode deploys the entries of the archive in d.Body and returns the
// folder they landed in. The archive is spooled to a temporary file, checked
// against d.Declared, and read twice: once to validate every entry name and
// the limits, so nothing is written for an archive that would be refused,
// then to store the entries. Only the archive's own faults are
// ErrBadArchive: a failed read of the spooled archive, or a blob store that
// fails to write an entry, returns its own error, which the routes answer
// 500.
func (s *Service) Explode(ctx context.Context, d Explode) (model.Item, error) {
	if err := s.EdgeGate(ctx, d.Repo, d.Cached); err != nil {
		return model.Item{}, err
	}
	if err := s.EvidenceGate(ctx, d.Repo, d.Cached, d.Path); err != nil {
		return model.Item{}, err
	}
	// BEFORE_UPLOAD asks once, for the archive's own path, before it is
	// spooled. Its entries land beside that path, so a modifiedRepoPath
	// cannot move them one by one and refuses the explode [I].
	if err := s.beforeUpload(ctx, &d.Deploy, false); err != nil {
		return model.Item{}, err
	}
	declared, err := ParseChecksums(d.Declared)
	if err != nil {
		return model.Item{}, err
	}
	f, size, err := spool(d.Body, declared, clientPolicy(d.Repo))
	if err != nil {
		return model.Item{}, err
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	kind, err := sniff(f, d.Path)
	if err != nil {
		return model.Item{}, fmt.Errorf("item: read archive: %w", err)
	}
	dir := path.Dir(strings.Trim(d.Path, "/"))
	if dir == "." {
		dir = ""
	}
	folders, err := s.validateEntries(ctx, f, size, kind, d, dir)
	if err != nil {
		return model.Item{}, err
	}
	files, err := s.uploadEntries(ctx, f, size, kind, d, dir)
	if err != nil {
		return model.Item{}, err
	}
	// Every entry is inspected before any is written, so an atomic explode
	// holds its transaction for the writes alone.
	for i, fl := range files {
		e := d.Deploy
		e.Path = fl.path
		if files[i].env, err = s.inspected(ctx, e, digestsOf(fl.info), fl.info.Size); err != nil {
			return model.Item{}, err
		}
	}
	now := s.now()
	write := func(ctx context.Context, fl explodeFile) error {
		e := d.Deploy
		e.Path = fl.path
		_, err := s.putFile(
			ctx,
			fl.env,
			e,
			digestsOf(fl.info),
			fl.info.Size,
			kernel.Checksums{},
			now,
		)
		// An entry the format takes without storing, such as Maven's
		// snapshot metadata, is left out as a single upload of it would be.
		var accepted *format.AcceptedError
		if errors.As(err, &accepted) {
			return nil
		}
		return err
	}
	if d.Atomic {
		err = s.Store.Tx(ctx, func(ctx context.Context) error {
			if err := d.checkCurrent(ctx, d.Path, false, accessapi.ActionWrite); err != nil {
				return err
			}
			for _, p := range folders {
				if err := d.checkCurrent(ctx, p, true, accessapi.ActionWrite); err != nil {
					return err
				}
				if err := s.ensureFolders(ctx, d.Target, p, d.By, now); err != nil {
					return err
				}
			}
			for _, fl := range files {
				if err := write(ctx, fl); err != nil {
					return err
				}
			}
			return nil
		})
	} else {
		if d.CheckCurrent != nil {
			err = s.Store.Tx(ctx, func(ctx context.Context) error {
				return d.checkCurrent(ctx, d.Path, false, accessapi.ActionWrite)
			})
		}
		for _, p := range folders {
			if err != nil {
				break
			}
			target := d.Target
			target.Path = p
			// The validation pass asked BEFORE_CREATE about every folder.
			if _, err = s.makeFolder(ctx, target, nil, d.By, false); err != nil {
				break
			}
		}
		for _, fl := range files {
			if err != nil {
				break
			}
			err = s.Store.Tx(ctx, func(ctx context.Context) error { return write(ctx, fl) })
		}
	}
	if err != nil {
		return model.Item{}, err //nolint:wrapcheck // ours, from the transaction
	}
	if dir == "" {
		return model.Item{RepoKey: d.Repo.Key, Folder: true, Created: now, CreatedBy: d.By}, nil
	}
	folder, err := s.Store.Items().Get(ctx, d.Repo.Key, false, dir)
	if err != nil {
		return model.Item{}, fmt.Errorf("item: get %s: %w", dir, err)
	}
	return folder, nil
}

// validateEntries checks every entry before anything is stored, and returns
// the folders the archive lists (with no file inside, they would otherwise
// not appear). BEFORE_CREATE asks about each file entry, and each listed
// folder not there yet, here, so a refusal of any entry refuses the whole
// explode with nothing written [I].
func (s *Service) validateEntries(
	ctx context.Context,
	f *os.File,
	size int64,
	kind ArchiveKind,
	d Explode,
	dir string,
) ([]string, error) {
	var folders []string
	var entries int
	var total int64
	err := archive.Walk(f, size, kind, func(e archive.Entry) error {
		entries++
		if entries > maxExplodeEntries {
			return fmt.Errorf("%w: more than %d entries", ErrBadArchive, maxExplodeEntries)
		}
		rel, err := archive.Clean(e.Name)
		if err != nil || rel == "" {
			return err //nolint:wrapcheck // archive's own ErrUnusable
		}
		target := join(dir, rel)
		// An entry names its own path: one below the evidence folder
		// refuses the whole archive in this pass, before anything is stored.
		if err := s.EvidenceGate(ctx, d.Repo, d.Cached, target); err != nil {
			return err
		}
		entry := d.Deploy
		entry.Path = target
		if d.CheckWrite != nil && (e.Dir || e.Regular) {
			if err := d.CheckWrite(target, e.Dir); err != nil {
				return err
			}
		}
		if e.Dir {
			folders = append(folders, target)
			if !s.wants(ctx, artapi.ActionBeforeCreate, d.Repo, d.Cached, target) {
				return nil
			}
			if _, err := s.Store.Items().Get(ctx, d.Repo.Key, false, target); !errors.Is(err, kernel.ErrNotFound) {
				return err //nolint:wrapcheck // nil, or the store names itself
			}
			return s.beforeCreate(ctx, entry, 0, true)
		}
		if !e.Regular {
			return nil
		}
		total += max(e.Size, 0)
		if total > maxExplodeBytes {
			return fmt.Errorf("%w: the entries exceed %d bytes", ErrBadArchive, maxExplodeBytes)
		}
		existing, err := s.Store.Items().Get(ctx, d.Repo.Key, false, target)
		switch {
		case err == nil && existing.Folder:
			return fmt.Errorf("%w: %s is a folder", ErrConflict, target)
		case err == nil && d.CanOverwritePath != nil && !d.CanOverwritePath(target):
			return &OverwriteDeniedError{Repo: d.Repo.Key, Path: target, User: d.By}
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("item: get %s: %w", target, err)
		}
		// The header's size is the uploader's claim; the worker sees it as
		// a deploy's Content-Length.
		return s.beforeCreate(ctx, entry, e.Size, false)
	})
	return folders, err //nolint:wrapcheck // archive's ErrUnusable or failed read, or ours from the walk
}

// uploadEntries stores the content of every file entry in the blob store,
// counting the bytes actually extracted against MaxExplodeBytes.
func (s *Service) uploadEntries(
	ctx context.Context,
	f *os.File,
	size int64,
	kind ArchiveKind,
	d Explode,
	dir string,
) ([]explodeFile, error) {
	var files []explodeFile
	budget := maxExplodeBytes
	err := archive.Walk(f, size, kind, func(e archive.Entry) error {
		rel, err := archive.Clean(e.Name)
		if err != nil || rel == "" || e.Dir || !e.Regular {
			return err //nolint:wrapcheck // archive's own ErrUnusable
		}
		r, err := e.Open()
		if err != nil {
			return e.Wrap(err)
		}
		lr := &io.LimitedReader{R: r, N: budget + 1}
		entry := &entryReader{r: lr}
		u, err := s.Blobs.BeginUpload(ctx)
		if err != nil {
			return fmt.Errorf("item: begin upload: %w", err)
		}
		if _, err := u.Append(ctx, entry); err != nil {
			_ = u.Abort(context.WithoutCancel(ctx))
			// A read of the entry that failed is reported as the walk
			// reports one: the archive's fault, or a failed read of the
			// spooled upload. A store that fails the write is the server's
			// fault, which answers 500, not 400 "unusable archive".
			if entry.failed != nil {
				return e.Wrap(entry.failed)
			}
			return fmt.Errorf("item: store %s: %w", e.Name, err)
		}
		if lr.N == 0 {
			_ = u.Abort(context.WithoutCancel(ctx))
			return fmt.Errorf("%w: the entries exceed %d bytes", ErrBadArchive, maxExplodeBytes)
		}
		info, err := u.Commit(ctx, blob.Digests{})
		if err != nil {
			_ = u.Abort(context.WithoutCancel(ctx))
			return fmt.Errorf("item: commit upload: %w", err)
		}
		budget -= info.Size
		files = append(files, explodeFile{path: join(dir, rel), info: info})
		return nil
	})
	return files, err //nolint:wrapcheck // archive's ErrUnusable or failed read, or ours from the walk
}

// entryReader reads an archive entry into a blob upload and keeps the
// first error a read of it gave, other than io.EOF. Append returns the
// error of either side of its copy, so only this tells a failed read of
// the entry from a store that failed to write it.
type entryReader struct {
	r      io.Reader
	failed error
}

func (e *entryReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && e.failed == nil {
		e.failed = err
	}
	return n, err //nolint:wrapcheck // a pass-through reader
}

// sniff tells the kind of the archive in ra, named name, from its first
// bytes. archive.KindOf ignores its read's error, so content that cannot be
// read would pass for a file that is no archive, which the item routes
// refuse as bad content; a failed read returns its error instead. io.EOF
// ends content shorter than archive.SniffLen on every blob store:
// archive.ReaderAt answers a read past the end as bytes.Reader does.
func sniff(ra io.ReaderAt, name string) (ArchiveKind, error) {
	head := make([]byte, archive.SniffLen)
	n, err := ra.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return NotArchive, err //nolint:wrapcheck // the caller names what it read
	}
	return archive.Sniff(head[:n], name), nil
}

// spool copies body to a temporary file, refusing more than MaxExplodeBytes,
// and checks the declared checksums under the client-checksums policy.
func spool(body io.Reader, declared kernel.Checksums, verify bool) (*os.File, int64, error) {
	f, err := os.CreateTemp("", "artifactweave-explode-*")
	if err != nil {
		return nil, 0, fmt.Errorf("item: spool archive: %w", err)
	}
	fail := func(err error) (*os.File, int64, error) {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, 0, err
	}
	h := blob.NewHasher()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, maxExplodeBytes+1))
	if err != nil {
		return fail(fmt.Errorf("item: spool archive: %w", err))
	}
	if n > maxExplodeBytes {
		return fail(fmt.Errorf("%w: the archive exceeds %d bytes", ErrBadArchive, maxExplodeBytes))
	}
	if verify {
		got := h.Sum()
		for _, c := range [][2]string{
			{declared.SHA256, got.SHA256},
			{declared.SHA512, got.SHA512},
			{declared.SHA1, got.SHA1},
			{declared.MD5, got.MD5},
		} {
			if c[0] != "" && c[0] != c[1] {
				return fail(ErrChecksumMismatch)
			}
		}
	}
	return f, n, nil
}

func digestsOf(info blob.Info) kernel.Checksums {
	d := info.Digests
	return kernel.Checksums{SHA256: d.SHA256, SHA512: d.SHA512, SHA1: d.SHA1, MD5: d.MD5}
}

// ArchiveEntry finds the entry at entry inside the archive file it and
// calls serve with its size and content, returning serve's error.
// ErrNotFound when the file is not an archive, is a corrupt one or has no
// such entry, or when serve fails on a read of an entry too corrupt to
// read through; when a read of the file's blob fails, the error is that
// read's.
func (s *Service) ArchiveEntry(
	ctx context.Context,
	it model.Item,
	entry string,
	serve func(size int64, r io.Reader) error,
) error {
	want, err := archive.Clean(entry)
	if err != nil || want == "" {
		return ErrNotFound
	}
	content, info, err := s.Blobs.Open(ctx, it.Actual.SHA256)
	if err != nil {
		return fmt.Errorf("item: open %s: %w", it.FullPath(), err)
	}
	defer func() { _ = content.Close() }()
	ra := archive.ReaderAt(content)
	kind, err := sniff(ra, it.Name)
	if err != nil {
		return fmt.Errorf("item: read %s: %w", it.FullPath(), err)
	}
	if kind == NotArchive {
		return ErrNotFound
	}
	var served error
	err = archive.Walk(ra, info.Size, kind, func(e archive.Entry) error {
		name, err := archive.Clean(e.Name)
		if err != nil || name != want || e.Dir || !e.Regular {
			return nil //nolint:nilerr // an unusable entry is just not the one
		}
		r, err := e.Open()
		if err != nil {
			return e.Wrap(err)
		}
		if c, ok := r.(io.Closer); ok {
			defer func() { _ = c.Close() }()
		}
		reads := &entryReads{r: r}
		served = serve(e.Size, reads)
		if served != nil && reads.err != nil {
			// A corrupt entry is no entry, as a corrupt archive is none.
			// RTFACT-24360 shows 7.x answering 404 for an entry whose
			// archive stream ends before it is read; 404 for one whose own
			// bytes cannot be read through is inferred from it [I]. A
			// failed read of the blob stays that read's error.
			if failed := e.Wrap(reads.err); errors.Is(failed, ErrBadArchive) {
				served = ErrNotFound
			} else {
				served = failed
			}
		}
		return errFound
	})
	switch {
	case errors.Is(err, errFound):
		return served
	case err == nil, errors.Is(err, ErrBadArchive):
		return ErrNotFound
	}
	return fmt.Errorf("item: read %s: %w", it.FullPath(), err)
}

// entryReads keeps the first failed read of an archive entry, so that
// ArchiveEntry tells a read of a corrupt entry from serve's own failure.
type entryReads struct {
	r   io.Reader
	err error
}

func (e *entryReads) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && e.err == nil {
		e.err = err
	}
	return n, err //nolint:wrapcheck // the entry's own error, which ArchiveEntry classifies
}

// ArchiveFiles writes files to w as one archive of kind, each named by its
// path relative to base, with ".md5", ".sha1" and ".sha256" sidecars when
// sums is set. The archive is streamed: nothing is buffered beyond one
// file's copy buffer.
func (s *Service) ArchiveFiles(
	ctx context.Context,
	files []model.Item,
	base string,
	kind ArchiveKind,
	sums bool,
	w io.Writer,
) error {
	aw, err := newArchiveWriter(w, kind)
	if err != nil {
		return err
	}
	for _, f := range files {
		name := strings.TrimPrefix(strings.TrimPrefix(f.FullPath(), base), "/")
		content, _, err := s.Blobs.Open(ctx, f.Actual.SHA256)
		if err != nil {
			return fmt.Errorf("item: open %s: %w", f.FullPath(), err)
		}
		err = aw.add(name, f.Size, f.Modified, content)
		_ = content.Close()
		if err != nil {
			return err
		}
		if !sums {
			continue
		}
		for _, sc := range []struct{ ext, v string }{
			{".md5", f.Actual.MD5}, {".sha1", f.Actual.SHA1}, {".sha256", f.Actual.SHA256},
		} {
			if sc.v == "" {
				continue
			}
			if err := aw.add(name+sc.ext, int64(len(sc.v)), f.Modified,
				strings.NewReader(sc.v)); err != nil {
				return err
			}
		}
	}
	return aw.close()
}

type archiveWriter struct {
	zw *zip.Writer
	tw *tar.Writer
	gz *gzip.Writer
}

func newArchiveWriter(w io.Writer, kind ArchiveKind) (*archiveWriter, error) {
	switch kind {
	case Zip:
		return &archiveWriter{zw: zip.NewWriter(w)}, nil
	case Tar:
		return &archiveWriter{tw: tar.NewWriter(w)}, nil
	case TarGz:
		gz := gzip.NewWriter(w)
		return &archiveWriter{tw: tar.NewWriter(gz), gz: gz}, nil
	}
	return nil, fmt.Errorf("%w: unknown archive kind", ErrBadArchive)
}

func (a *archiveWriter) add(name string, size int64, mod time.Time, r io.Reader) error {
	if a.zw != nil {
		fw, err := a.zw.CreateHeader(&zip.FileHeader{
			Name: name, Method: zip.Deflate, Modified: mod.UTC(),
		})
		if err != nil {
			return fmt.Errorf("item: archive %s: %w", name, err)
		}
		if _, err := io.Copy(fw, r); err != nil {
			return fmt.Errorf("item: archive %s: %w", name, err)
		}
		return nil
	}
	if err := a.tw.WriteHeader(&tar.Header{
		Name: name, Mode: 0o644, Size: size, ModTime: mod.UTC(), Typeflag: tar.TypeReg,
		Format: tar.FormatPAX,
	}); err != nil {
		return fmt.Errorf("item: archive %s: %w", name, err)
	}
	if _, err := io.Copy(a.tw, r); err != nil {
		return fmt.Errorf("item: archive %s: %w", name, err)
	}
	return nil
}

func (a *archiveWriter) close() error {
	if a.zw != nil {
		return a.zw.Close() //nolint:wrapcheck // the end of the stream
	}
	if err := a.tw.Close(); err != nil {
		return fmt.Errorf("item: archive: %w", err)
	}
	if a.gz != nil {
		return a.gz.Close() //nolint:wrapcheck // the end of the stream
	}
	return nil
}

// FolderDownload reads the folder download setting, with Artifactory's
// defaults for what is unset: off, 1024 MB and 5000 files.
func FolderDownload(
	ctx context.Context,
	st interface{ Settings() settings.SettingsStore },
) (model.FolderDownloadSettings, error) {
	fd := model.FolderDownloadSettings{}
	err := st.Settings().Get(ctx, settings.SettingFolderDownload, &fd)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fd, fmt.Errorf("item: folder download setting: %w", err)
	}
	if fd.MaxDownloadSizeMB <= 0 {
		fd.MaxDownloadSizeMB = 1024
	}
	if fd.MaxFiles <= 0 {
		fd.MaxFiles = 5000
	}
	return fd, nil
}
