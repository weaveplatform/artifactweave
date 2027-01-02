package registry

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrSamePlace is a promotion onto itself: the same repository, image and
// tag.
var ErrSamePlace = errors.New("registry: the source and the target are the same")

// Rename is one tag a promotion takes, and the tag it lands as.
type Rename struct {
	From string
	To   string
}

// Promotion is a JFrog Docker promote (decision 0031): tags of From's image
// copied or moved to To's image, which may be in another repository of the
// same package type, under another name. To.By is who promotes.
type Promotion struct {
	From Owner
	To   Owner
	Tags []Rename
	Copy bool
}

// PromotedTags returns the tags a promotion of o's image takes: tag alone,
// or every tag of the image when tag is empty. kernel.ErrNotFound when the
// image holds no tag, or tag names no folder holding a manifest.
func (s *Service) PromotedTags(ctx context.Context, o Owner, tag string) ([]string, error) {
	if tag == "" {
		tags, _, err := layout.Tags(ctx, s.Store.Items(), o.Repo.Key, o.Name)
		if err != nil {
			return nil, err //nolint:wrapcheck // the layout names itself
		}
		if len(tags) == 0 {
			return nil, fmt.Errorf("registry: image %s: %w", o.Name, kernel.ErrNotFound)
		}
		return tags, nil
	}
	if _, err := s.TagManifest(ctx, o, tag); err != nil {
		return nil, err
	}
	return []string{tag}, nil
}

// TagManifest is the manifest file tag holds in o's image; kernel.ErrNotFound
// for a reserved name, a digest folder or a folder holding none.
func (s *Service) TagManifest(ctx context.Context, o Owner, tag string) (model.Item, error) {
	if layout.ReservedTag(tag) || layout.IsDigestFolder(tag) {
		return model.Item{}, fmt.Errorf(
			"registry: tag %s of %s: %w",
			tag,
			o.Name,
			kernel.ErrNotFound,
		)
	}
	m, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false, o.Name+"/"+tag)
	switch {
	case err != nil:
		return model.Item{}, err //nolint:wrapcheck // the layout names itself
	case !ok:
		return model.Item{}, fmt.Errorf(
			"registry: tag %s of %s: %w",
			tag,
			o.Name,
			kernel.ErrNotFound,
		)
	}
	return m, nil
}

// Promote lands each of p's tags in p.To through the item service, so the
// trash can, the package index and events follow as for any copy or move.
// It asks p.From for Read on each tag and platform folder it copies and for
// Delete on each that a move removes, and p.To for Delete on a tag it
// replaces and Annotate on each it lands, whose properties it sets; one that is
// refused refuses the promotion whole. A tag folder lands with its blobs
// linked, never copied as bytes, and a manifest list takes its platform
// manifests along, each to its digest folder. A target tag holding another
// manifest is replaced as a push replaces it, keeping it under Tag Retention,
// and the target image's tag limits apply afterwards. Without p.Copy each tag
// folder moves, keeping its history, and the platform manifests nothing left
// in the source image names go too. All of it is one transaction.
func (s *Service) Promote(ctx context.Context, p Promotion) error {
	ctx = artifactevents.WithActor(ctx, p.To.By)
	for _, r := range p.Tags {
		if p.From.Repo.Key == p.To.Repo.Key && p.From.Name == p.To.Name && r.From == r.To {
			return ErrSamePlace
		}
	}
	items := s.items()
	// A promotion is its own operation (docker.promoted), whose item
	// copies, moves and deletes no worker guards [I] (HOOK-04).
	err := s.Store.Tx(item.WithGatesSettled(ctx), func(ctx context.Context) error {
		want := accessapi.ActionRead
		if !p.Copy {
			want |= accessapi.ActionDelete
		}
		if err := p.To.checkCurrent(ctx, p.To.Name+"/", accessapi.ActionWrite); err != nil {
			return err
		}
		// The manifests a target tag and a source tag held until now.
		var replaced, left []string
		var landed, platforms []string
		for _, r := range p.Tags {
			if err := p.To.checkFolders(ctx, accessapi.ActionAnnotate, r.To); err != nil {
				return err
			}
			if err := p.From.checkFolders(ctx, want, r.From); err != nil {
				return err
			}
			manifest, err := s.TagManifest(ctx, p.From, r.From)
			if err != nil {
				return err
			}
			source, err := s.imageFacts(ctx, p.From, r.From, manifest.Actual.SHA256)
			if err != nil {
				return err
			}
			old, holds, err := layout.FolderManifest(ctx, s.Store.Items(), p.To.Repo.Key, false,
				p.To.Name+"/"+r.To)
			if err != nil {
				return err //nolint:wrapcheck // the layout names itself
			}
			if holds {
				replaced = append(replaced, old.Actual.SHA256)
			}
			left = append(left, manifest.Actual.SHA256)
			children, err := s.promoteTag(ctx, items, p, r)
			if err != nil {
				return err
			}
			if err := s.emitDocker(ctx, artapi.DockerPromoted, p.To, r.To, manifest.Actual.SHA256, &source, p.Copy); err != nil {
				return err
			}
			landed = append(landed, r.To)
			platforms = append(platforms, children...)
		}
		if !p.Copy && len(platforms) > 0 {
			orphans, err := s.unreferenced(ctx, p.From, nil, platforms)
			if err != nil {
				return err
			}
			if err := p.From.checkDelete(ctx, orphans...); err != nil {
				return err
			}
			for _, f := range orphans {
				dir := p.From.Name + "/" + f
				if _, err := items.Delete(
					ctx,
					item.Target{Repo: p.From.Repo, Path: dir},
					p.To.By,
				); err != nil {
					return fmt.Errorf("registry: remove %s: %w", dir, err)
				}
			}
		}
		if _, err := s.dropHeld(ctx, items, p.To, replaced...); err != nil {
			return err
		}
		if !p.Copy {
			if _, err := s.dropHeld(ctx, items, p.source(), left...); err != nil {
				return err
			}
		}
		return s.retain(ctx, items, Push{Owner: p.To, Folders: landed})
	})
	if err != nil {
		return err //nolint:wrapcheck // the transaction returns ours
	}
	return nil
}

// source is From as what a move removes or keeps there is written: by the
// user who promotes.
func (p Promotion) source() Owner {
	o := p.From
	o.By = p.To.By
	return o
}

// promoteTag lands one tag of p's source image in its target folder, and
// returns the platform digests the tag's manifest list names, for a move to
// clear up after. A tag of one platform is a tag of its own: it neither
// lands nor leaves the source with the list. A manifest a move takes out of
// the source stays pullable there by digest while a list names it.
func (s *Service) promoteTag(
	ctx context.Context,
	items *item.Service,
	p Promotion,
	r Rename,
) ([]string, error) {
	manifest, err := s.TagManifest(ctx, p.From, r.From)
	if err != nil {
		return nil, err
	}
	var children []string
	list := manifest.Name == layout.ListManifestFile
	if list {
		// Platforms first, while the list is still where they are read from.
		if children, err = s.promotePlatforms(ctx, items, p, manifest); err != nil {
			return nil, err
		}
	}
	if !p.Copy {
		if _, err := s.keepListed(ctx, items, p.source(), r.From); err != nil {
			return nil, err
		}
	}
	src, dst := p.From.Name+"/"+r.From, p.To.Name+"/"+r.To
	exists, same, err := s.folderState(ctx, p.To, r.To, manifest.Actual.SHA256)
	switch {
	case err != nil:
		return nil, err
	case same:
		// The target already holds this manifest, as after a repeated
		// promotion: nothing lands, and a move only leaves the source.
		if !p.Copy {
			if _, err := items.Delete(
				ctx,
				item.Target{Repo: p.From.Repo, Path: src},
				p.To.By,
			); err != nil {
				return nil, fmt.Errorf("registry: remove %s: %w", src, err)
			}
		}
	default:
		if exists {
			if err := p.To.checkDelete(ctx, r.To); err != nil {
				return nil, err
			}
			if err := s.replace(ctx, items, Push{Owner: p.To}, r.To, list); err != nil {
				return nil, err
			}
		}
		if err := s.landFolder(ctx, items, p.From, p.To, src, dst, r.To, !p.Copy); err != nil {
			return nil, err
		}
	}
	return children, nil
}

// promotePlatforms copies the platform manifests the list names to their
// digest folders in the target image, skipping each one the target already
// holds there, and returns every digest the list names, held or not: a move
// removes the source's copy of each, so a platform the target held before
// must not keep its source folder behind.
func (s *Service) promotePlatforms(
	ctx context.Context,
	items *item.Service,
	p Promotion,
	list model.Item,
) ([]string, error) {
	props, err := s.Store.Items().Properties(ctx, list.ID)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, fmt.Errorf("registry: properties of %s: %w", list.FullPath(), err)
	}
	m, err := s.stored(ctx, aql.Hit{Item: list, Properties: props})
	if err != nil {
		return nil, err
	}
	children := m.Children()
	for _, d := range children {
		hex, ok := layout.SHA256Hex(d)
		if !ok {
			continue
		}
		if _, held, err := s.folderState(ctx, p.To, layout.DigestFolder(hex), hex); err != nil {
			return nil, err
		} else if held {
			continue
		}
		folder, found, err := s.promotedPlatform(ctx, p.From, hex)
		if err != nil {
			return nil, err
		}
		if found {
			if err := s.holdPlatform(ctx, items, p.From, p.To, p.From.Name+"/"+folder, hex); err != nil {
				return nil, err
			}
			continue
		}
		// A platform the source image does not hold has nothing to copy; a
		// push would have refused the list without it. The target may hold
		// it in a tag, which the promotion may be about to replace.
		at, err := layout.FindManifest(ctx, s.Store.Items(), p.To.Repo.Key, p.To.Name, hex)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err //nolint:wrapcheck // the layout names itself
		}
		if err := s.holdPlatform(ctx, items, p.To, p.To.keeping(), at.Path, hex); err != nil {
			return nil, err
		}
	}
	return children, nil
}

// promotedPlatform returns the folder of o's image that the platform
// manifest hex is copied from, for which Read is asked: its digest folder,
// or, for a list stored before a push kept every platform there, a tag that
// holds it. A tag o may not read does not hide another that it may.
func (s *Service) promotedPlatform(ctx context.Context, o Owner, hex string) (string, bool, error) {
	folder := layout.DigestFolder(hex)
	_, held, err := s.folderState(ctx, o, folder, hex)
	if err != nil {
		return "", false, err
	}
	folders := []string{folder}
	if !held {
		if folders, err = layout.ManifestFolders(ctx, s.Store.Items(), o.Repo.Key, o.Name, hex); err != nil {
			return "", false, err //nolint:wrapcheck // the layout names itself
		}
	}
	var refused error
	for _, f := range folders {
		if refused = o.checkFolders(ctx, accessapi.ActionRead, f); refused == nil {
			return f, true, nil
		}
	}
	return "", false, refused
}

// isFolder reports whether dir exists in o's repository.
func (s *Service) isFolder(ctx context.Context, o Owner, dir string) (bool, error) {
	_, err := s.Store.Items().Get(ctx, o.Repo.Key, false, dir)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("registry: get %s: %w", dir, err)
	}
	return true, nil
}

// landFolder copies, or with move moves, the folder from in src's
// repository to the folder to in dst's, whose name below dst's image is
// folder, linking its blobs rather than copying their bytes, then names
// dst's image and the folder in the manifest's properties, so jf and the
// registry read it as their own. A digest folder filled from a tag is one
// no client pushed, which its manifest notes (layout.HeldPlatformProperty).
func (s *Service) landFolder(
	ctx context.Context,
	items *item.Service,
	src, dst Owner,
	from, to, folder string,
	move bool,
) error {
	res, err := items.Transfer(ctx, item.Transfer{
		From: item.Target{Repo: src.Repo, Path: from},
		To: item.Target{Repo: dst.Repo, Path: to, CheckCurrent: func(ctx context.Context, path string, _ bool, want accessapi.Actions) error {
			return dst.checkCurrent(ctx, path, want)
		}},
		Move:     move,
		FailFast: true, CanOverwrite: true, By: dst.By,
	})
	if err == nil && res.Failed > 0 {
		err = fmt.Errorf("%w: %d items: %v", errNotKept, res.Failed, res.Messages)
	}
	if err != nil {
		return fmt.Errorf("registry: promote %s: %w", from, err)
	}
	landed, ok, err := layout.FolderManifest(ctx, s.Store.Items(), dst.Repo.Key, false, to)
	switch {
	case err != nil:
		return err //nolint:wrapcheck // the layout names itself
	case !ok:
		return nil
	}
	set := model.Properties{}
	set.Set(layout.RepoNameProperty, dst.Name)
	set.Set(layout.ManifestProperty, folder)
	if layout.IsDigestFolder(folder) && !layout.IsDigestFolder(path.Base(from)) {
		set.Set(layout.HeldPlatformProperty, "true")
	}
	if err := items.Annotate(ctx, dst.Repo, landed, set, nil); err != nil {
		return fmt.Errorf("registry: properties of %s: %w", landed.FullPath(), err)
	}
	return nil
}

// Parent is a manifest list or image index that names a given manifest,
// with the tags it is pushed under.
type Parent struct {
	Digest string
	Tags   []string
}

// ParentManifests returns the manifest lists and image indexes of o's image
// that name the manifest tag holds (decision 0031), each once with the tags
// it sits under, ordered by digest. A push stores a list only where its
// platforms already are, so the image is all there is to search.
// kernel.ErrNotFound when tag holds no manifest.
func (s *Service) ParentManifests(ctx context.Context, o Owner, tag string) ([]Parent, error) {
	child, err := s.TagManifest(ctx, o, tag)
	if err != nil {
		return nil, err
	}
	return s.ParentsOfManifest(ctx, o, child)
}

// ParentsOfManifest searches the member holding child, including a remote cache,
// after the virtual download walk has selected and authorized that member.
func (s *Service) ParentsOfManifest(ctx context.Context, o Owner, child model.Item) ([]Parent, error) {
	want := "sha256:" + child.Actual.SHA256
	hits, err := layout.ImageManifestsIn(ctx, s.Store.Items(), o.Repo.Key, o.Name, child.Cached)
	if err != nil {
		return nil, err //nolint:wrapcheck // the layout names itself
	}
	byDigest := map[string]*Parent{}
	var parents []*Parent
	for _, h := range hits {
		if h.Item.Name != layout.ListManifestFile && first(h.Properties, layout.ManifestTypeProperty) != layout.MediaTypeOCIIndex &&
			first(h.Properties, layout.ManifestTypeProperty) != layout.MediaTypeDockerList {
			continue
		}
		digest := "sha256:" + h.Item.Actual.SHA256
		parent, seen := byDigest[digest]
		if !seen {
			m, err := s.stored(ctx, h)
			if err != nil {
				return nil, err
			}
			if slices.Contains(m.Children(), want) {
				parent = &Parent{Digest: digest, Tags: []string{}}
				parents = append(parents, parent)
			}
			byDigest[digest] = parent
		}
		if folder := path.Base(h.Item.Path); parent != nil && !layout.IsDigestFolder(folder) {
			parent.Tags = append(parent.Tags, folder)
		}
	}
	slices.SortFunc(parents, func(a, b *Parent) int { return strings.Compare(a.Digest, b.Digest) })
	out := make([]Parent, 0, len(parents))
	for _, p := range parents {
		slices.SortFunc(p.Tags, layout.Compare)
		out = append(out, *p)
	}
	return out, nil
}
