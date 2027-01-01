package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// CreateRequest is a signed document posted about the file at Path of
// Repository, which may be a virtual repository.
type CreateRequest struct {
	Repository, Path string
	// ProviderID is the request's providerId, the system that supplies the
	// evidence.
	ProviderID string
	// Body is the request's bytes, which become the evidence file's.
	Body []byte
}

var (
	// errDuplicate is P23 ruling R6's 409 [I].
	errDuplicate = apierror.New(http.StatusConflict, "The subject already holds this evidence document")
	// errDigest refuses a statement about other content than the file's.
	errDigest = apierror.New(http.StatusBadRequest, "the statement's subject sha256 digest is not the file's sha256")
	// errAttachment is the one answer for an attachment the caller may not
	// read, one that does not exist and one whose digest is not the
	// request's, so the request discloses nothing about a file.
	errAttachment = apierror.New(http.StatusBadRequest,
		"the attachment is not a file the caller can read with the sha256 the request gives")
	// errSubjectBusy answers a subject that was deleted and deployed again,
	// more than once, while the create held its place.
	errSubjectBusy = apierror.New(http.StatusConflict, "The subject changed during the request; send it again")
)

// resolved is the file a request's path names: the subject in the
// repository that stores it, and how the caller's permissions see it.
type resolved struct {
	subject artifactsapi.EvidenceSubject
	target  target
	// entity is set for a free entity named by its address: the create
	// stores its placeholder, which may not exist yet.
	entity *Entity
	// name and version are the package version the request named, if it
	// named one.
	name, version string
	// stage is the current stage of the release bundle version the file is
	// the statement of, which a prepared statement carries.
	stage string
}

// denied refuses a caller without the permission: anonymous is told to
// authenticate, a user that they lack the right.
func denied(p kernel.Principal) error {
	if p.Anonymous {
		return kernel.ErrUnauthenticated
	}
	return kernel.ErrForbidden
}

// subjectError is the answer for a subject that EvidenceFiles did not
// return: missing is 7.x's 404, and a folder and an evidence file are 400
// [I]. A file a remote repository has not cached is missing: nothing is
// fetched for it.
func subjectError(err error, key, p string) error {
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return fileNotFound(key, p)
	case errors.Is(err, kernel.ErrInvalid):
		return badRequestf("%s/%s is not a file evidence can be attached to", key, p)
	default:
		return fmt.Errorf("evidence subject %s/%s: %w", key, p, err)
	}
}

// createSubject finds the file a create is about and checks the caller's
// right to attach evidence to it.
//
// In a local, federated or remote repository the right is asked before the
// file is looked up, so a refusal says nothing about whether the file
// exists. A remote repository's file is the one in its cache, and the
// right is asked on the remote repository (P23 decision 71). A
// virtual repository is never asked itself: no permission target can name
// one. Its member that holds the file is, and a file the caller may not
// read there answers as a file no member holds.
//
// In a storing repository only the statement of a release bundle version
// that is no draft takes evidence (attachable).
func (s *Service) createSubject(ctx context.Context, p kernel.Principal, key, subjectPath string) (resolved, error) {
	c, err := s.repository(ctx, key)
	if err != nil {
		return resolved{}, err
	}
	if c.Class == repo.Virtual {
		subject, err := s.Files.Locate(ctx, key, subjectPath)
		if err != nil {
			return resolved{}, subjectError(err, key, subjectPath)
		}
		member, err := s.Repositories.Get(ctx, subject.Repository)
		if err != nil {
			return resolved{}, subjectError(err, key, subjectPath)
		}
		t := targetOf(member, subject.Path)
		if !s.allow(ctx, t, subject.Path, authority.Read) {
			return resolved{}, fileNotFound(key, subjectPath)
		}
		if !s.allow(ctx, t, subject.Path, authority.Create) {
			return resolved{}, denied(p)
		}
		if member.StoresBundlesV2() {
			if _, err := s.attachable(ctx, member.Key, subject.Path); err != nil {
				return resolved{}, err
			}
		}
		return resolved{subject: subject, target: t}, nil
	}
	t := targetOf(c, subjectPath)
	if !s.allow(ctx, t, subjectPath, authority.Create) {
		return resolved{}, denied(p)
	}
	if c.StoresBundlesV2() {
		if _, err := s.attachable(ctx, c.Key, subjectPath); err != nil {
			return resolved{}, err
		}
	}
	subject, err := s.Files.Subject(ctx, c.Key, subjectPath)
	if err != nil {
		return resolved{}, subjectError(err, key, subjectPath)
	}
	return resolved{subject: subject, target: t}, nil
}

// readable finds the file at p of the repository key, which may be a
// virtual one, if the caller may read it.
func (s *Service) readable(ctx context.Context, key, p string) (artifactsapi.EvidenceSubject, bool) {
	c, err := s.repository(ctx, key)
	if err != nil {
		return artifactsapi.EvidenceSubject{}, false
	}
	subject, err := s.Files.Locate(ctx, key, p)
	if err != nil {
		return artifactsapi.EvidenceSubject{}, false
	}
	if c.Class == repo.Virtual {
		if c, err = s.Repositories.Get(ctx, subject.Repository); err != nil {
			return artifactsapi.EvidenceSubject{}, false
		}
	}
	return subject, s.allow(ctx, targetOf(c, subject.Path), subject.Path, authority.Read)
}

// attachment checks the request's attachment against the statement and the
// file it names, and returns it as the record will hold it, without its
// path. It returns nil for a request without one.
func (s *Service) attachment(ctx context.Context, doc document) (*evidenceapi.Attachment, error) {
	if len(doc.attachments) == 0 {
		return nil, nil //nolint:nilnil // no attachment is not an error
	}
	in := doc.attachments[0]
	file, ok := s.readable(ctx, in.Repository, in.Path)
	if !ok || !strings.EqualFold(file.SHA256, in.SHA256) {
		return nil, errAttachment
	}
	out := &evidenceapi.Attachment{Name: path.Base(file.Path), SHA256: file.SHA256}
	if len(doc.statement.Attachments) == 0 {
		return out, nil
	}
	for _, named := range doc.statement.Attachments {
		if strings.EqualFold(named.SHA256, file.SHA256) {
			if named.Name != "" {
				out.Name = named.Name
			}
			out.Type = named.Type
			return out, nil
		}
	}
	return nil, badRequestf("the statement names no attachment with the sha256 of the request's attachment")
}

// verdict judges the document at the time at: a bundle whole, with its
// certificate or its key hint, and any other document by its envelope.
func (s *Service) verdict(ctx context.Context, doc document, at time.Time) (evidenceapi.Verdict, error) {
	var (
		v   evidenceapi.Verdict
		err error
	)
	if doc.bundle {
		v, err = s.Judge.Bundle(ctx, doc.sigstore, at)
	} else {
		v, err = s.Judge.Envelope(ctx, doc.envelope, at)
	}
	if err != nil {
		return evidenceapi.Verdict{}, fmt.Errorf("judge evidence: %w", err)
	}
	return v, nil
}

// Create stores a signed document as evidence about a file and returns its
// record.
//
// Everything that reads is done before the transaction: the subject and
// the caller's right to it, the document, the attachment and the verdict.
// The transaction then asks the caller's authority as it is now, locks the
// subject, and decides by the locked file's digest, so a subject
// overwritten since the first read refuses the create and two creates for
// one subject run one after the other.
func (s *Service) Create(ctx context.Context, req CreateRequest) (evidenceapi.Evidence, error) {
	return s.create(ctx, req, func(p kernel.Principal) (resolved, error) {
		return s.createSubject(ctx, p, req.Repository, trimPath(req.Path))
	})
}

// create is Create for the subject find returns, which find has checked
// the caller's right to.
func (s *Service) create(
	ctx context.Context, req CreateRequest, find func(kernel.Principal) (resolved, error),
) (evidenceapi.Evidence, error) {
	if s.EdgeRole {
		return evidenceapi.Evidence{}, errEdge
	}
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return evidenceapi.Evidence{}, kernel.ErrUnauthenticated
	}
	found, err := find(p)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	about, err := describe(found)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	doc, err := parseDocument(req.Body)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	if !register.Names(about, doc.statement.Subject[0].Digest) {
		if about.Type == evidenceapi.SubjectEntity {
			return evidenceapi.Evidence{}, errStatementEntity
		}
		return evidenceapi.Evidence{}, errDigest
	}
	if err := hasDigest(about); err != nil {
		return evidenceapi.Evidence{}, err
	}
	name, version, err := s.leadOf(ctx, found)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	if name != "" {
		about.Type, about.Name, about.Version = evidenceapi.SubjectPackage, name, version
	}
	// Before the attachment is checked: a client deletes the attachment's
	// source once its first upload is stored, and the same post, sent again
	// to reactivate the evidence, must not be refused for it.
	// A copy the subject holds active is answered as the duplicate it is,
	// not as a missing attachment.
	active, revoked, err := s.copies(ctx, found.subject, doc.sha256)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	held := active || revoked != nil
	var att *evidenceapi.Attachment
	if !held {
		if att, err = s.attachment(ctx, doc); err != nil {
			return evidenceapi.Evidence{}, err
		}
	}
	at := s.now()
	v, err := s.verdict(ctx, doc, at)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	slug := register.Slug(doc.statement.PredicateType)
	e := evidenceapi.Evidence{
		Subject: about, SHA256: doc.sha256, Size: int64(len(doc.raw)),
		PredicateType: doc.statement.PredicateType, PredicateSlug: slug, PredicateCategory: register.Category(slug),
		ProviderID: req.ProviderID, Stage: doc.statement.Stage, CreatedAt: at, CreatedBy: p.Name,
		Verdict: v,
	}
	if att != nil {
		e.Attachments = []evidenceapi.Attachment{*att}
	}
	var out evidenceapi.Evidence
	once := func() error {
		return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // write names its failures
			var err error
			out, err = s.write(ctx, found, doc, e, !held)
			return err
		})
	}
	err = once()
	if errors.Is(err, errPlaceholder) {
		// Another create may have stored the same placeholder first, which
		// ends this transaction and tells no more than that. A second one
		// reads what is there: the entity's id, or something else.
		if err = once(); errors.Is(err, errPlaceholder) {
			err = placeholderChanged(found.subject.Repository, found.subject.Path)
		}
	}
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	return out, nil
}

// errPlaceholder is a create whose entity's placeholder could not be
// stored for what is at its path.
var errPlaceholder = errors.New("the entity's placeholder conflicts with another file")

// copies looks among the subject's evidence, of its present content, for
// the document with the SHA-256 sha256: whether an unrevoked record holds
// it, and the newest revoked record that does, nil when there is none.
func (s *Service) copies(
	ctx context.Context, subject artifactsapi.EvidenceSubject, sha256 string,
) (active bool, revoked *evidenceapi.Evidence, err error) {
	q := evidenceapi.Query{
		Repository: subject.Repository, Path: subject.Path, SHA256: subject.SHA256,
		DocumentSHA256: sha256, IncludeRevoked: true,
	}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		found, next, err := s.Store.EvidenceRecords().Search(ctx, q, page)
		if err != nil {
			return false, nil, fmt.Errorf("find the document among the subject's evidence: %w", err)
		}
		for _, e := range found {
			switch {
			case e.RevokedAt.IsZero():
				active = true
			case revoked == nil:
				revoked = &e
			}
		}
		if next == "" {
			return active, revoked, nil
		}
		page.After = next
	}
}

// reactivate makes old, a revoked record of the document a create just
// posted again, active under its id, with the verdict v of this upload
// (P23 ruling R6). The record's other facts, its creation time, creator
// and attachment among them, stay as they were stored [I].
//
// The old verdict is not restored: a key that has since stopped being
// trusted would read as verified.
func (s *Service) reactivate(ctx context.Context, old evidenceapi.Evidence, v evidenceapi.Verdict) (evidenceapi.Evidence, error) {
	if err := s.Store.EvidenceRecords().Reactivate(ctx, old.ID, v); err != nil {
		return old, fmt.Errorf("reactivate the evidence record: %w", err)
	}
	old.RevokedAt, old.RevokedBy, old.Verdict = time.Time{}, "", v
	if err := s.Files.SetProperties(ctx, old.Subject.Repository, old.Path, facts.OfReactivation(v)); err != nil {
		return old, fmt.Errorf("record the reactivation on the evidence file: %w", err)
	}
	return old, nil
}

// write is Create's transaction. Nothing in it may fail a statement and
// go on: PostgreSQL aborts the transaction at the first failure, and a
// nested transaction's error fails this one even if it is dropped. So a
// duplicate and an attachment already stored are found by reading, under
// the subject's lock, never by a write that conflicts.
//
// checked says the request's attachment was checked before the
// transaction, which Create leaves out when it found a copy of the
// document among the subject's evidence.
func (s *Service) write(
	ctx context.Context, found resolved, doc document, e evidenceapi.Evidence, checked bool,
) (evidenceapi.Evidence, error) {
	subject := found.subject
	// First, before any other lock: it takes the authority guard.
	if err := s.Authority.AllowCurrent(
		ctx, found.target.resource, found.target.repo, subject.Path, authority.Create,
	); err != nil {
		return e, err //nolint:wrapcheck // the typed refusal carries its status
	}
	if found.entity != nil {
		_, err := s.Files.PutEntity(ctx, subject.Repository, found.entity.Type, found.entity.ID)
		if errors.Is(err, kernel.ErrConflict) {
			return e, fmt.Errorf("%w: %w", errPlaceholder, err)
		}
		if err != nil {
			return e, fmt.Errorf("store the entity's placeholder: %w", err)
		}
	}
	locked, err := s.Files.LockSubject(ctx, subject.Repository, subject.Path)
	switch {
	case errors.Is(err, kernel.ErrConflict):
		return e, errSubjectBusy
	case err != nil:
		return e, subjectError(err, subject.Repository, subject.Path)
	case locked.SHA256 != subject.SHA256:
		// Overwritten since the statement was compared with it.
		if e.Subject.Type == evidenceapi.SubjectEntity {
			return e, placeholderChanged(subject.Repository, subject.Path)
		}
		return e, errDigest
	}
	records := s.Store.EvidenceRecords()
	// Decided again under the lock: a revocation or another create of the
	// document may have committed since Create looked.
	active, revoked, err := s.copies(ctx, subject, e.SHA256)
	switch {
	case err != nil:
		return e, err
	case active:
		return e, errDuplicate
	case revoked != nil:
		if revoked.Generated {
			// The server's own evidence keeps the verdict it was stored with.
			e.Verdict = revoked.Verdict
		}
		return s.reactivate(ctx, *revoked, e.Verdict)
	case !checked:
		// The copy Create found is gone, and the attachment of a new record
		// was never checked.
		return e, errSubjectBusy
	}
	folder := register.Folder(subject.Path, subject.SHA256)
	for i, a := range e.Attachments {
		a.Path = register.AttachmentPath(folder, a.SHA256, a.Name)
		e.Attachments[i] = a
		stored, err := s.stored(ctx, subject.Repository, a.Path)
		if err != nil {
			return e, err
		}
		if stored {
			// The path holds the content's whole digest: the same attachment,
			// which another document of this subject brought.
			continue
		}
		err = s.Files.Put(ctx, artifactsapi.EvidenceFile{
			Repository: subject.Repository, Path: a.Path, SHA256: a.SHA256,
			Properties: facts.OfAttachment(subject.Path), CreatedBy: e.CreatedBy,
		})
		if errors.Is(err, kernel.ErrInvalid) {
			// Its content went, or its name is no file's, since it was read.
			return e, errAttachment
		}
		if err != nil {
			return e, fmt.Errorf("store the attachment: %w", err)
		}
	}
	// Two documents that differ can share a millisecond and the start of
	// their digests; the later one takes the next free millisecond.
	at := e.CreatedAt
	for {
		e.Name = register.FileName(e.PredicateSlug, at, e.SHA256, doc.bundle)
		e.Path = path.Join(folder, e.Name)
		taken, err := s.stored(ctx, subject.Repository, e.Path)
		if err != nil {
			return e, err
		}
		if !taken {
			break
		}
		at = at.Add(time.Millisecond)
	}
	e.ID = register.ID(subject.Repository, e.Path)
	if err := s.Files.Put(ctx, artifactsapi.EvidenceFile{
		Repository: subject.Repository, Path: e.Path, Content: doc.raw,
		Properties: facts.Of(e), CreatedBy: e.CreatedBy,
	}); err != nil {
		return e, fmt.Errorf("store the evidence file: %w", err)
	}
	if err := records.Create(ctx, e); err != nil {
		return e, fmt.Errorf("store the evidence record: %w", err)
	}
	return e, nil
}

// stored reports whether an evidence file is at p of repository. It reads,
// so it fails no statement of the transaction it runs in.
func (s *Service) stored(ctx context.Context, repository, p string) (bool, error) {
	return storedFile(ctx, s.Files, repository, p)
}

func storedFile(ctx context.Context, files artifactsapi.EvidenceFiles, repository, p string) (bool, error) {
	rc, err := files.Open(ctx, repository, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for the evidence file %s/%s: %w", repository, p, err)
	}
	_ = rc.Close()
	return true, nil
}
