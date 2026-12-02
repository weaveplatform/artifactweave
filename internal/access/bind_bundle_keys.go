package access

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/keymaterial"
)

var _ accessapi.BundleSigningKeys = bundleKeys{}

// bundleKeys binds the release bundle signing key store (decision 0023),
// checking what Add and Rename are given. The store's errors pass through
// unwrapped, so errors.Is with kernel.ErrConflict and kernel.ErrNotFound
// still applies. It holds the store alone, with no clock field: app compares
// access APIs with reflect.DeepEqual, which never finds two funcs equal.
type bundleKeys struct{ st port.Store }

// BundleSigningKeysOf returns the BundleSigningKeys binding over st alone,
// for code that holds a store before any module exists.
func BundleSigningKeysOf(st port.Store) accessapi.BundleSigningKeys {
	return bundleKeys{st: st}
}

// The armour header of one public key block; CheckPublic admits several
// blocks, and a second key would be stored and never used.
const pgpPublicBlock = "-----BEGIN PGP PUBLIC KEY BLOCK-----"

// invalidKey is a refusal of Add's or Rename's input. reason is fixed text
// or keymaterial's, which never quotes key material.
func invalidKey(reason string) error { return fmt.Errorf("%w: %s", kernel.ErrInvalid, reason) }

func (b bundleKeys) Add(ctx context.Context, k accessapi.BundleSigningKey) (accessapi.BundleSigningKey, error) {
	if strings.TrimSpace(k.Alias) == "" {
		return accessapi.BundleSigningKey{}, invalidKey("a key alias is required")
	}
	fingerprint, err := checkBundleKey(k)
	if err != nil {
		return accessapi.BundleSigningKey{}, err
	}
	stored := model.BundleSigningKey{
		Alias: k.Alias, PublicKey: k.PublicKey, Fingerprint: fingerprint,
		PrivateKey: k.PrivateKey, Passphrase: k.Passphrase,
		// The SQL column holds microseconds, so Add answers what Get reads.
		Created: time.Now().UTC().Truncate(time.Microsecond),
	}
	err = b.st.Tx(ctx, func(ctx context.Context) error {
		bs := b.st.BundleKeys()
		if err := bs.Create(ctx, stored); err != nil {
			return err //nolint:wrapcheck // the store's errors are the contract's
		}
		makeDefault := k.IsDefault
		if !makeDefault {
			_, err := bs.Default(ctx)
			if err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return err //nolint:wrapcheck // the store's errors are the contract's
			}
			makeDefault = err != nil
		}
		if !makeDefault {
			return nil
		}
		stored.IsDefault = true
		return bs.SetDefault(ctx, stored.Alias) //nolint:wrapcheck // the store's errors are the contract's
	})
	if err != nil {
		return accessapi.BundleSigningKey{}, err //nolint:wrapcheck // the store's errors are the contract's
	}
	return bundleKey(stored), nil
}

// checkBundleKey checks k's public half, and its private half with the
// passphrase when one is given, and returns the key's fingerprint.
func checkBundleKey(k accessapi.BundleSigningKey) (string, error) {
	if strings.TrimSpace(k.PublicKey) == "" {
		return "", invalidKey("a public key is required")
	}
	if err := keymaterial.CheckPublic(keymaterial.GPG, k.PublicKey); err != nil {
		return "", fromKeymaterial(err)
	}
	list, err := openpgp.ReadArmoredKeyRing(strings.NewReader(k.PublicKey))
	if err != nil || len(list) != 1 || strings.Count(k.PublicKey, pgpPublicBlock) != 1 {
		return "", invalidKey("the public key must hold exactly one key")
	}
	if k.PrivateKey != "" {
		if err := keymaterial.CheckPair(keymaterial.GPG, k.PrivateKey, k.PublicKey, k.Passphrase); err != nil {
			return "", fromKeymaterial(err)
		}
	}
	return hex.EncodeToString(list[0].PrimaryKey.Fingerprint), nil
}

// fromKeymaterial turns keymaterial's refusal into kernel.ErrInvalid with
// its reason alone.
func fromKeymaterial(err error) error {
	reason := strings.TrimPrefix(err.Error(), keymaterial.ErrInvalid.Error()+": ")
	return invalidKey(reason)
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
	if strings.TrimSpace(newAlias) == "" {
		return invalidKey("a new key alias is required")
	}
	//nolint:wrapcheck // the store's errors are the contract's
	return b.st.BundleKeys().Rename(ctx, oldAlias, newAlias)
}

func (b bundleKeys) Delete(ctx context.Context, alias string) error {
	//nolint:wrapcheck // the store's errors are the contract's
	return b.st.BundleKeys().Delete(ctx, alias)
}

func bundleKey(k model.BundleSigningKey) accessapi.BundleSigningKey {
	return accessapi.BundleSigningKey(k)
}
