package trusted

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var created = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// entity is a fresh EdDSA key, fast to make, created at created and expiring
// after lifetime when it is not zero.
func entity(t *testing.T, name string, lifetime time.Duration) *openpgp.Entity {
	t.Helper()
	cfg := &packet.Config{
		Algorithm: packet.PubKeyAlgoEdDSA, Time: func() time.Time { return created },
		KeyLifetimeSecs: uint32(lifetime / time.Second),
	}
	e, err := openpgp.NewEntity(name, "", strings.ReplaceAll(name, " ", ".")+"@example.invalid", cfg)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func armoured(t *testing.T, blockType string, serialize func(w io.Writer) error) string {
	t.Helper()
	var out bytes.Buffer
	w, err := armor.Encode(&out, blockType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := serialize(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String() + "\n"
}

func publicKey(t *testing.T, e *openpgp.Entity) string {
	t.Helper()
	return armoured(t, openpgp.PublicKeyType, func(w io.Writer) error {
		return e.Serialize(w)
	})
}

func privateKey(t *testing.T, e *openpgp.Entity) string {
	t.Helper()
	return armoured(t, openpgp.PrivateKeyType, func(w io.Writer) error {
		return e.SerializePrivate(w, nil)
	})
}

func sign(t *testing.T, e *openpgp.Entity, message []byte, at time.Time) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&out, e, bytes.NewReader(message),
		&packet.Config{Time: func() time.Time { return at }}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func rsaPublicKey(t *testing.T) (string, []byte) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), der
}

func service(t *testing.T) (*Service, port.KeyStore) {
	t.Helper()
	keys := inmem.New().Keys()
	s := New(keys)
	s.now = func() time.Time { return created.Add(time.Hour) }
	return s, keys
}

func wantInvalid(t *testing.T, err error, want string, secret string) {
	t.Helper()
	var inv Invalid
	if !errors.Is(err, kernel.ErrInvalid) || !errors.As(err, &inv) {
		t.Fatalf("err = %v, want an Invalid", err)
	}
	if !strings.Contains(inv.Reason, want) {
		t.Fatalf("reason %q, want it to contain %q", inv.Reason, want)
	}
	if secret != "" && strings.Contains(inv.Reason, secret) {
		t.Fatalf("reason %q echoes material", inv.Reason)
	}
}

func TestUnitParse(t *testing.T) {
	t.Run("openpgp without expiry", func(t *testing.T) {
		e := entity(t, "Release Key", 0)
		text := publicKey(t, e)
		k, got, err := parse(text)
		if err != nil {
			t.Fatal(err)
		}
		want := model.TrustedKey{
			PublicKey:   text,
			Fingerprint: hex.EncodeToString(e.PrimaryKey.Fingerprint),
			IssuedOn:    created,
			IssuedBy:    "Release Key <Release.Key@example.invalid>",
			Type:        "GPG",
		}
		if k != want || got == nil {
			t.Fatalf("parse = %+v, want %+v", k, want)
		}
		if len(k.Fingerprint) != 40 || strings.ToLower(k.Fingerprint) != k.Fingerprint {
			t.Fatalf("fingerprint %q is not a lower-case v4 fingerprint", k.Fingerprint)
		}
	})
	t.Run("openpgp with expiry", func(t *testing.T) {
		k, _, err := parse(publicKey(t, entity(t, "edge", 48*time.Hour)))
		if err != nil {
			t.Fatal(err)
		}
		if !k.ValidUntil.Equal(created.Add(48 * time.Hour)) {
			t.Fatalf("valid until %v", k.ValidUntil)
		}
	})
	t.Run("rsa", func(t *testing.T) {
		text, der := rsaPublicKey(t)
		k, e, err := parse(text)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(der)
		if e != nil || k.Fingerprint != hex.EncodeToString(sum[:]) || k.IssuedBy != "" ||
			!k.IssuedOn.IsZero() || !k.ValidUntil.IsZero() || k.PublicKey != text || k.Type != "RSA" {
			t.Fatalf("parse = %+v", k)
		}
	})
	t.Run("rsa pkcs1", func(t *testing.T) {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		text := string(pem.EncodeToMemory(&pem.Block{
			Type: "RSA PUBLIC KEY", Bytes: x509.MarshalPKCS1PublicKey(&k.PublicKey),
		}))
		if k, _, err := parse(text); err != nil || k.Type != "RSA" {
			t.Fatalf("parse = %+v, %v", k, err)
		}
	})

	e := entity(t, "refused", 0)
	pub := publicKey(t, e)
	priv := privateKey(t, e)
	body := strings.Split(strings.TrimSpace(pub), "\n")
	rsaText, _ := rsaPublicKey(t)
	for name, tc := range map[string]struct{ text, want string }{
		"empty":            {"  \n", "A public key is required"},
		"private":          {priv, "Invalid public key"},
		"truncated":        {strings.Join(body[:len(body)-3], "\n") + "\n" + body[len(body)-1], "Invalid public key"},
		"two blocks":       {pub + pub, "exactly one key"},
		"two rsa blocks":   {rsaText + rsaText, "exactly one key"},
		"not a key":        {"hello", "Invalid public key"},
		"certificate only": {"-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", "Invalid public key"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := parse(tc.text)
			secret := ""
			if len(body) > 2 {
				secret = body[2]
			}
			wantInvalid(t, err, tc.want, secret)
		})
	}
	t.Run("two keys in one block", func(t *testing.T) {
		other := entity(t, "other", 0)
		text := armoured(t, openpgp.PublicKeyType, func(w io.Writer) error {
			if err := e.Serialize(w); err != nil {
				return err
			}
			return other.Serialize(w)
		})
		_, _, err := parse(text)
		wantInvalid(t, err, "exactly one key", "")
	})
}

func TestUnitInvalid(t *testing.T) {
	err := fromKeymaterial(errors.New("other"))
	wantInvalid(t, err, "The public key is invalid", "")
}

func TestUnitServiceAdd(t *testing.T) {
	ctx := context.Background()
	s, keys := service(t)
	text := publicKey(t, entity(t, "a", 0))
	k, err := s.Add(ctx, "a", text)
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Kid) != 32 || k.Alias != "a" || k.PublicKey != text {
		t.Fatalf("Add = %+v", k)
	}
	stored, err := keys.TrustedKey(ctx, k.Kid)
	if err != nil || stored.Fingerprint != k.Fingerprint {
		t.Fatalf("stored %+v, %v", stored, err)
	}
	if _, err := s.Add(ctx, "a", publicKey(t, entity(t, "b", 0))); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("taken alias: %v", err)
	}
	_, err = s.Add(ctx, " ", text)
	wantInvalid(t, err, "An alias is required", "")
	_, err = s.Add(ctx, "c", "nope")
	wantInvalid(t, err, "Invalid public key", "")

	s.rand = iotest.ErrReader(errors.New("no entropy"))
	if _, err := s.Add(ctx, "d", text); err == nil || errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("failed randomness: %v", err)
	}
}

func TestUnitServiceEnsure(t *testing.T) {
	ctx := context.Background()
	s, _ := service(t)
	text := publicKey(t, entity(t, "edge", 0))
	first, added, err := s.Ensure(ctx, "edge", text)
	if err != nil || !added {
		t.Fatalf("first Ensure: %v %v", added, err)
	}
	again, added, err := s.Ensure(ctx, "edge", text)
	if err != nil || added || again != first {
		t.Fatalf("repeat Ensure = %+v %v %v", again, added, err)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %d rows, %v", len(list), err)
	}
	if _, _, err := s.Ensure(ctx, "edge", publicKey(t, entity(t, "other", 0))); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("another key: %v", err)
	}
	_, _, err = s.Ensure(ctx, "", text)
	wantInvalid(t, err, "An alias is required", "")
	_, _, err = s.Ensure(ctx, "x", "nope")
	wantInvalid(t, err, "Invalid public key", "")
}

// vanishingKeys is a key store on which the alias's key is removed between
// EnsureTrustedKey's insert and its read for the first vanish calls.
type vanishingKeys struct {
	port.KeyStore
	vanish  int
	ensures int
	listErr error
}

func (v *vanishingKeys) EnsureTrustedKey(ctx context.Context, k model.TrustedKey) (model.TrustedKey, bool, error) {
	v.ensures++
	if v.ensures <= v.vanish {
		return model.TrustedKey{}, false, fmt.Errorf("get trusted key alias %q: %w", k.Alias, kernel.ErrNotFound)
	}
	return v.KeyStore.EnsureTrustedKey(ctx, k)
}

func (v *vanishingKeys) TrustedKeys(ctx context.Context) ([]model.TrustedKey, error) {
	if v.listErr != nil {
		return nil, v.listErr
	}
	return v.KeyStore.TrustedKeys(ctx)
}

func TestUnitServiceEnsureRace(t *testing.T) {
	ctx := context.Background()
	text := publicKey(t, entity(t, "edge", 0))

	v := &vanishingKeys{KeyStore: inmem.New().Keys(), vanish: 1}
	k, added, err := New(v).Ensure(ctx, "edge", text)
	if err != nil || !added || k.Alias != "edge" || v.ensures != 2 {
		t.Fatalf("Ensure after a vanished key = %+v %v %v after %d passes", k, added, err, v.ensures)
	}

	v = &vanishingKeys{KeyStore: inmem.New().Keys(), vanish: 2}
	if _, _, err := New(v).Ensure(ctx, "edge", text); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("a vanished key on every pass: %v", err)
	}

	failure := errors.New("store down")
	v = &vanishingKeys{KeyStore: inmem.New().Keys(), listErr: failure}
	if _, err := New(v).Verify(ctx, nil, nil); !errors.Is(err, failure) {
		t.Fatalf("verify list failure: %v", err)
	}
}

// failingEnsure refuses every ensure with err.
type failingEnsure struct {
	port.KeyStore
	err error
}

func (f failingEnsure) EnsureTrustedKey(context.Context, model.TrustedKey) (model.TrustedKey, bool, error) {
	return model.TrustedKey{}, false, f.err
}

func TestUnitServiceEnsureStoreFailure(t *testing.T) {
	ctx := context.Background()
	text := publicKey(t, entity(t, "edge", 0))
	failure := errors.New("store down")
	s := New(failingEnsure{KeyStore: inmem.New().Keys(), err: failure})
	if _, _, err := s.Ensure(ctx, "edge", text); !errors.Is(err, failure) {
		t.Fatalf("ensure failure: %v", err)
	}
	s = New(inmem.New().Keys())
	s.rand = iotest.ErrReader(errors.New("no entropy"))
	if _, _, err := s.Ensure(ctx, "edge", text); err == nil || errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("failed randomness: %v", err)
	}
}

func TestUnitServiceDelete(t *testing.T) {
	ctx := context.Background()
	s, _ := service(t)
	k, err := s.Add(ctx, "a", publicKey(t, entity(t, "a", 0)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, k.Kid); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, k.Kid); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestUnitServiceVerify(t *testing.T) {
	ctx := context.Background()
	message := []byte(`{"name":"bundle","version":"1"}`)
	trustedKey := entity(t, "trusted", 0)
	expiring := entity(t, "expiring", 2*time.Hour)
	stranger := entity(t, "stranger", 0)

	s, _ := service(t)
	_, err := s.Verify(ctx, message, sign(t, trustedKey, message, created))
	wantInvalid(t, err, "No trusted OpenPGP key", "")

	rsaText, _ := rsaPublicKey(t)
	if _, err := s.Add(ctx, "rsa", rsaText); err != nil {
		t.Fatal(err)
	}
	_, err = s.Verify(ctx, message, sign(t, trustedKey, message, created))
	wantInvalid(t, err, "No trusted OpenPGP key", "")

	want, err := s.Add(ctx, "trusted", publicKey(t, trustedKey))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, "expiring", publicKey(t, expiring)); err != nil {
		t.Fatal(err)
	}
	good := sign(t, trustedKey, message, created.Add(time.Minute))
	if got, err := s.Verify(ctx, message, good); err != nil || got != want {
		t.Fatalf("Verify = %+v, %v; want %+v", got, err, want)
	}

	altered := append(bytes.Clone(message), ' ')
	_, err = s.Verify(ctx, altered, good)
	wantInvalid(t, err, "does not verify", "")

	_, err = s.Verify(ctx, message, sign(t, stranger, message, created.Add(time.Minute)))
	wantInvalid(t, err, "not made by a trusted key", "")

	expired := sign(t, expiring, message, created.Add(time.Minute))
	s.now = func() time.Time { return created.Add(3 * time.Hour) }
	_, err = s.Verify(ctx, message, expired)
	wantInvalid(t, err, "The signing key has expired", "")

	_, err = s.Verify(ctx, message, []byte("not a signature"))
	wantInvalid(t, err, "does not verify", "not a signature")
}

// TestUnitServiceVerifyReasons: an expired signature and a revoked key are
// named, and a stored key that no longer parses trusts nothing instead of
// failing every verification.
func TestUnitServiceVerifyReasons(t *testing.T) {
	ctx := context.Background()
	message := []byte("manifest")
	s, keys := service(t)
	if err := keys.CreateTrustedKey(ctx, model.TrustedKey{
		Kid: "broken", Alias: "broken",
		PublicKey: "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nAAAA\n-----END PGP PUBLIC KEY BLOCK-----\n",
	}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Verify(ctx, message, nil)
	wantInvalid(t, err, "No trusted OpenPGP key", "")

	signer := entity(t, "signer", 0)
	if _, err := s.Add(ctx, "signer", publicKey(t, signer)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&out, signer, bytes.NewReader(message), &packet.Config{
		Time: func() time.Time { return created }, SigLifetimeSecs: 60,
	}); err != nil {
		t.Fatal(err)
	}
	_, err = s.Verify(ctx, message, out.Bytes())
	wantInvalid(t, err, "The signature has expired", "")

	revoked := entity(t, "revoked", 0)
	signature := sign(t, revoked, message, created.Add(time.Minute))
	if err := revoked.RevokeKey(packet.KeyCompromised, "", &packet.Config{
		Time: func() time.Time { return created.Add(2 * time.Minute) },
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, "revoked", publicKey(t, revoked)); err != nil {
		t.Fatal(err)
	}
	_, err = s.Verify(ctx, message, signature)
	wantInvalid(t, err, "revoked", "")
}

// TestUnitParseCertificate: an RSA certificate is public material but is not
// a public key, so it is refused with the list of what is accepted.
func TestUnitParseCertificate(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: created, NotAfter: created.Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = parse(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	wantInvalid(t, err, "must be an OpenPGP public key, or one PEM public key that is RSA, ECDSA on P-256", "")
	if got := (Invalid{Reason: "why"}).Error(); got != "why" {
		t.Fatalf("Error() = %q", got)
	}
}
