package registry

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// MissingLinkedError is a file a manifest names that its repository does
// not hold: Digest as the manifest names it, and Path where the file would
// be, beside its manifest for a config or layer and in its digest folder
// for a platform manifest. It matches kernel.ErrNotFound.
type MissingLinkedError struct{ Digest, Path string }

func (e *MissingLinkedError) Error() string {
	return "registry: " + e.Digest + " is not at " + e.Path
}

// Unwrap makes the error a missing file to a caller that asks no more.
func (*MissingLinkedError) Unwrap() error { return kernel.ErrNotFound }

// IsRegistry reports whether c stores registry manifests in tag folders
// (decision 0031).
func IsRegistry(c repo.Config) bool {
	return c.PackageType == repo.Docker || c.PackageType == repo.OCI || c.PackageType == repo.HelmOCI
}

// LinkedFiles returns the files that belong with the manifest file m of c:
// the config and layers linked in its folder (decision 0031) and, when m
// is a list, each platform manifest the list names, from its digest folder
// when it has one, with that manifest's own config and layers. The manifest
// is not returned, and a file is returned once. A *MissingLinkedError, which
// matches kernel.ErrNotFound and names the digest, for a file the manifest
// names that the repository does not hold. A file that is no stored manifest
// of a registry repository has none.
func (s *Service) LinkedFiles(ctx context.Context, c repo.Config, m model.Item) ([]model.Item, error) {
	if !IsRegistry(c) || m.Folder || (m.Name != layout.ManifestFile && m.Name != layout.ListManifestFile) {
		return nil, nil
	}
	l := linker{s: s, repoKey: c.Key, seen: map[int64]bool{m.ID: true}}
	if err := l.add(ctx, m); err != nil {
		return nil, err
	}
	return l.out, nil
}

// linker gathers the files of one manifest. seen holds the manifests it
// has walked as well as the files it returns, so a list that names itself
// or one platform twice ends.
type linker struct {
	s       *Service
	repoKey string
	seen    map[int64]bool
	out     []model.Item
}

func (l *linker) take(it model.Item) bool {
	if l.seen[it.ID] {
		return false
	}
	l.seen[it.ID] = true
	l.out = append(l.out, it)
	return true
}

// add walks the manifest file at it: its blobs, or its platforms.
func (l *linker) add(ctx context.Context, it model.Item) error {
	items := l.s.Store.Items()
	props, err := items.Properties(ctx, it.ID)
	if err != nil {
		return fmt.Errorf("registry: properties of %s: %w", it.FullPath(), err)
	}
	m, err := l.s.stored(ctx, aql.Hit{Item: it, Properties: props})
	if err != nil {
		return err
	}
	dir := path.Dir(it.FullPath())
	for _, digest := range m.Blobs() {
		hex, ok := layout.SHA256Hex(digest)
		if !ok {
			continue
		}
		at := dir + "/" + layout.BlobFile(hex)
		blob, err := items.Get(ctx, l.repoKey, false, at)
		if errors.Is(err, kernel.ErrNotFound) {
			return &MissingLinkedError{Digest: digest, Path: at}
		}
		if err != nil {
			return fmt.Errorf("registry: get %s: %w", at, err)
		}
		l.take(blob)
	}
	if !m.IsIndex() {
		return nil
	}
	// The image is the folder above the tag or digest folder.
	name := path.Dir(dir)
	for _, d := range m.Manifests {
		hex, ok := layout.SHA256Hex(d.Digest)
		if !ok {
			continue
		}
		copies, err := layout.FindManifests(ctx, items, l.repoKey, name, hex)
		if err != nil {
			return err //nolint:wrapcheck // the layout names the manifest
		}
		own := name + "/" + layout.DigestFolder(hex)
		if len(copies) == 0 {
			return &MissingLinkedError{Digest: d.Digest, Path: own + "/" + layout.ManifestFile}
		}
		// The digest folder first. A release bundle stores the files at
		// these paths in its target, and a tag there is pushed over, while
		// the list goes on naming this manifest.
		platform := copies[0]
		if i := slices.IndexFunc(copies, func(c model.Item) bool { return c.Path == own }); i >= 0 {
			platform = copies[i]
		}
		if !l.take(platform) {
			continue
		}
		if err := l.add(ctx, platform); err != nil {
			return err
		}
	}
	return nil
}
