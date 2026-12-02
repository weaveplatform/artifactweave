package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func bundleKey(i int, alias string, isDefault bool) model.BundleSigningKey {
	return model.BundleSigningKey{
		Alias:       alias,
		PublicKey:   "-----BEGIN PGP PUBLIC KEY BLOCK-----\n" + alias,
		Fingerprint: fmt.Sprintf("%040x", i),
		PrivateKey:  "-----BEGIN PGP PRIVATE KEY BLOCK-----\n" + alias,
		Passphrase:  "pass-" + alias,
		IsDefault:   isDefault,
		Created:     storekit.At(i),
	}
}

// testBundleSigningKeys covers create, conflict, default exclusivity,
// rename and delete.
func testBundleSigningKeys(t *testing.T, s port.Store) {
	ctx := context.Background()
	bs := s.BundleKeys()
	_, err := bs.Default(ctx)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	a, c := bundleKey(1, "a", true), bundleKey(2, "c", false)
	storekit.Must(t, bs.Create(ctx, c))
	storekit.Must(t, bs.Create(ctx, a))
	storekit.Same(t, "Get", a, storekit.Get[model.BundleSigningKey](t)(bs.Get(ctx, "a")))
	storekit.Same(t, "Default", a, storekit.Get[model.BundleSigningKey](t)(bs.Default(ctx)))
	storekit.WantErr(t, bs.Create(ctx, bundleKey(3, "a", false)), kernel.ErrConflict)
	// A second default is refused rather than unseating the first.
	storekit.WantErr(t, bs.Create(ctx, bundleKey(3, "d", true)), kernel.ErrConflict)
	_, err = bs.Get(ctx, "d")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// A key without a private half or passphrase reads back as one.
	pub := bundleKey(4, "b", false)
	pub.PrivateKey, pub.Passphrase = "", ""
	storekit.Must(t, bs.Create(ctx, pub))
	storekit.Same(
		t,
		"List",
		[]model.BundleSigningKey{a, pub, c},
		storekit.Get[[]model.BundleSigningKey](t)(bs.List(ctx)),
	)

	// SetDefault moves the flag; the old default loses it.
	storekit.Must(t, bs.SetDefault(ctx, "c"))
	a.IsDefault, c.IsDefault = false, true
	storekit.Same(
		t,
		"List after SetDefault",
		[]model.BundleSigningKey{a, pub, c},
		storekit.Get[[]model.BundleSigningKey](t)(bs.List(ctx)),
	)
	storekit.Must(t, bs.SetDefault(ctx, "c"))
	storekit.Same(t, "SetDefault again", c, storekit.Get[model.BundleSigningKey](t)(bs.Default(ctx)))
	storekit.WantErr(t, bs.SetDefault(ctx, "nope"), kernel.ErrNotFound)
	storekit.Same(t, "Default after a refused SetDefault", c, storekit.Get[model.BundleSigningKey](t)(bs.Default(ctx)))

	// Rename keeps the material and the default flag.
	storekit.Must(t, bs.Rename(ctx, "c", "e"))
	e := c
	e.Alias = "e"
	storekit.Same(t, "renamed", e, storekit.Get[model.BundleSigningKey](t)(bs.Get(ctx, "e")))
	storekit.Same(t, "renamed default", e, storekit.Get[model.BundleSigningKey](t)(bs.Default(ctx)))
	_, err = bs.Get(ctx, "c")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, bs.Rename(ctx, "e", "a"), kernel.ErrConflict)
	storekit.WantErr(t, bs.Rename(ctx, "nope", "f"), kernel.ErrNotFound)
	storekit.Must(t, bs.Rename(ctx, "e", "e"))
	storekit.Same(
		t,
		"List after renames",
		[]model.BundleSigningKey{a, pub, e},
		storekit.Get[[]model.BundleSigningKey](t)(bs.List(ctx)),
	)

	storekit.Must(t, bs.Delete(ctx, "e"))
	storekit.WantErr(t, bs.Delete(ctx, "e"), kernel.ErrNotFound)
	_, err = bs.Default(ctx)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	// With no default left, a new one is accepted.
	storekit.Must(t, bs.Create(ctx, bundleKey(5, "f", true)))
}

// testBundleKeysApart checks that bundle keys and token signing keys share
// nothing: writing, defaulting, renaming and deleting bundle keys leaves
// every token key row as it was, and the reverse.
func testBundleKeysApart(t *testing.T, s port.Store) {
	ctx := context.Background()
	ks, bs := s.Keys(), s.BundleKeys()
	tokenKeys := []model.SigningKey{signingKey("access-token-k1"), signingKey("federated-token-p-k2")}
	for _, k := range tokenKeys {
		storekit.Must(t, ks.PutSigningKey(ctx, k))
	}
	// A bundle key under a token key's alias is a different key.
	same := bundleKey(1, "access-token-k1", true)
	storekit.Must(t, bs.Create(ctx, same))
	storekit.Must(t, bs.Create(ctx, bundleKey(2, "release", false)))
	storekit.Must(t, bs.SetDefault(ctx, "release"))
	storekit.Must(t, bs.Rename(ctx, "release", "release-2"))
	storekit.Must(t, bs.Delete(ctx, "access-token-k1"))
	storekit.Same(t, "token keys", tokenKeys, storekit.Get[[]model.SigningKey](t)(ks.SigningKeys(ctx)))

	storekit.Must(t, ks.DeleteSigningKey(ctx, "access-token-k1"))
	want := bundleKey(2, "release", true)
	want.Alias = "release-2"
	storekit.Same(
		t,
		"bundle keys",
		[]model.BundleSigningKey{want},
		storekit.Get[[]model.BundleSigningKey](t)(bs.List(ctx)),
	)
}
