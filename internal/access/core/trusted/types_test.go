package trusted

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// pkix is pub as one PEM "PUBLIC KEY" block, with the SHA-256 of its DER,
// the fingerprint the service derives.
func pkix(t *testing.T, pub crypto.PublicKey) (text, fingerprint string) {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), hex.EncodeToString(sum[:])
}

func ecdsaKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// pemKey is one accepted PEM key: its text, type, fingerprint and the key.
type pemKey struct {
	name, text, keyType, fingerprint string
	pub                              crypto.PublicKey
}

// pemKeys returns a fresh key of every PEM type the service accepts.
func pemKeys(t *testing.T) []pemKey {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	out := []pemKey{
		{name: "RSA", keyType: "RSA", pub: &rsaKey.PublicKey},
		{name: "ECDSA P-256", keyType: "ECDSA", pub: &ecdsaKey(t, elliptic.P256()).PublicKey},
		{name: "ECDSA P-384", keyType: "ECDSA", pub: &ecdsaKey(t, elliptic.P384()).PublicKey},
		{name: "ECDSA P-521", keyType: "ECDSA", pub: &ecdsaKey(t, elliptic.P521()).PublicKey},
		{name: "Ed25519", keyType: "Ed25519", pub: edPub},
	}
	for i := range out {
		out[i].text, out[i].fingerprint = pkix(t, out[i].pub)
	}
	return out
}

// samePublic reports whether got is the key want, by the standard library's
// own comparison.
func samePublic(got, want crypto.PublicKey) bool {
	eq, ok := want.(interface{ Equal(crypto.PublicKey) bool })
	return ok && got != nil && eq.Equal(got)
}

// TestUnitTrustedKeyTypes: EC keys on the three curves and Ed25519 keys are
// stored and listed with their type and fingerprint, as RSA and OpenPGP keys
// are; the store never holds the type; every other key is refused without
// echoing it.
func TestUnitTrustedKeyTypes(t *testing.T) {
	ctx := context.Background()
	s, keys := service(t)
	want := map[string]model.TrustedKey{}
	for _, k := range pemKeys(t) {
		got, err := s.Add(ctx, k.name, k.text)
		if err != nil {
			t.Fatalf("Add %s: %v", k.name, err)
		}
		if got.Type != k.keyType || got.Fingerprint != k.fingerprint || got.PublicKey != k.text ||
			got.Alias != k.name || len(got.Kid) != 32 || got.IssuedBy != "" || !got.IssuedOn.IsZero() || !got.ValidUntil.IsZero() {
			t.Errorf("Add %s = %+v, want type %s and fingerprint %s", k.name, got, k.keyType, k.fingerprint)
		}
		want[got.Kid] = got
		again, added, err := s.Ensure(ctx, k.name, k.text)
		if err != nil || added || again != got {
			t.Errorf("Ensure %s again = %+v, %v, %v; want the stored key", k.name, again, added, err)
		}
	}
	gpg, err := s.Add(ctx, "gpg", publicKey(t, entity(t, "gpg", 0)))
	if err != nil || gpg.Type != "GPG" {
		t.Fatalf("Add OpenPGP = %+v, %v", gpg, err)
	}
	want[gpg.Kid] = gpg
	// Ensure of a new alias reports the type as Add does.
	ensured := pemKeys(t)[1]
	fresh, added, err := s.Ensure(ctx, "ensured", ensured.text)
	if err != nil || !added || fresh.Type != "ECDSA" || fresh.Fingerprint != ensured.fingerprint {
		t.Fatalf("Ensure of a new EC key = %+v, %v, %v", fresh, added, err)
	}
	want[fresh.Kid] = fresh

	list, err := s.List(ctx)
	if err != nil || len(list) != len(want) {
		t.Fatalf("List = %d keys, %v; want %d", len(list), err, len(want))
	}
	for _, got := range list {
		if got != want[got.Kid] {
			t.Errorf("List holds %+v, want %+v", got, want[got.Kid])
		}
	}
	// The type is derived, never stored.
	stored, err := keys.TrustedKeys(ctx)
	if err != nil || len(stored) != len(want) {
		t.Fatalf("stored = %d keys, %v", len(stored), err)
	}
	for _, k := range stored {
		if k.Type != "" {
			t.Errorf("the store holds type %q for %s", k.Type, k.Alias)
		}
	}

	// An armoured OpenPGP key that holds an ECDSA key stays an OpenPGP key.
	pgpECDSA, err := openpgp.NewEntity("ec", "", "ec@example.invalid", &packet.Config{
		Algorithm: packet.PubKeyAlgoECDSA, Curve: packet.CurveNistP256, Time: func() time.Time { return created },
	})
	if err != nil {
		t.Fatal(err)
	}
	armouredEC, err := s.Add(ctx, "armoured-ec", publicKey(t, pgpECDSA))
	if err != nil || armouredEC.Type != "GPG" || len(armouredEC.Fingerprint) != 40 {
		t.Fatalf("Add armoured ECDSA = %+v, %v", armouredEC, err)
	}

	// A stored key that no longer parses has no type.
	if got := typed(model.TrustedKey{PublicKey: "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n", Type: "RSA"}); got.Type != "" {
		t.Errorf("typed of a broken key = %q, want no type", got.Type)
	}

	p256 := ecdsaKey(t, elliptic.P256())
	p256Text, _ := pkix(t, &p256.PublicKey)
	sec1, err := x509.MarshalECPrivateKey(p256)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(p256)
	if err != nil {
		t.Fatal(err)
	}
	p224Text, _ := pkix(t, &ecdsaKey(t, elliptic.P224()).PublicKey)
	x25519, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x25519Text, _ := pkix(t, x25519.PublicKey())
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: created, NotAfter: created.Add(time.Hour)}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &p256.PublicKey, p256)
	if err != nil {
		t.Fatal(err)
	}
	certText := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}))
	edText := pemKeys(t)[4].text
	const accepted = "must be an OpenPGP public key, or one PEM public key that is RSA, ECDSA on P-256, P-384 or P-521, or Ed25519"
	for name, tc := range map[string]struct{ text, want string }{
		"P-224":                  {p224Text, accepted},
		"X25519":                 {x25519Text, accepted},
		"certificate":            {certText, accepted},
		"SEC 1 private key":      {string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1})), "Invalid public key"},
		"PKCS#8 private key":     {string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})), "Invalid public key"},
		"two EC blocks":          {p256Text + p256Text, "exactly one key"},
		"EC key and Ed25519":     {p256Text + edText, "exactly one key"},
		"key and certificate":    {p256Text + certText, "exactly one key"},
		"key and private key":    {p256Text + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})), "Invalid public key"},
		"trailing text":          {p256Text + "trailing\n", "Invalid public key"},
		"leading text":           {"leading\n" + p256Text, "Invalid public key"},
		"EC key in an RSA block": {strings.ReplaceAll(p256Text, "PUBLIC KEY", "RSA PUBLIC KEY"), "Invalid public key"},
		"unparseable block":      {"-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n", "Invalid public key"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Add(ctx, "refused-"+name, tc.text)
			// The second line of a block is key material.
			secret := ""
			if lines := strings.Split(tc.text, "\n"); len(lines) > 2 && !strings.HasPrefix(lines[1], "-----") {
				secret = lines[1]
			}
			wantInvalid(t, err, tc.want, secret)
			if _, _, err := s.Ensure(ctx, "refused-"+name, tc.text); !errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("Ensure = %v, want a refusal", err)
			}
			if _, _, err := s.ByAlias(ctx, "refused-"+name); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("a refused key was stored: %v", err)
			}
		})
	}
}

// TestUnitByAlias: ByAlias finds a key by its exact alias and no other
// case, returns the public key of each PEM type and none for an OpenPGP key
// or a key that no longer parses.
func TestUnitByAlias(t *testing.T) {
	ctx := context.Background()
	s, keys := service(t)
	for _, k := range pemKeys(t) {
		alias := "Signer-" + k.name
		added, err := s.Add(ctx, alias, k.text)
		if err != nil {
			t.Fatal(err)
		}
		got, pub, err := s.ByAlias(ctx, alias)
		if err != nil || got != added || got.Type != k.keyType {
			t.Errorf("ByAlias(%q) = %+v, %v; want %+v", alias, got, err, added)
		}
		if !samePublic(pub, k.pub) {
			t.Errorf("ByAlias(%q) returned public key %T %v, want the uploaded %s key", alias, pub, pub, k.name)
		}
		for _, other := range []string{strings.ToLower(alias), strings.ToUpper(alias), alias + " ", " " + alias, ""} {
			got, pub, err := s.ByAlias(ctx, other)
			if !errors.Is(err, kernel.ErrNotFound) || pub != nil || got != (model.TrustedKey{}) {
				t.Errorf("ByAlias(%q) = %+v, %v, %v; want kernel.ErrNotFound and nothing", other, got, pub, err)
			}
		}
	}

	gpg, err := s.Add(ctx, "gpg", publicKey(t, entity(t, "gpg", 0)))
	if err != nil {
		t.Fatal(err)
	}
	got, pub, err := s.ByAlias(ctx, "gpg")
	if err != nil || pub != nil || got != gpg || got.Type != "GPG" {
		t.Errorf("ByAlias of an OpenPGP key = %+v, %v, %v; want the key and no public key", got, pub, err)
	}

	// A stored key that no longer parses is returned without a type or a
	// public key, so it verifies nothing.
	broken := model.TrustedKey{
		Kid: "broken", Alias: "broken", Type: "RSA",
		PublicKey: "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n",
	}
	if err := keys.CreateTrustedKey(ctx, broken); err != nil {
		t.Fatal(err)
	}
	got, pub, err = s.ByAlias(ctx, "broken")
	if err != nil || pub != nil || got.Type != "" || got.Kid != "broken" {
		t.Errorf("ByAlias of a broken key = %+v, %v, %v; want no type and no public key", got, pub, err)
	}

	failure := errors.New("store down")
	_, pub, err = New(failingByAlias{KeyStore: keys, err: failure}).ByAlias(ctx, "gpg")
	if !errors.Is(err, failure) || pub != nil {
		t.Errorf("ByAlias on a failing store = %v, %v", pub, err)
	}
}

type failingByAlias struct {
	port.KeyStore
	err error
}

func (f failingByAlias) TrustedKeyByAlias(context.Context, string) (model.TrustedKey, error) {
	return model.TrustedKey{}, f.err
}

// TestUnitVerifyIgnoresPEMKeys: a release bundle signature is never verified
// by an EC, Ed25519 or RSA trusted key. With only such keys stored there is
// no trusted OpenPGP key; beside an OpenPGP key they change nothing; and a
// PEM key in a row that claims the GPG type still joins no ring.
func TestUnitVerifyIgnoresPEMKeys(t *testing.T) {
	ctx := context.Background()
	message := []byte(`{"name":"bundle","version":"1"}`)
	signer := entity(t, "signer", 0)
	signature := sign(t, signer, message, created.Add(time.Minute))

	s, keys := service(t)
	for _, k := range pemKeys(t) {
		if _, err := s.Add(ctx, k.name, k.text); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.Verify(ctx, message, signature)
	wantInvalid(t, err, "No trusted OpenPGP key", "")

	// A row that claims GPG but holds PEM joins no ring either.
	forged := pemKeys(t)[1]
	if err := keys.CreateTrustedKey(ctx, model.TrustedKey{Kid: "forged", Alias: "forged", Type: "GPG", PublicKey: forged.text}); err != nil {
		t.Fatal(err)
	}
	_, err = s.Verify(ctx, message, signature)
	wantInvalid(t, err, "No trusted OpenPGP key", "")

	stranger := entity(t, "stranger", 0)
	if _, err := s.Add(ctx, "stranger", publicKey(t, stranger)); err != nil {
		t.Fatal(err)
	}
	_, err = s.Verify(ctx, message, signature)
	wantInvalid(t, err, "not made by a trusted key", "")

	want, err := s.Add(ctx, "signer", publicKey(t, signer))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Verify(ctx, message, signature)
	if err != nil || got != want || got.Type != "GPG" {
		t.Fatalf("Verify = %+v, %v; want the OpenPGP key %+v", got, err, want)
	}
	_, err = s.Verify(ctx, append(bytes.Clone(message), ' '), signature)
	wantInvalid(t, err, "does not verify", "")
}
