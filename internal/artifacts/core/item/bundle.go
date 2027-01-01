package item

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// BundlePut is a file that release bundle signing or distribution places
// (artapi.BundleItems.Put).
type BundlePut struct {
	Repo repo.Config
	// Path is repository-relative.
	Path string
	// SHA256 names content the blob store already holds; with Content it
	// is optional and, when set, must be Content's.
	SHA256 string
	// Content, when not nil, is stored as the file's bytes instead.
	Content []byte
	// Properties become the file's whole property set.
	Properties model.Properties
}

// PutBundle stores p's file from the content held under p.SHA256, by the
// checksum deploy path, or from p.Content by the deploy path as a file the
// server writes itself (Deploy.Trusted), in ctx's transaction or one of
// its own, under the
// bundle-write marker (artifactevents.WithBundleWrite). Every hook a
// client's deploy runs runs, and the item feed and events report it as a
// local change. It checks no caller: its caller authorised the bundle
// operation. Errors: kernel.ErrInvalid wrapped with ErrNoBlob when no
// content has the SHA-256, or with the cause of a malformed path or
// checksum or of a repository that is neither local nor federated;
// kernel.ErrConflict wrapped with ErrConflict when a folder is in the way.
func (s *Service) PutBundle(ctx context.Context, p BundlePut) (model.Item, error) {
	if err := bundleRepository(p.Repo); err != nil {
		return model.Item{}, err
	}
	full := strings.Trim(p.Path, "/")
	if _, _, _, err := kernel.SplitItemPath(full); err != nil {
		return model.Item{}, fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
	}
	if p.Content == nil && strings.TrimSpace(p.SHA256) == "" {
		return model.Item{}, fmt.Errorf("%w: %w: a bundle file needs its SHA-256", kernel.ErrInvalid, ErrBadChecksum)
	}
	props := p.Properties
	if props == nil {
		// shouldReplaceProperties with no properties clears the file's,
		// which is what a whole set of none means.
		props = model.Properties{}
	}
	d := Deploy{
		shouldReplaceProperties: true,
		Target:                  Target{Repo: p.Repo, Path: full},
		Declared:                kernel.Checksums{SHA256: p.SHA256},
		Properties:              props,
	}
	var (
		stored model.Item
		err    error
	)
	if p.Content != nil {
		d.Body, d.Trusted = bytes.NewReader(p.Content), true
		stored, err = s.Deploy(artifactevents.WithBundleWrite(ctx), d)
	} else {
		stored, err = s.DeployByChecksum(artifactevents.WithBundleWrite(ctx), d)
	}
	switch {
	case errors.Is(err, ErrChecksumMismatch):
		return model.Item{}, fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
	case errors.Is(err, ErrNoBlob), errors.Is(err, ErrBadChecksum):
		return model.Item{}, fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
	case errors.Is(err, ErrConflict):
		return model.Item{}, conflict(err)
	case err != nil:
		return model.Item{}, err
	}
	return stored, nil
}

// DeleteBundle removes the file at p of cfg under the bundle-write marker,
// into the trash can when it is on, as a client's delete does, and with the
// same hooks, feed and events. Nothing at p is not an error; a folder at p
// is kernel.ErrConflict, since a bundle names files.
func (s *Service) DeleteBundle(ctx context.Context, cfg repo.Config, p string) error {
	return s.deleteBundle(ctx, cfg, p, false)
}

// DeleteBundleFolder removes the folder at p of cfg with everything below
// it, as DeleteBundle removes a file: a source bundle version's folder in
// its storing repository. Nothing at p is not an error; a file at p is
// kernel.ErrConflict, so a caller that names a version's folder never
// removes a file that happens to sit there instead.
func (s *Service) DeleteBundleFolder(ctx context.Context, cfg repo.Config, p string) error {
	return s.deleteBundle(ctx, cfg, p, true)
}

// PruneBundleFolder removes the folder at p of cfg when it holds nothing,
// then each folder above it that the removal leaves empty, as DeleteBundle
// removes a file: what an edge's remote delete leaves behind once it has
// removed a version's files. It stops at the first folder that still holds
// an item, and at the repository's root, which is never removed. Nothing at
// p, or a file there, removes nothing: a file is never what a caller that
// names the folder above a removed file meant to remove.
func (s *Service) PruneBundleFolder(ctx context.Context, cfg repo.Config, p string) error {
	if err := bundleRepository(cfg); err != nil {
		return err
	}
	full := strings.Trim(p, "/")
	if full == "" || full == kernel.RootPath {
		return nil
	}
	if _, _, _, err := kernel.SplitItemPath(full); err != nil {
		return fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
	}
	ctx = artifactevents.WithBundleWrite(ctx)
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		for full != kernel.RootPath {
			it, err := s.Store.Items().Get(ctx, cfg.Key, false, full)
			switch {
			case errors.Is(err, kernel.ErrNotFound):
				// Its parent may still be one this caller emptied.
			case err != nil:
				return fmt.Errorf("item: get %s: %w", full, err)
			case !it.Folder:
				return nil
			default:
				children, _, err := s.Store.Items().Children(ctx, cfg.Key, false, full, kernel.Page{Limit: 1})
				if err != nil {
					return fmt.Errorf("item: list %s: %w", full, err)
				}
				if len(children) > 0 {
					return nil
				}
				if _, err := s.Delete(ctx, Target{Repo: cfg, Path: full}, ""); err != nil {
					return err
				}
			}
			full, _, _, _ = kernel.SplitItemPath(full)
		}
		return nil
	})
}

func (s *Service) deleteBundle(ctx context.Context, cfg repo.Config, p string, folder bool) error {
	if err := bundleRepository(cfg); err != nil {
		return err
	}
	full := strings.Trim(p, "/")
	if _, _, _, err := kernel.SplitItemPath(full); err != nil {
		return fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
	}
	ctx = artifactevents.WithBundleWrite(ctx)
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		it, err := s.Store.Items().Get(ctx, cfg.Key, false, full)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("item: get %s: %w", full, err)
		case it.Folder && !folder:
			return fmt.Errorf("%w: %w: %s is a folder", kernel.ErrConflict, ErrConflict, full)
		case !it.Folder && folder:
			return fmt.Errorf("%w: %w: %s is a file", kernel.ErrConflict, ErrConflict, full)
		}
		_, err = s.Delete(ctx, Target{Repo: cfg, Path: full}, "")
		return err
	})
}

// bundleRepository refuses a repository that holds no content of its own:
// a bundle's files go into a local or federated repository, whatever its
// package type, since an edge places them where the bundle names.
func bundleRepository(c repo.Config) error {
	if c.Class != repo.Local && c.Class != repo.Federated {
		return fmt.Errorf("%w: repository %s is %s, not local or federated", kernel.ErrInvalid, c.Key, c.Class)
	}
	return nil
}

// HoldBundle references content the blob store holds for an edge's staged
// release bundle (artapi.BundleItems.Hold), in ctx's transaction or one of
// its own. Content the index records keeps the recorded checksums, as a
// federated member's change does (federatedChecksums); other content is
// recorded with c's, whose SHA-256 the peer engine verified as it stored
// the content. Errors: kernel.ErrInvalid wrapped with ErrNoBlob when the
// blob store does not hold the content, or with ErrBadChecksum when c has
// no SHA-256 or the index records another size; ErrCollected, wrapped,
// while garbage collection removes it.
func (s *Service) HoldBundle(ctx context.Context, c kernel.Checksums, size int64) error {
	if strings.TrimSpace(c.SHA256) == "" {
		return fmt.Errorf("%w: %w: held content needs its SHA-256", kernel.ErrInvalid, ErrBadChecksum)
	}
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		b, err := s.Store.Blobs().Find(ctx, kernel.Checksums{SHA256: c.SHA256})
		switch {
		case err == nil:
			if b.Size != size {
				return fmt.Errorf("%w: %w: content %s has %d bytes, not %d",
					kernel.ErrInvalid, ErrBadChecksum, c.SHA256, b.Size, size)
			}
			c = b.Checksums
		case errors.Is(err, kernel.ErrNotFound):
			// Unindexed content is what the peer engine fetched: the row
			// Ref creates must never name content the blob store lacks.
			ok, err := s.Blobs.Exists(ctx, c.SHA256)
			if err != nil {
				return fmt.Errorf("item: blob exists: %w", err)
			}
			if !ok {
				return fmt.Errorf("%w: %w: %s", kernel.ErrInvalid, ErrNoBlob, c.SHA256)
			}
		default:
			return fmt.Errorf("item: find blob %s: %w", c.SHA256, err)
		}
		return s.reference(ctx, c, size, s.now())
	})
}

// ReleaseBundle drops one reference HoldBundle took on sha256, in ctx's
// transaction or a statement of its own.
func (s *Service) ReleaseBundle(ctx context.Context, sha256 string) error {
	if _, err := s.Store.Blobs().Unref(ctx, sha256, 1); err != nil {
		return fmt.Errorf("item: release held content %s: %w", sha256, err)
	}
	return nil
}

// BundleProperties returns the properties of the file at p of c
// (artapi.BundleItems.Properties), in a map of its own. Nothing at the path
// and a folder there are kernel.ErrNotFound. It checks no caller, as the
// rest of the bundle port.
func (s *Service) BundleProperties(ctx context.Context, c repo.Config, p string) (map[string][]string, error) {
	full := strings.Trim(p, "/")
	it, err := s.Store.Items().Get(ctx, c.Key, inCache(c), full)
	switch {
	case err != nil:
		return nil, fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
	case it.Folder:
		return nil, fmt.Errorf("item: %s:%s is a folder: %w", c.Key, full, kernel.ErrNotFound)
	}
	props, err := s.Store.Items().Properties(ctx, it.ID)
	if err != nil {
		return nil, fmt.Errorf("item: properties of %s:%s: %w", c.Key, full, err)
	}
	out := make(map[string][]string, len(props))
	for k, values := range props {
		out[k] = append([]string{}, values...)
	}
	return out, nil
}

// BundleSHA256 returns the SHA-256 of the file at p of c
// (artapi.BundleItems.SHA256). Nothing at the path and a folder there are
// kernel.ErrNotFound. It checks no caller, as the rest of the bundle port.
func (s *Service) BundleSHA256(ctx context.Context, c repo.Config, p string) (string, error) {
	full := strings.Trim(p, "/")
	it, err := s.Store.Items().Get(ctx, c.Key, inCache(c), full)
	switch {
	case err != nil:
		return "", fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
	case it.Folder:
		return "", fmt.Errorf("item: %s:%s is a folder: %w", c.Key, full, kernel.ErrNotFound)
	}
	return it.Actual.SHA256, nil
}

// SetBundleProperties makes props the whole property set of the file at p
// of c (artapi.BundleItems.SetProperties), in ctx's transaction or one of
// its own, under the bundle-write marker. The change goes through annotate,
// so the format's Annotated hook, the property events and the item feed
// follow as they do for a client's change; a set that is the file's already
// changes nothing. The format is not asked to admit it, as it is not asked
// for the properties PutBundle sets. Nothing at the path and a folder there
// are kernel.ErrNotFound.
func (s *Service) SetBundleProperties(ctx context.Context, c repo.Config, p string, props map[string][]string) error {
	if err := bundleRepository(c); err != nil {
		return err
	}
	full := strings.Trim(p, "/")
	ctx = artifactevents.WithBundleWrite(ctx)
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		it, err := s.Store.Items().Get(ctx, c.Key, false, full)
		switch {
		case err != nil:
			return fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
		case it.Folder:
			return fmt.Errorf("item: %s:%s is a folder: %w", c.Key, full, kernel.ErrNotFound)
		}
		return s.applyProperties(ctx, Target{Repo: c, Path: full}, it, props)
	})
}

// OpenBundle opens the content of the file at p of c
// (artapi.BundleItems.Open). Nothing at the path, a folder there and a file
// whose content the blob store no longer holds are kernel.ErrNotFound. It
// checks no caller, as the rest of the bundle port.
func (s *Service) OpenBundle(ctx context.Context, c repo.Config, p string) (io.ReadCloser, error) {
	full := strings.Trim(p, "/")
	it, err := s.Store.Items().Get(ctx, c.Key, inCache(c), full)
	switch {
	case err != nil:
		return nil, fmt.Errorf("item: get %s:%s: %w", c.Key, full, err)
	case it.Folder:
		return nil, fmt.Errorf("item: %s:%s is a folder: %w", c.Key, full, kernel.ErrNotFound)
	}
	rc, _, err := s.Blobs.Open(ctx, it.Actual.SHA256)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, fmt.Errorf("item: content of %s:%s: %w: %w", c.Key, full, kernel.ErrNotFound, err)
	}
	if err != nil {
		return nil, fmt.Errorf("item: open %s:%s: %w", c.Key, full, err)
	}
	return rc, nil
}
