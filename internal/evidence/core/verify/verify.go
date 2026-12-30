package verify

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// pssSuffix is what an RSA-PSS signature appends to the alias in its keyid
// (research 46, "Keys and algorithms").
const pssSuffix = ";PS256"

// Keys finds a trusted key by its alias: accessapi.TrustedKeys.ByAlias.
type Keys interface {
	ByAlias(ctx context.Context, alias string) (accessapi.TrustedKey, crypto.PublicKey, error)
}

// Judge decides verdicts against what the administrator trusts: the trusted
// keys, and for a certificate-signed bundle the trust roots and the signer
// rules. The zero Judge trusts nothing.
type Judge struct {
	// Keys are the trusted keys. Nil is a server with none: every keyid is
	// unknown.
	Keys Keys
	// Roots are the trust roots of evidence.trusted_root_file. Nil is no
	// file configured, which is recorded as its own reason: no bundle was
	// checked, so none is called invalid.
	Roots *attest.Roots
	// Signers are the rules of evidence.trusted_signers.
	Signers Signers
}

// rank orders the reasons by how far a signature came: the higher, the
// further.
var rank = map[evidenceapi.Reason]int{
	evidenceapi.ReasonNoKeyID:           1,
	evidenceapi.ReasonUnknownKey:        2,
	evidenceapi.ReasonUnsupportedKey:    3,
	evidenceapi.ReasonSignatureMismatch: 4,
}

// Envelope judges e's signatures at the time at.
func (j Judge) Envelope(ctx context.Context, e attest.Envelope, at time.Time) (evidenceapi.Verdict, error) {
	var best evidenceapi.Verdict
	for _, sig := range e.Signatures {
		reason, fingerprint, err := j.signature(ctx, e, sig)
		switch {
		case err != nil:
			return evidenceapi.Verdict{}, err
		case reason == "":
			return evidenceapi.Verdict{
				Signature: evidenceapi.SignatureValid, KeyAlias: sig.KeyID, KeyFingerprint: fingerprint, DecidedAt: at,
			}, nil
		case rank[reason] > rank[best.Reason]:
			best = evidenceapi.Verdict{Signature: resultOf(reason), KeyAlias: sig.KeyID, Reason: reason, DecidedAt: at}
		}
	}
	return best, nil
}

// resultOf is the signature result a reason is stored with: only a
// signature checked against a key is invalid; the others were never checked.
func resultOf(reason evidenceapi.Reason) evidenceapi.SignatureResult {
	if reason == evidenceapi.ReasonSignatureMismatch {
		return evidenceapi.SignatureInvalid
	}
	return evidenceapi.SignatureUnchecked
}

// signature judges one signature: an empty reason and the key's
// fingerprint when it verifies.
func (j Judge) signature(ctx context.Context, e attest.Envelope, sig attest.Signature) (evidenceapi.Reason, string, error) {
	if sig.KeyID == "" {
		return evidenceapi.ReasonNoKeyID, "", nil
	}
	trusted, key, err := j.key(ctx, sig.KeyID)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return evidenceapi.ReasonUnknownKey, "", nil
	case err != nil:
		return "", "", fmt.Errorf("trusted key of a signature: %w", err)
	}
	switch err := e.Check(sig, key); {
	case err == nil:
		return "", trusted.Fingerprint, nil
	case errors.Is(err, attest.ErrUnsupportedKey):
		return evidenceapi.ReasonUnsupportedKey, "", nil
	default:
		return evidenceapi.ReasonSignatureMismatch, "", nil
	}
}

// key finds the trusted key keyid names: the key under that alias, or, for
// an RSA-PSS keyid, the key under the alias before the suffix.
func (j Judge) key(ctx context.Context, keyid string) (accessapi.TrustedKey, crypto.PublicKey, error) {
	if j.Keys == nil {
		return accessapi.TrustedKey{}, nil, kernel.ErrNotFound
	}
	trusted, key, err := j.Keys.ByAlias(ctx, keyid)
	if alias, pss := strings.CutSuffix(keyid, pssSuffix); pss && alias != "" && errors.Is(err, kernel.ErrNotFound) {
		trusted, key, err = j.Keys.ByAlias(ctx, alias)
	}
	return trusted, key, err //nolint:wrapcheck // the caller names what was asked
}

// Bundle judges a Sigstore bundle. at is the time recorded as DecidedAt and
// plays no part in the checks: a certificate is judged at its proven
// signing time (attest.Roots.Verify).
//
// A bundle signed with a key is judged as an envelope whose one signature
// names the bundle's hint: the hint is all such a bundle says of its key,
// and the keyid inside its envelope is not read [I].
//
// A bundle with a certificate is verified only when the roots vouch for it
// and a signer rule matches the identity in the certificate. Issuer, subject
// and root digest are recorded whenever the certificate was verified, and
// left empty otherwise: an unverified certificate proves nothing about its
// signer.
func (j Judge) Bundle(ctx context.Context, b attest.Bundle, at time.Time) (evidenceapi.Verdict, error) {
	if hint := b.KeyHint(); hint != "" {
		env := b.Envelope()
		// A copy: the bundle keeps the envelope the client sent.
		env.Signatures = slices.Clone(env.Signatures)
		for i := range env.Signatures {
			env.Signatures[i].KeyID = hint
		}
		return j.Envelope(ctx, env, at)
	}
	if j.Roots == nil {
		return evidenceapi.Verdict{
			Signature: evidenceapi.SignatureUnchecked, Reason: evidenceapi.ReasonNoTrustRoot, DecidedAt: at,
		}, nil
	}
	signer, err := j.Roots.Verify(b)
	switch {
	case errors.Is(err, attest.ErrSignature):
		return evidenceapi.Verdict{
			Signature: evidenceapi.SignatureInvalid, Reason: evidenceapi.ReasonSignatureMismatch, DecidedAt: at,
		}, nil
	case err != nil:
		// Verify has no other outcome than these two and a signer, so
		// whatever else it may one day return is not trusted either.
		return evidenceapi.Verdict{
			Signature: evidenceapi.SignatureInvalid, Reason: evidenceapi.ReasonCertificateUntrusted, DecidedAt: at,
		}, nil
	}
	v := evidenceapi.Verdict{
		Signature:         evidenceapi.SignatureValid,
		CertificateIssuer: signer.Issuer, CertificateSubject: signer.Subject, TrustRootDigest: signer.RootDigest,
		DecidedAt: at,
	}
	rule, trusted := j.Signers.Match(signer.Issuer, signer.Subject)
	if !trusted {
		v.Reason = evidenceapi.ReasonSignerNotTrusted
		return v, nil
	}
	v.SignerRule = rule
	return v, nil
}
