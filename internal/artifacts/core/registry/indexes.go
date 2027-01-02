package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Referrers returns the descriptors of the manifests in o's image whose
// subject is the digest subject, of artifactType alone when it is set: what
// GET .../referrers/<digest> lists (decision 0031). Each manifest appears
// once whichever folders hold it, sorted by digest, with the media type it
// was pushed with, its size, its artifactType and its annotations. None is
// an empty list, never an error: the referrers API answers no 404. With
// readable set, only a manifest in a folder it accepts, asked at the
// manifest's file, is listed.
func (s *Service) Referrers(
	ctx context.Context,
	o Owner,
	subject, artifactType string,
	readable func(path string) bool,
) ([]layout.Descriptor, error) {
	hits, err := layout.FindReferrers(ctx, s.Store.Items(), o.Repo.Key, o.Name,
		subject, artifactType)
	if err != nil {
		return nil, err //nolint:wrapcheck // the layout names itself
	}
	out := []layout.Descriptor{}
	seen := map[string]bool{}
	for _, h := range hits {
		hex := h.Item.Actual.SHA256
		if seen[hex] || readable != nil && !readable(h.Item.FullPath()) {
			continue
		}
		seen[hex] = true
		m, err := s.stored(ctx, h)
		if err != nil {
			return nil, err
		}
		out = append(out, layout.Descriptor{
			MediaType:    m.MediaType,
			Digest:       "sha256:" + hex,
			Size:         h.Item.Size,
			ArtifactType: first(h.Properties, layout.ArtifactTypeProperty),
			Annotations:  m.Annotations,
		})
	}
	slices.SortFunc(
		out,
		func(a, b layout.Descriptor) int { return strings.Compare(a.Digest, b.Digest) },
	)
	return out, nil
}

// UnreferencedPlatforms returns the digest folders, below o's image, of the
// platform manifests that the list manifest in folder lists and that no
// other tag folder holds and no other index in the image lists: what
// deleting the multi-architecture tag also removes, as Artifactory does from
// 7.118.0 (decision 0031), and what tag retention removes with a list
// manifest. A tag that holds a platform keeps it, whatever the tag's name.
// A folder holding an image manifest, or nothing, has none. The list's own digest folder, when it was pushed by digest too, is
// another index that lists them, so its platforms stay.
func (s *Service) UnreferencedPlatforms(
	ctx context.Context,
	o Owner,
	folder string,
) ([]string, error) {
	m, ok, err := s.folderList(ctx, o, folder)
	if err != nil || !ok {
		return nil, err
	}
	return s.unreferenced(ctx, o, []string{folder}, m.Children())
}

// unreferenced returns the digest folders, below o's image, of the manifests
// among digests that no tag folder outside gone holds and no index in a
// folder outside gone lists: platform manifests nothing would name once the
// folders in gone are removed. A digest whose folder the image does not
// hold is left out.
func (s *Service) unreferenced(
	ctx context.Context,
	o Owner,
	gone []string,
	digests []string,
) ([]string, error) {
	items := s.Store.Items()
	hits, err := layout.ImageManifests(ctx, items, o.Repo.Key, o.Name)
	if err != nil {
		return nil, err //nolint:wrapcheck // the layout names itself
	}
	kept := map[string]bool{}
	for _, h := range hits {
		f := path.Base(h.Item.Path)
		if slices.Contains(gone, f) {
			continue
		}
		if !layout.IsDigestFolder(f) {
			// An index a tag holds may be another index's entry.
			kept["sha256:"+h.Item.Actual.SHA256] = true
		}
		if h.Item.Name != layout.ListManifestFile {
			continue
		}
		other, err := s.stored(ctx, h)
		if err != nil {
			return nil, err
		}
		for _, d := range other.Children() {
			kept[d] = true
		}
	}
	var out []string
	for _, d := range digests {
		hex, ok := layout.SHA256Hex(d)
		if !ok || kept[d] {
			continue
		}
		kept[d] = true // a list naming a platform twice names it once
		dir := o.Name + "/" + layout.DigestFolder(hex)
		if _, err := items.Get(ctx, o.Repo.Key, false, dir); errors.Is(err, kernel.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("registry: get %s: %w", dir, err)
		}
		out = append(out, layout.DigestFolder(hex))
	}
	return out, nil
}

// DeleteMultiArch removes the tag folder of o's image together with the
// platform manifests UnreferencedPlatforms names, in one transaction,
// sending them to the trash can when it is on (decision 0010), by o.By: 7.x
// deletes the tag "with all of their sub-architectures". A tag a user pushed
// for one platform is its own and stays. As with RemoveTag, a manifest a
// remaining list names stays pullable and a folder the registry kept for a
// list that is gone goes. It returns the folders removed, the tag first;
// kernel.ErrNotFound when the image has no such tag. Delete is asked on every
// one of those folders, and nothing is removed unless all allow it. DELETE
// /artifactory/api/docker/<repo>/v2/delete (#226) calls it.
func (s *Service) DeleteMultiArch(ctx context.Context, o Owner, tag string) ([]string, error) {
	ctx = artifactevents.WithActor(ctx, o.By)
	var removed []string
	// A registry's delete is its own operation (docker.deleted), whose
	// items no delete worker guards [I] (HOOK-04).
	err := s.Store.Tx(item.WithGatesSettled(ctx), func(ctx context.Context) error {
		if err := o.checkDelete(ctx, tag); err != nil {
			return err
		}
		dir := o.Name + "/" + tag
		f, err := s.Store.Items().Get(ctx, o.Repo.Key, false, dir)
		if err == nil && !f.Folder {
			err = kernel.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("registry: tag %s: %w", dir, err)
		}
		platforms, err := s.UnreferencedPlatforms(ctx, o, tag)
		if err != nil {
			return err
		}
		manifest, err := s.TagManifest(ctx, o, tag)
		if err != nil {
			return err
		}
		removed = append([]string{tag}, platforms...)
		if err := o.checkDelete(ctx, removed...); err != nil {
			return err
		}
		items := s.items()
		if _, err := s.keepListed(ctx, items, o, tag); err != nil {
			return err
		}
		if err := removeFolders(ctx, items, o, removed); err != nil {
			return err
		}
		dropped, err := s.dropHeld(ctx, items, o, manifest.Actual.SHA256)
		if err != nil {
			return err
		}
		removed = append(removed, dropped...)
		return s.emitDocker(ctx, artapi.DockerDeleted, o, tag, manifest.Actual.SHA256, nil, false)
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // the transaction returns ours
	}
	return removed, nil
}

// ListsBlob reports whether the manifest h found lists the blob hex as its
// config or as a layer. An index lists manifests, not blobs.
func (s *Service) ListsBlob(ctx context.Context, h aql.Hit, hex string) (bool, error) {
	m, err := s.stored(ctx, h)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(m.BlobDescriptors(), func(d layout.Descriptor) bool {
		return d.Digest == "sha256:"+hex
	}), nil
}

// stored parses the manifest a hit found, as it was pushed: with the media
// type it was pushed with, or for one deployed through the REST API without
// that property, its own mediaType or its file name's type. A file that is
// no manifest the registry stores has no fields; only a failure to read it
// is an error.
func (s *Service) stored(ctx context.Context, h aql.Hit) (layout.Manifest, error) {
	r, _, err := s.Blobs.Open(ctx, h.Item.Actual.SHA256)
	if err != nil {
		return layout.Manifest{}, fmt.Errorf("registry: open %s: %w", h.Item.FullPath(), err)
	}
	defer func() { _ = r.Close() }()
	body, err := io.ReadAll(io.LimitReader(r, layout.MaxManifestSize+1))
	if err != nil {
		return layout.Manifest{}, fmt.Errorf("registry: read %s: %w", h.Item.FullPath(), err)
	}
	t := first(h.Properties, layout.ManifestTypeProperty)
	m, err := layout.ParseManifest(t, body, h.Item.Actual.SHA256)
	if err != nil && t == "" {
		// An OCI manifest may leave its mediaType out; its file names it.
		byName := layout.MediaTypeOCIManifest
		if h.Item.Name == layout.ListManifestFile {
			byName = layout.MediaTypeOCIIndex
		}
		m, err = layout.ParseManifest(byName, body, h.Item.Actual.SHA256)
	}
	if err != nil {
		return layout.Manifest{MediaType: t}, nil
	}
	return m, nil
}

func first(p model.Properties, key string) string {
	if v := p[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}
