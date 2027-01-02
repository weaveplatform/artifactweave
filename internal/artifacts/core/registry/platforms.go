package registry

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// unknownPlatform stands in for an os or architecture an index entry's
// platform leaves empty. buildx writes it itself for attestation
// manifests, whose tags were named <tag>-unknown-unknown.
const unknownPlatform = "unknown"

// platformTags returns the tags that artifactweave wrote for the platforms
// of the list m in tag until it stopped, as JFrog 7.184.0 adds none
// (decision 0031), each with the SHA-256 of the platform manifest it was
// written for: <tag>-<os>-<architecture> for each entry that names a
// platform. They are written no more and go with no list. Only Max Unique
// Tags still asks for them (derivedTags), since a repository keeps those it
// has. A variant is not part of the name. A name given twice holds the last
// entry that gives it, and a name outside the tag grammar was never
// written. An image manifest, and an entry with no platform or a digest
// under another algorithm, give none.
func platformTags(m layout.Manifest, tag string) map[string]string {
	out := map[string]string{}
	if !m.IsIndex() || layout.IsDigestFolder(tag) {
		return out
	}
	for _, d := range m.Manifests {
		hex, ok := layout.SHA256Hex(d.Digest)
		if !ok || d.Platform == nil {
			continue
		}
		name := tag + "-" + orUnknown(d.Platform.OS) + "-" + orUnknown(d.Platform.Architecture)
		if layout.ValidTag(name) && !layout.ReservedTag(name) {
			out[name] = hex
		}
	}
	return out
}

func orUnknown(v string) string {
	if v == "" {
		return unknownPlatform
	}
	return v
}

// keeping is o for a folder the registry itself writes to keep a platform
// pullable. A push by digest asks Write on the image and not on the digest
// folder, and a delete asks no Write at all, so Write there is not asked:
// a caller whose patterns name only tags would otherwise be refused the
// push or the delete itself. Delete of what is in the way is.
func (o Owner) keeping() Owner {
	check := o.CheckCurrent
	if check == nil {
		return o
	}
	o.CheckCurrent = func(ctx context.Context, path string, want accessapi.Actions) error {
		if !want.Has(accessapi.ActionDelete) {
			return nil
		}
		return check(ctx, path, accessapi.ActionDelete)
	}
	return o
}

// holdPlatforms stores each manifest the list m names in its digest folder
// in o's image when it is not there yet, as JFrog 7.184.0 keeps it: copied
// by reference from a folder that holds it, which may be a tag alone. It
// runs before the list is stored, so a platform that only the list's own
// tag held, as when a list is pushed over the tag its platform was pushed
// to, is kept before the list replaces it.
func (s *Service) holdPlatforms(
	ctx context.Context,
	items *item.Service,
	o Owner,
	m layout.Manifest,
) error {
	for _, d := range m.Children() {
		hex, ok := layout.SHA256Hex(d)
		if !ok {
			continue
		}
		_, held, err := s.folderState(ctx, o, layout.DigestFolder(hex), hex)
		if err != nil {
			return err
		}
		if held {
			continue
		}
		src, err := layout.FindManifest(ctx, s.Store.Items(), o.Repo.Key, o.Name, hex)
		if errors.Is(err, kernel.ErrNotFound) {
			// A delete took the platform since the push found it.
			return &BlobsUnknownError{Digests: []string{d}}
		}
		if err != nil {
			return err //nolint:wrapcheck // the layout names itself
		}
		if err := s.holdPlatform(ctx, items, o, o.keeping(), src.Path, hex); err != nil {
			return err
		}
	}
	return nil
}

// holdPlatform copies the folder from of src's repository, which holds the
// manifest hex, to that manifest's digest folder in dst's image.
func (s *Service) holdPlatform(
	ctx context.Context,
	items *item.Service,
	src, dst Owner,
	from, hex string,
) error {
	folder := layout.DigestFolder(hex)
	to := dst.Name + "/" + folder
	found, err := s.isFolder(ctx, dst, to)
	if err != nil {
		return err
	}
	if found {
		// A folder of other files goes first, as a push by digest replaces
		// it: a copy to a folder that exists would land inside it, and the
		// platform would be nowhere.
		if err := dst.checkDelete(ctx, folder); err != nil {
			return err
		}
		if err := s.removeFolder(ctx, items, dst, folder, false); err != nil {
			return err
		}
	}
	return s.landFolder(ctx, items, src, dst, from, to, folder, false)
}

// keepListed keeps the manifest in folder of o's image pullable by digest
// when folder is about to go and a list in another folder names it. A tag's
// manifest is copied to its digest folder unless it is there already, which
// it is for every list pushed since a push stores the platforms there; a
// list stored before may name a platform that a tag alone holds. The digest
// folder itself stays instead, which keepListed reports: it may be a tag's
// retained version, and then no longer counts as one.
func (s *Service) keepListed(
	ctx context.Context,
	items *item.Service,
	o Owner,
	folder string,
) (bool, error) {
	m, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false, o.Name+"/"+folder)
	if err != nil || !ok {
		return false, err //nolint:wrapcheck // the layout names itself
	}
	hex := m.Actual.SHA256
	own := layout.DigestFolder(hex)
	if folder != own {
		// Asked first: it is one lookup, where listed reads every list.
		if _, held, err := s.folderState(ctx, o, own, hex); err != nil || held {
			return false, err
		}
	}
	listed, err := s.listed(ctx, o, folder, hex)
	if err != nil || !listed {
		return false, err
	}
	if folder != own {
		return false, s.holdPlatform(ctx, items, o, o.keeping(), m.Path, hex)
	}
	set := model.Properties{}
	set.Set(layout.ManifestProperty, own)
	set.Set(layout.HeldPlatformProperty, "true")
	if err := items.Annotate(ctx, o.Repo, m, set, nil); err != nil {
		return false, fmt.Errorf("registry: keep %s: %w", m.FullPath(), err)
	}
	return true, nil
}

// listed reports whether a list of o's image outside folder names the
// manifest hex.
func (s *Service) listed(ctx context.Context, o Owner, folder, hex string) (bool, error) {
	hits, err := layout.ImageManifests(ctx, s.Store.Items(), o.Repo.Key, o.Name)
	if err != nil {
		return false, err //nolint:wrapcheck // the layout names itself
	}
	read := map[string]bool{}
	for _, h := range hits {
		if h.Item.Name != layout.ListManifestFile || path.Base(h.Item.Path) == folder ||
			read[h.Item.Actual.SHA256] {
			continue
		}
		read[h.Item.Actual.SHA256] = true // one list under many tags is read once
		m, err := s.stored(ctx, h)
		if err != nil {
			return false, err
		}
		if slices.Contains(m.Children(), "sha256:"+hex) {
			return true, nil
		}
	}
	return false, nil
}

// dropHeld removes the digest folder of each manifest of hexes, which a
// folder of o's image held until now, when the registry wrote it to keep a
// list's platform (layout.HeldPlatformProperty) and no tag holds the
// manifest and no list names it any more. Nobody pushed that folder, so it
// would stay for good otherwise. A folder a client pushed by digest stays,
// as the manifest DELETE by tag leaves it. It asks no Delete on the folder:
// the caller removed the manifest from the tag it was pushed to [I]. It
// runs after everything the operation stores, or a list about to land would
// not count. It returns the folders it removed.
func (s *Service) dropHeld(
	ctx context.Context,
	items *item.Service,
	o Owner,
	hexes ...string,
) ([]string, error) {
	var gone []string
	for _, hex := range hexes {
		folder := layout.DigestFolder(hex)
		_, held, err := s.heldPlatform(ctx, o, folder)
		if err != nil {
			return nil, err
		}
		if !held {
			continue
		}
		_, lone, err := s.loneTwin(ctx, o, nil, hex)
		if err != nil {
			return nil, err
		}
		if !lone {
			continue
		}
		if err := removeFolders(ctx, items, o, []string{folder}); err != nil {
			return nil, err
		}
		gone = append(gone, folder)
	}
	return gone, nil
}

// heldPlatform returns the manifest in folder of o's image, and whether the
// registry itself wrote the folder to keep a list's platform.
func (s *Service) heldPlatform(ctx context.Context, o Owner, folder string) (model.Item, bool, error) {
	m, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false, o.Name+"/"+folder)
	if err != nil || !ok {
		return m, false, err //nolint:wrapcheck // the layout names itself
	}
	props, err := s.Store.Items().Properties(ctx, m.ID)
	if err != nil {
		return m, false, fmt.Errorf("registry: properties of %s: %w", m.FullPath(), err)
	}
	return m, len(props[layout.HeldPlatformProperty]) > 0, nil
}

// pushedByDigest makes folder, which already holds the manifest a client
// pushes to it by digest, the client's own, which no tag's removal takes
// along (dropHeld).
func (s *Service) pushedByDigest(
	ctx context.Context,
	items *item.Service,
	o Owner,
	folder string,
) error {
	m, held, err := s.heldPlatform(ctx, o, folder)
	if err != nil || !held {
		return err
	}
	if err := items.Annotate(ctx, o.Repo, m, nil, []string{layout.HeldPlatformProperty}); err != nil {
		return fmt.Errorf("registry: properties of %s: %w", m.FullPath(), err)
	}
	return nil
}

// folderList parses the list manifest folder of o's image holds; ok is
// false when it holds none.
func (s *Service) folderList(
	ctx context.Context,
	o Owner,
	folder string,
) (layout.Manifest, bool, error) {
	items := s.Store.Items()
	list, err := items.Get(ctx, o.Repo.Key, false, o.Name+"/"+folder+"/"+layout.ListManifestFile)
	if errors.Is(err, kernel.ErrNotFound) {
		return layout.Manifest{}, false, nil
	}
	if err != nil {
		return layout.Manifest{}, false,
			fmt.Errorf("registry: get the list in %s/%s: %w", o.Name, folder, err)
	}
	props, err := items.Properties(ctx, list.ID)
	if err != nil {
		return layout.Manifest{}, false,
			fmt.Errorf("registry: properties of the list in %s/%s: %w", o.Name, folder, err)
	}
	m, err := s.stored(ctx, aql.Hit{Item: list, Properties: props})
	return m, err == nil, err
}

// derivedTags returns the tags in o's image that still hold the platform a
// list tag of the image names them for (platformTags). Max Unique Tags does
// not count them [I]: a repository from before lists got no platform tags
// has one for each platform, and counting them would make the next push
// remove images the limit had room for.
func (s *Service) derivedTags(ctx context.Context, o Owner) (map[string]bool, error) {
	hits, err := layout.ImageManifests(ctx, s.Store.Items(), o.Repo.Key, o.Name)
	if err != nil {
		return nil, err //nolint:wrapcheck // the layout names itself
	}
	held := map[string]string{}
	for _, h := range hits {
		held[path.Base(h.Item.Path)] = h.Item.Actual.SHA256
	}
	out := map[string]bool{}
	for _, h := range hits {
		folder := path.Base(h.Item.Path)
		if h.Item.Name != layout.ListManifestFile || layout.IsDigestFolder(folder) {
			continue
		}
		m, err := s.stored(ctx, h)
		if err != nil {
			return nil, err
		}
		for tag, hex := range platformTags(m, folder) {
			if held[tag] == hex {
				out[tag] = true
			}
		}
	}
	return out, nil
}

// removeFolders deletes each folder of o's image through the item service,
// to the trash can when it is on.
func removeFolders(ctx context.Context, items *item.Service, o Owner, folders []string) error {
	for _, f := range folders {
		dir := o.Name + "/" + f
		if _, err := items.Delete(ctx, item.Target{Repo: o.Repo, Path: dir}, o.By); err != nil {
			return fmt.Errorf("registry: remove %s: %w", dir, err)
		}
	}
	return nil
}
