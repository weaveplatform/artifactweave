package registry

import (
	"context"
	"maps"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

// listsKey is the context key of the lists readLists parsed.
type listsKey struct{}

// parsedAs is everything stored parses a manifest from.
type parsedAs struct{ mediaType, file, sha256 string }

func asParsed(h aql.Hit) parsedAs {
	return parsedAs{first(h.Properties, layout.ManifestTypeProperty), h.Item.Name, h.Item.Actual.SHA256}
}

// readLists returns ctx with the manifest lists of o's image parsed: every
// one, or only those a push did not store whole (storedWhole), the ones
// needed opens. It runs before a transaction, which holds the store's write
// lock and then opens none of them again (stored): a manifest's content
// never changes under its digest. Which lists the image holds is still asked
// inside the transaction. A list that appeared in between is read there, and
// so is one that could not be read here, whose failure only then matters.
func (s *Service) readLists(ctx context.Context, o Owner, every bool) context.Context {
	hits, err := layout.ImageLists(ctx, s.Store.Items(), o.Repo.Key, o.Name)
	if err != nil {
		return ctx
	}
	before, _ := ctx.Value(listsKey{}).(map[parsedAs]layout.Manifest)
	parsed := maps.Clone(before) // a promotion reads two images
	if parsed == nil {
		parsed = map[parsedAs]layout.Manifest{}
	}
	for _, h := range hits {
		if !every && storedWhole(h.Properties, o.Name) {
			continue
		}
		k := asParsed(h)
		if _, ok := parsed[k]; ok {
			continue
		}
		if m, err := s.stored(ctx, h); err == nil {
			parsed[k] = m
		}
	}
	return context.WithValue(ctx, listsKey{}, parsed)
}

// readNeeded is readLists for the lists needed opens, when removing or
// replacing folders of o's image would make it look at any: when one of them
// is the last that holds its manifest.
func (s *Service) readNeeded(ctx context.Context, o Owner, folders ...string) context.Context {
	for _, f := range folders {
		m, ok, err := layout.FolderManifest(ctx, s.Store.Items(), o.Repo.Key, false, o.Name+"/"+f)
		if err != nil || !ok {
			continue
		}
		held, err := layout.ManifestFolders(ctx, s.Store.Items(), o.Repo.Key, o.Name, m.Actual.SHA256)
		if err == nil && len(held) == 1 {
			return s.readLists(ctx, o, false)
		}
	}
	return ctx
}

// storedWhole reports whether the list with properties p was stored in the
// image name by a push that kept each of its platforms in its digest folder
// (holdPlatforms). Such a push also gives the list its own media type as
// layout.ContentTypeProperty, which none did before. A list that the item
// API copied from another image names that image still, and its platforms
// may not have come along.
func storedWhole(p model.Properties, name string) bool {
	t := first(p, layout.ContentTypeProperty)
	return t != "" && t == first(p, layout.ManifestTypeProperty) &&
		first(p, layout.RepoNameProperty) == name
}
