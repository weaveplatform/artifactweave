package inmem

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// BundleKeys returns the release bundle signing key store (decision 0023).
// Nothing here outlives the process, so private keys and passphrases are
// kept as given, not sealed as the SQL store seals them.
func (s *Store) BundleKeys() port.BundleKeyStore { return bundleKeys{s} }

type bundleKeys struct{ s *Store }

func (bs bundleKeys) t() *memtx.Table[string, model.BundleSigningKey] {
	return memtx.TableOf[string, model.BundleSigningKey](bs.s.Store, "bundle_signing_keys")
}

// defaultAlias returns the default key's alias, or "" when none is. Call it
// under the gate.
func (bs bundleKeys) defaultAlias() string {
	for alias, k := range bs.t().Rows {
		if k.IsDefault {
			return alias
		}
	}
	return ""
}

func (bs bundleKeys) Create(ctx context.Context, k model.BundleSigningKey) error {
	return bs.s.Do(ctx, func() error {
		if bs.t().Has(k.Alias) {
			return memtx.Conflict("bundle signing key", k.Alias)
		}
		// The SQL store's partial unique index refuses a second default.
		if k.IsDefault && bs.defaultAlias() != "" {
			return memtx.Conflict("default bundle signing key", k.Alias)
		}
		bs.t().Put(k.Alias, k)
		return nil
	})
}

func (bs bundleKeys) Get(ctx context.Context, alias string) (model.BundleSigningKey, error) {
	return getKeyed(bs.s, ctx, bs.t, "bundle signing key", alias)
}

func (bs bundleKeys) List(ctx context.Context) ([]model.BundleSigningKey, error) {
	return listKeyed(bs.s, ctx, bs.t, func(k model.BundleSigningKey) string { return k.Alias })
}

func (bs bundleKeys) Default(ctx context.Context) (model.BundleSigningKey, error) {
	var out model.BundleSigningKey
	err := bs.s.Do(ctx, func() error {
		alias := bs.defaultAlias()
		if alias == "" {
			return memtx.NotFound("bundle signing key", "default")
		}
		out = kernel.Clone(bs.t().Rows[alias])
		return nil
	})
	return out, err
}

func (bs bundleKeys) SetDefault(ctx context.Context, alias string) error {
	return bs.s.Do(ctx, func() error {
		k, ok := bs.t().Get(alias)
		if !ok {
			return memtx.NotFound("bundle signing key", alias)
		}
		if old := bs.defaultAlias(); old != "" && old != alias {
			prev, _ := bs.t().Get(old)
			prev.IsDefault = false
			bs.t().Put(old, prev)
		}
		k.IsDefault = true
		bs.t().Put(alias, k)
		return nil
	})
}

func (bs bundleKeys) Rename(ctx context.Context, oldAlias, newAlias string) error {
	return bs.s.Do(ctx, func() error {
		k, ok := bs.t().Get(oldAlias)
		switch {
		case !ok:
			return memtx.NotFound("bundle signing key", oldAlias)
		case oldAlias == newAlias:
			return nil
		case bs.t().Has(newAlias):
			return memtx.Conflict("bundle signing key", newAlias)
		}
		bs.t().Del(oldAlias)
		k.Alias = newAlias
		bs.t().Put(newAlias, k)
		return nil
	})
}

func (bs bundleKeys) Delete(ctx context.Context, alias string) error {
	return deleteKeyed(bs.s, ctx, bs.t, "bundle signing key", alias)
}
