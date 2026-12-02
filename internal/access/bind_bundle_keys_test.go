package access_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// pgpKey is an armoured OpenPGP key pair, its private half locked with
// passphrase when one is given.
type pgpKey struct {
	public, private, fingerprint string
}

func newPGPKey(t *testing.T, name, passphrase string) pgpKey {
	t.Helper()
	e, err := openpgp.NewEntity(name, "", name+"@example.invalid", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	var pub bytes.Buffer
	w, err := armor.Encode(&pub, openpgp.PublicKeyType, nil)
	must(t, err)
	must(t, e.Serialize(w))
	must(t, w.Close())
	if passphrase != "" {
		must(t, e.EncryptPrivateKeys([]byte(passphrase), nil))
	}
	var priv bytes.Buffer
	w, err = armor.Encode(&priv, openpgp.PrivateKeyType, nil)
	must(t, err)
	must(t, e.SerializePrivateWithoutSigning(w, nil))
	must(t, w.Close())
	return pgpKey{pub.String(), priv.String(), hex.EncodeToString(e.PrimaryKey.Fingerprint)}
}

// TestUnitBundleSigningKeysBinding: API().BundleSigningKeys and
// BundleSigningKeysOf add, read, default, rename and delete bundle keys over
// the store, the first key added becoming the default, with the store's
// errors matching the contract's sentinels.
func TestUnitBundleSigningKeysBinding(t *testing.T) {
	one := newPGPKey(t, "one", "secret-pass")
	two := newPGPKey(t, "two", "")
	world := newWorld(t)
	ctx := t.Context()
	for name, bk := range map[string]accessapi.BundleSigningKeys{
		"API": world.api.BundleSigningKeys, "BundleSigningKeysOf": access.BundleSigningKeysOf(world.st),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := bk.Default(ctx)
			if !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("Default with no keys: %v", err)
			}
			a, err := bk.Add(ctx, accessapi.BundleSigningKey{
				Alias: "a", PublicKey: one.public, PrivateKey: one.private, Passphrase: "secret-pass",
			})
			if err != nil || !a.IsDefault || a.Fingerprint != one.fingerprint || a.Created.IsZero() ||
				a.PrivateKey != one.private || !a.HasPassphrase() {
				t.Fatalf("first Add = default %v, fingerprint %q, %v", a.IsDefault, a.Fingerprint, err)
			}
			b, err := bk.Add(ctx, accessapi.BundleSigningKey{Alias: "b", PublicKey: two.public})
			if err != nil || b.IsDefault || b.HasPassphrase() || b.PrivateKey != "" {
				t.Fatalf("public-only Add = default %v, %v", b.IsDefault, err)
			}
			if got, err := bk.Get(ctx, "a"); err != nil || got != a {
				t.Errorf("Get = %v, %v", got.Alias, err)
			}
			if _, err := bk.Add(ctx, accessapi.BundleSigningKey{Alias: "a", PublicKey: two.public}); !errors.Is(err, kernel.ErrConflict) {
				t.Errorf("Add of a taken alias: %v", err)
			}
			// Asking for the default moves it.
			c, err := bk.Add(ctx, accessapi.BundleSigningKey{
				Alias: "c", PublicKey: two.public, PrivateKey: two.private, IsDefault: true,
			})
			if err != nil || !c.IsDefault {
				t.Fatalf("default Add = %v, %v", c.IsDefault, err)
			}
			if d, err := bk.Default(ctx); err != nil || d != c {
				t.Errorf("Default = %v, %v; want c", d.Alias, err)
			}
			must(t, bk.SetDefault(ctx, "a"))
			if err := bk.SetDefault(ctx, "nope"); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("SetDefault of an unknown alias: %v", err)
			}
			must(t, bk.Rename(ctx, "a", "renamed"))
			renamed, err := bk.Get(ctx, "renamed")
			if err != nil || !renamed.IsDefault || renamed.PrivateKey != one.private ||
				renamed.Passphrase != "secret-pass" || renamed.Fingerprint != one.fingerprint {
				t.Errorf("renamed key = default %v, %v", renamed.IsDefault, err)
			}
			if err := bk.Rename(ctx, "renamed", "b"); !errors.Is(err, kernel.ErrConflict) {
				t.Errorf("Rename onto a taken alias: %v", err)
			}
			if err := bk.Rename(ctx, "a", "x"); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("Rename of an unknown alias: %v", err)
			}
			if err := bk.Rename(ctx, "renamed", " "); !errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("Rename to a blank alias: %v", err)
			}
			list, err := bk.List(ctx)
			if err != nil || len(list) != 3 || list[0].Alias != "b" || list[1].Alias != "c" || list[2] != renamed {
				t.Errorf("List = %d keys, %v", len(list), err)
			}
			for _, alias := range []string{"renamed", "b", "c"} {
				must(t, bk.Delete(ctx, alias))
			}
			if err := bk.Delete(ctx, "b"); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("Delete of an unknown alias: %v", err)
			}
		})
	}

	canceled := canceledContext(ctx)
	bk := access.BundleSigningKeysOf(world.st)
	for name, err := range map[string]error{
		"List":    second(bk.List(canceled)),
		"Get":     second(bk.Get(canceled, "a")),
		"Default": second(bk.Default(canceled)),
		"Add": second(bk.Add(canceled, accessapi.BundleSigningKey{
			Alias: "a", PublicKey: one.public,
		})),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s with a canceled context = %v, want the store's context.Canceled", name, err)
		}
	}
}

// TestUnitBundleSigningKeysRefuse: Add refuses key material that does not
// check, with kernel.ErrInvalid and a message free of key material, and
// stores nothing.
func TestUnitBundleSigningKeysRefuse(t *testing.T) {
	one := newPGPKey(t, "one", "secret-pass")
	two := newPGPKey(t, "two", "")
	world := newWorld(t)
	ctx := t.Context()
	bk := world.api.BundleSigningKeys
	for name, k := range map[string]accessapi.BundleSigningKey{
		"blank alias":        {Alias: " ", PublicKey: one.public},
		"no public key":      {Alias: "k"},
		"not a key":          {Alias: "k", PublicKey: "not a key"},
		"private as public":  {Alias: "k", PublicKey: two.private},
		"two public keys":    {Alias: "k", PublicKey: one.public + "\n" + two.public},
		"wrong passphrase":   {Alias: "k", PublicKey: one.public, PrivateKey: one.private, Passphrase: "wrong"},
		"no passphrase":      {Alias: "k", PublicKey: one.public, PrivateKey: one.private},
		"mismatched halves":  {Alias: "k", PublicKey: one.public, PrivateKey: two.private},
		"private not a key":  {Alias: "k", PublicKey: two.public, PrivateKey: "not a key"},
		"public as private":  {Alias: "k", PublicKey: two.public, PrivateKey: two.public},
		"rsa as the public":  {Alias: "k", PublicKey: "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n"},
		"passphrase leakage": {Alias: "k", PublicKey: one.public, PrivateKey: one.private, Passphrase: "hunter2-secret"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := bk.Add(ctx, k)
			if !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("Add = %v, want kernel.ErrInvalid", err)
			}
			msg := err.Error()
			for _, secret := range []string{"hunter2", "secret-pass", "BEGIN PGP", "not a key"} {
				if strings.Contains(msg, secret) {
					t.Errorf("the refusal %q quotes key material", msg)
				}
			}
		})
	}
	if list, err := bk.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("a refused Add stored %d keys, %v", len(list), err)
	}
}

// TestUnitBundleSigningKeyJSON: no JSON encoding of the contract's key, or
// of a list of them, carries the private key or the passphrase.
func TestUnitBundleSigningKeyJSON(t *testing.T) {
	one := newPGPKey(t, "one", "secret-pass")
	world := newWorld(t)
	ctx := t.Context()
	bk := world.api.BundleSigningKeys
	k, err := bk.Add(ctx, accessapi.BundleSigningKey{
		Alias: "a", PublicKey: one.public, PrivateKey: one.private, Passphrase: "secret-pass",
	})
	must(t, err)
	list, err := bk.List(ctx)
	must(t, err)
	def, err := bk.Default(ctx)
	must(t, err)
	stored, err := world.st.BundleKeys().Get(ctx, "a")
	must(t, err)
	for name, v := range map[string]any{
		"Add": k, "Default": def, "List": list, "pointer": &k, "map": map[string]any{"key": k},
		"model": stored,
	} {
		raw, err := json.Marshal(v)
		must(t, err)
		if bytes.Contains(raw, []byte("PRIVATE KEY")) || bytes.Contains(raw, []byte("secret-pass")) {
			t.Errorf("%s: key material in JSON: %s", name, raw)
		}
		if !bytes.Contains(raw, []byte(`"Alias":"a"`)) {
			t.Errorf("%s: JSON lost the alias: %s", name, raw)
		}
	}
}

// failingDefault fails BundleKeyStore.Default with a store error.
type failingDefault struct{ port.Store }

func (s failingDefault) BundleKeys() port.BundleKeyStore {
	return failingDefaultKeys{s.Store.BundleKeys()}
}

type failingDefaultKeys struct{ port.BundleKeyStore }

var errDefaultRead = errors.New("default read failed")

func (failingDefaultKeys) Default(context.Context) (model.BundleSigningKey, error) {
	return model.BundleSigningKey{}, errDefaultRead
}

// TestUnitBundleSigningKeysAddRollsBack: when Add cannot tell whether a
// default exists, it fails with the store's error and keeps nothing.
func TestUnitBundleSigningKeysAddRollsBack(t *testing.T) {
	one := newPGPKey(t, "one", "")
	world := newWorld(t)
	ctx := t.Context()
	_, err := access.BundleSigningKeysOf(failingDefault{world.st}).Add(ctx, accessapi.BundleSigningKey{
		Alias: "a", PublicKey: one.public,
	})
	if !errors.Is(err, errDefaultRead) {
		t.Fatalf("Add = %v, want the store's error", err)
	}
	if _, err := world.st.BundleKeys().Get(ctx, "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a failed Add kept its key: %v", err)
	}
}
