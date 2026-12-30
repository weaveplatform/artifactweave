package item

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// MsgEvidenceReadOnly is the refusal of a client's write below
// artapi.EvidenceFolder, as 7.x words it for a PUT (captured, research 46
// "Storage and generated evidence"). It names the folder, not the path
// the client sent.
const MsgEvidenceReadOnly = "The " + artapi.EvidenceFolder +
	" directory is read-only: skipping the operation on: '%s/" + artapi.EvidenceFolder + "/'"

// EvidenceRefusal is the 403 a client's write into c's evidence folder is
// answered with.
func EvidenceRefusal(c repo.Config) *format.RejectionError {
	return format.Rejectf(http.StatusForbidden, MsgEvidenceReadOnly, c.Key)
}

// ReservesEvidence reports whether the server keeps artapi.EvidenceFolder
// of c to itself: in a local or federated repository, and in the cache of
// a remote one (P23 LIFE-01b, #2783). The folder of a cache is never
// filled from the upstream, which may be a server with an evidence folder
// of its own: a read below it is answered from the cache alone
// (source.Service.Read), so what it holds is what this server wrote.
func ReservesEvidence(c repo.Config, cached bool) bool {
	if c.Class == repo.Remote {
		return cached
	}
	return !cached && (c.Class == repo.Local || c.Class == repo.Federated)
}

// holdsFiles reports whether c stores files evidence can be about, and
// with them evidence files: a local or federated repository in its own
// items, a remote one in its cache.
func holdsFiles(c repo.Config) bool {
	return c.Class == repo.Local || c.Class == repo.Federated || c.Class == repo.Remote
}

// inCache reports whether the files of c that evidence is about, and its
// evidence files, are items of a cache.
func inCache(c repo.Config) bool { return c.Class == repo.Remote }

// errNoFiles is the refusal of a repository that stores no files.
func errNoFiles(c repo.Config) error {
	return fmt.Errorf("%w: repository %s is %s, not local, federated or remote", kernel.ErrInvalid, c.Key, c.Class)
}

// EvidenceGate refuses a client's write to p of c when p is the evidence
// folder or below it, before any content is stored or transaction opened.
// The path asked is the path written, which is not always the request's:
// a format, a worker, a layout translation and an archive each choose
// paths of their own, and each is asked here. A change from a federated
// member passes (artifactevents.IsRemote): the member that made it was
// the server writing its own evidence. Unlike EdgeGate, a release bundle
// write does not pass [I]: a bundle names any path, and must not plant
// evidence. The evidence module writes through artapi.EvidenceFiles,
// which asks no gate.
func (*Service) EvidenceGate(ctx context.Context, c repo.Config, cached bool, p string) error {
	if !ReservesEvidence(c, cached) || !artapi.IsEvidencePath(p) || artifactevents.IsRemote(ctx) {
		return nil
	}
	return EvidenceRefusal(c)
}

// InEvidenceFolder reports whether it, an item of c, is the evidence
// folder the server keeps to itself or lies below it. A client's change
// of everything below a repository's root passes such an item over.
func InEvidenceFolder(c repo.Config, cached bool, it model.Item) bool {
	return ReservesEvidence(c, cached) && artapi.IsEvidencePath(it.FullPath())
}

// withoutEvidence returns its, the items of a whole repository, without
// those of c's evidence folder, for a client's operation on the root: a
// delete, copy, move or recursive change of everything leaves the folder
// as it is [I]. A federated member's change is applied whole.
func withoutEvidence(ctx context.Context, c repo.Config, cached bool, its []model.Item) []model.Item {
	if !ReservesEvidence(c, cached) || artifactevents.IsRemote(ctx) {
		return its
	}
	return slices.DeleteFunc(slices.Clone(its), func(it model.Item) bool {
		return InEvidenceFolder(c, cached, it)
	})
}

// evidencePath is p as an evidence file's or folder's path in c: below
// artapi.EvidenceFolder, or the folder itself when root is set.
func evidencePath(c repo.Config, p string, root bool) (string, error) {
	if !holdsFiles(c) {
		return "", errNoFiles(c)
	}
	full := strings.Trim(p, "/")
	if !artapi.IsEvidencePath(full) || full == artapi.EvidenceFolder && !root {
		return "", fmt.Errorf("%w: %s is not below %s", kernel.ErrInvalid, full, artapi.EvidenceFolder)
	}
	if _, _, _, err := kernel.SplitItemPath(full); err != nil {
		return "", fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
	}
	return full, nil
}

// PutEvidence creates the evidence file f in c (artapi.EvidenceFiles.Put),
// in ctx's transaction or one of its own. The content is stored first,
// outside the transaction as every deploy's is; a transaction that fails
// leaves it without a reference, for garbage collection.
func (s *Service) PutEvidence(ctx context.Context, c repo.Config, f artapi.EvidenceFile) error {
	full, err := evidencePath(c, f.Path, false)
	if err != nil {
		return err
	}
	actual, size, err := s.evidenceContent(ctx, f)
	if err != nil {
		return err
	}
	d := Deploy{
		Target: Target{Repo: c, Cached: inCache(c), Path: full}, Properties: model.Properties(f.Properties),
		By: f.CreatedBy, Trusted: true, IfAbsent: true,
	}
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		written, err := s.writeFile(ctx, d, fileWrite{actual: actual, size: size}, s.now())
		switch {
		case errors.Is(err, ErrExists), errors.Is(err, ErrConflict):
			// A file or a folder at the path, or a file where a folder
			// above it must go.
			return fmt.Errorf("%w: %w", kernel.ErrConflict, err)
		case err != nil:
			return err
		}
		return s.feed(ctx, written.Item, artapi.ItemCreate)
	})
}

// PutEntity stores the placeholder of an entity in c and returns it as a
// subject (artapi.EvidenceFiles.PutEntity), in ctx's transaction or one of
// its own. The caller in ctx is recorded as its creator.
//
// What is at the path is read first: a create that fails for a file
// already there would abort a PostgreSQL transaction, and most calls find
// the placeholder an earlier one stored.
func (s *Service) PutEntity(ctx context.Context, c repo.Config, entityType, id string) (artapi.EvidenceSubject, error) {
	if c.Class != repo.Local && c.Class != repo.Federated {
		return artapi.EvidenceSubject{}, fmt.Errorf("%w: repository %s is %s, not local or federated", kernel.ErrInvalid, c.Key, c.Class)
	}
	full := artapi.EntityPlaceholder(entityType, id)
	if _, _, depth, err := kernel.SplitItemPath(full); err != nil || depth != entityDepth {
		return artapi.EvidenceSubject{}, fmt.Errorf("%w: %q is no entity's path", kernel.ErrInvalid, full)
	}
	sum := sha256.Sum256([]byte(id))
	digest := hex.EncodeToString(sum[:])
	var out artapi.EvidenceSubject
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		it, err := s.Store.Items().Get(ctx, c.Key, false, full)
		switch {
		case err == nil && (it.Folder || it.Actual.SHA256 != digest):
			return fmt.Errorf("%w: %s:%s is not the placeholder of the entity", kernel.ErrConflict, c.Key, full)
		case err == nil:
			out = subjectOf(c, it)
			return nil
		case !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
		}
		actual, size, err := s.evidenceContent(ctx, artapi.EvidenceFile{Content: []byte(id)})
		if err != nil {
			return err
		}
		caller, _ := kernel.FromContext(ctx)
		written, err := s.writeFile(ctx, Deploy{
			Target: Target{Repo: c, Path: full}, By: caller.Name, Trusted: true, IfAbsent: true,
		}, fileWrite{actual: actual, size: size}, s.now())
		switch {
		case errors.Is(err, ErrExists), errors.Is(err, ErrConflict):
			return fmt.Errorf("%w: %w", kernel.ErrConflict, err)
		case err != nil:
			return err
		}
		out = subjectOf(c, written.Item)
		return s.feed(ctx, written.Item, artapi.ItemCreate)
	})
	if err != nil {
		return artapi.EvidenceSubject{}, err //nolint:wrapcheck // the callback names its failures
	}
	return out, nil
}

// entityDepth is the segments of a placeholder's path: the entities
// folder, the type, the shard and the id.
const entityDepth = 4

// evidenceContent returns the checksums and size of f's content, storing
// f.Content when it is given.
func (s *Service) evidenceContent(ctx context.Context, f artapi.EvidenceFile) (kernel.Checksums, int64, error) {
	want := strings.TrimSpace(f.SHA256)
	if f.Content == nil {
		if want == "" {
			return kernel.Checksums{}, 0, fmt.Errorf("%w: %w: an evidence file needs content or its SHA-256",
				kernel.ErrInvalid, ErrBadChecksum)
		}
		b, err := s.Store.Blobs().Find(ctx, kernel.Checksums{SHA256: want})
		if errors.Is(err, kernel.ErrNotFound) {
			return kernel.Checksums{}, 0, fmt.Errorf("%w: %w: %s", kernel.ErrInvalid, ErrNoBlob, want)
		}
		if err != nil {
			return kernel.Checksums{}, 0, fmt.Errorf("item: find blob %s: %w", want, err)
		}
		// The index can name content that garbage collection already removed.
		ok, err := s.Blobs.Exists(ctx, b.Checksums.SHA256)
		if err != nil {
			return kernel.Checksums{}, 0, fmt.Errorf("item: blob exists: %w", err)
		}
		if !ok {
			return kernel.Checksums{}, 0, fmt.Errorf("%w: %w: %s", kernel.ErrInvalid, ErrNoBlob, want)
		}
		return b.Checksums, b.Size, nil
	}
	if sum := sha256.Sum256(f.Content); want != "" && want != hex.EncodeToString(sum[:]) {
		return kernel.Checksums{}, 0, fmt.Errorf("%w: %w: the content is not %s", kernel.ErrInvalid, ErrChecksumMismatch, want)
	}
	u, err := s.Blobs.BeginUpload(ctx)
	if err != nil {
		return kernel.Checksums{}, 0, fmt.Errorf("item: begin upload: %w", err)
	}
	if _, err := u.Append(ctx, bytes.NewReader(f.Content)); err != nil {
		_ = u.Abort(context.WithoutCancel(ctx))
		return kernel.Checksums{}, 0, fmt.Errorf("item: upload: %w", err)
	}
	info, err := u.Commit(ctx, blob.Digests{})
	if err != nil {
		_ = u.Abort(context.WithoutCancel(ctx))
		return kernel.Checksums{}, 0, fmt.Errorf("item: commit upload: %w", err)
	}
	return digestsOf(info), info.Size, nil
}

// evidenceFile reads the evidence file at full of c; a folder there is as
// missing as nothing.
func (s *Service) evidenceFile(ctx context.Context, c repo.Config, full string) (model.Item, error) {
	it, err := s.Store.Items().Get(ctx, c.Key, inCache(c), full)
	switch {
	case err != nil:
		return model.Item{}, fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
	case it.Folder:
		return model.Item{}, fmt.Errorf("item: %s:%s is a folder: %w", c.Key, full, kernel.ErrNotFound)
	}
	return it, nil
}

// OpenEvidence opens the content of the evidence file at p of c
// (artapi.EvidenceFiles.Open).
func (s *Service) OpenEvidence(ctx context.Context, c repo.Config, p string) (io.ReadCloser, error) {
	full, err := evidencePath(c, p, false)
	if err != nil {
		return nil, err
	}
	it, err := s.evidenceFile(ctx, c, full)
	if err != nil {
		return nil, err
	}
	rc, _, err := s.Blobs.Open(ctx, it.Actual.SHA256)
	if errors.Is(err, blob.ErrNotFound) {
		// The file's content is gone, so there is nothing to read.
		return nil, fmt.Errorf("item: content of %s:%s: %w: %w", c.Key, full, kernel.ErrNotFound, err)
	}
	if err != nil {
		return nil, fmt.Errorf("item: open %s:%s: %w", c.Key, full, err)
	}
	return rc, nil
}

// SetEvidenceProperties sets the named properties of the evidence file at
// p of c, removing those given no value (artapi.EvidenceFiles.SetProperties),
// in ctx's transaction or one of its own.
//
// A change of the verdict alone is not reported to the item feed: the
// verdict is not sent (sentProperties), so the members would be told of a
// change that changed nothing for them, and a member that judges a
// document it received would send it back to where it came from.
func (s *Service) SetEvidenceProperties(ctx context.Context, c repo.Config, p string, set map[string][]string) error {
	full, err := evidencePath(c, p, false)
	if err != nil {
		return err
	}
	put := model.Properties{}
	var remove []string
	for k, values := range set {
		if len(values) == 0 {
			remove = append(remove, k)
			continue
		}
		put[k] = values
	}
	slices.Sort(remove)
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		it, err := s.evidenceFile(ctx, c, full)
		if err != nil {
			return err
		}
		if err := s.Store.Items().PatchProperties(ctx, it.ID, put, remove, s.now()); err != nil {
			return fmt.Errorf("item: properties of %s:%s: %w", c.Key, full, err)
		}
		if len(set) == 1 {
			if _, verdict := set[artapi.EvidenceVerdictProperty]; verdict {
				return nil
			}
		}
		return s.feed(ctx, it, artapi.ItemProperties)
	})
}

// DeleteEvidence removes the evidence file at p of c, or with folder the
// folder there and everything below it (artapi.EvidenceFiles.Delete and
// DeleteFolder), in ctx's transaction or one of its own. Nothing goes to
// the trash can, and the content's references are released at once.
func (s *Service) DeleteEvidence(ctx context.Context, c repo.Config, p string, folder bool) error {
	full, err := evidencePath(c, p, folder)
	if err != nil {
		return err
	}
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		it, err := s.Store.Items().Get(ctx, c.Key, inCache(c), full)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
		case it.Folder && !folder:
			return fmt.Errorf("%w: %w: %s is a folder", kernel.ErrConflict, ErrConflict, full)
		case !it.Folder && folder:
			return fmt.Errorf("%w: %w: %s is a file", kernel.ErrConflict, ErrConflict, full)
		}
		res, err := s.Store.Items().Delete(ctx, c.Key, inCache(c), full)
		if err != nil {
			return fmt.Errorf("item: delete %s:%s: %w", c.Key, full, err)
		}
		for sha, n := range res.BlobRefs {
			if _, err := s.Store.Blobs().Unref(ctx, sha, n); err != nil {
				return fmt.Errorf("item: release blob %s: %w", sha, err)
			}
		}
		return s.feedRemoved(ctx, res.Removed, false)
	})
}

// EvidenceSubject returns the file at p of c, a local or federated
// repository or a remote one, whose file is the one its cache holds
// (artapi.EvidenceFiles.Subject). Nothing is fetched: a file the cache
// does not hold is missing.
func (s *Service) EvidenceSubject(ctx context.Context, c repo.Config, p string) (artapi.EvidenceSubject, error) {
	if !holdsFiles(c) {
		return artapi.EvidenceSubject{}, errNoFiles(c)
	}
	full, err := subjectPath(p)
	if err != nil {
		return artapi.EvidenceSubject{}, err
	}
	it, err := s.Store.Items().Get(ctx, c.Key, inCache(c), full)
	switch {
	case err != nil:
		return artapi.EvidenceSubject{}, fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
	case it.Folder:
		return artapi.EvidenceSubject{}, fmt.Errorf("%w: %s:%s is a folder", kernel.ErrInvalid, c.Key, full)
	}
	return subjectOf(c, it), nil
}

// subjectLockAttempts bounds LockEvidenceSubject's re-reads. Each one means
// another transaction deleted or replaced the item between the read by path
// and the lock by id, which a client cannot keep up for long.
const subjectLockAttempts = 3

// LockEvidenceSubject is EvidenceSubject, holding the item's row lock until
// ctx's transaction ends (artapi.EvidenceFiles.LockSubject).
//
// The item is found by path and locked by id, since the store locks rows by
// id alone. An overwrite keeps the id (ItemStore.Put), so it waits for the
// lock and the row read under it is current. A delete followed by a deploy
// gives the path a new id: the lock then finds no row, or a row that is no
// longer this file, and the path is read again.
func (s *Service) LockEvidenceSubject(ctx context.Context, c repo.Config, p string) (artapi.EvidenceSubject, error) {
	if !holdsFiles(c) {
		return artapi.EvidenceSubject{}, errNoFiles(c)
	}
	full, err := subjectPath(p)
	if err != nil {
		return artapi.EvidenceSubject{}, err
	}
	for range subjectLockAttempts {
		it, err := s.Store.Items().Get(ctx, c.Key, inCache(c), full)
		switch {
		case err != nil:
			return artapi.EvidenceSubject{}, fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
		case it.Folder:
			return artapi.EvidenceSubject{}, fmt.Errorf("%w: %s:%s is a folder", kernel.ErrInvalid, c.Key, full)
		}
		locked, err := s.Store.Items().GetByID(ctx, it.ID)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return artapi.EvidenceSubject{}, fmt.Errorf("item: lock %s:%s: %w", c.Key, full, err)
		case locked.Folder || locked.Cached != inCache(c) || locked.RepoKey != c.Key || locked.FullPath() != full:
			continue
		}
		return subjectOf(c, locked), nil
	}
	return artapi.EvidenceSubject{}, fmt.Errorf("%w: %s:%s changed while it was locked", kernel.ErrConflict, c.Key, full)
}

// CurrentEvidenceDigests returns the SHA-256 of the file at each of paths
// in c, a local, federated or remote repository, keyed by the path as given
// (artapi.EvidenceFiles.CurrentDigests). A path that holds no file, holds a
// folder or cannot be a subject's has no entry.
//
// It reads each path by the repository's path index, one read a path: the
// store has no read of several paths, and a caller's batch is one page.
func (s *Service) CurrentEvidenceDigests(ctx context.Context, c repo.Config, paths []string) (map[string]string, error) {
	if !holdsFiles(c) {
		return nil, errNoFiles(c)
	}
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		if _, seen := out[p]; seen {
			continue
		}
		full, err := subjectPath(p)
		if err != nil {
			continue
		}
		it, err := s.Store.Items().Get(ctx, c.Key, inCache(c), full)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
		case !it.Folder:
			out[p] = it.Actual.SHA256
		}
	}
	return out, nil
}

// subjectPath is p as a subject's path: a file's, outside the evidence
// folder, since evidence about an evidence file would be kept beside the
// file it is about.
func subjectPath(p string) (string, error) {
	full := strings.Trim(p, "/")
	if artapi.IsEvidencePath(full) {
		return "", fmt.Errorf("%w: %s is below %s", kernel.ErrInvalid, full, artapi.EvidenceFolder)
	}
	if _, _, _, err := kernel.SplitItemPath(full); err != nil {
		return "", fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
	}
	return full, nil
}

func subjectOf(c repo.Config, it model.Item) artapi.EvidenceSubject {
	return artapi.EvidenceSubject{
		Repository: c.Key, Class: c.Class, Path: it.FullPath(), SHA256: it.Actual.SHA256, Size: it.Size,
	}
}

// LocateEvidenceSubject is EvidenceSubject, resolving a virtual repository
// to the first of its members that holds a file at p, a remote member in
// its cache (artapi.EvidenceFiles.Locate). The members are those the storage API
// lists (virtual.Stored), which applies no include or exclude pattern: the
// caller's permission on the member decides, not the virtual's patterns.
func (s *Service) LocateEvidenceSubject(ctx context.Context, c repo.Config, p string) (artapi.EvidenceSubject, error) {
	if c.Class != repo.Virtual {
		return s.EvidenceSubject(ctx, c, p)
	}
	full, err := subjectPath(p)
	if err != nil {
		return artapi.EvidenceSubject{}, err
	}
	members, err := virtual.Members(ctx, s.Store.Repos(), c, virtual.Options{Order: virtual.Stored})
	if err != nil {
		return artapi.EvidenceSubject{}, fmt.Errorf("item: members of %s: %w", c.Key, err)
	}
	// unusable is why a member that has something at the path cannot give
	// the subject, kept for the answer when no member can.
	// The first member's reason is the answer when no member can serve.
	var unusable error
	refuse := func(err error) {
		if unusable == nil {
			unusable = err
		}
	}
	for _, m := range members {
		cached := m.Repo.Class == repo.Remote
		it, err := s.Store.Items().Get(ctx, m.Repo.Key, cached, full)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return artapi.EvidenceSubject{}, fmt.Errorf("item: get %s:%s: %w", m.Repo.Key, full, err)
		case it.Folder:
			refuse(fmt.Errorf("%w: %s:%s is a folder", kernel.ErrInvalid, m.Repo.Key, full))
		default:
			return subjectOf(m.Repo, it), nil
		}
	}
	if unusable != nil {
		return artapi.EvidenceSubject{}, unusable
	}
	return artapi.EvidenceSubject{}, fmt.Errorf("item: %s:%s: %w", c.Key, full, kernel.ErrNotFound)
}
