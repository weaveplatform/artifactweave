package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// ErrNotPropagated is the answer for a revocation that could not be
// written: 7.x's 503 with its documented code. The message is [I]. Nothing
// changed, so the client may send the request again, after the second
// Retry-After names: the specification's 503 promises the header.
var ErrNotPropagated = &apierror.Error{
	Status: http.StatusServiceUnavailable, Code: "REVOCATION_NOT_PROPAGATED",
	Message: "The revocation was not stored; try again.", RetryAfterSeconds: 1,
}

// Revoke withdraws the evidence whose file is called name among the
// evidence of the file at subjectPath of the repository key. The file, its
// attachments and its verdict stay; reads that do not ask for revoked
// evidence stop returning it.
//
// The subject's content is not asked for: evidence of content since
// overwritten is revoked too, or it would come back unrevoked with that
// content. Evidence that is already revoked keeps its first revocation,
// and a name that names no evidence changes nothing; neither is an error,
// so the answer does not say whether the evidence exists.
//
// A failure to write is ErrNotPropagated wrapping its cause.
func (s *Service) Revoke(ctx context.Context, key, subjectPath, name string) error {
	return s.revokeWith(ctx, name, func(p kernel.Principal) (repository, subject string, t target, err error) {
		return s.revokeSubject(ctx, p, key, trimPath(subjectPath))
	})
}

// revokeWith is Revoke for the subject find returns, which find has
// checked the caller's right to.
func (s *Service) revokeWith(
	ctx context.Context, name string, find func(kernel.Principal) (repository, subject string, t target, err error),
) error {
	if s.EdgeRole {
		return errEdge
	}
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return kernel.ErrUnauthenticated
	}
	repository, subject, t, err := find(p)
	if err != nil {
		return err
	}
	// Neither is looked for before the transaction, and PostgreSQL answers a
	// NUL in a parameter as a fault, which would be a 503 to try again.
	if strings.ContainsRune(subject+name, 0) {
		return badRequestf("the subject or the evidence name holds a NUL character")
	}
	at := s.now()
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		// First, before any other lock: it takes the authority guard.
		if err := s.Authority.AllowCurrent(ctx, t.resource, t.repo, subject, authority.Revoke); err != nil {
			return err //nolint:wrapcheck // the typed refusal carries its status
		}
		return s.revoke(ctx, repository, subject, name, p.Name, at)
	})
	if err == nil || refusal(err) {
		return err //nolint:wrapcheck // a refusal carries its status
	}
	return fmt.Errorf("%w: %w", ErrNotPropagated, err)
}

// refusal reports whether err is an answer to the caller, which the
// kernel's permission and credential errors are too, and not a failure of
// the server to write.
func refusal(err error) bool {
	var typed *apierror.Error
	return errors.As(err, &typed)
}

// revokeSubject finds the repository and path a revocation's records are
// stored under and checks the caller's right to revoke there.
//
// The refusal comes before anything is looked up, so it is the same
// whether or not the file or the evidence exists. A virtual repository is
// resolved to its member that holds the file, whose permissions decide;
// with no such member, or a file the caller may not read there, the
// answer is the refusal too [I]: a 404 would tell a caller without rights
// which paths hold files.
func (s *Service) revokeSubject(
	ctx context.Context, p kernel.Principal, key, subjectPath string,
) (repository, subject string, t target, err error) {
	c, err := s.repository(ctx, key)
	if err != nil {
		return "", "", t, err
	}
	if c.Class == repo.Virtual {
		found, err := s.Files.Locate(ctx, key, subjectPath)
		switch {
		case errors.Is(err, kernel.ErrNotFound), errors.Is(err, kernel.ErrInvalid):
			return "", "", t, denied(p)
		case err != nil:
			return "", "", t, fmt.Errorf("evidence subject %s/%s: %w", key, subjectPath, err)
		}
		if c, err = s.Repositories.Get(ctx, found.Repository); err != nil {
			return "", "", t, fmt.Errorf("evidence repository %s: %w", found.Repository, err)
		}
		subjectPath = found.Path
	}
	t = targetOf(c, subjectPath)
	if !s.allow(ctx, t, subjectPath, authority.Revoke) {
		return "", "", t, denied(p)
	}
	return c.Key, subjectPath, t, nil
}

// revoke is Revoke's transaction after the authority check. It fails no
// statement and goes on: every state it meets is found by reading.
func (s *Service) revoke(ctx context.Context, repository, subject, name, by string, at time.Time) error {
	records := s.Store.EvidenceRecords()
	// Every digest the path has held: the content is not part of the
	// selection.
	q := evidenceapi.Query{Repository: repository, Path: subject, DocumentName: name, IncludeRevoked: true}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		found, next, err := records.Search(ctx, q, page)
		if err != nil {
			return fmt.Errorf("find the evidence %s of %s/%s: %w", name, repository, subject, err)
		}
		for _, e := range found {
			if !e.RevokedAt.IsZero() {
				continue
			}
			if err := s.revokeOne(ctx, e, by, at); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}

// revokeOne revokes the record and writes the revocation onto its file.
//
// The property is written from the record as it reads after the store's
// Revoke, not from by and at: of two revocations that both found the
// record active, the store keeps the first, and the second then writes
// the first's name and time again instead of its own.
func (s *Service) revokeOne(ctx context.Context, e evidenceapi.Evidence, by string, at time.Time) error {
	records := s.Store.EvidenceRecords()
	if err := records.Revoke(ctx, e.ID, by, at); err != nil {
		return fmt.Errorf("revoke the evidence record: %w", err)
	}
	now, err := records.ByID(ctx, e.ID)
	if err != nil {
		return fmt.Errorf("read the revoked evidence record: %w", err)
	}
	// Looked for by reading: a property write that fails would fail the
	// transaction. A record whose file is gone is revoked all the same.
	present, err := s.stored(ctx, e.Subject.Repository, e.Path)
	if err != nil || !present {
		return err
	}
	if err := s.Files.SetProperties(
		ctx, e.Subject.Repository, e.Path, facts.OfRevocation(now.RevokedBy, now.RevokedAt),
	); err != nil {
		return fmt.Errorf("record the revocation on the evidence file: %w", err)
	}
	return nil
}
