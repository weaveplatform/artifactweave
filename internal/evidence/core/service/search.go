package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// DefaultSearchLimit is a search's page when the request names none [I]:
// 7.x documents the parameter and no default.
const DefaultSearchLimit = kernel.DefaultLimit

// maxIDLength is the longest evidence id 7.x documents.
const maxIDLength = 64

// SearchQuery is a search of one repository's evidence.
type SearchQuery struct {
	// Repository is the subject's repository. One that does not exist, and
	// a virtual one, which holds no evidence of its own [I], select
	// nothing. A remote repository's cache key ("<key>-cache") selects
	// the repository's evidence.
	Repository string
	// Folder and Name narrow the search by the subject's path, each on its
	// own (evidenceapi.Query).
	Folder         *string
	Name, SHA256   string
	IncludeRevoked bool
	// Limit is the most records to return: zero is DefaultSearchLimit, and
	// more than kernel.MaxLimit is kernel.MaxLimit.
	Limit int
	// Offset is how many of the records the caller is shown to pass over.
	Offset int
}

// Search returns the page of q and whether a record follows it, newest
// first.
//
// offset counts the records the caller is shown, so the answer says
// nothing about the rest. Passing them over reads each one: the caller's
// permission and the subject's present content are decided record by
// record, which no count in the store can do.
func (s *Service) Search(ctx context.Context, q SearchQuery) (found []evidenceapi.Evidence, more bool, err error) {
	if _, ok := kernel.FromContext(ctx); !ok {
		return nil, false, kernel.ErrUnauthenticated
	}
	if q.Repository == "" {
		// 7.x's text, captured (research 46, "REST reads").
		return nil, false, badRequestf("repoKey is empty")
	}
	if q.Limit < 0 || q.Offset < 0 {
		return nil, false, badRequestf("limit and offset cannot be negative")
	}
	query := evidenceapi.Query{
		Repository: q.Repository, Folder: q.Folder, Name: q.Name, SHA256: q.SHA256,
		IncludeRevoked: q.IncludeRevoked,
	}
	page := kernel.Page{}
	for skip := q.Offset; skip > 0; {
		page.Limit = min(skip, kernel.MaxLimit)
		passed, next, err := s.Reader.Search(ctx, query, page)
		if err != nil {
			return nil, false, fmt.Errorf("search evidence of %s: %w", q.Repository, err)
		}
		if next == "" {
			// The list ends at or before the offset.
			return nil, false, nil
		}
		skip -= len(passed)
		page.After = next
	}
	page.Limit = q.Limit
	if page.Limit == 0 {
		page.Limit = DefaultSearchLimit
	}
	matches, next, err := s.Reader.Search(ctx, query, page)
	if err != nil {
		return nil, false, fmt.Errorf("search evidence of %s: %w", q.Repository, err)
	}
	for _, m := range matches {
		found = append(found, m.Evidence)
	}
	return found, next != "", nil
}

// ByID returns the evidence id names, with its subject's name and version.
// Every reason the caller is not shown it gives one answer, 7.x's for an
// unknown id (research 46, "REST reads"): the id does not disclose whether
// evidence exists.
func (s *Service) ByID(ctx context.Context, id string, includeRevoked bool) (evidenceapi.Evidence, error) {
	if _, ok := kernel.FromContext(ctx); !ok {
		return evidenceapi.Evidence{}, kernel.ErrUnauthenticated
	}
	if len(id) > maxIDLength {
		return evidenceapi.Evidence{}, badRequestf("an evidence id has at most %d characters", maxIDLength)
	}
	e, err := s.Reader.ByID(ctx, id, includeRevoked)
	if errors.Is(err, kernel.ErrNotFound) {
		return evidenceapi.Evidence{}, apierror.New(http.StatusNotFound, "evidence not found: "+id)
	}
	if err != nil {
		return evidenceapi.Evidence{}, fmt.Errorf("evidence %s: %w", id, err)
	}
	return e, nil
}

// Documents returns the predicate and signatures of found, keyed by id,
// asking the reader for as many at once as it takes. A record whose file
// is gone has no entry.
func (s *Service) Documents(
	ctx context.Context, found []evidenceapi.Evidence,
) (map[string]evidenceapi.Document, error) {
	out := make(map[string]evidenceapi.Document, len(found))
	for start := 0; start < len(found); start += evidenceapi.MaxDocuments {
		batch := found[start:min(start+evidenceapi.MaxDocuments, len(found))]
		ids := make([]string, len(batch))
		for i, e := range batch {
			ids[i] = e.ID
		}
		docs, err := s.Reader.Documents(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("evidence documents: %w", err)
		}
		for id, doc := range docs {
			out[id] = doc
		}
	}
	return out, nil
}
