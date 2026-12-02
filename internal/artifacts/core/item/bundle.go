package item

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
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
