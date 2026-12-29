package verify

import (
	"context"
	"crypto"
	"errors"
	"fmt"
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

// Judge decides verdicts against the trusted keys. A nil Keys is a server
// with no trusted keys: every keyid is unknown.
type Judge struct {
	Keys Keys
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

// Unchecked is the verdict of a Sigstore bundle, which nothing judges until
// signer rules exist (SIG-04, #2768). alias is the bundle's key hint, empty
// for one that carries a certificate.
func Unchecked(alias string, at time.Time) evidenceapi.Verdict {
	return evidenceapi.Verdict{
		Signature: evidenceapi.SignatureUnchecked, KeyAlias: alias,
		Reason: evidenceapi.ReasonBundleUnchecked, DecidedAt: at,
	}
}
