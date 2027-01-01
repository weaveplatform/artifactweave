package service

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Recorder stores the evidence the server makes itself
// (evidenceapi.Recorder). It is not Service.Create without a principal: it
// asks no permission, takes no attachment and judges no signature, and
// shares only what a record and its file are.
type Recorder struct {
	Store port.Store
	Files artifactsapi.EvidenceFiles
}

var _ evidenceapi.Recorder = Recorder{}

// Record stores g, in the transaction in ctx or one of its own.
func (r Recorder) Record(ctx context.Context, g evidenceapi.Generated) (evidenceapi.Evidence, error) {
	doc, err := parseDocument(g.Envelope)
	if err != nil {
		return evidenceapi.Evidence{}, fmt.Errorf("generated evidence %s: %w: %w", g.Name, kernel.ErrInvalid, err)
	}
	slug := register.Slug(doc.statement.PredicateType)
	at := g.CreatedAt.UTC().Truncate(time.Microsecond)
	e := evidenceapi.Evidence{
		Name: g.Name, SHA256: doc.sha256, Size: int64(len(doc.raw)),
		PredicateType: doc.statement.PredicateType, PredicateSlug: slug, PredicateCategory: register.Category(slug),
		ProviderID: g.ProviderID, Stage: doc.statement.Stage, CreatedAt: at, CreatedBy: g.CreatedBy, Generated: true,
		Verdict: evidenceapi.Verdict{
			Signature: evidenceapi.SignatureUnchecked, KeyAlias: g.KeyAlias,
			Reason: evidenceapi.ReasonGenerated, DecidedAt: at,
		},
	}
	// Told apart from the transaction's error: an error returned from a
	// nested transaction fails the caller's whole transaction, and a caller
	// that repeats a write goes on after this one.
	taken := false
	err = r.Store.Tx(ctx, func(ctx context.Context) error {
		taken = false
		subject, err := r.Files.LockSubject(ctx, g.Repository, g.SubjectPath)
		if err != nil {
			return fmt.Errorf("the subject %s/%s of generated evidence: %w", g.Repository, g.SubjectPath, err)
		}
		e.Subject = evidenceapi.Subject{
			Type: fileSubjectType(subject.Repository, subject.Path), Repository: subject.Repository,
			Path: subject.Path, SHA256: subject.SHA256,
		}
		if !register.Names(e.Subject, doc.statement.Subject[0].Digest) {
			return fmt.Errorf("generated evidence %s is not about %s/%s: %w",
				g.Name, g.Repository, g.SubjectPath, kernel.ErrInvalid)
		}
		e.Path = path.Join(register.Folder(subject.Path, subject.SHA256), g.Name)
		e.ID = register.ID(subject.Repository, e.Path)
		if taken, err = storedFile(ctx, r.Files, subject.Repository, e.Path); err != nil || taken {
			return err
		}
		if err := r.Files.Put(ctx, artifactsapi.EvidenceFile{
			Repository: subject.Repository, Path: e.Path, Content: doc.raw,
			Properties: facts.Of(e), CreatedBy: e.CreatedBy,
		}); err != nil {
			return fmt.Errorf("store the generated evidence file: %w", err)
		}
		if err := r.Store.EvidenceRecords().Create(ctx, e); err != nil {
			return fmt.Errorf("store the generated evidence record: %w", err)
		}
		return nil
	})
	switch {
	case errors.Is(err, kernel.ErrConflict):
		// The subject's lock, the file store and the record store report a
		// conflict of their own with this sentinel. It has failed the
		// caller's transaction, so it must not read as the name being
		// taken; a retry meets the state the other writer left.
		return evidenceapi.Evidence{}, fmt.Errorf("generated evidence %s: %w: %s", g.Name, kernel.ErrStore, err.Error())
	case err != nil:
		return evidenceapi.Evidence{}, err //nolint:wrapcheck // the callback names its failures
	case taken:
		return evidenceapi.Evidence{}, fmt.Errorf("generated evidence %s: %w", e.Path, kernel.ErrConflict)
	}
	return e, nil
}

// Remove removes the evidence called name about the file at subjectPath.
func (r Recorder) Remove(ctx context.Context, repository, subjectPath, name string) error {
	return r.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		found, err := r.take(ctx, evidenceapi.Query{
			Repository: repository, Path: subjectPath, DocumentName: name, IncludeRevoked: true,
		})
		if err != nil {
			return err
		}
		for _, e := range found {
			// A repository that is gone took its files along.
			if err := r.Files.Delete(ctx, repository, e.Path); err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return fmt.Errorf("remove the evidence file %s/%s: %w", repository, e.Path, err)
			}
		}
		return nil
	})
}

// RemoveSubject removes all evidence about the file at subjectPath, with
// the folder that holds it.
func (r Recorder) RemoveSubject(ctx context.Context, repository, subjectPath string) error {
	return r.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		// A create holds the subject's lock until it commits. Waiting for it
		// here lets its record be found; one that comes later finds the
		// subject gone once this transaction has removed it.
		switch _, err := r.Files.Subject(ctx, repository, subjectPath); {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return fmt.Errorf("the subject %s/%s of evidence: %w", repository, subjectPath, err)
		default:
			if _, err := r.Files.LockSubject(ctx, repository, subjectPath); err != nil {
				return fmt.Errorf("the subject %s/%s of evidence: %w", repository, subjectPath, err)
			}
		}
		for {
			found, err := r.take(ctx, evidenceapi.Query{Repository: repository, Path: subjectPath, IncludeRevoked: true})
			if err != nil {
				return err
			}
			if len(found) == 0 {
				break
			}
		}
		folder := artifactsapi.EvidenceSubjectFolder(subjectPath)
		if err := r.Files.DeleteFolder(ctx, repository, folder); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("remove the evidence folder %s/%s: %w", repository, folder, err)
		}
		return nil
	})
}

// take deletes one page of the records q selects and returns them.
func (r Recorder) take(ctx context.Context, q evidenceapi.Query) ([]evidenceapi.Evidence, error) {
	records := r.Store.EvidenceRecords()
	found, _, err := records.Search(ctx, q, kernel.Page{Limit: kernel.MaxLimit})
	if err != nil {
		return nil, fmt.Errorf("find the evidence of %s/%s: %w", q.Repository, q.Path, err)
	}
	for _, e := range found {
		if err := records.Delete(ctx, e.ID); err != nil {
			return nil, fmt.Errorf("remove the evidence record %s: %w", e.ID, err)
		}
	}
	return found, nil
}
