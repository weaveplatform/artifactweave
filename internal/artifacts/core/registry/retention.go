package registry

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// errNotKept is a previous manifest Tag Retention could not move whole to
// its digest folder; the push fails rather than keep half of it.
var errNotKept = errors.New("registry: not every item moved")

// Removal says what goes with a tag that RemoveTag removes.
type Removal struct {
	// Platforms removes, with a manifest list or image index, the digest
	// folders of its platform manifests that no tag holds and no list left
	// in the image names (decision 0031).
	Platforms bool
	// Retained removes the tag's previous manifests that Tag Retention kept.
	Retained bool
	// Twin removes the tag's digest twin when nothing else keeps it
	// (loneTwin).
	Twin bool
}

// RemoveTag removes the tag folder of o's image through the item service:
// its files go to the trash can when it is on, and the package index
// (decision 0018) drops the version in the same transaction, so a caller
// keeps nothing in step itself. A manifest DELETE by tag removes with no
// Removal, the multi-architecture delete with Platforms, and Max Unique
// Tags with all three. Whatever the Removal, a manifest that a list left in
// the image names stays pullable by digest (keepListed), and a digest folder
// the registry wrote for a list that is gone goes with the last tag holding
// its manifest (dropHeld). kernel.ErrNotFound when the image has no such tag.
func (s *Service) RemoveTag(ctx context.Context, o Owner, tag string, r Removal) error {
	ctx = artifactevents.WithActor(ctx, o.By)
	items := s.items()
	// A tag's removal is a registry operation (docker.deleted), and so
	// is Tag Retention's move of a tag it keeps: no item worker guards
	// them [I] (HOOK-04).
	err := s.Store.Tx(item.WithGatesSettled(ctx), func(ctx context.Context) error {
		if err := o.checkDelete(ctx, tag); err != nil {
			return err
		}
		dir := o.Name + "/" + tag
		_, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false, dir)
		switch {
		case err != nil:
			return err //nolint:wrapcheck // the layout names itself
		case !ok || layout.IsDigestFolder(tag):
			return fmt.Errorf("registry: tag %s of %s: %w", tag, o.Name, kernel.ErrNotFound)
		}
		return s.removeTag(ctx, items, o, tag, r)
	})
	if err != nil {
		return err //nolint:wrapcheck // the transaction returns ours
	}
	return nil
}

// deleteTag removes the tag folder, whose manifest's SHA-256 is held, or ""
// when it holds none.
func (s *Service) deleteTag(
	ctx context.Context,
	items *item.Service,
	o Owner,
	tag, held string,
	r Removal,
) error {
	if err := s.removeFolder(ctx, items, o, tag, r.Platforms); err != nil {
		return err
	}
	if r.Retained {
		kept, err := layout.Retained(ctx, s.Store.Items(), o.Repo.Key, o.Name, tag)
		if err != nil {
			return err //nolint:wrapcheck // the layout names itself
		}
		for _, m := range kept {
			if err := s.removeFolder(ctx, items, o, path.Base(m.Path), r.Platforms); err != nil {
				return err
			}
		}
	}
	if held == "" {
		return nil
	}
	if !r.Twin {
		_, err := s.dropHeld(ctx, items, o, held)
		return err
	}
	// The tag and what it kept are gone, so whatever still keeps the twin
	// is something else.
	twin, ok, err := s.loneTwin(ctx, o, nil, held)
	if err != nil || !ok {
		return err
	}
	return s.removeFolder(ctx, items, o, path.Base(twin.Path), r.Platforms)
}

// removeFolder deletes one tag or digest folder of o's image, to the trash
// can when it is on. With platforms, a list manifest in it takes along the
// platform manifests nothing else in the image holds or lists. A manifest
// in it that a remaining list names stays pullable by digest (keepListed).
func (s *Service) removeFolder(
	ctx context.Context,
	items *item.Service,
	o Owner,
	folder string,
	platforms bool,
) error {
	stays, err := s.keepListed(ctx, items, o, folder)
	if err != nil || stays {
		return err
	}
	var orphans []string
	if platforms {
		if orphans, err = s.UnreferencedPlatforms(ctx, o, folder); err != nil {
			return err
		}
	}
	return removeFolders(ctx, items, o, append([]string{folder}, orphans...))
}

func setting(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}

// replace clears folder of p's image for a different manifest, an index
// or list when list is set. With Tag Retention at 2 or more, a tag's
// previous manifest moves with its blobs to its own digest folder, still
// naming the tag (decision 0031). When that folder already exists because
// the manifest was also pushed by digest, as Helm 3.18 pushes every chart,
// that twin becomes the retained version in its place (adoptTwin). What
// is not moved goes as an overwrite replaces a file, except that the
// previous manifest goes to the trash can when it is on, as captured on
// JFrog 7.184.0; its layers do not, there or here. A
// list overwritten by an image that way takes the platform manifests
// nothing else holds or names along, as 7.x removes "all of the
// sub-manifests related to the original revision"
// (additional-docker-information, "Overwriting List Manifests with a
// Manifest and Vice-Versa"; RTFACT-29681). A list overwritten by a list
// keeps them, 7.x's default, which overwrites "only the list manifest"
// (DV-084). A manifest that is not kept and that a list elsewhere in the
// image names stays pullable by digest (keepListed).
func (s *Service) replace(
	ctx context.Context,
	items *item.Service,
	p Push,
	folder string,
	list bool,
) error {
	dir := p.Name + "/" + folder
	old, stored, err := layout.FolderManifest(ctx, s.Store.Items(), p.Repo.Key, false, dir)
	if err != nil {
		return err //nolint:wrapcheck // the layout names itself
	}
	if stored && !layout.IsDigestFolder(folder) &&
		setting(p.Repo.DockerTagRetention, repo.DefaultDockerTagRetention) >= 2 {
		to := p.Name + "/" + layout.DigestFolder(old.Actual.SHA256)
		_, err := s.Store.Items().Get(ctx, p.Repo.Key, false, to)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return s.keep(ctx, items, p, dir, to)
		case err != nil:
			return fmt.Errorf("registry: get %s: %w", to, err)
		}
		if err := s.adoptTwin(ctx, items, p, folder, old.Actual.SHA256); err != nil {
			return err
		}
		if err := s.shareEvidence(ctx, items, p, folder, to); err != nil {
			return err
		}
	}
	if _, err := s.keepListed(ctx, items, p.Owner, folder); err != nil {
		return err
	}
	var orphans []string
	if !list {
		if orphans, err = s.UnreferencedPlatforms(ctx, p.Owner, folder); err != nil {
			return err
		}
		// What goes with the list asks the Delete its own delete asks [I].
		if err = p.checkDelete(ctx, orphans...); err != nil {
			return err
		}
	}
	// An overwrite of each file the tag held, not their deletion: the
	// evidence about them stays, hidden, and shows again if the same image
	// returns to the tag (P23 decision 62). A delete of the tag takes it.
	replaced := item.Target{Repo: p.Repo, Path: dir, KeepEvidence: true}
	if stored {
		err = items.PurgeReplaced(ctx, replaced, old, p.By)
	} else {
		_, err = items.Purge(ctx, replaced)
	}
	if err != nil {
		return fmt.Errorf("registry: replace %s: %w", dir, err)
	}
	return removeFolders(ctx, items, p.Owner, orphans)
}

// keep moves a tag folder to the digest folder to, keeping its times and
// properties, as Tag Retention keeps a previous version. The retained
// version takes a copy of the evidence of its files, and the tag keeps
// its own for the push that brings the same image back (KeepEvidence).
func (s *Service) keep(ctx context.Context, items *item.Service, p Push, dir, to string) error {
	res, err := items.Transfer(ctx, item.Transfer{
		From: item.Target{Repo: p.Repo, Path: dir, KeepEvidence: true},
		To:   item.Target{Repo: p.Repo, Path: to},
		Move: true, FailFast: true, By: p.By,
	})
	if err == nil && res.Failed > 0 {
		err = fmt.Errorf("%w: %d items: %v", errNotKept, res.Failed, res.Messages)
	}
	if err != nil {
		return fmt.Errorf("registry: retain %s: %w", dir, err)
	}
	return nil
}

// retain applies the repository's Tag Retention and Max Unique Tags to the
// pushed image after a push to a tag (decision 0031): each pushed tag
// keeps at most dockerTagRetention minus one previous manifests, and the
// image at most maxUniqueTags tags, not counting a tag that holds a list's
// platform under the name artifactweave once gave it (derivedTags). The
// oldest pushed go first, latest included, each with its retained versions,
// the platform manifests nothing else holds or names and its digest twin
// (decision 0039). A push by digest adds no tag and checks nothing.
func (s *Service) retain(ctx context.Context, items *item.Service, p Push) error {
	var tags []string
	for _, f := range p.Folders {
		if !layout.IsDigestFolder(f) {
			tags = append(tags, f)
		}
	}
	if len(tags) == 0 {
		return nil
	}
	if keep := setting(p.Repo.DockerTagRetention, repo.DefaultDockerTagRetention); keep >= 2 {
		for _, tag := range tags {
			kept, err := layout.Retained(ctx, s.Store.Items(), p.Repo.Key, p.Name, tag)
			if err != nil {
				return err //nolint:wrapcheck // the layout names itself
			}
			for _, m := range kept[:max(0, len(kept)-(keep-1))] {
				if err := s.removeFolder(ctx, items, p.Owner, path.Base(m.Path), true); err != nil {
					return err
				}
			}
		}
	}
	limit := setting(p.Repo.MaxUniqueTags, 0)
	if limit <= 0 {
		return nil
	}
	pkg, err := s.Store.Packages().Find(ctx, p.Repo.Key, p.Name)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("registry: package %s: %w", p.Name, err)
	}
	versions, err := s.Store.Packages().Versions(ctx, pkg.ID)
	if err != nil {
		return fmt.Errorf("registry: tags of %s: %w", p.Name, err)
	}
	derived, err := s.derivedTags(ctx, p.Owner)
	if err != nil {
		return err
	}
	versions = slices.DeleteFunc(versions, func(v model.PackageVersion) bool {
		return derived[v.Version]
	})
	for _, v := range versions[:max(0, len(versions)-limit)] {
		if err := s.removeTag(ctx, items, p.Owner, v.Version,
			Removal{Platforms: true, Retained: true, Twin: true}); err != nil {
			return err
		}
	}
	return nil
}

// Both explicit deletion and tag-limit cleanup own the same logical transition.
func (s *Service) removeTag(ctx context.Context, items *item.Service, o Owner, tag string, r Removal) error {
	manifest, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false, o.Name+"/"+tag)
	if err != nil {
		return fmt.Errorf("registry: capture deleted manifest: %w", err)
	}
	if err := s.deleteTag(ctx, items, o, tag, manifest.Actual.SHA256, r); err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return s.emitDocker(ctx, artapi.DockerDeleted, o, tag, manifest.Actual.SHA256, nil, false)
}
