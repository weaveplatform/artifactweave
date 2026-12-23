package trusted

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// bundlePair is an armoured key pair and its fingerprint, the private half
// locked with passphrase when one is given. The public half is written
// first: locking changes nothing in it.
func bundlePair(t *testing.T, name, passphrase string) (public, private, fingerprint string) {
	t.Helper()
	e := entity(t, name, 0)
	public = publicKey(t, e)
	if passphrase != "" {
		if err := e.EncryptPrivateKeys([]byte(passphrase), nil); err != nil {
			t.Fatal(err)
		}
	}
	private = armoured(t, openpgp.PrivateKeyType, func(w io.Writer) error {
		return e.SerializePrivateWithoutSigning(w, nil)
	})
	return public, private, hex.EncodeToString(e.PrimaryKey.Fingerprint)
}

// TestUnitAddBundleKey: the first key added becomes the default, a later
// one only when it asks to, the stored key is what Get reads, and the
// store's conflict passes through.
func TestUnitAddBundleKey(t *testing.T) {
	ctx := t.Context()
	onePub, onePriv, oneFP := bundlePair(t, "one", "secret-pass")
	twoPub, twoPriv, _ := bundlePair(t, "two", "")
	st := inmem.New()

	a, err := AddBundleKey(ctx, st, model.BundleSigningKey{
		Alias: "a", PublicKey: onePub, PrivateKey: onePriv, Passphrase: "secret-pass",
		Fingerprint: "caller-supplied", IsDefault: false,
	})
	if err != nil || !a.IsDefault || a.Fingerprint != oneFP || a.Created.IsZero() ||
		a.PrivateKey != onePriv || a.Passphrase != "secret-pass" {
		t.Fatalf("first AddBundleKey = default %v, fingerprint %q, %v", a.IsDefault, a.Fingerprint, err)
	}
	if got, err := st.BundleKeys().Get(ctx, "a"); err != nil || got != a {
		t.Errorf("the stored key = %v, %v; want what AddBundleKey answered", got.Alias, err)
	}
	b, err := AddBundleKey(ctx, st, model.BundleSigningKey{Alias: "b", PublicKey: twoPub})
	if err != nil || b.IsDefault || b.PrivateKey != "" {
		t.Fatalf("second AddBundleKey = default %v, %v", b.IsDefault, err)
	}
	_, err = AddBundleKey(ctx, st, model.BundleSigningKey{Alias: "a", PublicKey: twoPub})
	if !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("AddBundleKey of a taken alias = %v", err)
	}
	c, err := AddBundleKey(ctx, st, model.BundleSigningKey{Alias: "c", PublicKey: twoPub, PrivateKey: twoPriv, IsDefault: true})
	if err != nil || !c.IsDefault {
		t.Fatalf("default AddBundleKey = %v, %v", c.IsDefault, err)
	}
	if d, err := st.BundleKeys().Default(ctx); err != nil || d != c {
		t.Errorf("the default = %v, %v; want c", d.Alias, err)
	}
}

// TestUnitAddBundleKeyRefuses: key material that does not check is refused
// with kernel.ErrInvalid, in the contract's words and none of the key's,
// and nothing is stored.
func TestUnitAddBundleKeyRefuses(t *testing.T) {
	ctx := t.Context()
	onePub, onePriv, _ := bundlePair(t, "one", "secret-pass")
	twoPub, twoPriv, _ := bundlePair(t, "two", "")
	st := inmem.New()
	for name, c := range map[string]struct {
		k    model.BundleSigningKey
		want string
	}{
		"blank alias":       {model.BundleSigningKey{Alias: " ", PublicKey: onePub}, "store: invalid record: a key alias is required"},
		"no public key":     {model.BundleSigningKey{Alias: "k", PublicKey: " "}, "store: invalid record: a public key is required"},
		"not a key":         {model.BundleSigningKey{Alias: "k", PublicKey: "not a key"}, ""},
		"private as public": {model.BundleSigningKey{Alias: "k", PublicKey: twoPriv}, ""},
		"two public keys": {
			model.BundleSigningKey{Alias: "k", PublicKey: onePub + "\n" + twoPub},
			"store: invalid record: the public key must hold exactly one key",
		},
		"wrong passphrase":  {model.BundleSigningKey{Alias: "k", PublicKey: onePub, PrivateKey: onePriv, Passphrase: "hunter2-secret"}, ""},
		"no passphrase":     {model.BundleSigningKey{Alias: "k", PublicKey: onePub, PrivateKey: onePriv}, ""},
		"mismatched halves": {model.BundleSigningKey{Alias: "k", PublicKey: onePub, PrivateKey: twoPriv}, ""},
		"public as private": {model.BundleSigningKey{Alias: "k", PublicKey: twoPub, PrivateKey: twoPub}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := AddBundleKey(ctx, st, c.k)
			if !errors.Is(err, kernel.ErrInvalid) || got != (model.BundleSigningKey{}) {
				t.Fatalf("AddBundleKey = %v, %v; want kernel.ErrInvalid and no key", got.Alias, err)
			}
			// A bundle key's refusal is the kernel's sentinel with a reason,
			// never the trusted key API's Invalid, whose text differs.
			var other Invalid
			if errors.As(err, &other) {
				t.Errorf("the refusal %v is a trusted key Invalid", err)
			}
			msg := err.Error()
			if c.want != "" && msg != c.want {
				t.Errorf("the refusal = %q, want %q", msg, c.want)
			}
			for _, secret := range []string{"hunter2", "secret-pass", "BEGIN PGP", "not a key"} {
				if strings.Contains(msg, secret) {
					t.Errorf("the refusal %q quotes key material", msg)
				}
			}
		})
	}
	if list, err := st.BundleKeys().List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("a refused AddBundleKey stored %d keys, %v", len(list), err)
	}
}

var errBundleStore = errors.New("bundle key store failed")

// failingBundleKeys fails the default read, the default write or both.
type failingBundleKeys struct {
	BundleKeyStore
	read, write error
}

func (s failingBundleKeys) BundleKeys() port.BundleKeyStore {
	return failingBundleKeyStore{BundleKeyStore: s.BundleKeyStore.BundleKeys(), s: s}
}

type failingBundleKeyStore struct {
	port.BundleKeyStore
	s failingBundleKeys
}

func (k failingBundleKeyStore) Default(ctx context.Context) (model.BundleSigningKey, error) {
	if k.s.read != nil {
		return model.BundleSigningKey{}, k.s.read
	}
	return k.BundleKeyStore.Default(ctx) //nolint:wrapcheck // a pass-through test double
}

func (k failingBundleKeyStore) SetDefault(ctx context.Context, alias string) error {
	if k.s.write != nil {
		return k.s.write
	}
	return k.BundleKeyStore.SetDefault(ctx, alias) //nolint:wrapcheck // a pass-through test double
}

// TestUnitAddBundleKeyRollsBack: the key and its default are one
// transaction, so a failure after the key is created keeps nothing, and the
// store's error comes back unwrapped.
func TestUnitAddBundleKeyRollsBack(t *testing.T) {
	ctx := t.Context()
	pub, _, _ := bundlePair(t, "one", "")
	for name, wrap := range map[string]func(BundleKeyStore) BundleKeyStore{
		"default read": func(st BundleKeyStore) BundleKeyStore {
			return failingBundleKeys{BundleKeyStore: st, read: errBundleStore}
		},
		"default write": func(st BundleKeyStore) BundleKeyStore {
			return failingBundleKeys{BundleKeyStore: st, write: errBundleStore}
		},
	} {
		st := inmem.New()
		_, err := AddBundleKey(ctx, wrap(st), model.BundleSigningKey{Alias: "a", PublicKey: pub})
		if err != errBundleStore { //nolint:errorlint // the store's error, returned as it is
			t.Errorf("%s: AddBundleKey = %v, want the store's error unwrapped", name, err)
		}
		if _, err := st.BundleKeys().Get(ctx, "a"); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: a failed AddBundleKey kept its key: %v", name, err)
		}
	}
}

// TestUnitRenameBundleKey: a blank new alias is refused before the store is
// asked, and the store's refusals pass through.
func TestUnitRenameBundleKey(t *testing.T) {
	ctx := t.Context()
	pub, _, _ := bundlePair(t, "one", "")
	st := inmem.New()
	for _, alias := range []string{"a", "b"} {
		if _, err := AddBundleKey(ctx, st, model.BundleSigningKey{Alias: alias, PublicKey: pub}); err != nil {
			t.Fatal(err)
		}
	}
	if err := RenameBundleKey(ctx, st, "a", "renamed"); err != nil {
		t.Fatal(err)
	}
	if k, err := st.BundleKeys().Get(ctx, "renamed"); err != nil || !k.IsDefault {
		t.Errorf("the renamed key = default %v, %v", k.IsDefault, err)
	}
	err := RenameBundleKey(ctx, st, "renamed", " ")
	if !errors.Is(err, kernel.ErrInvalid) || err.Error() != "store: invalid record: a new key alias is required" {
		t.Errorf("RenameBundleKey to a blank alias = %v", err)
	}
	if err := RenameBundleKey(ctx, st, "renamed", "b"); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("RenameBundleKey onto a taken alias = %v", err)
	}
	if err := RenameBundleKey(ctx, st, "a", "x"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("RenameBundleKey of an unknown alias = %v", err)
	}
}
