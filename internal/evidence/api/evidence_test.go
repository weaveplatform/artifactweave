package api_test

import (
	"testing"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
)

// TestUnitVerdictVerified: evidence counts as verified only for a valid
// signature with no recorded reason that exactly one trusted party vouches
// for, a key or a signer rule. The alias the document names and the
// certificate it carries prove nothing.
func TestUnitVerdictVerified(t *testing.T) {
	reasons := []evidenceapi.Reason{
		evidenceapi.ReasonNoKeyID, evidenceapi.ReasonUnknownKey, evidenceapi.ReasonUnsupportedKey,
		evidenceapi.ReasonSignatureMismatch, evidenceapi.ReasonNoTrustRoot,
		evidenceapi.ReasonCertificateUntrusted, evidenceapi.ReasonSignerNotTrusted,
		// Stored before signer rules judged bundles (SIG-04, #2768), and
		// written by nothing since: a row that holds it stays unverified.
		"bundle_unchecked",
	}
	// The wire values are fixed by the ticket; a renamed constant would
	// change what is stored.
	names := []string{
		"no_key_id", "unknown_key", "unsupported_key", "signature_mismatch", "no_trust_root",
		"certificate_untrusted", "signer_not_trusted", "bundle_unchecked",
	}
	for i, r := range reasons {
		if string(r) != names[i] {
			t.Errorf("reason %d = %q, want %q", i, r, names[i])
		}
	}
	if evidenceapi.SignatureValid != "valid" || evidenceapi.SignatureInvalid != "invalid" ||
		evidenceapi.SignatureUnchecked != "unchecked" {
		t.Error("the signature results changed their stored values")
	}

	byKey := evidenceapi.Verdict{
		Signature: evidenceapi.SignatureValid, KeyAlias: "release", KeyFingerprint: "fp:01", DecidedAt: time.Unix(1, 0),
	}
	byRule := evidenceapi.Verdict{
		Signature: evidenceapi.SignatureValid, SignerRule: "ci", CertificateIssuer: "issuer",
		CertificateSubject: "subject", TrustRootDigest: "aa",
	}
	for name, v := range map[string]evidenceapi.Verdict{"a trusted key": byKey, "a signer rule": byRule} {
		if !v.Verified() {
			t.Errorf("%s: not verified: %+v", name, v)
		}
		for _, r := range reasons {
			with := v
			with.Reason = r
			if with.Verified() {
				t.Errorf("%s with reason %s is verified", name, r)
			}
		}
		for _, result := range []evidenceapi.SignatureResult{evidenceapi.SignatureInvalid, evidenceapi.SignatureUnchecked, ""} {
			with := v
			with.Signature = result
			if with.Verified() {
				t.Errorf("%s with signature %q is verified", name, result)
			}
		}
	}

	both := byKey
	both.SignerRule = "ci"
	for name, v := range map[string]evidenceapi.Verdict{
		"the zero verdict": {},
		"a valid signature that names neither a key nor a rule": {Signature: evidenceapi.SignatureValid},
		"a valid signature that names both":                     both,
		// What the document claims about itself is not trust.
		"only the alias the document names": {Signature: evidenceapi.SignatureValid, KeyAlias: "release"},
		"only a certificate": {
			Signature: evidenceapi.SignatureValid, CertificateIssuer: "issuer", CertificateSubject: "subject",
			TrustRootDigest: "aa",
		},
	} {
		if v.Verified() {
			t.Errorf("%s is verified: %+v", name, v)
		}
	}
	for _, r := range reasons {
		if (evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, Reason: r}).Verified() {
			t.Errorf("reason %s alone is verified", r)
		}
	}
}

// TestUnitOrderValid: the zero order and the five fields are orders; any
// other name is not, in either direction.
func TestUnitOrderValid(t *testing.T) {
	for _, f := range []evidenceapi.OrderField{
		"", evidenceapi.OrderCreatedAt, evidenceapi.OrderName, evidenceapi.OrderPredicateCategory,
		evidenceapi.OrderPredicateType, evidenceapi.OrderVerified,
	} {
		for _, ascending := range []bool{false, true} {
			if !(evidenceapi.Order{Field: f, Ascending: ascending}).Valid() {
				t.Errorf("order by %q is not valid", f)
			}
		}
	}
	// The stored spellings a cursor carries.
	if evidenceapi.OrderCreatedAt != "created_at" || evidenceapi.OrderName != "name" ||
		evidenceapi.OrderPredicateCategory != "predicate_category" ||
		evidenceapi.OrderPredicateType != "predicate_type" || evidenceapi.OrderVerified != "verified" {
		t.Error("the order fields changed their values")
	}
	for _, f := range []evidenceapi.OrderField{"id", "CREATED_AT", "created_at "} {
		if (evidenceapi.Order{Field: f}).Valid() {
			t.Errorf("order by %q is valid", f)
		}
	}
	if evidenceapi.MaxDocuments != 100 {
		t.Errorf("MaxDocuments = %d", evidenceapi.MaxDocuments)
	}
}
