package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// Seal purposes of the bundle signing key columns (decision 0017), sealed
// under the key's alias.
//
//nolint:gosec // G101: column names, not credentials
const (
	purposeBundlePrivate    = "bundle_signing_keys.private_key"
	purposeBundlePassphrase = "bundle_signing_keys.passphrase"
)

// BundleKeys returns the release bundle signing key store (decision 0023),
// with private keys and passphrases sealed (decision 0017).
func (s *Store) BundleKeys() port.BundleKeyStore { return bundleKeys{s} }

type bundleKeys struct{ s *Store }

const bundleKeyCols = "alias, public_key, fingerprint, private_key, passphrase, is_default, created_at"

func (bs bundleKeys) scan(row interface{ Scan(...any) error }) (model.BundleSigningKey, error) {
	var (
		k          model.BundleSigningKey
		priv, pass []byte
		created    sql.NullInt64
	)
	if err := row.Scan(&k.Alias, &k.PublicKey, &k.Fingerprint, &priv, &pass, &k.IsDefault, &created); err != nil {
		return k, err //nolint:wrapcheck // wrapped by the caller
	}
	k.Created = dialect.FromMicros(created)
	var err error
	if k.PrivateKey, err = bs.s.Unseal(purposeBundlePrivate, k.Alias, priv); err != nil {
		return k, err
	}
	k.Passphrase, err = bs.s.Unseal(purposeBundlePassphrase, k.Alias, pass)
	return k, err
}

// sealed returns k's private key and passphrase sealed under alias, the row
// id they are authenticated with.
func (bs bundleKeys) sealed(alias string, k model.BundleSigningKey) (priv, pass []byte, err error) {
	if priv, err = bs.s.Seal(purposeBundlePrivate, alias, k.PrivateKey); err != nil {
		return nil, nil, err
	}
	pass, err = bs.s.Seal(purposeBundlePassphrase, alias, k.Passphrase)
	return priv, pass, err
}

func (bs bundleKeys) Create(ctx context.Context, k model.BundleSigningKey) error {
	priv, pass, err := bs.sealed(k.Alias, k)
	if err != nil {
		return err
	}
	_, err = bs.s.Exec(ctx, fmt.Sprintf("create bundle signing key %q", k.Alias),
		dialect.Insert("bundle_signing_keys", strings.Split(bundleKeyCols, ", ")),
		k.Alias, k.PublicKey, k.Fingerprint, priv, pass, k.IsDefault, dialect.Micros(k.Created))
	return err
}

func (bs bundleKeys) get(ctx context.Context, op, where string, arg any) (model.BundleSigningKey, error) {
	k, err := bs.scan(bs.s.Q(ctx).QueryRowContext(ctx,
		bs.s.Dialect().Rebind("SELECT "+bundleKeyCols+" FROM bundle_signing_keys WHERE "+where+
			bs.s.LockClause(ctx)),
		arg))
	return k, bs.s.Wrap(op, err)
}

func (bs bundleKeys) Get(ctx context.Context, alias string) (model.BundleSigningKey, error) {
	return bs.get(ctx, fmt.Sprintf("get bundle signing key %q", alias), "alias = ?", alias)
}

func (bs bundleKeys) Default(ctx context.Context) (model.BundleSigningKey, error) {
	return bs.get(ctx, "get default bundle signing key", "is_default = ?", true)
}

func (bs bundleKeys) List(ctx context.Context) ([]model.BundleSigningKey, error) {
	var out []model.BundleSigningKey
	err := bs.s.Rows(ctx, "list bundle signing keys",
		"SELECT "+bundleKeyCols+" FROM bundle_signing_keys ORDER BY alias", nil,
		func(r *sql.Rows) error {
			k, err := bs.scan(r)
			out = append(out, k)
			return err
		})
	return out, err
}

func (bs bundleKeys) SetDefault(ctx context.Context, alias string) error {
	return bs.s.Tx(ctx, func(ctx context.Context) error {
		// Clear first, then set: PostgreSQL checks the partial unique index
		// row by row, so one statement flipping both rows could trip it.
		if _, err := bs.s.Exec(ctx, "clear default bundle signing key",
			"UPDATE bundle_signing_keys SET is_default = ? WHERE alias <> ? AND is_default = ?",
			false, alias, true); err != nil {
			return err
		}
		return bs.s.ExecOne(ctx, fmt.Sprintf("set default bundle signing key %q", alias),
			"UPDATE bundle_signing_keys SET is_default = ? WHERE alias = ?", true, alias)
	})
}

func (bs bundleKeys) Rename(ctx context.Context, oldAlias, newAlias string) error {
	return bs.s.Tx(ctx, func(ctx context.Context) error {
		k, err := bs.Get(ctx, oldAlias)
		if err != nil || oldAlias == newAlias {
			return err
		}
		// The sealed values are authenticated with the alias, so moving the
		// row reseals them under the new one; left as they were, the key
		// would no longer unseal.
		priv, pass, err := bs.sealed(newAlias, k)
		if err != nil {
			return err
		}
		return bs.s.ExecOne(ctx, fmt.Sprintf("rename bundle signing key %q to %q", oldAlias, newAlias),
			"UPDATE bundle_signing_keys SET alias = ?, private_key = ?, passphrase = ? WHERE alias = ?",
			newAlias, priv, pass, oldAlias)
	})
}

func (bs bundleKeys) Delete(ctx context.Context, alias string) error {
	return bs.s.ExecOne(ctx, fmt.Sprintf("delete bundle signing key %q", alias),
		"DELETE FROM bundle_signing_keys WHERE alias = ?", alias)
}
