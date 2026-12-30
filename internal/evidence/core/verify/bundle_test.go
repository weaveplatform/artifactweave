package verify_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest/attesttest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
)

const (
	workflowIssuer  = "https://oidc.ci.example"
	releaseWorkflow = "https://git.example/acme/app/.github/workflows/release.yml@refs/heads/main"
	workflowPattern = `https://git\.example/acme/[^/]+/\.github/workflows/.+`
)

func signers(t *testing.T, rules ...verify.SignerRule) verify.Signers {
	t.Helper()
	s, err := verify.NewSigners(rules)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func parsed(t *testing.T, raw []byte) attest.Bundle {
	t.Helper()
	b, err := attest.ParseBundle(raw)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestUnitJudgeBundle: each outcome of a certificate-signed bundle is the
// verdict of the ticket's table, only a matching signer rule makes one
// verified, and the signer's identity is recorded exactly when the
// certificate was verified.
func TestUnitJudgeBundle(t *testing.T) {
	ctx := t.Context()
	s := attesttest.NewServices()
	trusted, other := attesttest.NewAuthority("trusted", true), attesttest.NewAuthority("other", true)
	rootDoc := trusted.RootJSON(s.Log(), nil)
	roots, err := attest.LoadRoots(rootDoc)
	if err != nil {
		t.Fatal(err)
	}
	// As attest records it: of the document without surrounding white space.
	sum := sha256.Sum256(bytes.TrimSpace(rootDoc))
	digest := hex.EncodeToString(sum[:])
	rules := signers(t,
		verify.SignerRule{Name: "release-workflow", Issuer: workflowIssuer, Subject: releaseWorkflow},
		verify.SignerRule{Name: "any-workflow", Issuer: workflowIssuer, SubjectRegexp: workflowPattern},
	)
	judge := verify.Judge{Roots: roots, Signers: rules}
	from := func(a *attesttest.Authority, subject, issuer string) attesttest.Spec {
		return attesttest.Spec{From: a, Logged: true, Signer: subject, OIDCIssuer: issuer}
	}
	changed := from(trusted, releaseWorkflow, workflowIssuer)
	changed.Sent = []byte(strings.Replace(string(attesttest.Statement), "true", "null", 1))
	identified := func(issuer, subject string) evidenceapi.Verdict {
		return evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, CertificateIssuer: issuer, CertificateSubject: subject,
			TrustRootDigest: digest, DecidedAt: decided,
		}
	}
	byRule := func(rule, subject string) evidenceapi.Verdict {
		v := identified(workflowIssuer, subject)
		v.SignerRule = rule
		return v
	}
	notTrusted := func(issuer, subject string) evidenceapi.Verdict {
		v := identified(issuer, subject)
		v.Reason = evidenceapi.ReasonSignerNotTrusted
		return v
	}
	failed := func(result evidenceapi.SignatureResult, reason evidenceapi.Reason) evidenceapi.Verdict {
		return evidenceapi.Verdict{Signature: result, Reason: reason, DecidedAt: decided}
	}
	const elsewhere = "https://git.example/acme/tools/.github/workflows/build.yml@refs/tags/v1"
	for _, tc := range []struct {
		name  string
		judge verify.Judge
		spec  attesttest.Spec
		want  evidenceapi.Verdict
	}{
		{
			"no trust root file",
			verify.Judge{Signers: rules},
			from(trusted, releaseWorkflow, workflowIssuer),
			failed(evidenceapi.SignatureUnchecked, evidenceapi.ReasonNoTrustRoot),
		},
		{
			// Not called invalid: without roots nothing was checked.
			"no trust root file, and a changed payload",
			verify.Judge{Signers: rules},
			changed,
			failed(evidenceapi.SignatureUnchecked, evidenceapi.ReasonNoTrustRoot),
		},
		{"a changed payload", judge, changed, failed(evidenceapi.SignatureInvalid, evidenceapi.ReasonSignatureMismatch)},
		{
			"a certificate of another authority", judge, from(other, releaseWorkflow, workflowIssuer),
			failed(evidenceapi.SignatureInvalid, evidenceapi.ReasonCertificateUntrusted),
		},
		{
			"no log entry", judge,
			attesttest.Spec{From: trusted, Signer: releaseWorkflow, OIDCIssuer: workflowIssuer},
			failed(evidenceapi.SignatureInvalid, evidenceapi.ReasonCertificateUntrusted),
		},
		{
			"no rule for the signer", judge, from(trusted, attesttest.Subject, attesttest.Issuer),
			notTrusted(attesttest.Issuer, attesttest.Subject),
		},
		{
			"no rules at all",
			verify.Judge{Roots: roots},
			from(trusted, releaseWorkflow, workflowIssuer),
			notTrusted(workflowIssuer, releaseWorkflow),
		},
		{
			"the right subject from another issuer", judge, from(trusted, releaseWorkflow, attesttest.Issuer),
			notTrusted(attesttest.Issuer, releaseWorkflow),
		},
		{
			"a subject that only contains the expression's match", judge,
			from(trusted, "https://elsewhere.test/?"+elsewhere, workflowIssuer),
			notTrusted(workflowIssuer, "https://elsewhere.test/?"+elsewhere),
		},
		// Both rules match this subject, and the first in the list is named.
		{"an exact rule", judge, from(trusted, releaseWorkflow, workflowIssuer), byRule("release-workflow", releaseWorkflow)},
		{"an expression", judge, from(trusted, elsewhere, workflowIssuer), byRule("any-workflow", elsewhere)},
	} {
		got, err := tc.judge.Bundle(ctx, parsed(t, s.BundleJSON(tc.spec)), decided)
		if err != nil || got != tc.want {
			t.Errorf("%s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
		if got.Verified() != (tc.want.SignerRule != "") {
			t.Errorf("%s: Verified() = %v", tc.name, got.Verified())
		}
	}

	// A bundle that was never parsed carries no certificate to verify.
	got, err := judge.Bundle(ctx, attest.Bundle{}, decided)
	if want := failed(evidenceapi.SignatureInvalid, evidenceapi.ReasonCertificateUntrusted); err != nil || got != want {
		t.Errorf("the zero bundle: %+v, %v; want %+v", got, err, want)
	}
}

// TestUnitJudgeKeySignedBundle: a bundle signed with a key is judged by the
// trusted key its hint names, as an envelope with that keyid is, whether or
// not trust roots are configured.
func TestUnitJudgeKeySignedBundle(t *testing.T) {
	ctx := t.Context()
	s := attesttest.NewServices()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authority := attesttest.NewAuthority("trusted", true)
	roots, err := attest.LoadRoots(authority.RootJSON(s.Log(), nil))
	if err != nil {
		t.Fatal(err)
	}
	trusted := keys{"release": &key.PublicKey, "stranger": &stranger.PublicKey, "pgp": nil}
	failed := func(result evidenceapi.SignatureResult, alias string, reason evidenceapi.Reason) evidenceapi.Verdict {
		return evidenceapi.Verdict{Signature: result, KeyAlias: alias, Reason: reason, DecidedAt: decided}
	}
	for _, tc := range []struct {
		name, hint string
		want       evidenceapi.Verdict
	}{
		{"the trusted key the hint names", "release", evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, KeyAlias: "release", KeyFingerprint: "fp-release", DecidedAt: decided,
		}},
		{"a hint no key has", "nobody", failed(evidenceapi.SignatureUnchecked, "nobody", evidenceapi.ReasonUnknownKey)},
		{"another key's hint", "stranger", failed(evidenceapi.SignatureInvalid, "stranger", evidenceapi.ReasonSignatureMismatch)},
		{"a key that verifies nothing", "pgp", failed(evidenceapi.SignatureUnchecked, "pgp", evidenceapi.ReasonUnsupportedKey)},
	} {
		raw := s.BundleJSON(attesttest.Spec{KeyHint: &tc.hint, Key: key})
		for name, judge := range map[string]verify.Judge{
			"without roots": {Keys: trusted},
			"with roots":    {Keys: trusted, Roots: roots},
		} {
			b := parsed(t, raw)
			got, err := judge.Bundle(ctx, b, decided)
			if err != nil || got != tc.want {
				t.Errorf("%s, %s: %+v, %v; want %+v", tc.name, name, got, err, tc.want)
			}
			if got.Verified() != (tc.want.Reason == "") {
				t.Errorf("%s, %s: Verified() = %v", tc.name, name, got.Verified())
			}
			// The hint is put on a copy: the bundle's own envelope, whose
			// signature the fixture gives no keyid, stays as it was sent.
			if id := b.Envelope().Signatures[0].KeyID; id != "" {
				t.Errorf("%s, %s: judging wrote the keyid %q into the bundle's envelope", tc.name, name, id)
			}
		}
	}

	// Without trusted keys every hint is unknown.
	hint := "release"
	raw := s.BundleJSON(attesttest.Spec{KeyHint: &hint, Key: key})
	got, err := verify.Judge{Roots: roots}.Bundle(ctx, parsed(t, raw), decided)
	if want := failed(evidenceapi.SignatureUnchecked, "release", evidenceapi.ReasonUnknownKey); err != nil || got != want {
		t.Errorf("no keys: %+v, %v; want %+v", got, err, want)
	}
	// A failure to read the trusted keys is an error, never a verdict.
	hint = "broken"
	raw = s.BundleJSON(attesttest.Spec{KeyHint: &hint, Key: key})
	got, err = verify.Judge{Keys: trusted}.Bundle(ctx, parsed(t, raw), decided)
	if !errors.Is(err, errBoom) || got != (evidenceapi.Verdict{}) {
		t.Errorf("a store fault: verdict %+v, error %v; want no verdict and the store's error", got, err)
	}
}

// TestUnitSignerRules: the issuer is compared exactly, a subject exactly or
// by an expression that must match all of it, the first matching rule in the
// list wins, and every rule that cannot be applied is refused by its name,
// or by its position when it has none.
func TestUnitSignerRules(t *testing.T) {
	const tag = "https://git.example/acme/app/.github/workflows/release.yml@refs/tags/v1"
	rules := signers(t,
		verify.SignerRule{Name: "release-workflow", Issuer: workflowIssuer, Subject: releaseWorkflow},
		verify.SignerRule{Name: "any-workflow", Issuer: workflowIssuer, SubjectRegexp: workflowPattern},
		verify.SignerRule{Name: "later", Issuer: workflowIssuer, Subject: tag},
		verify.SignerRule{Name: "alternatives", Issuer: "https://accounts.example.test", SubjectRegexp: `alice@example\.test|bob@example\.test`},
		verify.SignerRule{Name: "exact-only", Issuer: "https://accounts.example.test", Subject: "carol@example.test"},
	)
	for _, tc := range []struct {
		name, issuer, subject, rule string
	}{
		{"an exact subject", workflowIssuer, releaseWorkflow, "release-workflow"},
		{"an expression over the whole subject", workflowIssuer, "https://git.example/acme/lib/.github/workflows/ci.yml@refs/heads/main", "any-workflow"},
		// The expression matches it too, and stands earlier than its own rule.
		{"the first of two matching rules", workflowIssuer, tag, "any-workflow"},
		{"the first alternative", "https://accounts.example.test", "alice@example.test", "alternatives"},
		{"the last alternative", "https://accounts.example.test", "bob@example.test", "alternatives"},
		{"another issuer", "https://accounts.example.test", releaseWorkflow, ""},
		{"an issuer that only starts the same", workflowIssuer + "/", releaseWorkflow, ""},
		{"an issuer in another case", strings.ToUpper(workflowIssuer), releaseWorkflow, ""},
		{"a subject in another case", workflowIssuer, strings.ToUpper(releaseWorkflow), ""},
		{"an exact subject no expression covers", "https://accounts.example.test", "carol@example.test", "exact-only"},
		{"a subject that starts with the exact one", "https://accounts.example.test", "carol@example.test.elsewhere.test", ""},
		{"a subject that ends with the exact one", "https://accounts.example.test", "mallory+carol@example.test", ""},
		// Not the exact rule, which stands first: the expression after it.
		{"a longer subject an expression covers", workflowIssuer, releaseWorkflow + "x", "any-workflow"},
		{"a subject with the match as its query", workflowIssuer, "https://elsewhere.test/?" + releaseWorkflow, ""},
		{"a subject with a line after the match", workflowIssuer, "https://git.example/acme/lib/.github/workflows/ci.yml\nx", ""},
		{"an owner the expression does not name", workflowIssuer, "https://git.example/other/lib/.github/workflows/ci.yml", ""},
		// Each alternative is anchored at both ends, not the first at the
		// start and the last at the end.
		{"text after the first alternative", "https://accounts.example.test", "alice@example.test.elsewhere.test", ""},
		{"text before the last alternative", "https://accounts.example.test", "mallory+bob@example.test", ""},
		{"no issuer", "", releaseWorkflow, ""},
		{"no subject", workflowIssuer, "", ""},
	} {
		rule, ok := rules.Match(tc.issuer, tc.subject)
		if rule != tc.rule || ok != (tc.rule != "") {
			t.Errorf("%s: matched %q, %v; want %q", tc.name, rule, ok, tc.rule)
		}
	}
	// The zero value and an empty list hold no rule.
	if rule, ok := (verify.Signers{}).Match(workflowIssuer, releaseWorkflow); ok || rule != "" {
		t.Errorf("no rules matched %q", rule)
	}
	if empty, err := verify.NewSigners(nil); err != nil {
		t.Errorf("no rules: %v", err)
	} else if _, ok := empty.Match(workflowIssuer, releaseWorkflow); ok {
		t.Error("no rules trust a signer")
	}

	good := verify.SignerRule{Name: "good", Issuer: workflowIssuer, Subject: releaseWorkflow}
	for _, tc := range []struct {
		name  string
		rules []verify.SignerRule
		want  []string
	}{
		{"no name", []verify.SignerRule{good, {Issuer: workflowIssuer, Subject: "s"}}, []string{"rule 2 has no name"}},
		{
			"a repeated name",
			[]verify.SignerRule{good, {Name: "good", Issuer: workflowIssuer, SubjectRegexp: "s"}},
			[]string{`rule "good" repeats the name of an earlier rule`},
		},
		{"no issuer", []verify.SignerRule{{Name: "ci", Subject: "s"}}, []string{`rule "ci" has no issuer`}},
		{
			"both subject forms",
			[]verify.SignerRule{{Name: "ci", Issuer: workflowIssuer, Subject: "s", SubjectRegexp: "s"}},
			[]string{`rule "ci" sets both subject and subject_regexp`},
		},
		{
			"neither subject form",
			[]verify.SignerRule{{Name: "ci", Issuer: workflowIssuer}},
			[]string{`rule "ci" sets neither subject nor subject_regexp`},
		},
		{
			"a bad expression",
			[]verify.SignerRule{{Name: "ci", Issuer: workflowIssuer, SubjectRegexp: "a(b"}},
			[]string{`rule "ci" has a subject_regexp that is no RE2 expression`},
		},
		{
			// Inside the anchoring group it would compile, anchored at one
			// end only.
			"an expression that closes a group it never opened",
			[]verify.SignerRule{{Name: "ci", Issuer: workflowIssuer, SubjectRegexp: "a)|(b"}},
			[]string{`rule "ci" has a subject_regexp that is no RE2 expression`},
		},
		{
			"every fault is reported",
			[]verify.SignerRule{{Subject: "s"}, good, {Name: "third", Issuer: workflowIssuer}},
			[]string{"rule 1 has no name", "rule 1 has no issuer", `rule "third" sets neither subject nor subject_regexp`},
		},
	} {
		got, err := verify.NewSigners(tc.rules)
		if !errors.Is(err, verify.ErrSignerRule) {
			t.Errorf("%s: error %v, want ErrSignerRule", tc.name, err)
			continue
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q does not say %q", tc.name, err, want)
			}
		}
		if _, ok := got.Match(workflowIssuer, releaseWorkflow); ok {
			t.Errorf("%s: the refused rules still trust a signer", tc.name)
		}
	}
}
