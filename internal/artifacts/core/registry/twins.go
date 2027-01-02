package registry

import (
	"context"
	"fmt"
	"path"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

// loneTwin returns the manifest of a tag's digest twin in o's image: the
// digest folder holding the manifest hex as a push by digest left it, its
// docker.manifest naming the folder itself, when no tag folder outside gone
// holds hex and no list outside gone names it. Helm 3.18 and later push
// every chart by digest and then by tag, so each chart version has a twin
// (research 30, 6.2); Max Unique Tags counts tags, as JFrog intends (known
// issue RTDEV-88173), and a twin that outlived its tag would keep every
// chart the limit removed (decision 0039). A twin another tag holds is that
// tag's too, one a list names is a platform manifest, and a digest folder
// naming a tag is that tag's retained version, so none of them is lone.
func (s *Service) loneTwin(
	ctx context.Context,
	o Owner,
	gone []string,
	hex string,
) (model.Item, bool, error) {
	free, err := s.unreferenced(ctx, o, gone, []string{"sha256:" + hex}, true)
	if err != nil || len(free) == 0 {
		return model.Item{}, false, err
	}
	m, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false,
		o.Name+"/"+free[0])
	if err != nil {
		return model.Item{}, false, err //nolint:wrapcheck // the layout names itself
	}
	if !ok || m.Actual.SHA256 != hex {
		return model.Item{}, false, nil
	}
	props, err := s.Store.Items().Properties(ctx, m.ID)
	if err != nil {
		return model.Item{}, false,
			fmt.Errorf("registry: properties of %s: %w", m.FullPath(), err)
	}
	return m, first(props, layout.ManifestProperty) == free[0], nil
}

// adoptTwin makes the lone twin of hex, the manifest a push is replacing in
// folder of p's image, that tag's retained version under Tag Retention: it
// is the folder the retained copy would move to, so naming the tag in its
// docker.manifest keeps the manifest as the move would have, and retention
// then counts and trims it like any retained version (decision 0039).
// Without that, each chart version Helm 3.18 pushed over would leave its
// previous manifest uncounted, and never removed.
func (s *Service) adoptTwin(
	ctx context.Context,
	items *item.Service,
	p Push,
	folder, hex string,
) error {
	twin, ok, err := s.loneTwin(ctx, p.Owner, []string{folder}, hex)
	if err != nil || !ok {
		return err
	}
	set := model.Properties{}
	set.Set(layout.ManifestProperty, folder)
	if err := items.Annotate(ctx, p.Repo, twin, set, nil); err != nil {
		return fmt.Errorf("registry: retain %s: %w", path.Dir(twin.FullPath()), err)
	}
	return nil
}

// shareEvidence gives the digest folder to, which already held the
// manifest a push is replacing in folder of p's image, a copy of the
// evidence about the tag's files, when that folder is the tag's retained
// version: the twin adoptTwin just adopted, or a version retained before,
// which a push of the same image back to the tag and then over it meets
// again. Where keep would have moved the tag folder and its evidence
// along, nothing moves here, so the retained version would otherwise show
// none of what was attached through the tag. A digest folder that is
// another tag's, or a list's platform manifest, takes nothing.
func (s *Service) shareEvidence(
	ctx context.Context,
	items *item.Service,
	p Push,
	folder, to string,
) error {
	m, ok, err := layout.FolderManifest(ctx, s.Store.Items(), p.Repo.Key, false, to)
	if err != nil || !ok {
		return err //nolint:wrapcheck // the layout names itself
	}
	props, err := s.Store.Items().Properties(ctx, m.ID)
	if err != nil {
		return fmt.Errorf("registry: properties of %s: %w", m.FullPath(), err)
	}
	if first(props, layout.ManifestProperty) != folder {
		return nil
	}
	if err := items.ShareEvidence(ctx, p.Repo, p.Name+"/"+folder, to); err != nil {
		return fmt.Errorf("registry: retain evidence of %s: %w", to, err)
	}
	return nil
}
