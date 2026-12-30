package evidence_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest/attesttest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// The identity of the signer the rules name: a workflow, as its OIDC
// issuer and the subject of its signing certificate.
const (
	ciIssuer        = "https://oidc.ci.example"
	releaseWorkflow = "https://git.example/acme/app/.github/workflows/release.yml@refs/heads/main"
	anyWorkflow     = `https://git\.example/acme/[^/]+/\.github/workflows/.+`
)

// sigstoreWorld signs the bundles of a test: a transparency log, a
// certificate authority whose root the server is given, and one whose root
// it is not.
type sigstoreWorld struct {
	t                *testing.T
	services         *attesttest.Services
	listed, unlisted *attesttest.Authority
}

func newSigstoreWorld(t *testing.T) *sigstoreWorld {
	t.Helper()
	return &sigstoreWorld{
		t: t, services: attesttest.NewServices(),
		listed: attesttest.NewAuthority("listed", true), unlisted: attesttest.NewAuthority("unlisted", true),
	}
}

// root is the trust root file of authority a as the server reads it at
// start, and the digest a verdict records for that root.
func (s *sigstoreWorld) root(a *attesttest.Authority) (*attest.Roots, string) {
	s.t.Helper()
	doc := a.RootJSON(s.services.Log(), nil)
	roots, err := attest.LoadRoots(doc)
	if err != nil {
		s.t.Fatal(err)
	}
	return roots, sha256Hex(string(bytes.TrimSpace(doc)))
}

// bundle is a bundle of payload whose certificate authority a issued to
// the signer subject, authenticated by issuer.
func (s *sigstoreWorld) bundle(a *attesttest.Authority, issuer, subject string, payload []byte) string {
	return string(s.services.BundleJSON(attesttest.Spec{From: a, Logged: true, Payload: payload, OIDCIssuer: issuer, Signer: subject}))
}

// keyBundle is a bundle of payload that key signed and that names the key
// by hint, with no certificate.
func (s *sigstoreWorld) keyBundle(key *ecdsa.PrivateKey, hint string, payload []byte) string {
	return string(s.services.BundleJSON(attesttest.Spec{KeyHint: &hint, Key: key, Payload: payload}))
}

// trusting gives a router the trust a server reads at start from
// evidence.trusted_root_file and evidence.trusted_signers.
func trusting(t *testing.T, roots *attest.Roots, rules ...verify.SignerRule) harness.Tune {
	t.Helper()
	signers, err := verify.NewSigners(rules)
	if err != nil {
		t.Fatal(err)
	}
	return func(c *harness.Config) { c.EvidenceTrustRoots, c.EvidenceSigners = roots, signers }
}

// restarted is the world behind a router built again over the same store
// and blob store, as a restart with other configuration builds it.
func (w *fileWorld) restarted(tune ...harness.Tune) *fileWorld {
	w.t.Helper()
	auth, err := authn.NewAuthenticator(w.store.Users(), w.store.Settings(), authn.Options{Hash: support.TestHash})
	if err != nil {
		w.t.Fatal(err)
	}
	cfg := harness.Config{Store: w.store, Blobs: w.blobs, Auth: auth}
	for _, f := range tune {
		f(&cfg)
	}
	next := *w
	next.h = harness.Router(cfg)
	return &next
}

func ecKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// ecEnvelope is an envelope of payload under keyID whose signature key
// made over signed, which is the payload unless the case changes it.
func ecEnvelope(t *testing.T, key *ecdsa.PrivateKey, keyID string, payload, signed []byte) string {
	t.Helper()
	sum := sha256.Sum256(attest.PAE(attest.PayloadType, signed))
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return envelopeOf(payload, "", signature{keyID: keyID, sig: sig})
}

// judged posts body about the application as alice, and checks the answer
// and the stored verdict against want, whose decision time and key
// fingerprint are not compared: byKey says whether a trusted key's
// fingerprint must be recorded. It returns the record's id.
func (w *fileWorld) judged(name, body string, want evidenceapi.Verdict, byKey bool) string {
	w.t.Helper()
	answer := w.created("alice", "libs-local/"+appPath, body)
	id, _ := answer["id"].(string)
	got := w.record(id).Verdict
	verified := want.Reason == ""
	key, _ := answer["signing_key"].(map[string]any)
	if answer["verified"] != verified || key["alias"] != want.KeyAlias {
		w.t.Errorf("%s: answered verified %v under %v, want %v under %q", name, answer["verified"], key["alias"], verified, want.KeyAlias)
	}
	if file, _ := answer["name"].(string); strings.HasSuffix(file, ".sigstore.json") != attest.IsBundle([]byte(body)) {
		w.t.Errorf("%s: file name %q", name, file)
	}
	if got.DecidedAt.IsZero() || (got.KeyFingerprint != "") != byKey || got.Verified() != verified {
		w.t.Errorf("%s: verdict %+v, verified %v; want a decision time, verified %v and a fingerprint only for a trusted key",
			name, got, got.Verified(), verified)
	}
	got.DecidedAt, got.KeyFingerprint = time.Time{}, ""
	if got != want {
		w.t.Errorf("%s: verdict %+v, want %+v", name, got, want)
	}
	return id
}

// verdicts is the stored verdict of each record, by id.
func (w *fileWorld) verdicts() map[string]evidenceapi.Verdict {
	w.t.Helper()
	out := map[string]evidenceapi.Verdict{}
	for _, e := range w.records() {
		out[e.ID] = e.Verdict
	}
	return out
}

// unchanged fails unless every verdict of before is stored as it was, and
// every record of before is read with the verified it had.
func (w *fileWorld) unchanged(name string, before map[string]evidenceapi.Verdict) {
	w.t.Helper()
	now := w.verdicts()
	for id, was := range before {
		is, ok := now[id]
		if !ok || !is.DecidedAt.Equal(was.DecidedAt) {
			w.t.Errorf("%s: the verdict of %s was decided at %v, now %v", name, id, was.DecidedAt, is.DecidedAt)
			continue
		}
		is.DecidedAt, was.DecidedAt = time.Time{}, time.Time{}
		if is != was {
			w.t.Errorf("%s: the verdict of %s is %+v, was %+v", name, id, is, was)
		}
	}
	listed := map[string]any{}
	for _, entry := range w.listed("bob", "libs-local/"+appPath) {
		record, _ := entry.(map[string]any)
		id, _ := record["id"].(string)
		listed[id] = record["verified"]
	}
	for id, was := range before {
		if listed[id] != was.Verified() {
			w.t.Errorf("%s: %s is read with verified %v, want %v", name, id, listed[id], was.Verified())
		}
	}
}

func failedVerdict(result evidenceapi.SignatureResult, reason evidenceapi.Reason, alias string) evidenceapi.Verdict {
	return evidenceapi.Verdict{Signature: result, Reason: reason, KeyAlias: alias}
}

// TestAccEvidenceVerdicts: on one server with a trust root file and one
// signer rule, the same subject receives an envelope a trusted EC key
// signed, the same statement under an unknown alias, an envelope changed
// after signing, a bundle from the listed signer and a bundle from another
// signer of the same root. All are stored. The first and the fourth are
// verified and the others carry their reason, and so do a bundle changed
// after signing, a bundle no root vouches for, a bundle whose subject only
// contains what the rule's expression matches and a bundle of the right
// subject from another issuer. The signer's identity is recorded exactly
// when the certificate was verified. Deleting the trusted key changes none
// of them. A server without a trust root file stores a bundle unchecked.
func TestAccEvidenceVerdicts(t *testing.T) {
	sig := newSigstoreWorld(t)
	roots, digest := sig.root(sig.listed)
	key, stranger := ecKey(t), ecKey(t)
	const (
		valid     = evidenceapi.SignatureValid
		invalid   = evidenceapi.SignatureInvalid
		unchecked = evidenceapi.SignatureUnchecked
	)
	identified := func(issuer, subject string) evidenceapi.Verdict {
		return evidenceapi.Verdict{Signature: valid, CertificateIssuer: issuer, CertificateSubject: subject, TrustRootDigest: digest}
	}
	notTrusted := func(issuer, subject string) evidenceapi.Verdict {
		v := identified(issuer, subject)
		v.Reason = evidenceapi.ReasonSignerNotTrusted
		return v
	}
	t.Run("a trust root file and one signer rule", func(t *testing.T) {
		overStores(t, func(t *testing.T, st harness.Store) {
			w := newFileWorld(t, st, trusting(t, roots, verify.SignerRule{Name: "any-workflow", Issuer: ciIssuer, SubjectRegexp: anyWorkflow}))
			kid := w.trustedKey("builder", &key.PublicKey)
			payload := statementFor(sha256Hex(appContent), "")
			changed := statementFor(sha256Hex(appContent), `,"stage":"changed"`)
			byRule := identified(ciIssuer, releaseWorkflow)
			byRule.SignerRule = "any-workflow"
			const elsewhere = "https://elsewhere.example/?" + releaseWorkflow

			w.judged("an envelope a trusted EC key signed", ecEnvelope(t, key, "builder", payload, payload),
				evidenceapi.Verdict{Signature: valid, KeyAlias: "builder"}, true)
			w.judged("the same statement under an unknown alias", ecEnvelope(t, key, "nobody", payload, payload),
				failedVerdict(unchecked, evidenceapi.ReasonUnknownKey, "nobody"), false)
			w.judged("an envelope changed after signing", ecEnvelope(t, key, "builder", changed, payload),
				failedVerdict(invalid, evidenceapi.ReasonSignatureMismatch, "builder"), false)
			w.judged("a bundle from the listed signer", sig.bundle(sig.listed, ciIssuer, releaseWorkflow, payload), byRule, false)
			w.judged("a bundle from another signer of the same root", sig.bundle(sig.listed, attesttest.Issuer, attesttest.Subject, payload),
				notTrusted(attesttest.Issuer, attesttest.Subject), false)
			if n := len(w.listed("bob", "libs-local/"+appPath)); n != 5 {
				t.Errorf("the subject lists %d records, want the five uploads", n)
			}

			tampered := string(sig.services.BundleJSON(attesttest.Spec{
				From: sig.listed, Logged: true, Payload: payload, Sent: changed, OIDCIssuer: ciIssuer, Signer: releaseWorkflow,
			}))
			w.judged("a bundle changed after signing", tampered, failedVerdict(invalid, evidenceapi.ReasonSignatureMismatch, ""), false)
			w.judged("a bundle no root vouches for", sig.bundle(sig.unlisted, ciIssuer, releaseWorkflow, payload),
				failedVerdict(invalid, evidenceapi.ReasonCertificateUntrusted, ""), false)
			w.judged("a bundle without the log entry the root demands",
				string(sig.services.BundleJSON(attesttest.Spec{From: sig.listed, Payload: payload, OIDCIssuer: ciIssuer, Signer: releaseWorkflow})),
				failedVerdict(invalid, evidenceapi.ReasonCertificateUntrusted, ""), false)
			w.judged("a subject that contains what the expression matches", sig.bundle(sig.listed, ciIssuer, elsewhere, payload),
				notTrusted(ciIssuer, elsewhere), false)
			w.judged("the right subject from another issuer", sig.bundle(sig.listed, attesttest.Issuer, releaseWorkflow, payload),
				notTrusted(attesttest.Issuer, releaseWorkflow), false)
			w.judged("a bundle the stranger's key signed under the trusted key's hint", sig.keyBundle(stranger, "builder", payload),
				failedVerdict(invalid, evidenceapi.ReasonSignatureMismatch, "builder"), false)

			before := w.verdicts()
			if len(before) != 11 {
				t.Fatalf("%d records stored, want the 11 uploads", len(before))
			}
			w.must(w.send(http.MethodDelete, "/artifactory/api/security/keys/trusted/"+kid, "admin", ""), http.StatusNoContent)
			w.unchanged("after the trusted key was deleted", before)
		})
	})
	t.Run("no trust root file", func(t *testing.T) {
		overStores(t, func(t *testing.T, st harness.Store) {
			w := newFileWorld(t, st)
			payload := statementFor(sha256Hex(appContent), "")
			w.judged("a bundle from a signer no root can vouch for", sig.bundle(sig.listed, ciIssuer, releaseWorkflow, payload),
				failedVerdict(unchecked, evidenceapi.ReasonNoTrustRoot, ""), false)
		})
	})
}

// keyPair stores key as a server key pair under name, with name as its
// alias too.
func (w *fileWorld) keyPair(name string, key *ecdsa.PrivateKey) {
	w.t.Helper()
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		w.t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		w.t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{
		"pairName": name, "pairType": "ECDSA", "alias": name,
		"privateKey": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
		"publicKey":  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})),
	})
	if err != nil {
		w.t.Fatal(err)
	}
	w.must(support.Do(w.t, w.h, http.MethodPost, "/artifactory/api/security/keypair",
		map[string]string{"Authorization": support.Basic("admin", "pw")["Authorization"], "Content-Type": "application/json"}, string(body)),
		http.StatusCreated)
}

// TestAccEvidenceKeySignedBundle: a bundle signed with a key is verified
// by the trusted key its hint names. A server key pair of that name is no
// trusted key: its bundle is stored unverified while no trusted key has the
// name, and as a signature that does not match once another key is trusted
// under it. Trust roots and signer rules play no part.
func TestAccEvidenceKeySignedBundle(t *testing.T) {
	sig := newSigstoreWorld(t)
	roots, _ := sig.root(sig.listed)
	trusted, pair := ecKey(t), ecKey(t)
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st, trusting(t, roots, verify.SignerRule{Name: "release-workflow", Issuer: ciIssuer, Subject: releaseWorkflow}))
		w.keyPair("release", pair)
		payload := statementFor(sha256Hex(appContent), "")
		w.judged("the key pair's bundle, with no trusted key of its name", sig.keyBundle(pair, "release", payload),
			failedVerdict(evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnknownKey, "release"), false)

		w.trustedKey("release", &trusted.PublicKey)
		w.judged("the trusted key's bundle", sig.keyBundle(trusted, "release", payload),
			evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyAlias: "release"}, true)
		w.judged("the key pair's bundle, with another key trusted under its name", sig.keyBundle(pair, "release", payload),
			failedVerdict(evidenceapi.SignatureInvalid, evidenceapi.ReasonSignatureMismatch, "release"), false)
		w.judged("a hint no trusted key has", sig.keyBundle(trusted, "nobody", payload),
			failedVerdict(evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnknownKey, "nobody"), false)
	})
}

// TestAccEvidenceVerdictIsFixed: a verdict is decided at upload and never
// again. Deleting the trusted key, and restarting with other signer rules,
// with another trust root or with none, change no stored verdict and no
// verified a read returns, while each new upload is judged by the trust of
// its own moment. A record stored before signer rules judged bundles keeps
// the reason it was given, and reads as unverified.
func TestAccEvidenceVerdictIsFixed(t *testing.T) {
	sig := newSigstoreWorld(t)
	roots, digest := sig.root(sig.listed)
	otherRoots, otherDigest := sig.root(sig.unlisted)
	key := ecKey(t)
	release := verify.SignerRule{Name: "release-workflow", Issuer: ciIssuer, Subject: releaseWorkflow}
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st, trusting(t, roots, release))
		kid := w.trustedKey("builder", &key.PublicKey)
		statement := func(stage string) []byte {
			return statementFor(sha256Hex(appContent), `,"stage":"`+stage+`"`)
		}
		byKey := evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyAlias: "builder"}
		byRule := func(digest string) evidenceapi.Verdict {
			return evidenceapi.Verdict{
				Signature: evidenceapi.SignatureValid, SignerRule: "release-workflow",
				CertificateIssuer: ciIssuer, CertificateSubject: releaseWorkflow, TrustRootDigest: digest,
			}
		}
		first := statement("first")
		w.judged("an envelope of the trusted key", ecEnvelope(t, key, "builder", first, first), byKey, true)
		w.judged("a key-signed bundle of the trusted key", sig.keyBundle(key, "builder", first), byKey, true)
		w.judged("a bundle of the trusted signer", sig.bundle(sig.listed, ciIssuer, releaseWorkflow, first), byRule(digest), false)
		// What a server before signer rules stored for a bundle.
		w.insert(evidenceapi.Evidence{
			ID: "before-signer-rules", Name: "old.sigstore.json", Subject: subjectOf(appPath, appContent),
			CreatedAt: time.Unix(60, 0).UTC(),
			Verdict: evidenceapi.Verdict{
				Signature: evidenceapi.SignatureUnchecked, KeyAlias: "hint", Reason: "bundle_unchecked", DecidedAt: time.Unix(60, 0).UTC(),
			},
		})
		before := w.verdicts()
		if len(before) != 4 || before["before-signer-rules"].Reason != "bundle_unchecked" {
			t.Fatalf("the fixture: %+v", before)
		}
		w.unchanged("at first", before)
		unknown := failedVerdict(evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnknownKey, "builder")

		w.must(w.send(http.MethodDelete, "/artifactory/api/security/keys/trusted/"+kid, "admin", ""), http.StatusNoContent)
		w.unchanged("after the trusted key was deleted", before)
		later := statement("after the key")
		w.judged("an envelope after its key was deleted", ecEnvelope(t, key, "builder", later, later), unknown, false)
		w.judged("a key-signed bundle after its key was deleted", sig.keyBundle(key, "builder", later), unknown, false)

		other := w.restarted(trusting(t, roots, verify.SignerRule{
			Name: "release-workflow", Issuer: ciIssuer, Subject: strings.Replace(releaseWorkflow, "/app/", "/lib/", 1),
		}))
		other.unchanged("after a restart with another rule", before)
		other.judged("a bundle the new rule does not name", sig.bundle(sig.listed, ciIssuer, releaseWorkflow, statement("other rule")),
			evidenceapi.Verdict{
				Signature: evidenceapi.SignatureValid, Reason: evidenceapi.ReasonSignerNotTrusted,
				CertificateIssuer: ciIssuer, CertificateSubject: releaseWorkflow, TrustRootDigest: digest,
			}, false)

		moved := w.restarted(trusting(t, otherRoots, release))
		moved.unchanged("after a restart with another root", before)
		moved.judged("a bundle of the root that was replaced", sig.bundle(sig.listed, ciIssuer, releaseWorkflow, statement("old root")),
			failedVerdict(evidenceapi.SignatureInvalid, evidenceapi.ReasonCertificateUntrusted, ""), false)
		moved.judged("a bundle of the new root", sig.bundle(sig.unlisted, ciIssuer, releaseWorkflow, statement("new root")), byRule(otherDigest), false)

		bare := w.restarted()
		bare.unchanged("after a restart without trust", before)
		bare.judged("a bundle on a server without a trust root", sig.bundle(sig.listed, ciIssuer, releaseWorkflow, statement("no root")),
			failedVerdict(evidenceapi.SignatureUnchecked, evidenceapi.ReasonNoTrustRoot, ""), false)
		bare.unchanged("after every later upload", before)

		rec := bare.byID("admin", "before-signer-rules", "")
		if got := decoded(t, bare.must(rec, http.StatusOK)); got["verified"] != false {
			t.Errorf("the record of an unjudged bundle is read as %v, want verified false", got)
		}
	})
}
