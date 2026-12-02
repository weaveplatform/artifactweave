package signing

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/eddsa"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/go-jose/go-jose/v4"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// pgpKey is a generated OpenPGP key: its armoured halves, the private half
// locked with passphrase when one is given, and the entity for checks.
type pgpKey struct {
	public, private, passphrase string
	entity                      *openpgp.Entity
}

// key is the access contract's view of k under alias, with the stored
// passphrase.
func (k pgpKey) key(alias string) accessapi.BundleSigningKey {
	return accessapi.BundleSigningKey{Alias: alias, PublicKey: k.public, PrivateKey: k.private, Passphrase: k.passphrase}
}

func newPGPKey(t testing.TB, algo packet.PublicKeyAlgorithm, passphrase string) pgpKey {
	t.Helper()
	cfg := &packet.Config{Algorithm: algo, RSABits: 2048}
	if algo == packet.PubKeyAlgoECDSA {
		cfg.Curve = packet.CurveNistP256
	}
	e, err := openpgp.NewEntity("bundle signer", "", "signer@example.invalid", cfg)
	must(t, err)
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
	public := pub.String()
	// The entity used for checks is read back from the public armour, so
	// it holds no unlocked private material.
	ring, err := openpgp.ReadArmoredKeyRing(&pub)
	must(t, err)
	return pgpKey{public: public, private: priv.String(), passphrase: passphrase, entity: ring[0]}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// RSA generation takes most of a second under the race detector, so the
// tests share two RSA keys.
var (
	rsaOnce     sync.Once
	rsaLocked   pgpKey // locked with "correct horse"
	rsaUnlocked pgpKey
)

func rsaKeys(t *testing.T) (pgpKey, pgpKey) {
	t.Helper()
	rsaOnce.Do(func() {
		rsaLocked = newPGPKey(t, packet.PubKeyAlgoRSA, "correct horse")
		rsaUnlocked = newPGPKey(t, packet.PubKeyAlgoRSA, "")
	})
	return rsaLocked, rsaUnlocked
}

func fixtureBundle() (model.ReleaseBundle, []model.BundleArtifact) {
	b := model.ReleaseBundle{Name: "app", Version: "1.0", Description: "not in the manifest"}
	arts := []model.BundleArtifact{
		{
			SourcePath: "libs-release/b/b.jar", TargetPath: "prod/b/b.jar",
			Checksums: kernel.Checksums{SHA256: "bbbb", SHA1: "not in the manifest"},
			Props: []model.PropertyValues{
				{Key: "z", Values: []string{"2", "1"}},
				{Key: "a&b", Values: []string{"<x>"}},
			},
		},
		{SourcePath: "libs-release/a/a.jar", TargetPath: "prod/a/a.jar", Checksums: kernel.Checksums{SHA256: "aaaa"}},
	}
	return b, arts
}

// goldenManifest pins Canonical's bytes for fixtureBundle: a change to the
// byte form changes every signature edges hold, so it must be deliberate.
const goldenManifest = `{"artifacts":[` +
	`{"checksum":"aaaa","props":[],"source_repo_path":"libs-release/a/a.jar","target_repo_path":"prod/a/a.jar"},` +
	`{"checksum":"bbbb","props":[{"key":"a&b","values":["<x>"]},{"key":"z","values":["1","2"]}],` +
	`"source_repo_path":"libs-release/b/b.jar","target_repo_path":"prod/b/b.jar"}],` +
	`"name":"app","version":"1.0"}`

// TestUnitCanonicalManifest: Canonical writes the golden bytes, the same
// for the bundle in any input order, without changing its input; Digest is
// their SHA-256 in lower-case hex.
func TestUnitCanonicalManifest(t *testing.T) {
	b, arts := fixtureBundle()
	got := Canonical(b, arts)
	if string(got) != goldenManifest {
		t.Fatalf("Canonical =\n%s\nwant\n%s", got, goldenManifest)
	}
	if arts[0].Props[0].Key != "z" || arts[0].Props[0].Values[0] != "2" {
		t.Fatalf("Canonical sorted its input: %+v", arts[0].Props)
	}
	reordered := []model.BundleArtifact{arts[1], arts[0]}
	reordered[1].Props = []model.PropertyValues{
		{Key: "a&b", Values: []string{"<x>"}}, {Key: "z", Values: []string{"1", "2"}},
	}
	if again := Canonical(b, reordered); !bytes.Equal(again, got) {
		t.Fatalf("reordered input gives\n%s", again)
	}
	sum := sha256.Sum256([]byte(goldenManifest))
	if d := Digest(got); d != hex.EncodeToString(sum[:]) || d != strings.ToLower(d) || len(d) != 64 {
		t.Fatalf("Digest = %q", d)
	}
	if empty := Canonical(model.ReleaseBundle{Name: "n", Version: "v"}, nil); string(empty) !=
		`{"artifacts":[],"name":"n","version":"v"}` {
		t.Fatalf("empty manifest = %s", empty)
	}
}

// fakeVerifier verifies against one armoured public key, as TrustedKeys
// does against its store.
type fakeVerifier struct{ calls int }

func (f *fakeVerifier) Verify(context.Context, []byte, []byte) (accessapi.TrustedKey, error) {
	f.calls++
	return accessapi.TrustedKey{}, errors.New("not reached")
}

// TestUnitSignAndCheck: a manifest Sign signs verifies through Check
// against access's trusted keys holding the public half, and is refused for
// altered bytes, a set holding only another key, no trusted key, no
// verifier and no signature, each matching kernel.ErrInvalid.
func TestUnitSignAndCheck(t *testing.T) {
	locked, unlocked := rsaKeys(t)
	ctx := t.Context()
	b, arts := fixtureBundle()
	canonical := Canonical(b, arts)
	signature, err := Sign(canonical, locked.key("signer"), "")
	must(t, err)
	if !bytes.HasPrefix(signature, []byte("-----BEGIN PGP SIGNATURE-----")) {
		t.Fatalf("signature is not armoured: %.40s", signature)
	}

	trusted := accesstest.New(t).API().TrustedKeys
	if _, err := Check(ctx, trusted, canonical, signature); !errors.Is(err, kernel.ErrInvalid) ||
		strings.HasPrefix(err.Error(), kernel.ErrInvalid.Error()) {
		t.Fatalf("Check with no trusted key = %v", err)
	}
	_, err = trusted.Add(ctx, "other", unlocked.public)
	must(t, err)
	if _, err := Check(ctx, trusted, canonical, signature); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Check against another key = %v", err)
	}
	_, err = trusted.Add(ctx, "edge-copy", locked.public)
	must(t, err)
	k, err := Check(ctx, trusted, canonical, signature)
	if err != nil || k.Alias != "edge-copy" {
		t.Fatalf("Check = %+v, %v", k, err)
	}
	altered := bytes.Replace(canonical, []byte("aaaa"), []byte("aaab"), 1)
	if _, err := Check(ctx, trusted, altered, signature); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Check of altered bytes = %v", err)
	}
	if _, err := Check(ctx, nil, canonical, signature); !errors.Is(err, kernel.ErrInvalid) ||
		err.Error() != reasonNoTrustedKeys {
		t.Fatalf("Check without a verifier = %v", err)
	}
	v := &fakeVerifier{}
	if _, err := Check(ctx, v, canonical, []byte(" \n")); !errors.Is(err, kernel.ErrInvalid) ||
		err.Error() != reasonNotSigned || v.calls != 0 {
		t.Fatalf("Check without a signature = %v after %d calls", err, v.calls)
	}
	if _, err := Check(ctx, v, canonical, signature); err == nil || errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Check passes a verifier's failure through: %v", err)
	}
}

// TestUnitSignPassphrase: a non-empty X-GPG-PASSPHRASE wins over the stored
// passphrase, which is used without one. A passphrase that does not unlock
// the key, a key without a private half and one that does not parse are
// refused as kernel.ErrInvalid, and no error carries the passphrase or the
// private armour.
func TestUnitSignPassphrase(t *testing.T) {
	locked, unlocked := rsaKeys(t)
	canonical := []byte(goldenManifest)
	verify := func(t *testing.T, signature []byte) {
		t.Helper()
		_, err := openpgp.CheckArmoredDetachedSignature(openpgp.EntityList{locked.entity},
			bytes.NewReader(canonical), bytes.NewReader(signature), nil)
		must(t, err)
	}

	stored := locked.key("signer")
	sig, err := Sign(canonical, stored, "")
	must(t, err)
	verify(t, sig)

	wrongStored := stored
	wrongStored.Passphrase = "stale stored secret"
	sig, err = Sign(canonical, wrongStored, "correct horse")
	must(t, err)
	verify(t, sig)

	for name, tc := range map[string]struct {
		key        accessapi.BundleSigningKey
		passphrase string
		reason     string
	}{
		"wrong header over the right stored": {stored, "wrong header secret", reasonWrongPassword},
		"wrong stored and no header":         {wrongStored, "", reasonWrongPassword},
		"no private key":                     {accessapi.BundleSigningKey{PublicKey: locked.public}, "", reasonNoPrivateKey},
		"unreadable private key": {
			accessapi.BundleSigningKey{PrivateKey: "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\nnot a key"},
			"", reasonKeyUnreadable,
		},
	} {
		t.Run(name, func(t *testing.T) {
			sig, err := Sign(canonical, tc.key, tc.passphrase)
			if !errors.Is(err, kernel.ErrInvalid) || err.Error() != tc.reason || sig != nil {
				t.Fatalf("Sign = %d bytes, %v", len(sig), err)
			}
			for _, secret := range []string{"wrong header secret", "stale stored secret", "correct horse", locked.private} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error %q carries a secret", err)
				}
			}
		})
	}

	// A key stored without a passphrase signs whatever header is sent.
	sig, err = Sign(canonical, unlocked.key("open"), "ignored")
	must(t, err)
	_, err = openpgp.CheckArmoredDetachedSignature(openpgp.EntityList{unlocked.entity},
		bytes.NewReader(canonical), bytes.NewReader(sig), nil)
	must(t, err)
}

// TestUnitSignJWS: an RSA key signs RS256 and an Ed25519 key EdDSA, kid the
// alias; the compact JWS verifies with the key's public half and carries
// the claims, its signature claim a detached signature over the manifest
// when none was given and the caller's otherwise. Another algorithm and a
// wrong passphrase are refused.
func TestUnitSignJWS(t *testing.T) {
	locked, _ := rsaKeys(t)
	edKey := newPGPKey(t, packet.PubKeyAlgoEdDSA, "ed secret")
	canonical := []byte(goldenManifest)
	claims := JWSClaims{
		ID: "1", Name: "app", Version: "1.0", Created: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
		Description: "d", ReleaseNotes: model.ReleaseNotes{Syntax: "plain_text", Content: "n"}, Type: "SOURCE",
		Artifacts: []JWSArtifact{{RepoPath: "prod/a/a.jar", Checksum: "aaaa"}},
	}
	for name, tc := range map[string]struct {
		key    pgpKey
		alg    jose.SignatureAlgorithm
		public any
	}{
		"RSA":     {locked, jose.RS256, locked.entity.PrimaryKey.PublicKey.(*rsa.PublicKey)},
		"Ed25519": {edKey, jose.EdDSA, ed25519.PublicKey(edKey.entity.PrimaryKey.PublicKey.(*eddsa.PublicKey).X)},
	} {
		t.Run(name, func(t *testing.T) {
			public := tc.public
			compact, err := SignJWS(canonical, claims, tc.key.key("rb-key"), "")
			must(t, err)
			obj, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{tc.alg})
			must(t, err)
			h := obj.Signatures[0].Header
			if h.KeyID != "rb-key" || h.Algorithm != string(tc.alg) {
				t.Fatalf("header = kid %q, alg %q", h.KeyID, h.Algorithm)
			}
			payload, err := obj.Verify(public)
			must(t, err)
			var got JWSClaims
			must(t, json.Unmarshal(payload, &got))
			if got.Name != "app" || !got.Created.Equal(claims.Created) || got.Artifacts[0] != claims.Artifacts[0] ||
				got.ReleaseNotes != claims.ReleaseNotes || got.Type != "SOURCE" {
				t.Fatalf("claims = %+v", got)
			}
			_, err = openpgp.CheckArmoredDetachedSignature(openpgp.EntityList{tc.key.entity},
				bytes.NewReader(canonical), strings.NewReader(got.Signature), nil)
			must(t, err)
		})
	}

	given := claims
	given.Signature, given.Artifacts = "given signature", nil
	compact, err := SignJWS(canonical, given, locked.key("rb-key"), "")
	must(t, err)
	obj, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{jose.RS256})
	must(t, err)
	payload := obj.UnsafePayloadWithoutVerification()
	if !bytes.Contains(payload, []byte(`"signature":"given signature"`)) ||
		!bytes.Contains(payload, []byte(`"artifacts":[]`)) {
		t.Fatalf("payload = %s", payload)
	}

	ecdsaKey := newPGPKey(t, packet.PubKeyAlgoECDSA, "")
	if _, err := SignJWS(canonical, claims, ecdsaKey.key("ec"), ""); !errors.Is(err, kernel.ErrInvalid) ||
		err.Error() != reasonNoJWSAlgorithm {
		t.Fatalf("ECDSA key = %v", err)
	}
	if _, err := SignJWS(canonical, claims, locked.key("rb-key"), "wrong"); !errors.Is(err, kernel.ErrInvalid) ||
		strings.Contains(err.Error(), "wrong") {
		t.Fatalf("wrong passphrase = %v", err)
	}
}

// TestUnitJWSKeyEd25519V6: a key in the v6 Ed25519 encoding signs EdDSA,
// as the legacy EdDSA encoding does.
func TestUnitJWSKeyEd25519V6(t *testing.T) {
	e, err := openpgp.NewEntity("v6", "", "v6@example.invalid",
		&packet.Config{Algorithm: packet.PubKeyAlgoEd25519, V6Keys: true})
	must(t, err)
	alg, signer, err := jwsKey(e.PrivateKey.PrivateKey)
	if err != nil || alg != jose.EdDSA {
		t.Fatalf("jwsKey = %q, %v", alg, err)
	}
	if _, ok := signer.(ed25519.PrivateKey); !ok {
		t.Fatalf("signer is %T", signer)
	}
}
