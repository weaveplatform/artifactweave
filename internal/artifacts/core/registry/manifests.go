package registry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// BlobsUnknownError is a manifest that references blobs the image does
// not hold: MANIFEST_BLOB_UNKNOWN, once for each digest.
type BlobsUnknownError struct {
	Digests []string
}

// Error names every unknown digest, in the order the manifest lists them.
// The Docker registry API answers with one MANIFEST_BLOB_UNKNOWN for each of
// Digests rather than with this text.
func (e *BlobsUnknownError) Error() string {
	return "registry: manifest references unknown blobs: " + strings.Join(e.Digests, ", ")
}

// SizeMismatchError is a manifest whose descriptors give sizes other than
// the stored content's: MANIFEST_INVALID, once for each. Docker's reference
// registry checks only that the content exists, but a client trusting the
// size reads past or stops short of it (the image specification: such
// content "SHOULD NOT be trusted"), so the push is refused (decision 0031).
type SizeMismatchError struct {
	Mismatches []SizeMismatch
}

// SizeMismatch is one descriptor whose size differs from the stored content.
type SizeMismatch struct {
	Digest   string
	Declared int64
	Stored   int64
}

// Error names every mismatched descriptor with its declared and stored
// sizes, in the order the manifest lists them. The Docker registry API answers
// with one MANIFEST_INVALID for each of Mismatches rather than with this text.
func (e *SizeMismatchError) Error() string {
	parts := make([]string, 0, len(e.Mismatches))
	for _, m := range e.Mismatches {
		parts = append(
			parts,
			fmt.Sprintf("%s declares %d bytes, stored %d", m.Digest, m.Declared, m.Stored),
		)
	}
	return "registry: manifest descriptor sizes differ from the stored content: " + strings.Join(
		parts,
		", ",
	)
}

// Push is a manifest to store in an image.
type Push struct {
	// CheckCurrent repeats conditional native tag overwrite checks after taking
	// the owner's authority fence and before writing tags or platforms.
	CheckCurrent func(context.Context) error

	Owner
	Manifest layout.Manifest
	// Body is the manifest exactly as the client sent it, which jf reads
	// back to take the config's digest (research 23, 5.1).
	Body []byte
	// Folders are where it is stored, each a direct child of the image: a
	// tag, or the digest folder with any tags pushed alongside it.
	Folders []string
}

// Replaces reports whether storing the manifest whose SHA-256 is hex in
// folder of o's image would replace what the folder holds: a different
// manifest, or files of any kind. A promotion that replaces needs Delete as
// well as Deploy (DV-035); landing the manifest a folder already holds
// changes nothing.
func (s *Service) Replaces(ctx context.Context, o Owner, folder, hex string) (bool, error) {
	exists, same, err := s.folderState(ctx, o, folder, hex)
	return exists && !same, err
}

// PushNeedsDelete reports whether pushing the manifest hex to folder of o's
// image, one the push names, needs Delete as well as Deploy (DV-035). A tag
// that exists needs it whichever manifest it holds, as 7.184.0 refuses the
// same manifest too; a digest folder only when it holds something else, so
// that a client may repeat a push by digest with Deploy alone [I].
func (s *Service) PushNeedsDelete(ctx context.Context, o Owner, folder, hex string) (bool, error) {
	exists, same, err := s.folderState(ctx, o, folder, hex)
	return exists && (!same || !layout.IsDigestFolder(folder)), err
}

// folderState looks at folder of o's image: whether it exists as a folder,
// and whether it holds the manifest hex.
func (s *Service) folderState(
	ctx context.Context,
	o Owner,
	folder, hex string,
) (bool, bool, error) {
	items := s.Store.Items()
	dir := o.Name + "/" + folder
	f, err := items.Get(ctx, o.Repo.Key, false, dir)
	if errors.Is(err, kernel.ErrNotFound) || (err == nil && !f.Folder) {
		// A file in the way is the deploy's conflict to report.
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("registry: get %s: %w", dir, err)
	}
	for _, file := range []string{layout.ManifestFile, layout.ListManifestFile} {
		it, err := items.Get(ctx, o.Repo.Key, false, dir+"/"+file)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return true, false, fmt.Errorf("registry: get %s/%s: %w", dir, file, err)
		}
		return true, it.Actual.SHA256 == hex, nil
	}
	return true, false, nil
}

// PutManifest stores p's manifest in each of its folders (decision 0031):
// the exact bytes as manifest.json, or list.manifest.json for an index or
// manifest list, with the properties jf and Docker clients read, and an
// image's config and layers linked beside it by reference to their stored
// content, never copied. Every blob an image needs, and every manifest an
// index lists, must already be in the image (a *BlobsUnknownError
// otherwise); a subject need not be. A folder holding the same manifest is
// left as it is; one holding another manifest, or anything else, is
// replaced, keeping a tag's previous manifest under Tag Retention. Each
// manifest an index lists is stored in its digest folder too, when a tag
// alone holds it, and no tag is added for it (holdPlatforms). The
// repository's tag limits then apply to the image, all in one transaction.
func (s *Service) PutManifest(ctx context.Context, p Push) error {
	ctx = artifactevents.WithActor(ctx, p.By)
	m := p.Manifest
	if err := s.childrenPresent(ctx, p.Owner, m.Manifests); err != nil {
		return err
	}
	found, err := s.present(ctx, p.Owner, m.BlobDescriptors())
	if err != nil {
		return err
	}
	// An index names many platforms and no labels, so it gets neither.
	var cfg layout.Config
	if !m.IsIndex() {
		cfg = s.config(ctx, m)
	}
	items := s.items()
	if err := s.gateManifest(ctx, items, p); err != nil {
		return err
	}
	info, err := s.commitBody(ctx, p.Body, m.Digest)
	if err != nil {
		return err
	}
	// Every file the transaction writes was gated above, or is the
	// registry's own (tags, platforms, the blobs a folder links).
	err = s.Store.Tx(item.WithCreatesGated(ctx), func(ctx context.Context) error {
		if err := p.checkCurrent(ctx, p.Name+"/", accessapi.ActionWrite); err != nil {
			return err
		}
		if p.CheckCurrent != nil {
			if err := p.CheckCurrent(ctx); err != nil {
				return err
			}
		}
		if err := s.holdPlatforms(ctx, items, p.Owner, m); err != nil {
			return err
		}
		changed := false
		var replaced []string
		for _, folder := range p.Folders {
			old, holds, err := layout.FolderManifest(ctx, s.Store.Items(), p.Repo.Key, false, p.Name+"/"+folder)
			if err != nil {
				return err //nolint:wrapcheck // the layout names itself
			}
			if !holds || old.Actual.SHA256 != m.Digest {
				changed = true
			}
			if holds && old.Actual.SHA256 != m.Digest {
				replaced = append(replaced, old.Actual.SHA256)
			}
			if err := s.putFolder(ctx, items, p, folder, cfg, found, info); err != nil {
				return err
			}
		}
		if _, err := s.dropHeld(ctx, items, p.Owner, replaced...); err != nil {
			return err
		}
		if err := s.retain(ctx, items, p); err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return s.emitDocker(ctx, artapi.DockerPushed, p.Owner, pushReference(p), m.Digest, nil, false)
	})
	if err != nil {
		return err //nolint:wrapcheck // the transaction returns ours
	}
	return nil
}

// gateManifest runs a manifest push's gates before any of it is stored
// (HOOK-03): BEFORE_UPLOAD once, for the manifest file of the first folder
// the client named, and BEFORE_CREATE for the manifest file of each
// folder. A STOP is a 409 and a modifiedRepoPath, which cannot move a
// manifest, a 403 [I]; the registry answers both DENIED.
func (s *Service) gateManifest(ctx context.Context, items *item.Service, p Push) error {
	if s.Gate == nil || len(p.Folders) == 0 {
		return nil
	}
	file := func(folder string) item.Deploy {
		return item.Deploy{
			Target: item.Target{Repo: p.Repo, Path: p.Name + "/" + folder + "/" + p.Manifest.File()},
			By:     p.By, Trusted: true,
		}
	}
	if err := items.GateUpload(ctx, file(p.Folders[0])); err != nil {
		return err //nolint:wrapcheck // the worker's refusal is the answer
	}
	for _, folder := range p.Folders {
		if err := items.GateCreate(ctx, file(folder), int64(len(p.Body)), false); err != nil {
			return err //nolint:wrapcheck // the worker's refusal is the answer
		}
	}
	return nil
}

// present finds each blob in o's image and returns the SHA-256s it found,
// once each. A digest it did not find is a *BlobsUnknownError; a descriptor
// whose size is not the found blob's is a *SizeMismatchError, checked from
// the item already found rather than by reading content. A digest under
// another algorithm cannot be stored here, so it is never found.
func (s *Service) present(
	ctx context.Context,
	o Owner,
	descs []layout.Descriptor,
) ([]string, error) {
	return s.sized(descs, func(hex string) (model.Item, error) {
		return layout.FindBlob(ctx, s.Store.Items(), o.Repo.Key, o.Name, hex)
	})
}

// childrenPresent checks that each manifest an index lists is stored in o's
// image, by tag or by digest, at the size the index gives: clients push the
// platform manifests first, and jf finds them there (research 23, 5.1).
// Those missing are a *BlobsUnknownError, MANIFEST_BLOB_UNKNOWN as decision
// 0031 answers it; a digest under another algorithm cannot be stored here,
// so it is missing.
func (s *Service) childrenPresent(ctx context.Context, o Owner, descs []layout.Descriptor) error {
	_, err := s.sized(descs, func(hex string) (model.Item, error) {
		return layout.FindManifest(ctx, s.Store.Items(), o.Repo.Key, o.Name, hex)
	})
	return err
}

// sized looks each descriptor's content up once with find and returns the
// SHA-256s found, in order: missing content is a *BlobsUnknownError, which
// wins over sizes, and a found item of another size a *SizeMismatchError.
func (s *Service) sized(
	descs []layout.Descriptor,
	find func(hex string) (model.Item, error),
) ([]string, error) {
	var found, missing []string
	var mismatched []SizeMismatch
	sizes := map[string]int64{}
	reported := map[SizeMismatch]bool{}
	for _, d := range descs {
		stored, seen := sizes[d.Digest]
		if !seen {
			hex, ok := layout.SHA256Hex(d.Digest)
			it, err := model.Item{}, kernel.ErrNotFound
			if ok {
				it, err = find(hex)
			}
			switch {
			case err == nil:
				found = append(found, hex)
				stored = it.Size
			case errors.Is(err, kernel.ErrNotFound):
				missing = append(missing, d.Digest)
				stored = -1
			default:
				return nil, err //nolint:wrapcheck // the layout names itself
			}
			sizes[d.Digest] = stored
		}
		mm := SizeMismatch{Digest: d.Digest, Declared: d.Size, Stored: stored}
		if stored >= 0 && d.Size != stored && !reported[mm] {
			reported[mm] = true
			mismatched = append(mismatched, mm)
		}
	}
	if len(missing) > 0 {
		return nil, &BlobsUnknownError{Digests: missing}
	}
	if len(mismatched) > 0 {
		return nil, &SizeMismatchError{Mismatches: mismatched}
	}
	return found, nil
}

// config reads the image's platform and labels from its config blob, which
// present found in the image. A config that cannot be read gives nothing:
// its properties never fail a push.
func (s *Service) config(ctx context.Context, m layout.Manifest) layout.Config {
	hex, _ := layout.SHA256Hex(m.Config.Digest)
	r, _, err := s.Blobs.Open(ctx, hex)
	if err != nil {
		return layout.Config{}
	}
	defer func() { _ = r.Close() }()
	return layout.ReadConfig(m.ConfigType(), r)
}

// commitBody stores the manifest's bytes in the blob store, verified
// against its digest, before the transaction that records it.
func (s *Service) commitBody(ctx context.Context, body []byte, hex string) (blob.Info, error) {
	up, err := s.Blobs.BeginUpload(ctx, blob.WithExpectedSHA256(hex))
	if err != nil {
		return blob.Info{}, fmt.Errorf("registry: begin manifest upload: %w", err)
	}
	return commit(ctx, up, bytes.NewReader(body), hex)
}

// putFolder writes the manifest into one folder inside PutManifest's
// transaction.
func (s *Service) putFolder(
	ctx context.Context,
	items *item.Service,
	p Push,
	folder string,
	cfg layout.Config,
	blobs []string,
	info blob.Info,
) error {
	m := p.Manifest
	dir := p.Name + "/" + folder
	exists, same, err := s.folderState(ctx, p.Owner, folder, m.Digest)
	switch {
	case err != nil:
		return err
	case same:
		if layout.IsDigestFolder(folder) {
			return s.pushedByDigest(ctx, items, p.Owner, folder)
		}
		return nil
	case exists:
		if err := s.replace(ctx, items, p, folder, m.IsIndex()); err != nil {
			return err
		}
	}
	// The registry writes the manifest file, so its computed checksums are
	// the originals.
	_, err = items.DeployCommitted(ctx, item.Deploy{
		Target:     item.Target{Repo: p.Repo, Path: dir + "/" + m.File()},
		Declared:   kernel.Checksums{SHA256: m.Digest},
		Properties: layout.PushProperties(m, p.Name, folder, cfg),
		By:         p.By,
		Trusted:    true,
	}, info)
	if err != nil {
		return fmt.Errorf("registry: store manifest in %s: %w", dir, err)
	}
	for _, hex := range blobs {
		_, err := items.DeployByChecksum(ctx, item.Deploy{
			Target:   item.Target{Repo: p.Repo, Path: dir + "/" + layout.BlobFile(hex)},
			Declared: kernel.Checksums{SHA256: hex},
			By:       p.By,
		})
		if errors.Is(err, item.ErrNoBlob) {
			// Garbage collection took the content since it was found.
			return &BlobsUnknownError{Digests: []string{"sha256:" + hex}}
		}
		if err != nil {
			return fmt.Errorf("registry: link %s into %s: %w", hex, dir, err)
		}
	}
	return nil
}
