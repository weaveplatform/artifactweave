package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/trusted"
)

var _ accessapi.BundleSigningKeys = bundleKeys{}

// bundleKeys binds the release bundle signing key store (decision 0023);
// core/trusted checks what Add and Rename are given. The store's errors
// pass through unwrapped, so errors.Is with kernel.ErrConflict and
// kernel.ErrNotFound still applies. It holds the store alone, with no clock field: app compares
// access APIs with reflect.DeepEqual, which never finds two funcs equal.
type bundleKeys struct{ st port.Store }

// BundleSigningKeysOf returns the BundleSigningKeys binding over st alone,
// for code that holds a store before any module exists.
func BundleSigningKeysOf(st port.Store) accessapi.BundleSigningKeys {
	return bundleKeys{st: st}
}

func (b bundleKeys) Add(ctx context.Context, k accessapi.BundleSigningKey) (accessapi.BundleSigningKey, error) {
	stored, err := trusted.AddBundleKey(ctx, b.st, model.BundleSigningKey(k))
	//nolint:wrapcheck // the store's errors are the contract's
	return bundleKey(stored), err
}

func (b bundleKeys) Get(ctx context.Context, alias string) (accessapi.BundleSigningKey, error) {
	k, err := b.st.BundleKeys().Get(ctx, alias)
	//nolint:wrapcheck // the store's errors are the contract's
	return bundleKey(k), err
}

func (b bundleKeys) List(ctx context.Context) ([]accessapi.BundleSigningKey, error) {
	keys, err := b.st.BundleKeys().List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // the store's errors are the contract's
	}
	out := make([]accessapi.BundleSigningKey, len(keys))
	for i, k := range keys {
		out[i] = bundleKey(k)
	}
	return out, nil
}

func (b bundleKeys) Default(ctx context.Context) (accessapi.BundleSigningKey, error) {
	k, err := b.st.BundleKeys().Default(ctx)
	//nolint:wrapcheck // the store's errors are the contract's
	return bundleKey(k), err
}

func (b bundleKeys) SetDefault(ctx context.Context, alias string) error {
	//nolint:wrapcheck // the store's errors are the contract's
	return b.st.BundleKeys().SetDefault(ctx, alias)
}

func (b bundleKeys) Rename(ctx context.Context, oldAlias, newAlias string) error {
	//nolint:wrapcheck // the store's errors are the contract's
	return trusted.RenameBundleKey(ctx, b.st, oldAlias, newAlias)
}

func (b bundleKeys) Delete(ctx context.Context, alias string) error {
	//nolint:wrapcheck // the store's errors are the contract's
	return b.st.BundleKeys().Delete(ctx, alias)
}

func bundleKey(k model.BundleSigningKey) accessapi.BundleSigningKey {
	return accessapi.BundleSigningKey(k)
}
