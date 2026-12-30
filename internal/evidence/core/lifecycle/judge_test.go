package lifecycle_test

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// judgedAt is the judging member's clock, later than any time a record
// was created or first judged at.
var judgedAt = time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)

// queue is the work queue, recording what was asked of it.
type queue struct {
	asked []work.WorkItem
	fail  error
}

func (q *queue) Enqueue(_ context.Context, kind, key string, payload []byte) error {
	if q.fail != nil {
		return q.fail
	}
	q.asked = append(q.asked, work.WorkItem{Kind: kind, Key: key, Payload: payload})
	return nil
}

// keys trusts the one key under the alias "signer".
type keys struct {
	pub  ed25519.PublicKey
	fail error
}

func (k keys) ByAlias(_ context.Context, alias string) (accessapi.TrustedKey, crypto.PublicKey, error) {
	switch {
	case k.fail != nil:
		return accessapi.TrustedKey{}, nil, k.fail
	case alias != "signer":
		return accessapi.TrustedKey{}, nil, kernel.ErrNotFound
	}
	return accessapi.TrustedKey{Alias: alias, Fingerprint: "fp-signer"}, k.pub, nil
}

// bench is a member that judges: a world whose reconciler asks a queue,
// the judge behind that queue, and the key that signs what it trusts.
type bench struct {
	*world
	q    *queue
	keys *keys
	priv ed25519.PrivateKey
	j    lifecycle.Judger
}

func newBench(t *testing.T) *bench {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b := &bench{world: newWorld(t), q: &queue{}, keys: &keys{pub: pub}, priv: priv}
	b.r.Work = b.q
	b.j = lifecycle.Judger{Reconciler: b.r, Judge: verify.Judge{Keys: b.keys}, Now: func() time.Time { return judgedAt }}
	return b
}

// statement is a signed statement's payload about the digest given, which
// says of the document what evidence() claims.
func statement(digest map[string]string) []byte {
	return statementWith(digest, map[string]any{})
}

// statementWith is statement with the members of change in place of its own.
func statementWith(digest map[string]string, change map[string]any) []byte {
	members := map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"subject":       []map[string]any{{"digest": digest}},
		"predicateType": "https://slsa.dev/provenance/v1",
		"predicate":     map[string]any{},
		"stage":         "PROD",
		"attachments":   []map[string]any{{"name": "report.pdf", "sha256": attSHA, "type": "application/pdf"}},
	}
	maps.Copy(members, change)
	raw, _ := json.Marshal(members)
	return raw
}

// envelope is payload in a DSSE envelope signed by b's key under keyid.
func (b *bench) envelope(payload []byte, keyid string) []byte {
	sig := ed25519.Sign(b.priv, attest.PAE(attest.PayloadType, payload))
	raw, _ := json.Marshal(map[string]any{
		"payloadType": attest.PayloadType,
		"payload":     base64.StdEncoding.EncodeToString(payload),
		"signatures":  []map[string]string{{"keyid": keyid, "sig": base64.StdEncoding.EncodeToString(sig)}},
	})
	return raw
}

// bundle is payload in a Sigstore bundle signed by b's key, which the
// bundle names by hint.
func (b *bench) bundle(payload []byte, hint string) []byte {
	sig := ed25519.Sign(b.priv, attest.PAE(attest.PayloadType, payload))
	return []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"publicKey":{"hint":"` +
		hint + `"}},"dsseEnvelope":{"payload":"` + base64.StdEncoding.EncodeToString(payload) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"` + base64.StdEncoding.EncodeToString(sig) + `"}]}}`)
}

// received stores raw as the document of e the way a member's change
// leaves it: the bytes, and what e says of itself without a verdict. It
// returns e with the document's digest and size.
func (b *bench) received(e evidenceapi.Evidence, raw []byte) evidenceapi.Evidence {
	sum := sha256.Sum256(raw)
	e.SHA256, e.Size = hex.EncodeToString(sum[:]), int64(len(raw))
	props := facts.Of(e)
	delete(props, facts.Verdict)
	key := e.Subject.Repository + ":" + e.Path
	b.files.held[key] = artifactsapi.EvidenceFile{
		Repository: e.Subject.Repository, Path: e.Path, SHA256: e.SHA256, Size: e.Size, Properties: props,
	}
	b.files.content[key] = raw
	return e
}

// run runs the judgement of e as the queue would.
func (b *bench) run(e evidenceapi.Evidence) error {
	payload, _ := json.Marshal(map[string]string{"repository": e.Subject.Repository, "path": e.Path})
	return b.j.Run(b.t.Context(), work.WorkItem{Kind: lifecycle.JudgeKind, Key: e.ID, Payload: payload})
}

// verdictOf is the verdict the file of e carries, and whether it has one.
func (b *bench) verdictOf(e evidenceapi.Evidence) (evidenceapi.Verdict, bool) {
	b.t.Helper()
	f := b.files.held[e.Subject.Repository+":"+e.Path]
	if len(f.Properties[facts.Verdict]) == 0 {
		return evidenceapi.Verdict{}, false
	}
	got, err := facts.RecordOf(f.Repository, f.Path, f.SHA256, f.Size, f.Properties)
	if err != nil {
		b.t.Fatal(err)
	}
	return got.Verdict, true
}

// trusted is the verdict of a document b's trusted key signed, as this
// member decides it.
func trusted() evidenceapi.Verdict {
	return evidenceapi.Verdict{
		Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "fp-signer", DecidedAt: judgedAt,
	}
}

// checkout is evidence about the entity checkout of type service, in the
// folder its id gives, as a create writes it.
func checkout() evidenceapi.Evidence {
	e := entity("proj-service-entity", "proj", "")
	e.Subject.SHA256 = register.EntityDigest("checkout")
	return at(e, e.Subject.Repository, e.Subject.Path)
}

// TestUnitJudgeJobOutcomes: the judgement of a document a member sent
// ends in one of four ways besides a verdict. The file is gone: nothing.
// It has a verdict already: the record is made to agree and nothing is
// judged again. It is not the evidence it claims to be: no record and one
// log line that names it. It cannot be read, or a store fails: an error,
// for the queue to retry and then park.
func TestUnitJudgeJobOutcomes(t *testing.T) {
	file := map[string]string{"sha256": subjectSHA}
	t.Run("judged", func(t *testing.T) {
		b := newBench(t)
		e := b.received(evidence(), b.envelope(statement(file), "signer"))
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		// This member's verdict and time; the original's creator and time.
		want := e
		want.Verdict = trusted()
		b.wantRecord(want)
		if got, ok := b.verdictOf(e); !ok || got != want.Verdict {
			t.Errorf("the file's verdict is %+v, %v; want %+v", got, ok, want.Verdict)
		}
		if !want.CreatedAt.Before(judgedAt) || want.CreatedBy != "alice" {
			t.Fatalf("the test's record was not created before it was judged: %+v", want)
		}
		// A second run finds the verdict and decides nothing.
		opened := b.files.opened
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		if b.files.opened != opened || b.st.creates != 1 || len(b.files.sets) != 1 {
			t.Errorf("a second run read the document %d times, made %d records and wrote %d verdicts",
				b.files.opened-opened, b.st.creates, len(b.files.sets))
		}
	})
	t.Run("judged and not verified", func(t *testing.T) {
		b := newBench(t)
		e := b.received(evidence(), b.envelope(statement(file), "nobody"))
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		want := e
		want.Verdict = evidenceapi.Verdict{
			Signature: evidenceapi.SignatureUnchecked, KeyAlias: "nobody", Reason: evidenceapi.ReasonUnknownKey, DecidedAt: judgedAt,
		}
		b.wantRecord(want)
	})
	t.Run("a bundle", func(t *testing.T) {
		b := newBench(t)
		e := b.received(evidence(), b.bundle(statement(file), "signer"))
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		want := e
		want.Verdict = trusted()
		b.wantRecord(want)
	})
	t.Run("an attachment the statement says nothing of", func(t *testing.T) {
		// A create accepts it, so the members must.
		b := newBench(t)
		e := b.received(evidence(), b.envelope(statementWith(file, map[string]any{"attachments": []map[string]any{}}), "signer"))
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		want := e
		want.Verdict = trusted()
		b.wantRecord(want)
	})
	t.Run("an entity", func(t *testing.T) {
		b := newBench(t)
		e := b.received(checkout(), b.envelope(statement(map[string]string{"service": "checkout"}), "signer"))
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		want := e
		want.Verdict = trusted()
		b.wantRecord(want)
	})
	t.Run("the file is gone", func(t *testing.T) {
		b := newBench(t)
		e := evidence()
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		if _, ok := b.record(e.ID); ok || b.files.opened != 0 || b.log.Len() != 0 {
			t.Errorf("a file that is gone: opened %d times, log %q", b.files.opened, b.log.String())
		}
	})
	t.Run("the file has a verdict", func(t *testing.T) {
		b := newBench(t)
		e := evidence()
		b.files.put(e)
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		// The verdict the file holds, decided when it was: not this run's.
		b.wantRecord(e)
		if b.files.opened != 0 || len(b.files.sets) != 0 || e.Verdict.DecidedAt.Equal(judgedAt) {
			t.Errorf("a judged file was read %d times and written %d times", b.files.opened, len(b.files.sets))
		}
	})
	t.Run("not the evidence it claims to be", func(t *testing.T) {
		ordinary := at(checkout(), "proj-service-entity", "org/checkout")
		inEntities := at(evidence(), "proj-service-entity", register.EntityPath("service", "checkout"))
		wrongFolder := entity("proj-service-entity", "proj", "")
		entityStatement := statement(map[string]string{"service": "checkout"})
		for name, c := range map[string]struct {
			e   evidenceapi.Evidence
			raw func(b *bench) []byte
			// spoil changes the stored file after it was received.
			spoil func(f *artifactsapi.EvidenceFile)
		}{
			"no JSON":      {evidence(), func(*bench) []byte { return []byte("not json") }, nil},
			"no envelope":  {evidence(), func(*bench) []byte { return []byte(`{}`) }, nil},
			"no statement": {evidence(), func(b *bench) []byte { return b.envelope([]byte(`{}`), "signer") }, nil},
			"a bundle that does not parse": {evidence(), func(*bench) []byte {
				return []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`)
			}, nil},
			"a statement about other content": {evidence(), func(b *bench) []byte {
				return b.envelope(statement(map[string]string{"sha256": attSHA}), "signer")
			}, nil},
			"a statement about an entity, on a file": {evidence(), func(b *bench) []byte {
				return b.envelope(entityStatement, "signer")
			}, nil},
			"an entity claimed at an ordinary path": {ordinary, func(b *bench) []byte {
				return b.envelope(entityStatement, "signer")
			}, nil},
			"a file's evidence in the entities folder": {inEntities, func(b *bench) []byte {
				return b.envelope(statement(file), "signer")
			}, nil},
			"an entity in a folder that is not its id's": {wrongFolder, func(b *bench) []byte {
				return b.envelope(entityStatement, "signer")
			}, nil},
			"an entity whose statement names another type": {checkout(), func(b *bench) []byte {
				return b.envelope(statement(map[string]string{"team": "checkout"}), "signer")
			}, nil},
			"an entity whose statement is a file's": {checkout(), func(b *bench) []byte {
				return b.envelope(statement(map[string]string{"sha256": register.EntityDigest("checkout")}), "signer")
			}, nil},
			"an entity whose statement names it and a file": {checkout(), func(b *bench) []byte {
				return b.envelope(statement(map[string]string{"service": "checkout", "sha256": register.EntityDigest("checkout")}), "signer")
			}, nil},
			"a predicate type the statement does not have": {evidence(), func(b *bench) []byte {
				return b.envelope(statementWith(file, map[string]any{"predicateType": "https://cyclonedx.org/bom/v1.4"}), "signer")
			}, nil},
			"a slug that is not the predicate type's": {func() evidenceapi.Evidence {
				e := evidence()
				e.PredicateSlug = "approval"
				return e
			}(), func(b *bench) []byte { return b.envelope(statement(file), "signer") }, nil},
			"a stage the statement does not have": {evidence(), func(b *bench) []byte {
				return b.envelope(statementWith(file, map[string]any{"stage": "DEV"}), "signer")
			}, nil},
			"an attachment the statement does not name": {evidence(), func(b *bench) []byte {
				return b.envelope(statementWith(file, map[string]any{
					"attachments": []map[string]any{{"name": "report.pdf", "sha256": subjectSHA, "type": "application/pdf"}},
				}), "signer")
			}, nil},
			"another subject than its folder's": {evidence(), func(b *bench) []byte {
				return b.envelope(statement(file), "signer")
			}, func(f *artifactsapi.EvidenceFile) { f.Properties[facts.Subject] = []string{"org/other.jar"} }},
			"properties that do not parse": {evidence(), func(b *bench) []byte {
				return b.envelope(statement(file), "signer")
			}, func(f *artifactsapi.EvidenceFile) { f.Properties[facts.Record] = []string{"{not json"} }},
			"a document larger than any create stores": {evidence(), func(b *bench) []byte {
				return b.envelope(statement(file), "signer")
			}, func(f *artifactsapi.EvidenceFile) { f.Size = 16<<20 + 1 }},
		} {
			b := newBench(t)
			e := b.received(c.e, c.raw(b))
			if c.spoil != nil {
				key := e.Subject.Repository + ":" + e.Path
				f := b.files.held[key]
				f.Properties = maps.Clone(f.Properties)
				c.spoil(&f)
				b.files.held[key] = f
			}
			if err := b.run(e); err != nil {
				t.Errorf("%s: %v, want the job ended", name, err)
			}
			if _, ok := b.record(e.ID); ok || len(b.files.sets) != 0 {
				t.Errorf("%s: a record was made or a verdict written", name)
			}
			if logged := b.log.String(); strings.Count(logged, "\n") != 1 || !strings.Contains(logged, e.Path) {
				t.Errorf("%s: the log is %q, want one line that names the path", name, logged)
			}
		}
	})
	t.Run("cannot be read, or a store fails", func(t *testing.T) {
		for name, fault := range map[string]func(b *bench, e evidenceapi.Evidence){
			"the file's item":      func(b *bench, _ evidenceapi.Evidence) { b.files.fail = errBoom },
			"the record":           func(b *bench, _ evidenceapi.Evidence) { b.st.fail["byID"] = errBoom },
			"the content":          func(b *bench, _ evidenceapi.Evidence) { b.files.openFail = errBoom },
			"content that is gone": func(b *bench, e evidenceapi.Evidence) { delete(b.files.content, "libs-local:"+e.Path) },
			"content that is not the item's": func(b *bench, e evidenceapi.Evidence) {
				b.files.content["libs-local:"+e.Path] = []byte("other bytes")
			},
			"the trusted keys":          func(b *bench, _ evidenceapi.Evidence) { b.keys.fail = errBoom },
			"the file's item, again":    func(b *bench, _ evidenceapi.Evidence) { b.files.fail, b.files.failAt = errBoom, 2 },
			"the verdict's write":       func(b *bench, _ evidenceapi.Evidence) { b.files.setFail = errBoom },
			"the record's create":       func(b *bench, _ evidenceapi.Evidence) { b.st.fail["create"] = errBoom },
			"a refusal from the reader": func(b *bench, _ evidenceapi.Evidence) { b.files.openFail = fmt.Errorf("blob: %w", kernel.ErrInvalid) },
		} {
			b := newBench(t)
			e := b.received(evidence(), b.envelope(statement(map[string]string{"sha256": subjectSHA}), "signer"))
			fault(b, e)
			err := b.run(e)
			// A document that could not be read was not refused: the same
			// run may succeed when it can.
			if err == nil || errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("%s: %v, want an error for the queue to retry", name, err)
			}
			if b.st.creates != 0 {
				t.Errorf("%s: a record was made", name)
			}
		}
	})
	t.Run("a job nothing can read", func(t *testing.T) {
		b := newBench(t)
		for _, payload := range []string{
			`{`, `null`, `{"path":".evidence/aa/bb/doc.json"}`, `{"repository":"libs-local","path":"org/app.jar"}`,
			`{"repository":"libs-local","path":".evidence/aa/bb/attachments/report.pdf"}`,
		} {
			b.log.Reset()
			if err := b.j.Run(t.Context(), work.WorkItem{Kind: lifecycle.JudgeKind, Key: "k", Payload: []byte(payload)}); err != nil {
				t.Errorf("payload %s: %v, want the job ended", payload, err)
			}
			if !strings.Contains(b.log.String(), "unreadable") {
				t.Errorf("payload %s: the log is %q", payload, b.log.String())
			}
		}
		if len(b.files.asked) != 0 {
			t.Errorf("a job that names no document read %q", b.files.asked)
		}
	})
	if lifecycle.JudgeKind != "evidence.judge" {
		t.Errorf("the kind is %q: work queued under the name it had is stranded", lifecycle.JudgeKind)
	}
}

// TestUnitJudgeSettles: the verdict is written by what the file is when
// the transaction reads it again, not by what it was when it was judged.
func TestUnitJudgeSettles(t *testing.T) {
	signedFile := func(b *bench) evidenceapi.Evidence {
		return b.received(evidence(), b.envelope(statement(map[string]string{"sha256": subjectSHA}), "signer"))
	}
	t.Run("removed meanwhile", func(t *testing.T) {
		b := newBench(t)
		e := signedFile(b)
		b.files.onOpen = func() { delete(b.files.held, "libs-local:"+e.Path) }
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		if _, ok := b.record(e.ID); ok || len(b.files.sets) != 0 {
			t.Error("a removed document was given a verdict or a record")
		}
	})
	t.Run("replaced meanwhile", func(t *testing.T) {
		b := newBench(t)
		e := signedFile(b)
		// The item names other content once the first document's bytes
		// were read: the verdict is of a document that is no longer there.
		b.files.onOpen = func() {
			f := b.files.held["libs-local:"+e.Path]
			f.SHA256 = attSHA
			b.files.held["libs-local:"+e.Path] = f
		}
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		if _, ok := b.record(e.ID); ok || len(b.files.sets) != 0 {
			t.Error("the verdict of a replaced document was written")
		}
	})
	t.Run("judged meanwhile", func(t *testing.T) {
		b := newBench(t)
		e := signedFile(b)
		other := e
		other.Verdict = evidenceapi.Verdict{Signature: evidenceapi.SignatureUnchecked, Reason: evidenceapi.ReasonUnknownKey}
		b.files.onOpen = func() {
			f := b.files.held["libs-local:"+e.Path]
			f.Properties = facts.Of(other)
			b.files.held["libs-local:"+e.Path] = f
		}
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		// The verdict that was written first stays.
		b.wantRecord(other)
		if len(b.files.sets) != 0 {
			t.Error("a second verdict was written over the first")
		}
	})
}

// TestUnitJudgeReactivation: evidence a member revoked and uploaded again
// arrives here as a file that is no longer revoked. The record stays
// revoked until this member has judged the document again, and then takes
// the new verdict, as the member that received the upload did.
func TestUnitJudgeReactivation(t *testing.T) {
	// revoked is a bench that holds e revoked in the index, with the file
	// as the member's reactivation left it: this member's first verdict,
	// and no revocation.
	revoked := func(t *testing.T) (*bench, evidenceapi.Evidence, evidenceapi.Evidence) {
		t.Helper()
		b := newBench(t)
		e := b.received(evidence(), b.envelope(statement(map[string]string{"sha256": subjectSHA}), "signer"))
		was := e
		was.RevokedBy, was.RevokedAt = "bob", time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
		if err := b.st.Store.EvidenceRecords().Create(t.Context(), asStored(was)); err != nil {
			t.Fatal(err)
		}
		f := b.files.held["libs-local:"+e.Path]
		f.Properties = facts.Of(e)
		b.files.held["libs-local:"+e.Path] = f
		return b, e, was
	}
	t.Run("the event asks, the job judges", func(t *testing.T) {
		b, e, was := revoked(t)
		b.reconcile(e)
		// Until it is judged again the record stays revoked.
		b.wantRecord(was)
		if len(b.q.asked) != 1 || b.q.asked[0].Kind != lifecycle.JudgeKind || b.q.asked[0].Key != e.ID {
			t.Fatalf("asked %+v, want the document's judgement", b.q.asked)
		}
		if err := b.j.Run(t.Context(), b.q.asked[0]); err != nil {
			t.Fatal(err)
		}
		want := e
		want.Verdict = trusted()
		b.wantRecord(want)
		if got, ok := b.verdictOf(e); !ok || got != want.Verdict {
			t.Errorf("the file's verdict is %+v, %v; want the new one", got, ok)
		}
		if b.st.creates != 0 || b.st.deletes != 0 {
			t.Errorf("a reactivation made %d creates and %d deletes, want the record kept", b.st.creates, b.st.deletes)
		}
		// Again: nothing is owed, and nothing is judged.
		opened := b.files.opened
		b.reconcile(e)
		if err := b.run(e); err != nil {
			t.Fatal(err)
		}
		if len(b.q.asked) != 1 || b.files.opened != opened {
			t.Errorf("a settled reactivation asked %d times and read the document %d times more", len(b.q.asked), b.files.opened-opened)
		}
	})
	t.Run("without a queue the file leads", func(t *testing.T) {
		b, e, _ := revoked(t)
		b.r.Work = nil
		b.reconcile(e)
		b.wantRecord(e)
	})
	t.Run("faults", func(t *testing.T) {
		for name, fault := range map[string]func(b *bench){
			"the request":        func(b *bench) { b.q.fail = errBoom },
			"the record":         func(b *bench) { b.st.fail["reactivate"] = errBoom },
			"the file's verdict": func(b *bench) { b.files.setFail = errBoom },
		} {
			b, e, was := revoked(t)
			fault(b)
			err := b.r.Reconcile(t.Context(), "libs-local", e.Path)
			if err == nil {
				err = b.run(e)
			}
			if !errors.Is(err, errBoom) {
				t.Errorf("%s: %v, want the fault", name, err)
			}
			if name != "the file's verdict" {
				b.wantRecord(was)
			}
		}
	})
}

// TestUnitEvidenceUnjudged: what the consumer does with a document that
// has no verdict. It takes the verdict of a record this member holds of
// the same document about the same content, tests the new place against
// that record, and otherwise asks for a judgement.
func TestUnitEvidenceUnjudged(t *testing.T) {
	// unjudged puts e's file without its verdict.
	unjudged := func(w *world, e evidenceapi.Evidence) {
		w.files.put(e)
		f := w.files.held[e.Subject.Repository+":"+e.Path]
		f.Properties = maps.Clone(f.Properties)
		delete(f.Properties, facts.Verdict)
		w.files.held[e.Subject.Repository+":"+e.Path] = f
	}
	hold := func(t *testing.T, w *world, e evidenceapi.Evidence) {
		t.Helper()
		if err := w.st.Store.EvidenceRecords().Create(t.Context(), asStored(e)); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a copy keeps the verdict", func(t *testing.T) {
		b := newBench(t)
		e := evidence()
		hold(t, b.world, e)
		// The member's copy claims another verdict's worth of nothing: its
		// file has none, and this member's record of the document decides.
		copied := at(e, "releases-local", "final/app.jar")
		unjudged(b.world, copied)
		b.reconcile(copied)
		b.wantRecord(copied)
		// Decided when the held record was, to the store's precision.
		got, ok := b.verdictOf(copied)
		want := asStored(e).Verdict
		decided := got.DecidedAt
		got.DecidedAt, want.DecidedAt = time.Time{}, time.Time{}
		if !ok || got != want || !decided.Equal(asStored(e).Verdict.DecidedAt) {
			t.Errorf("the copy's verdict is %+v at %v, %v; want the held record's, decided when it was", got, decided, ok)
		}
		if len(b.q.asked) != 0 || b.files.opened != 0 {
			t.Errorf("a copy was judged again: %d requests, %d reads", len(b.q.asked), b.files.opened)
		}
		// Another document about the same content has no verdict to take.
		another := copied
		another.Name = "other-" + docName
		another.SHA256 = attSHA
		another = at(another, "releases-local", "final/app.jar")
		unjudged(b.world, another)
		b.reconcile(another)
		if _, ok := b.record(another.ID); ok || len(b.q.asked) != 1 || b.q.asked[0].Key != another.ID {
			t.Errorf("another document was indexed, or asked %+v", b.q.asked)
		}
		var asked struct{ Repository, Path string }
		if err := json.Unmarshal(b.q.asked[0].Payload, &asked); err != nil || asked.Repository != "releases-local" || asked.Path != another.Path {
			t.Errorf("the request names %+v, %v", asked, err)
		}
	})
	t.Run("a revoked copy stays revoked", func(t *testing.T) {
		b := newBench(t)
		e := evidence()
		hold(t, b.world, e)
		copied := at(e, "releases-local", "final/app.jar")
		copied.RevokedBy, copied.RevokedAt = "bob", time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
		unjudged(b.world, copied)
		b.reconcile(copied)
		b.wantRecord(copied)
	})
	t.Run("the held record's entity, not the claim's", func(t *testing.T) {
		b := newBench(t)
		held := checkout()
		hold(t, b.world, held)
		// The placeholder of another type has the same content, the id, so
		// the same folder and document: only the held record says which
		// type the statement was signed for.
		claimed := held
		claimed.Subject.EntityType = "team"
		claimed = at(claimed, "proj-team-entity", register.EntityPath("team", "checkout"))
		unjudged(b.world, claimed)
		b.reconcile(claimed)
		if _, ok := b.record(claimed.ID); ok || len(b.files.sets) != 0 || len(b.q.asked) != 0 {
			t.Errorf("evidence of one entity was indexed for another: %d verdicts written, %d requests", len(b.files.sets), len(b.q.asked))
		}
		if logged := b.log.String(); strings.Count(logged, "\n") != 1 || !strings.Contains(logged, claimed.Path) {
			t.Errorf("the log is %q, want one line that names the path", logged)
		}
		// Where the held record's entity is, the copy is indexed.
		same := at(held, "other-service-entity", held.Subject.Path)
		unjudged(b.world, same)
		b.reconcile(same)
		scoped := same
		scoped.Subject.Project = ""
		b.wantRecord(scoped)
	})
	t.Run("a claim that describes the document otherwise", func(t *testing.T) {
		for name, change := range map[string]func(e *evidenceapi.Evidence){
			"predicate type": func(e *evidenceapi.Evidence) { e.PredicateType = "https://example.test/approval/v1" },
			"slug":           func(e *evidenceapi.Evidence) { e.PredicateSlug = "approval" },
			"category":       func(e *evidenceapi.Evidence) { e.PredicateCategory = "" },
			"stage":          func(e *evidenceapi.Evidence) { e.Stage = "DEV" },
			"attachment":     func(e *evidenceapi.Evidence) { e.Attachments = nil },
		} {
			b := newBench(t)
			e := evidence()
			hold(t, b.world, e)
			copied := at(e, "releases-local", "final/app.jar")
			change(&copied)
			unjudged(b.world, copied)
			b.reconcile(copied)
			// The verdict held is of the document as it was signed; the
			// judge reads that again and compares.
			if _, ok := b.record(copied.ID); ok || len(b.files.sets) != 0 || len(b.q.asked) != 1 {
				t.Errorf("%s: took the held verdict, or asked %+v", name, b.q.asked)
			}
		}
	})
	t.Run("nothing to take a verdict from", func(t *testing.T) {
		b := newBench(t)
		e := evidence()
		unjudged(b.world, e)
		// A record of the document that was at the path before goes; one
		// of this document stays for the judgement to settle.
		before := e
		before.SHA256 = attSHA
		hold(t, b.world, before)
		b.reconcile(e)
		if _, ok := b.record(e.ID); ok || len(b.q.asked) != 1 {
			t.Errorf("another document's record was left, or asked %+v", b.q.asked)
		}
		// Without a queue nothing is asked, and nothing fails.
		b.r.Work = nil
		b.reconcile(e)
		if len(b.q.asked) != 1 {
			t.Errorf("asked %d times", len(b.q.asked))
		}
	})
	t.Run("files that are not this server's evidence", func(t *testing.T) {
		b := newBench(t)
		e := evidence()
		b.files.held["libs-local:"+e.Path] = artifactsapi.EvidenceFile{
			Repository: "libs-local", Path: e.Path, SHA256: docSHA, Properties: map[string][]string{"some": {"property"}},
		}
		b.reconcile(e)
		broken := at(e, "libs-local", "org/broken.jar")
		unjudged(b.world, broken)
		f := b.files.held["libs-local:"+broken.Path]
		f.Properties[facts.Record] = []string{"{not json"}
		b.files.held["libs-local:"+broken.Path] = f
		b.reconcile(broken)
		misplaced := at(checkout(), "proj-service-entity", "org/checkout")
		unjudged(b.world, misplaced)
		hold(t, b.world, misplaced)
		b.reconcile(misplaced)
		if _, ok := b.record(misplaced.ID); ok || len(b.q.asked) != 0 || b.st.creates != 0 {
			t.Errorf("asked %+v, %d creates; want nothing asked or indexed, and the misplaced record gone", b.q.asked, b.st.creates)
		}
		if logged := b.log.String(); strings.Count(logged, "\n") != 1 || !strings.Contains(logged, broken.Path) {
			t.Errorf("the log is %q, want the broken file alone", logged)
		}
	})
	t.Run("store faults", func(t *testing.T) {
		e := evidence()
		copied := at(e, "releases-local", "final/app.jar")
		for name, c := range map[string]struct {
			held  bool
			fault func(b *bench)
		}{
			"the search":             {false, func(b *bench) { b.st.fail["search"] = errBoom }},
			"the request":            {false, func(b *bench) { b.q.fail = errBoom }},
			"the record at the path": {false, func(b *bench) { b.st.fail["byID"] = errBoom }},
			"the earlier record's delete": {false, func(b *bench) {
				before := copied
				before.SHA256 = attSHA
				hold(t, b.world, before)
				b.st.fail["delete"] = errBoom
			}},
			"the verdict's write": {true, func(b *bench) { b.files.setFail = errBoom }},
			"the record's create": {true, func(b *bench) { b.st.fail["create"] = errBoom }},
		} {
			b := newBench(t)
			if c.held {
				hold(t, b.world, e)
			}
			unjudged(b.world, copied)
			c.fault(b)
			if err := b.r.Reconcile(t.Context(), "releases-local", copied.Path); !errors.Is(err, errBoom) {
				t.Errorf("%s: %v, want the fault, for the bus to retry", name, err)
			}
		}
	})
}
