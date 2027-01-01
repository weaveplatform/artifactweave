package artifacts

import (
	"context"
	"errors"
	"fmt"
	"io"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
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

func (b bundleItems) Open(ctx context.Context, repository, path string) (io.ReadCloser, error) {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return nil, fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	return b.items.OpenBundle(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (b bundleItems) Properties(ctx context.Context, repository, path string) (map[string][]string, error) {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return nil, fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	props, err := b.items.BundleProperties(ctx, c, path)
	return props, err //nolint:wrapcheck // the item service names the item
}

func (b bundleItems) SHA256(ctx context.Context, repository, path string) (string, error) {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return "", fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	return b.items.BundleSHA256(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (b bundleItems) SetProperties(ctx context.Context, repository, path string, properties map[string][]string) error {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	return b.items.SetBundleProperties(ctx, c, path, properties) //nolint:wrapcheck // the item service names the item
}

func (b bundleItems) Delete(ctx context.Context, repository, path string) error {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	return b.items.DeleteBundle(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (b bundleItems) Hold(ctx context.Context, c artifactsapi.BundleContent) error {
	sums := kernel.Checksums{SHA256: c.SHA256, SHA1: c.SHA1, MD5: c.MD5}
	return b.items.HoldBundle(ctx, sums, c.Size) //nolint:wrapcheck // the item service names the content
}

func (b bundleItems) Release(ctx context.Context, sha256 string) error {
	return b.items.ReleaseBundle(ctx, sha256) //nolint:wrapcheck // the item service names the content
}

func (b bundleItems) DeleteFolder(ctx context.Context, repository, path string) error {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	return b.items.DeleteBundleFolder(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (b bundleItems) PruneFolder(ctx context.Context, repository, path string) error {
	c, err := b.store.Repos().Get(ctx, repository)
	if err != nil {
		return fmt.Errorf("bundle repository %s: %w", repository, err)
	}
	return b.items.PruneBundleFolder(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

// BundleItemsOver returns BundleItems over items for a caller that builds
// no module: `artifactweave instance clone` releases the content an
// unfinished received distribution job held through it, and config apply
// that of the deleted release bundles of a storing repository it deletes.
// items needs only the store for Release; the other methods need what the
// module gives its own item service.
func BundleItemsOver(st Store, items *item.Service) artifactsapi.BundleItems {
	return bundleItems{store: st, items: items}
}
