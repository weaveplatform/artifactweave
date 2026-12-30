package service

import (
	"context"
	"errors"
	"fmt"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// SubjectQuery narrows a read by subject.
type SubjectQuery struct {
	// PredicateCategories keeps only evidence in one of them; empty keeps
	// all.
	PredicateCategories []string
	IncludeRevoked      bool
}

// BySubject returns the evidence of the file at subjectPath of the
// repository key, newest first, for the file's content as it is now:
// evidence of content since overwritten is not returned (P23 ruling 62).
//
// An unknown repository is 7.x's 404 for every caller. In a local,
// federated or remote repository a caller without Read on the path is
// refused whether or not the file exists; a readable path with no file,
// or no evidence, is an empty list. A remote repository's file is the one
// its cache holds, and one it has not cached is no file: nothing is
// fetched. A virtual repository answers for its member that holds the
// file, and an empty list when none does or the caller may not read it
// there [I].
func (s *Service) BySubject(ctx context.Context, key, subjectPath string, q SubjectQuery) ([]evidenceapi.Evidence, error) {
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return nil, kernel.ErrUnauthenticated
	}
	subject, found, err := s.readSubject(ctx, p, key, trimPath(subjectPath))
	if err != nil || !found {
		return nil, err
	}
	return s.evidenceOf(ctx, subject, q)
}

// evidenceOf returns every record about the present content of subject
// that the caller is shown.
func (s *Service) evidenceOf(ctx context.Context, subject artifactsapi.EvidenceSubject, q SubjectQuery) ([]evidenceapi.Evidence, error) {
	query := evidenceapi.Query{
		Repository: subject.Repository, Path: subject.Path, SHA256: subject.SHA256,
		PredicateCategories: q.PredicateCategories, IncludeRevoked: q.IncludeRevoked,
	}
	var out []evidenceapi.Evidence
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := s.Reader.Search(ctx, query, page)
		if err != nil {
			return nil, fmt.Errorf("evidence of %s/%s: %w", subject.Repository, subject.Path, err)
		}
		for _, m := range batch {
			out = append(out, m.Evidence)
		}
		if next == "" {
			return out, nil
		}
		page.After = next
	}
}

// readSubject finds the file a read is about. found is false, with no
// error, when the answer is an empty list.
func (s *Service) readSubject(
	ctx context.Context, p kernel.Principal, key, subjectPath string,
) (subject artifactsapi.EvidenceSubject, found bool, err error) {
	c, err := s.repository(ctx, key)
	if err != nil {
		return subject, false, err
	}
	if c.Class == repo.Virtual {
		if subject, err = s.Files.Locate(ctx, key, subjectPath); err == nil {
			var member repo.Config
			if member, err = s.Repositories.Get(ctx, subject.Repository); err == nil &&
				!s.allow(ctx, targetOf(member, subject.Path), subject.Path, authority.Read) {
				return subject, false, nil
			}
		}
	} else {
		// A remote repository's file is the one its cache holds.
		if !s.allow(ctx, targetOf(c, subjectPath), subjectPath, authority.Read) {
			return subject, false, denied(p)
		}
		subject, err = s.Files.Subject(ctx, c.Key, subjectPath)
	}
	switch {
	case errors.Is(err, kernel.ErrNotFound), errors.Is(err, kernel.ErrInvalid):
		// No such file, or a folder: nothing has evidence there.
		return subject, false, nil
	case err != nil:
		return subject, false, fmt.Errorf("evidence subject %s/%s: %w", key, subjectPath, err)
	}
	return subject, true, nil
}
