package bundlev2

import (
	"context"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// scriptedTrust answers ByAlias and Verify as a test scripts them, and as
// the real trusted keys otherwise.
type scriptedTrust struct {
	accessapi.TrustedKeys
	byAlias func(alias string) (accessapi.TrustedKey, crypto.PublicKey, error)
	verify  error
}

func (s scriptedTrust) ByAlias(ctx context.Context, alias string) (accessapi.TrustedKey, crypto.PublicKey, error) {
	if s.byAlias != nil {
		return s.byAlias(alias)
	}
	return s.TrustedKeys.ByAlias(ctx, alias) //nolint:wrapcheck // the fake passes the store's answer on
}

func (s scriptedTrust) Verify(ctx context.Context, message, signature []byte) (accessapi.TrustedKey, error) {
	if s.verify != nil {
		return accessapi.TrustedKey{}, s.verify
	}
	return s.TrustedKeys.Verify(ctx, message, signature) //nolint:wrapcheck // as above
}

// reseal returns sealed with change applied to its decoded form.
func reseal(t *testing.T, sealed []byte, change func(*envelope)) []byte {
	t.Helper()
	var env envelope
	must(t, json.Unmarshal(sealed, &env))
	change(&env)
	out, err := json.Marshal(env)
	must(t, err)
	return out
}

// TestUnitBundleV2VerifyEnvelope: Verify returns the key name and the
// statement for an envelope Seal made with an RSA and with a GPG pair whose
// public key is trusted under the pair's name, and refuses everything
// else: an untrusted keyid, a signature by another trusted key, a changed
// payload or payloadType, no signature or two, and a trusted key of
// another type or of none. No refusal echoes the signature.
func TestUnitBundleV2VerifyEnvelope(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	trusted := w.api.TrustedKeys
	st := fixtureStatement()
	payload := encoded(t, st)

	first, other := rsaKeys(t)
	w.store(t, rsaPair(t, "release-rsa", first))
	w.store(t, rsaPair(t, "other-rsa", other))
	gpg := w.store(t, gpgPair(t, "release-gpg", fixturePassphrase, nil))
	otherGPG := w.store(t, gpgPair(t, "other-gpg", "", nil))
	for alias, public := range map[string]string{
		"release-rsa": publicPEM(t, first), "other-rsa": publicPEM(t, other),
		"release-gpg": gpg.PublicKey, "other-gpg": otherGPG.PublicKey,
	} {
		if _, err := trusted.Add(ctx, alias, public); err != nil {
			t.Fatalf("trust %s: %v", alias, err)
		}
	}
	seal := func(name string) []byte {
		t.Helper()
		sealed, _, err := w.signer.Seal(ctx, name, st)
		must(t, err)
		return sealed
	}
	byRSA, byOtherRSA, byGPG, byOtherGPG := seal("release-rsa"), seal("other-rsa"), seal("release-gpg"), seal("other-gpg")

	for _, name := range []string{"release-rsa", "release-gpg"} {
		t.Run("accepts "+name, func(t *testing.T) {
			keyName, statement, err := Verify(ctx, seal(name), trusted)
			if err != nil || keyName != name || string(statement) != payload {
				t.Fatalf("Verify = %q, %s, %v; want %q and the statement", keyName, statement, err, name)
			}
			parsed, err := ParseStatement(statement)
			if err != nil || parsed.Predicate.CreatedBy != "admin" {
				t.Fatalf("the verified statement does not parse: %+v, %v", parsed.Predicate, err)
			}
		})
	}

	named := func(sealed []byte, keyID string) []byte {
		return reseal(t, sealed, func(e *envelope) { e.Signatures[0].KeyID = keyID })
	}
	tampered := base64.StdEncoding.EncodeToString([]byte(strings.Replace(payload, `"createdBy":"admin"`, `"createdBy":"mallory"`, 1)))
	untyped := scriptedTrust{TrustedKeys: trusted, byAlias: func(alias string) (accessapi.TrustedKey, crypto.PublicKey, error) {
		return accessapi.TrustedKey{Kid: "k1", Alias: alias}, nil, nil
	}}
	ofType := func(keyType string) scriptedTrust {
		return scriptedTrust{TrustedKeys: trusted, byAlias: func(alias string) (accessapi.TrustedKey, crypto.PublicKey, error) {
			return accessapi.TrustedKey{Kid: "k1", Alias: alias, Type: keyType}, nil, nil
		}}
	}
	for _, tc := range []struct {
		name     string
		envelope []byte
		keys     accessapi.TrustedKeys
		reason   string
	}{
		{"an untrusted keyid", named(byRSA, "unknown"), trusted, `no trusted key is stored under "unknown"`},
		{"an untrusted keyid on a GPG signature", named(byGPG, "unknown"), trusted, `no trusted key is stored under "unknown"`},
		{"an RSA signature by another trusted key", named(byOtherRSA, "release-rsa"), trusted, "does not verify"},
		{"a GPG signature by another trusted key", named(byOtherGPG, "release-gpg"), trusted, "made by another trusted key"},
		{"an RSA signature under a GPG key's name", named(byRSA, "release-gpg"), trusted, "does not verify"},
		{"a GPG signature under an RSA key's name", named(byGPG, "release-rsa"), trusted, "does not verify"},
		{
			"a changed payload under an RSA signature",
			reseal(t, byRSA, func(e *envelope) { e.Payload = tampered }), trusted, "does not verify",
		},
		{
			"a changed payload under a GPG signature",
			reseal(t, byGPG, func(e *envelope) { e.Payload = tampered }), trusted, "does not verify",
		},
		{
			"a changed payloadType",
			reseal(t, byRSA, func(e *envelope) { e.PayloadType = "application/json" }), trusted, "payloadType",
		},
		{
			"two signatures",
			reseal(t, byRSA, func(e *envelope) { e.Signatures = append(e.Signatures, e.Signatures[0]) }), trusted,
			"2 signatures",
		},
		{"no signature", reseal(t, byRSA, func(e *envelope) { e.Signatures = nil }), trusted, "0 signatures"},
		{"a trusted key whose type is empty", byRSA, untyped, `of type "" verifies no release bundle`},
		{"a trusted key whose type is empty, under a GPG signature", byGPG, untyped, `of type "" verifies no release bundle`},
		{"a trusted key of another type", byRSA, ofType("ECDSA"), `of type "ECDSA" verifies no release bundle`},
		{"an RSA key without its public half", byRSA, ofType("RSA"), "holds no RSA public key"},
		{"what is no envelope", []byte("not json"), trusted, "not a DSSE envelope"},
		{"a payload that is not base64", reseal(t, byRSA, func(e *envelope) { e.Payload = "%%%" }), trusted, "payload is not base64"},
		{"an empty payload", reseal(t, byRSA, func(e *envelope) { e.Payload = "" }), trusted, "payload is not base64"},
		{
			"a signature that is not base64",
			reseal(t, byRSA, func(e *envelope) { e.Signatures[0].Sig = "%%%" }), trusted, "signature is not base64",
		},
		{
			"a GPG check that is refused",
			byGPG,
			scriptedTrust{TrustedKeys: trusted, verify: kernel.ErrInvalid},
			"does not verify",
		},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			keyName, statement, err := Verify(ctx, tc.envelope, tc.keys)
			if !errors.Is(err, kernel.ErrInvalid) || keyName != "" || statement != nil {
				t.Fatalf("Verify = %q, %s, %v; want kernel.ErrInvalid alone", keyName, statement, err)
			}
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("the refusal %q does not say %q", err, tc.reason)
			}
			var env envelope
			if json.Unmarshal(tc.envelope, &env) == nil {
				for _, s := range env.Signatures {
					if len(s.Sig) > 8 && strings.Contains(err.Error(), s.Sig) {
						t.Fatalf("the refusal echoes the signature: %v", err)
					}
				}
			}
			if m := holdsSecret(err.Error()); m != "" {
				t.Fatalf("the refusal holds %q: %v", m, err)
			}
		})
	}

	// A fault of the store is no verdict on the envelope.
	errStore := errors.New("the store is down")
	down := scriptedTrust{TrustedKeys: trusted, byAlias: func(string) (accessapi.TrustedKey, crypto.PublicKey, error) {
		return accessapi.TrustedKey{}, nil, errStore
	}}
	if _, _, err := Verify(ctx, byRSA, down); !errors.Is(err, errStore) || errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Verify with a failing key read = %v", err)
	}
	if _, _, err := Verify(ctx, byGPG, scriptedTrust{TrustedKeys: trusted, verify: errStore}); !errors.Is(err, errStore) ||
		errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Verify with a failing signature check = %v", err)
	}
}
