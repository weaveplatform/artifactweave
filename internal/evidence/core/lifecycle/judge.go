package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// JudgeKind is the work kind that judges one document a federated member
// sent. It is stored with the queued work: renaming it strands what is
// queued under the old name.
const JudgeKind = "evidence.judge"

// maxDocument is the most bytes of a document the judge reads: the largest
// a create accepts (evidencehttp.FileSizeLimitMB, 16 MiB), which every
// member enforces, so a longer one was never created as evidence. The two
// numbers must stay equal.
const maxDocument = 16 << 20

var (
	// errChanged reports a document whose bytes are not the ones its item
	// names, which a read during an overwrite gives: the queue tries again.
	errChanged = errors.New("evidence: the document changed while it was read")
	// errUnread reports a document whose content could not be read. The
	// cause is given as text: were it wrapped, a cause that matches
	// kernel.ErrInvalid would read as a document refused for good.
	errUnread = errors.New("evidence: the document cannot be read")
)

// judgement is the payload of JudgeKind.
type judgement struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
}

// Judger judges the documents the Reconciler could not index for want of a
// verdict, and those a member reactivated: it reads the signed bytes,
// which the sender could not choose without the signer's key, and tests
// against them what the file's properties claim.
type Judger struct {
	Reconciler

	Judge verify.Judge
	// Now is the clock of a verdict; nil is time.Now.
	Now func() time.Time
}

func (j Judger) now() time.Time {
	if j.Now == nil {
		return time.Now()
	}
	return j.Now()
}

// Run is the handler of JudgeKind. Its four results:
//
//   - The file is gone: done. The event of its removal deletes the record.
//   - The file has a verdict and no reactivation is owed: the record is
//     made to agree with it, and nothing is judged. A verdict is fixed once
//     written (ruling R17), and a job that runs twice must not decide a
//     second time.
//   - The document does not parse, is not about the subject its path and
//     properties name, or breaks the entity rule: no record, one log line
//     that names the path, done. Trying again would read the same bytes.
//   - The file cannot be read, or a store fails: the error is returned,
//     and the queue tries again and parks the work after its last attempt.
//
// Otherwise the document is judged against this member's trusted keys and
// roots, outside any transaction, and one transaction then writes the
// verdict to the file and creates the record. The verdict's time is this
// member's; the creator and the creation time are the original's (ruling
// R13). For a reactivation the transaction clears the record's revocation
// with the new verdict instead (port.EvidenceStore.Reactivate).
func (j Judger) Run(ctx context.Context, item work.WorkItem) error {
	var p judgement
	if err := json.Unmarshal(item.Payload, &p); err != nil || p.Repository == "" || !document(p.Path) {
		// As an unreadable event: it never becomes readable.
		j.log().WarnContext(ctx, "evidence judgement unreadable; skipped", "key", item.Key, "error", err)
		return nil
	}
	f, due, err := j.owed(ctx, p)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return err
	case len(f.Properties[facts.Verdict]) != 0 && !due:
		return j.agree(ctx, p)
	}
	claim, err := j.claim(ctx, f)
	if err != nil {
		if errors.Is(err, kernel.ErrInvalid) {
			j.log().WarnContext(ctx, "evidence file is not the evidence it claims to be; not indexed",
				"repository", p.Repository, "path", p.Path, "error", err)
			return nil
		}
		return err
	}
	v, err := j.verdict(ctx, claim)
	if err != nil {
		return fmt.Errorf("evidence: judge %s:%s: %w", p.Repository, p.Path, err)
	}
	return j.settle(ctx, p, f.SHA256, v)
}

// owed reads the file p names and whether a reactivation is owed: its
// record is revoked and the file no longer is.
func (j Judger) owed(ctx context.Context, p judgement) (artifactsapi.EvidenceFile, bool, error) {
	f, err := j.Files.File(ctx, p.Repository, p.Path)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			return f, false, err //nolint:wrapcheck // the caller matches it
		}
		return f, false, fmt.Errorf("evidence: read %s:%s: %w", p.Repository, p.Path, err)
	}
	have, err := j.Store.EvidenceRecords().ByID(ctx, register.ID(p.Repository, p.Path))
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return f, false, nil
	case err != nil:
		return f, false, fmt.Errorf("evidence: record of %s:%s: %w", p.Repository, p.Path, err)
	}
	return f, reactivated(have, f), nil
}

// agree makes the record what the file says, as an event of the file would.
func (j Judger) agree(ctx context.Context, p judgement) error {
	return j.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // Reconcile names its failures
		return j.Reconcile(ctx, p.Repository, p.Path)
	})
}

// parsed is a document's signed content.
type parsed struct {
	bundle   bool
	sigstore attest.Bundle
	envelope attest.Envelope
}

// claim returns what f's properties say f is, after testing it against
// f's signed statement. A refusal matches kernel.ErrInvalid; any other
// error is a fault to try again after.
//
// The properties and the path are the sender's, the statement is the
// signer's. Below the entities folder the path must be the placeholder of
// the claimed type and id and the statement's digest exactly that type and
// id; elsewhere a claim to be an entity's is refused and the statement's
// digest must be the SHA-256 the folder is named for (register.Placed and
// register.Names, the rules a create is held to). The rest of what a create
// takes from the statement must be what it says too (described).
func (j Judger) claim(ctx context.Context, f artifactsapi.EvidenceFile) (claimed, error) {
	c, err := facts.ClaimOf(f.Repository, f.Path, f.SHA256, f.Size, f.Properties)
	if err != nil {
		return claimed{}, err //nolint:wrapcheck // names the property
	}
	if !register.Placed(c.Subject) || !filed(c) {
		return claimed{}, fmt.Errorf("%w: its subject is not at the place its type names", kernel.ErrInvalid)
	}
	if c.Generated {
		// As in Reconciler.unjudged, for a claim that changed once it was
		// queued: judged, it would be a generated record that is verified.
		return claimed{}, fmt.Errorf("%w: it claims to be evidence a server wrote itself", kernel.ErrInvalid)
	}
	if c.Subject.Type == evidenceapi.SubjectEntity && c.Subject.SHA256 != register.EntityDigest(c.Subject.EntityID) {
		// The folder is named for the placeholder's content, the id.
		return claimed{}, fmt.Errorf("%w: its folder is not the entity's", kernel.ErrInvalid)
	}
	if f.Size > maxDocument {
		return claimed{}, fmt.Errorf("%w: it is larger than a document may be", kernel.ErrInvalid)
	}
	raw, err := j.read(ctx, f)
	if err != nil {
		return claimed{}, err
	}
	doc, statement, err := parse(raw)
	if err != nil {
		return claimed{}, err
	}
	if !register.Names(c.Subject, statement.Subject[0].Digest) {
		return claimed{}, fmt.Errorf("%w: its statement is not about its subject", kernel.ErrInvalid)
	}
	if err := described(c, statement); err != nil {
		return claimed{}, err
	}
	return claimed{record: c, doc: doc}, nil
}

// filed reports whether e's document lies in the folder of the subject it
// names. A deletion finds evidence by its folder, so a document that named
// another subject would be shown for a file it does not go with.
func filed(e evidenceapi.Evidence) bool {
	return path.Dir(e.Path) == register.Folder(e.Subject.Path, e.Subject.SHA256)
}

// described refuses a claim that does not say of the document what its
// statement does: the predicate type with the slug and category that follow
// from it, the stage, and each attachment the statement names. Readers show
// these beside the verdict, so a member could otherwise pass a verified
// document off as one of another kind.
//
// An attachment is not tested when the statement names none, since a create
// takes one the signer said nothing of (service.attachment). The creator,
// the time and the provider are in no statement: they stay the member's
// word.
func described(c evidenceapi.Evidence, st attest.Statement) error {
	slug := register.Slug(st.PredicateType)
	if c.PredicateType != st.PredicateType || c.PredicateSlug != slug || c.PredicateCategory != register.Category(slug) ||
		c.Stage != st.Stage {
		return fmt.Errorf("%w: its predicate type or stage is not its statement's", kernel.ErrInvalid)
	}
	if len(st.Attachments) == 0 {
		return nil
	}
	for _, a := range c.Attachments {
		if !slices.ContainsFunc(st.Attachments, func(named attest.AttachmentRef) bool {
			return strings.EqualFold(named.SHA256, a.SHA256) && named.Type == a.Type && (named.Name == "" || named.Name == a.Name)
		}) {
			return fmt.Errorf("%w: its statement does not name its attachment", kernel.ErrInvalid)
		}
	}
	return nil
}

// alike reports whether a and b, records of one document, say the same of
// it in what described tests.
func alike(a, b evidenceapi.Evidence) bool {
	return a.PredicateType == b.PredicateType && a.PredicateSlug == b.PredicateSlug &&
		a.PredicateCategory == b.PredicateCategory && a.Stage == b.Stage &&
		slices.EqualFunc(a.Attachments, b.Attachments, func(x, y evidenceapi.Attachment) bool {
			return x.SHA256 == y.SHA256 && x.Name == y.Name && x.Type == y.Type
		})
}

// claimed is a document with what it claims, found to be about its subject.
type claimed struct {
	record evidenceapi.Evidence
	doc    parsed
}

// read returns f's bytes, which must be the ones its item names.
func (j Judger) read(ctx context.Context, f artifactsapi.EvidenceFile) ([]byte, error) {
	rc, err := j.Files.Open(ctx, f.Repository, f.Path)
	if err != nil {
		return nil, fmt.Errorf("%s:%s: %w: %v", f.Repository, f.Path, errUnread, err) //nolint:errorlint // see errUnread
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(io.LimitReader(rc, maxDocument+1))
	if err != nil {
		return nil, fmt.Errorf("%s:%s: %w: %v", f.Repository, f.Path, errUnread, err) //nolint:errorlint // see errUnread
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != f.SHA256 {
		return nil, fmt.Errorf("%s:%s: %w", f.Repository, f.Path, errChanged)
	}
	return raw, nil
}

// parse reads a stored document as a create detects it: a Sigstore bundle
// by its media type, anything else as a DSSE envelope.
func parse(raw []byte) (parsed, attest.Statement, error) {
	var (
		doc parsed
		err error
	)
	if attest.IsBundle(raw) {
		if doc.sigstore, err = attest.ParseBundle(raw); err != nil {
			return parsed{}, attest.Statement{}, err //nolint:wrapcheck // attest names the fault
		}
		doc.bundle, doc.envelope = true, doc.sigstore.Envelope()
	} else if doc.envelope, err = attest.ParseEnvelope(raw); err != nil {
		return parsed{}, attest.Statement{}, err //nolint:wrapcheck // attest names the fault
	}
	statement, err := attest.ParseStatement(doc.envelope.Payload)
	if err != nil {
		return parsed{}, attest.Statement{}, err //nolint:wrapcheck // attest names the fault
	}
	return doc, statement, nil
}

// verdict judges c's document now, as a create does: a bundle whole, any
// other document by its envelope.
func (j Judger) verdict(ctx context.Context, c claimed) (evidenceapi.Verdict, error) {
	if c.doc.bundle {
		return j.Judge.Bundle(ctx, c.doc.sigstore, j.now()) //nolint:wrapcheck // Run names the document
	}
	return j.Judge.Envelope(ctx, c.doc.envelope, j.now()) //nolint:wrapcheck // Run names the document
}

// settle writes the verdict v of the document with the digest sha256 in
// one transaction, deciding again what is owed from the file as it is then:
// the document may have been removed, replaced, or judged by another run
// since it was read. Each of those has its own event, so nothing is lost
// by leaving them to it.
func (j Judger) settle(ctx context.Context, p judgement, sha256 string, v evidenceapi.Verdict) error {
	return j.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		f, due, err := j.owed(ctx, p)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return err
		case f.SHA256 != sha256:
			return nil
		case due:
			return j.reactivate(ctx, p, v)
		case len(f.Properties[facts.Verdict]) != 0:
			return j.Reconcile(ctx, p.Repository, p.Path)
		}
		if err := j.Files.SetProperties(ctx, p.Repository, p.Path, facts.OfVerdict(v)); err != nil {
			return fmt.Errorf("evidence: record the verdict on %s:%s: %w", p.Repository, p.Path, err)
		}
		return j.Reconcile(ctx, p.Repository, p.Path)
	})
}

// reactivate clears the revocation of the record of p's document with the
// verdict v and writes v to the file, the two writes a reactivation on the
// member that received the upload makes (service.reactivate). The record's
// other facts stay as they were stored.
func (j Judger) reactivate(ctx context.Context, p judgement, v evidenceapi.Verdict) error {
	if err := j.Store.EvidenceRecords().Reactivate(ctx, register.ID(p.Repository, p.Path), v); err != nil {
		return fmt.Errorf("evidence: reactivate the record of %s:%s: %w", p.Repository, p.Path, err)
	}
	if err := j.Files.SetProperties(ctx, p.Repository, p.Path, facts.OfVerdict(v)); err != nil {
		return fmt.Errorf("evidence: record the verdict on %s:%s: %w", p.Repository, p.Path, err)
	}
	return nil
}
