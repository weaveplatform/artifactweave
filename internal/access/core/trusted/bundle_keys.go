package trusted

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/keymaterial"
)

// BundleKeyStore is what admitting a release bundle signing key reads and
// writes: the key store and its unit of work. The application's composite
// store satisfies it.
type BundleKeyStore interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
	BundleKeys() port.BundleKeyStore
}

// invalidKey is a refusal of AddBundleKey's or RenameBundleKey's input.
// reason is fixed text or keymaterial's, which never quotes key material.
func invalidKey(reason string) error { return fmt.Errorf("%w: %s", kernel.ErrInvalid, reason) }

// AddBundleKey checks k and stores it (decision 0023): an alias is required,
// and the key becomes the default when k.IsDefault or when no other key is.
// The store's errors pass through unwrapped, so errors.Is with
// kernel.ErrConflict still applies.
func AddBundleKey(ctx context.Context, st BundleKeyStore, k model.BundleSigningKey) (model.BundleSigningKey, error) {
	if strings.TrimSpace(k.Alias) == "" {
		return model.BundleSigningKey{}, invalidKey("a key alias is required")
	}
	fingerprint, err := checkBundleKey(k)
	if err != nil {
		return model.BundleSigningKey{}, err
	}
	stored := model.BundleSigningKey{
		Alias: k.Alias, PublicKey: k.PublicKey, Fingerprint: fingerprint,
		PrivateKey: k.PrivateKey, Passphrase: k.Passphrase,
		// The SQL column holds microseconds, so Add answers what Get reads.
		Created: time.Now().UTC().Truncate(time.Microsecond),
	}
	err = st.Tx(ctx, func(ctx context.Context) error {
		bs := st.BundleKeys()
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
		return model.BundleSigningKey{}, err //nolint:wrapcheck // the store's errors are the contract's
	}
	return stored, nil
}

// checkBundleKey checks k's public half, and its private half with the
// passphrase when one is given, and returns the key's fingerprint.
func checkBundleKey(k model.BundleSigningKey) (string, error) {
	if strings.TrimSpace(k.PublicKey) == "" {
		return "", invalidKey("a public key is required")
	}
	if err := keymaterial.CheckPublic(keymaterial.GPG, k.PublicKey); err != nil {
		return "", bundleKeyFromKeymaterial(err)
	}
	list, err := openpgp.ReadArmoredKeyRing(strings.NewReader(k.PublicKey))
	// The armour header is counted too: CheckPublic admits several blocks,
	// and a second key would be stored and never used.
	if err != nil || len(list) != 1 || strings.Count(k.PublicKey, publicBlock) != 1 {
		return "", invalidKey("the public key must hold exactly one key")
	}
	if k.PrivateKey != "" {
		if err := keymaterial.CheckPair(keymaterial.GPG, k.PrivateKey, k.PublicKey, k.Passphrase); err != nil {
			return "", bundleKeyFromKeymaterial(err)
		}
	}
	return hex.EncodeToString(list[0].PrimaryKey.Fingerprint), nil
}

// bundleKeyFromKeymaterial turns keymaterial's refusal into kernel.ErrInvalid
// with its reason alone. It is not fromKeymaterial: a trusted key's refusal
// is an Invalid with other text, and each API answers its own.
func bundleKeyFromKeymaterial(err error) error {
	reason := strings.TrimPrefix(err.Error(), keymaterial.ErrInvalid.Error()+": ")
	return invalidKey(reason)
}

// RenameBundleKey renames oldAlias to newAlias, which may not be blank. The
// store's errors pass through unwrapped.
func RenameBundleKey(ctx context.Context, st BundleKeyStore, oldAlias, newAlias string) error {
	if strings.TrimSpace(newAlias) == "" {
		return invalidKey("a new key alias is required")
	}
	//nolint:wrapcheck // the store's errors are the contract's
	return st.BundleKeys().Rename(ctx, oldAlias, newAlias)
}
