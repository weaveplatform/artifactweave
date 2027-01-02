package registry

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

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
// platform. Only Max Unique Tags still asks for them (derivedTags), since a
// repository keeps those it has. A variant is not part of the name. A name
// given twice holds the last entry that gives it, and a name outside the tag
// grammar was never written. An image manifest, and an entry with no platform
// or a digest under another algorithm, give none.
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
		held, err := s.claim(ctx, items, o, hex)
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

// claim reports whether the digest folder of the manifest hex in o's image
// holds it. One that Tag Retention kept for a tag becomes the manifest's own
// again: a list names it, so trimming the tag's versions must not take it.
func (s *Service) claim(ctx context.Context, items *item.Service, o Owner, hex string) (bool, error) {
	folder := layout.DigestFolder(hex)
	m, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false, o.Name+"/"+folder)
	if err != nil || !ok || m.Actual.SHA256 != hex {
		return false, err //nolint:wrapcheck // the layout names itself
	}
	props, err := s.Store.Items().Properties(ctx, m.ID)
	if err != nil {
		return false, fmt.Errorf("registry: properties of %s: %w", m.FullPath(), err)
	}
	if first(props, layout.ManifestProperty) == folder {
		return true, nil
	}
	set := model.Properties{}
	set.Set(layout.ManifestProperty, folder)
	if err := items.Annotate(ctx, o.Repo, m, set, nil); err != nil {
		return false, fmt.Errorf("registry: keep %s: %w", m.FullPath(), err)
	}
	return true, nil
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
		if err := s.clearFolder(ctx, items, dst, folder); err != nil {
			return err
		}
	}
	return s.landFolder(ctx, items, src, dst, from, to, folder, false)
}

// clearFolder removes a digest folder of o's image that does not hold its
// own manifest, as the item API can leave one. Another manifest in it that a
// list needs moves to its own digest folder when that is free. When it is
// not, clearing that one as well could go round in a circle, as when two
// folders hold each other's manifest, so it is a conflict and nothing
// changes.
func (s *Service) clearFolder(ctx context.Context, items *item.Service, o Owner, folder string) error {
	dir := o.Name + "/" + folder
	m, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false, dir)
	if err != nil {
		return err //nolint:wrapcheck // the layout names itself
	}
	if ok {
		needed, err := s.needed(ctx, o, folder, m.Actual.SHA256)
		if err != nil {
			return err
		}
		if needed {
			own := layout.DigestFolder(m.Actual.SHA256)
			if taken, err := s.isFolder(ctx, o, o.Name+"/"+own); err != nil {
				return err
			} else if taken {
				return fmt.Errorf("registry: %s holds a manifest a list names, and %s other files: %w",
					dir, own, item.ErrConflict)
			}
			if err := s.landFolder(ctx, items, o, o, dir, o.Name+"/"+own, own, false); err != nil {
				return err
			}
		}
	}
	return removeFolders(ctx, items, o, []string{folder})
}

// keepListed keeps the manifest in folder of o's image pullable by digest
// when folder is about to go and a list in another folder needs it there.
// A tag's manifest is copied to its digest folder. The digest folder itself
// stays instead, which keepListed reports: it is a tag's retained version,
// and from then on no longer counts as one.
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
	needed, err := s.needed(ctx, o, folder, hex)
	if err != nil || !needed {
		return false, err
	}
	if folder == layout.DigestFolder(hex) {
		return s.claim(ctx, items, o, hex)
	}
	return false, s.holdPlatform(ctx, items, o, o.keeping(), m.Path, hex)
}

// needed reports whether the image would lose the manifest hex with folder
// while a list in another folder names it. It runs under the store's write
// lock, on each removal and overwrite, so it reads as little as it can:
//
//   - A manifest that another folder holds as well, its digest folder or a
//     tag, needs nothing.
//   - A list that a push stored since pushes keep every platform in its
//     digest folder (storedWhole) needs nothing, and is not read.
//   - Of the lists from before, the one whose platform tag folder is comes
//     first. The others are read too, each manifest once: such a list may
//     name an entry with no platform, a nested index among them, two entries
//     whose tags had one name, or a platform whose tag was pushed over
//     since, and only the list itself says so.
func (s *Service) needed(ctx context.Context, o Owner, folder, hex string) (bool, error) {
	folders, err := layout.ManifestFolders(ctx, s.Store.Items(), o.Repo.Key, o.Name, hex)
	if err != nil {
		return false, err //nolint:wrapcheck // the layout names itself
	}
	if slices.ContainsFunc(folders, func(f string) bool { return f != folder }) {
		return false, nil
	}
	lists, err := layout.ImageLists(ctx, s.Store.Items(), o.Repo.Key, o.Name)
	if err != nil {
		return false, err //nolint:wrapcheck // the layout names itself
	}
	far := func(h aql.Hit) int {
		if strings.HasPrefix(folder, path.Base(h.Item.Path)+"-") {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(lists, func(a, b aql.Hit) int { return far(a) - far(b) })
	read := map[string]bool{}
	for _, h := range lists {
		if path.Base(h.Item.Path) == folder || storedWhole(h.Properties) || read[h.Item.Actual.SHA256] {
			continue
		}
		read[h.Item.Actual.SHA256] = true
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

// storedWhole reports whether the list with properties p was stored by a
// push that kept each of its platforms in its digest folder (holdPlatforms).
// Such a push also gives the list its own media type as
// layout.ContentTypeProperty, which none did before.
func storedWhole(p model.Properties) bool {
	t := first(p, layout.ContentTypeProperty)
	return t != "" && t == first(p, layout.ManifestTypeProperty)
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

// derivedTags returns the tags of o's image that are for one platform of a
// list another tag holds, each with that tag: <tag>-<os>-<architecture>,
// holding a manifest for that platform. Max Unique Tags does not count them,
// and removes them with the list. A repository from before lists got no
// platform tags has one for each platform, and counting them would make a
// push remove images the limit had room for. That holds after a new list is
// pushed to the tag as well, so the tag's own manifest decides, and the list
// does for an entry whose platform its config does not give.
func (s *Service) derivedTags(ctx context.Context, o Owner) (map[string]string, error) {
	hits, err := layout.ImageManifests(ctx, s.Store.Items(), o.Repo.Key, o.Name)
	if err != nil {
		return nil, err //nolint:wrapcheck // the layout names itself
	}
	held, lists := map[string]string{}, map[string]bool{}
	for _, h := range hits {
		folder := path.Base(h.Item.Path)
		held[folder] = h.Item.Actual.SHA256
		lists[folder] = h.Item.Name == layout.ListManifestFile && !layout.IsDigestFolder(folder)
	}
	out := map[string]string{}
	for _, h := range hits {
		folder := path.Base(h.Item.Path)
		if !lists[folder] {
			of, ok := strings.CutSuffix(folder, "-"+orUnknown(first(h.Properties, layout.OSProperty))+
				"-"+orUnknown(first(h.Properties, layout.ArchitectureProperty)))
			if ok && lists[of] {
				out[folder] = of
			}
			continue
		}
		m, err := s.stored(ctx, h)
		if err != nil {
			return nil, err
		}
		for tag, hex := range platformTags(m, folder) {
			if held[tag] == hex {
				out[tag] = folder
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
