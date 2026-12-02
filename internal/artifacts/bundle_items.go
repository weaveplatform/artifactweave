package artifacts

import (
	"context"
	"errors"
	"fmt"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// bundleItems is BundleItems over the module's item service, so a bundle's
// file runs the same formats, feed and events as a client's.
type bundleItems struct {
	store Store
	items *item.Service
}

func (b bundleItems) Put(ctx context.Context, p artifactsapi.BundlePut) error {
	c, err := b.store.Repos().Get(ctx, p.Repository)
	if err != nil {
		return fmt.Errorf("bundle repository %s: %w", p.Repository, err)
	}
	_, err = b.items.PutBundle(ctx, item.BundlePut{
		Repo: c, Path: p.Path, SHA256: p.SHA256, Content: p.Content, Properties: model.Properties(p.Properties),
	})
	if errors.Is(err, item.ErrNoBlob) {
		return fmt.Errorf("%w: %w", artifactsapi.ErrNoContent, err)
	}
	return err //nolint:wrapcheck // the item service names the item
}

func (b bundleItems) Delete(ctx context.Context, repository, path string) error {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	return b.items.DeleteBundle(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (b bundleItems) DeleteFolder(ctx context.Context, repository, path string) error {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	return b.items.DeleteBundleFolder(ctx, c, path) //nolint:wrapcheck // the item service names the item
}
