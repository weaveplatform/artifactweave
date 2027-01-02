package registry

import (
	"context"
	"errors"
	"fmt"
	"maps"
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
// platform. Only Max Unique Tags still asks for them (addedTags), since a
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

// MisplacedError is a digest folder Dir that has to make way for its own
// manifest while it alone holds another, Manifest, that a list names and
// whose own digest folder holds something else. Only copies and moves through
// the item API leave folders so. It is an item.ErrConflict.
type MisplacedError struct{ Dir, Manifest string }

// Error also says how to get out: with Manifest in a tag, Dir is free to go.
func (e *MisplacedError) Error() string {
	return fmt.Sprintf("%s holds the manifest %s, which a manifest list needs and whose own folder holds "+
		"other files. Push %s to a new tag and try again.", e.Dir, e.Manifest, e.Manifest)
}

func (*MisplacedError) Unwrap() error { return item.ErrConflict }

// clearFolder removes a digest folder of o's image that does not hold its
// own manifest, as the item API can leave one. Another manifest in it that a
// list needs moves to its own digest folder when that is free. When it is
// not, clearing that one as well could go round in a circle, as when two
// folders hold each other's manifest, so it is a *MisplacedError and nothing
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
				return &MisplacedError{Dir: dir, Manifest: "sha256:" + m.Actual.SHA256}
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
//     digest folder (storedWhole) needs nothing, and is not read. That does
//     not hold for a manifest in the digest folder of another, which the item
//     API put there: its own may be what was moved, so every list is read.
//   - The caller parsed the lists from before ahead of the transaction
//     (readLists), which then opens none. The one whose platform tag folder
//     is comes first, and the others follow, since such a list may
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
	misplaced := layout.IsDigestFolder(folder) && folder != layout.DigestFolder(hex)
	for _, h := range lists {
		if path.Base(h.Item.Path) == folder || !misplaced && storedWhole(h.Properties, o.Name) {
			continue
		}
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

// overLimit returns the tags of o's image that Max Unique Tags removes at
// limit, oldest first, versions being its tags in the order they were
// pushed. As captured on JFrog 7.184.0, a tag whose manifest a list that
// stays names stays too and is not counted, whatever its name, and every
// other tag counts by its age. JFrog also counts digest folders that no list
// names, so that a push by digest can remove a tag; those are never counted
// here.
//
// From the newest tag back, each is kept while there is room. Keeping a list
// makes room again where it names a tag counted before it [I]. Once a tag
// finds none, the older ones go as well, but for those a kept list names. A
// tag that artifactweave itself added for a platform (addedTags) is not
// counted either and goes with its tag [I].
func (s *Service) overLimit(
	ctx context.Context,
	o Owner,
	versions []model.PackageVersion,
	limit int,
) ([]string, error) {
	hits, err := layout.ImageManifests(ctx, s.Store.Items(), o.Repo.Key, o.Name)
	if err != nil {
		return nil, err //nolint:wrapcheck // the layout names itself
	}
	held, lists := map[string]aql.Hit{}, map[string]layout.Manifest{}
	for _, h := range hits {
		if folder := path.Base(h.Item.Path); !layout.IsDigestFolder(folder) {
			held[folder] = h
		}
		sha := h.Item.Actual.SHA256
		if _, read := lists[sha]; read || h.Item.Name != layout.ListManifestFile {
			continue
		}
		if lists[sha], err = s.stored(ctx, h); err != nil {
			return nil, err
		}
	}
	added := addedTags(held, lists)

	named, counted, room := map[string]bool{}, map[string]int{}, limit
	// under collects what the list sha names and named does not hold yet,
	// through the indexes it names as well.
	var under func(sha string, into map[string]bool)
	under = func(sha string, into map[string]bool) {
		for _, d := range lists[sha].Children() {
			if hex, ok := layout.SHA256Hex(d); ok && !named[hex] && !into[hex] {
				into[hex] = true
				under(hex, into)
			}
		}
	}
	over, full := map[string]bool{}, false
	for _, v := range slices.Backward(versions) {
		if added[v.Version] != "" {
			continue
		}
		sha := held[v.Version].Item.Actual.SHA256
		names := map[string]bool{}
		under(sha, names)
		freed := 0
		for hex := range names {
			freed += counted[hex]
		}
		if !named[sha] {
			if full = full || room+freed < 1; full {
				over[v.Version] = true
				continue
			}
			counted[sha]++
			room--
		}
		room += freed
		maps.Copy(named, names)
	}
	var goes func(tag string) bool
	goes = func(tag string) bool {
		if of := added[tag]; of != "" {
			return goes(of) && !named[held[tag].Item.Actual.SHA256]
		}
		return over[tag]
	}
	var out []string
	for _, v := range versions {
		if goes(v.Version) {
			out = append(out, v.Version)
		}
	}
	return out, nil
}

// addedTags returns the tags in held that artifactweave added for a platform
// of a list until it stopped, each with the tag the list was pushed to:
// <tag>-<os>-<architecture>, holding a manifest for that platform that was
// stored before the change, while anything stands at <tag>. Counting them
// would make the next push to <tag> remove images the limit had room for,
// whether it pushes a list or an image [I]. A manifest pushed since has
// layout.ConfigTypeProperty and is its user's own tag.
//
// The platform is the one a list still at <tag> gives the manifest, or the
// one its config gives. The config alone also fits a newer build that its
// user pushed there before the change, so the manifest must then be no newer
// than what stands at <tag>: platforms were pushed before their list. Push
// times say so after a copy, a move, a promotion and a federation too, which
// all keep them, and may be equal.
func addedTags(held map[string]aql.Hit, lists map[string]layout.Manifest) map[string]string {
	out := map[string]string{}
	before := func(tag string) bool {
		h, ok := held[tag]
		return ok && h.Item.Name == layout.ManifestFile && first(h.Properties, layout.ConfigTypeProperty) == ""
	}
	for tag, h := range held {
		if h.Item.Name == layout.ListManifestFile {
			for name, hex := range platformTags(lists[h.Item.Actual.SHA256], tag) {
				if before(name) && held[name].Item.Actual.SHA256 == hex {
					out[name] = tag
				}
			}
			continue
		}
		of, ok := strings.CutSuffix(tag, "-"+orUnknown(first(h.Properties, layout.OSProperty))+
			"-"+orUnknown(first(h.Properties, layout.ArchitectureProperty)))
		at, stands := held[of]
		if ok && stands && before(tag) && !layout.PushTime(h.Item).After(layout.PushTime(at.Item)) {
			out[tag] = of
		}
	}
	return out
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
