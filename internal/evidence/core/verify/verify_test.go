package verify_test

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// keys is the trusted keys by alias. A nil public key is a stored key that
// verifies nothing, as an OpenPGP key's is.
type keys map[string]crypto.PublicKey

func (k keys) ByAlias(_ context.Context, alias string) (accessapi.TrustedKey, crypto.PublicKey, error) {
	if alias == "broken" {
		return accessapi.TrustedKey{}, nil, errBoom
	}
	pub, ok := k[alias]
	if !ok {
		return accessapi.TrustedKey{}, nil, kernel.ErrNotFound
	}
	return accessapi.TrustedKey{Alias: alias, Fingerprint: "fp-" + alias}, pub, nil
}

var (
	errBoom = errors.New("boom")
	decided = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
)

func TestUnitJudgeEnvelope(t *testing.T) {
	ctx := t.Context()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	env := attest.Envelope{PayloadType: attest.PayloadType, Payload: []byte(`{"_type":"statement"}`)}
	pae := attest.PAE(env.PayloadType, env.Payload)
	good := ed25519.Sign(priv, pae)
	sum := sha256.Sum256(pae)
	pss, err := rsa.SignPSS(rand.Reader, rsaKey, crypto.SHA256, sum[:], nil)
	if err != nil {
		t.Fatal(err)
	}
	judge := verify.Judge{Keys: keys{
		"signer": pub, "other": otherPub, "pgp": nil, "rsa": &rsaKey.PublicKey,
		// An alias that itself ends in the RSA-PSS suffix is found whole.
		"odd;PS256": pub,
	}}
	sig := func(keyID string) attest.Signature { return attest.Signature{KeyID: keyID, Sig: good} }
	verified := func(alias, fingerprint string) evidenceapi.Verdict {
		return evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, KeyAlias: alias, KeyFingerprint: fingerprint, DecidedAt: decided,
		}
	}
	failed := func(result evidenceapi.SignatureResult, alias string, reason evidenceapi.Reason) evidenceapi.Verdict {
		return evidenceapi.Verdict{Signature: result, KeyAlias: alias, Reason: reason, DecidedAt: decided}
	}
	const (
		unchecked = evidenceapi.SignatureUnchecked
		invalid   = evidenceapi.SignatureInvalid
	)
	for _, tc := range []struct {
		name string
		sigs []attest.Signature
		want evidenceapi.Verdict
	}{
		{"a trusted key", []attest.Signature{sig("signer")}, verified("signer", "fp-signer")},
		{"no key id", []attest.Signature{sig("")}, failed(unchecked, "", evidenceapi.ReasonNoKeyID)},
		{"an unknown alias", []attest.Signature{sig("nobody")}, failed(unchecked, "nobody", evidenceapi.ReasonUnknownKey)},
		{"an alias in another case", []attest.Signature{sig("Signer")}, failed(unchecked, "Signer", evidenceapi.ReasonUnknownKey)},
		{"a key that verifies nothing", []attest.Signature{sig("pgp")}, failed(unchecked, "pgp", evidenceapi.ReasonUnsupportedKey)},
		{"a key that does not match", []attest.Signature{sig("other")}, failed(invalid, "other", evidenceapi.ReasonSignatureMismatch)},
		{
			"an RSA-PSS key id",
			[]attest.Signature{{KeyID: "rsa;PS256", Sig: pss}},
			verified("rsa;PS256", "fp-rsa"),
		},
		{"an alias that ends in the suffix", []attest.Signature{sig("odd;PS256")}, verified("odd;PS256", "fp-odd;PS256")},
		{"the suffix alone", []attest.Signature{sig(";PS256")}, failed(unchecked, ";PS256", evidenceapi.ReasonUnknownKey)},
		{
			"an unknown alias with the suffix",
			[]attest.Signature{sig("nobody;PS256")},
			failed(unchecked, "nobody;PS256", evidenceapi.ReasonUnknownKey),
		},
		{
			"the furthest failure wins",
			[]attest.Signature{sig(""), sig("nobody"), sig("pgp"), sig("other")},
			failed(invalid, "other", evidenceapi.ReasonSignatureMismatch),
		},
		{
			"the furthest failure wins, in any order",
			[]attest.Signature{sig("other"), sig("pgp"), sig("nobody"), sig("")},
			failed(invalid, "other", evidenceapi.ReasonSignatureMismatch),
		},
		{
			"an unsupported key before an unknown one",
			[]attest.Signature{sig("nobody"), sig(""), sig("pgp")},
			failed(unchecked, "pgp", evidenceapi.ReasonUnsupportedKey),
		},
		{
			"an unknown key before none",
			[]attest.Signature{sig(""), sig("nobody")},
			failed(unchecked, "nobody", evidenceapi.ReasonUnknownKey),
		},
		{
			"the first of two equal failures",
			[]attest.Signature{sig("first"), sig("second")},
			failed(unchecked, "first", evidenceapi.ReasonUnknownKey),
		},
		{
			"one verifying signature is enough, last",
			[]attest.Signature{sig("other"), sig("nobody"), sig("signer")},
			verified("signer", "fp-signer"),
		},
		{
			"one verifying signature is enough, first",
			[]attest.Signature{sig("signer"), sig("other")},
			verified("signer", "fp-signer"),
		},
	} {
		env.Signatures = tc.sigs
		got, err := judge.Envelope(ctx, env, decided)
		if err != nil || got != tc.want {
			t.Errorf("%s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
		if got.Verified() != (tc.want.Reason == "") {
			t.Errorf("%s: Verified() = %v", tc.name, got.Verified())
		}
	}

	// Without trusted keys every key id is unknown.
	env.Signatures = []attest.Signature{sig("signer")}
	got, err := verify.Judge{}.Envelope(ctx, env, decided)
	if want := failed(unchecked, "signer", evidenceapi.ReasonUnknownKey); err != nil || got != want {
		t.Errorf("no keys: %+v, %v; want %+v", got, err, want)
	}
}

// TestUnitJudgeKeysFailure: a failure to read the trusted keys is an error,
// never a verdict, so a store fault cannot be stored as "unknown key".
func TestUnitJudgeKeysFailure(t *testing.T) {
	env := attest.Envelope{
		PayloadType: attest.PayloadType, Payload: []byte("{}"),
		Signatures: []attest.Signature{{KeyID: "nobody", Sig: []byte("x")}, {KeyID: "broken", Sig: []byte("x")}},
	}
	got, err := verify.Judge{Keys: keys{}}.Envelope(t.Context(), env, decided)
	if !errors.Is(err, errBoom) || got != (evidenceapi.Verdict{}) {
		t.Errorf("verdict %+v, error %v; want no verdict and the store's error", got, err)
	}
}

func TestUnitUnchecked(t *testing.T) {
	got := verify.Unchecked("hint", decided)
	want := evidenceapi.Verdict{
		Signature: evidenceapi.SignatureUnchecked, KeyAlias: "hint",
		Reason: evidenceapi.ReasonBundleUnchecked, DecidedAt: decided,
	}
	if got != want || got.Verified() {
		t.Errorf("Unchecked = %+v, verified %v; want %+v, not verified", got, got.Verified(), want)
	}
}
