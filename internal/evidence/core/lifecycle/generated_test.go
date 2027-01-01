package lifecycle_test

import (
	"testing"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
)

// generated is evidence() as the server's recorder stores it about a
// release bundle's statement.
func generated() evidenceapi.Evidence {
	e := evidence()
	e.Generated, e.ProviderID, e.Attachments = true, "jfrog", nil
	e.Subject.Type = evidenceapi.SubjectReleaseBundle
	e.Verdict = evidenceapi.Verdict{
		Signature: evidenceapi.SignatureUnchecked, KeyAlias: "signer", Reason: evidenceapi.ReasonGenerated, DecidedAt: e.CreatedAt,
	}
	return at(e, "release-bundles-v2", "app/1.0.0/release-bundle.json.evd")
}

// TestUnitGeneratedEvidence: evidence the server wrote keeps the verdict it
// was stored with, whatever its file's events are: its record is made anew
// from the file, follows a revocation and its undoing, and is never judged,
// though the key that signed it is trusted. A document from another member
// that claims to be such evidence gets no record and no judgement, and a
// document with the same bytes that a client uploaded does not take its
// verdict.
func TestUnitGeneratedEvidence(t *testing.T) {
	b := newBench(t)
	e := b.received(generated(), b.envelope(statement(map[string]string{"sha256": subjectSHA}), "signer"))
	b.files.put(e)
	b.reconcile(e)
	b.wantRecord(e)
	revoked := e
	revoked.RevokedBy, revoked.RevokedAt = "bob", time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	b.files.put(revoked)
	b.reconcile(e)
	b.wantRecord(revoked)
	b.files.put(e)
	b.reconcile(e)
	b.wantRecord(e)
	if err := b.run(e); err != nil {
		t.Fatal(err)
	}
	b.wantRecord(e)
	if len(b.q.asked) != 0 || b.files.opened != 0 || len(b.files.sets) != 0 {
		t.Fatalf("the evidence was queued %d times, read %d times and written %d times", len(b.q.asked), b.files.opened, len(b.files.sets))
	}

	// The same document at another path, uploaded elsewhere: judged.
	copied := e
	copied.Generated = false
	copied.Subject.Type = evidenceapi.SubjectArtifact
	copied = at(copied, "libs-local", "org/app.jar")
	raw := b.files.content[e.Subject.Repository+":"+e.Path]
	copied = b.received(copied, raw)
	b.reconcile(copied)
	if _, ok := b.record(copied.ID); ok || len(b.q.asked) != 1 {
		t.Fatalf("a document without a verdict has a record (%v) or was queued %d times, want once", ok, len(b.q.asked))
	}
	if err := b.run(copied); err != nil {
		t.Fatal(err)
	}
	copied.Verdict = trusted()
	b.wantRecord(copied)

	// A member's claim.
	claimed := at(generated(), "release-bundles-v2", "app/2.0.0/release-bundle.json.evd")
	claimed = b.received(claimed, b.envelope(statement(map[string]string{"sha256": subjectSHA}), "signer"))
	if f := b.files.held[claimed.Subject.Repository+":"+claimed.Path]; len(f.Properties[facts.Verdict]) != 0 {
		t.Fatal("the test's document has a verdict")
	}
	b.reconcile(claimed)
	if err := b.run(claimed); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.record(claimed.ID); ok || len(b.q.asked) != 1 {
		t.Fatalf("a claim to be generated has a record (%v), and the queue was asked %d times", ok, len(b.q.asked))
	}
}

// TestUnitGeneratedFollowsVerdict: whether a record is generated follows
// from this member's verdict. A judged document whose properties then say
// that a server generated it stays a judged one, and is queued to be judged
// again once a revocation of it is undone; generated evidence whose
// properties no longer say so stays generated.
func TestUnitGeneratedFollowsVerdict(t *testing.T) {
	b := newBench(t)
	judged := b.received(evidence(), b.envelope(statement(map[string]string{"sha256": subjectSHA}), "signer"))
	judged.Verdict = trusted()
	claims := judged
	claims.Generated = true
	b.files.put(claims)
	b.reconcile(judged)
	b.wantRecord(judged)

	revoked := claims
	revoked.RevokedBy, revoked.RevokedAt = "bob", time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	b.files.put(revoked)
	b.reconcile(judged)
	revoked.Generated = false
	b.wantRecord(revoked)
	b.files.put(claims)
	b.reconcile(judged)
	b.wantRecord(revoked)
	if len(b.q.asked) != 1 {
		t.Fatalf("a revocation undone queued %d judgements, want one", len(b.q.asked))
	}

	e := b.received(generated(), b.envelope(statement(map[string]string{"sha256": subjectSHA}), "signer"))
	silent := e
	silent.Generated = false
	b.files.put(silent)
	b.reconcile(e)
	b.wantRecord(e)
}
