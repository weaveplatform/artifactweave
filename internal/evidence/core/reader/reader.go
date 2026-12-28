package reader

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Reader is the module's evidenceapi.Reader: the store's records, less
// those whose subject the caller may not read.
type Reader struct {
	// Store is asked for its records on each call, not when the reader is
	// built: the module is constructed before its store may be used.
	Store Records
	// Repositories gives a subject's repository its class, which a
	// permission target can name in place of a key ("ANY LOCAL").
	Repositories artifactsapi.ProjectRepositoryLookup
	Authority    authority.Authority
}

// Records is the part of the module's store the reader reads.
type Records interface {
	EvidenceRecords() port.EvidenceStore
}

var _ evidenceapi.Reader = Reader{}

// view is one call's reading: the caller's context and the repositories it
// has looked up, so a page of records in one repository asks once.
type view struct {
	r     Reader
	ctx   context.Context //nolint:containedctx // a view lives for one call
	repos map[string]*accessapi.Repo
	// more is set when each stopped at a readable record its caller did
	// not take, so the list goes on.
	more bool
}

// open starts a call, refusing a context without a decider: nothing can be
// shown to a caller whose permissions were never evaluated.
func (r Reader) open(ctx context.Context) (*view, error) {
	if _, ok := accessapi.DeciderFrom(ctx); !ok {
		return nil, kernel.ErrForbidden
	}
	return &view{r: r, ctx: ctx, repos: map[string]*accessapi.Repo{}}, nil
}

// readable reports whether the caller may read e: Read on the subject's
// path in the subject's repository. A record whose repository no longer
// exists is unreadable to everyone, an administrator included: its
// permissions went with the repository, and a repository created later
// under the key must not inherit the evidence.
func (v *view) readable(e evidenceapi.Evidence) (bool, error) {
	key := e.Subject.Repository
	repo, seen := v.repos[key]
	if !seen {
		found, err := v.r.Repositories.ProjectRepository(v.ctx, key)
		switch {
		case err == nil:
			repo = &accessapi.Repo{Key: found.Key, Class: string(found.Class)}
		case !errors.Is(err, kernel.ErrNotFound):
			return false, fmt.Errorf("repository of evidence %s: %w", e.ID, err)
		}
		v.repos[key] = repo
	}
	if repo == nil {
		return false, nil
	}
	err := v.r.Authority.Allow(v.ctx, authority.Resource(e.Subject.Type), *repo, e.Subject.Path, authority.Read)
	return err == nil, nil
}

// each calls take with every readable record q selects, in order, from the
// position p continues after, reading the store p.Limit records at a time.
// It stops when take returns false.
func (v *view) each(q evidenceapi.Query, p kernel.Page, take func(evidenceapi.Evidence) bool) error {
	for {
		rows, next, err := v.r.Store.EvidenceRecords().Search(v.ctx, q, p)
		if err != nil {
			return fmt.Errorf("read evidence: %w", err)
		}
		for _, e := range rows {
			ok, err := v.readable(e)
			if err != nil {
				return err
			}
			if ok && !take(e) {
				v.more = true
				return nil
			}
		}
		if next == "" {
			return nil
		}
		p.After = next
	}
}

// ByID returns the record id names, or kernel.ErrNotFound, with the same
// text, when there is none, when it is revoked and includeRevoked is not
// set, and when the caller may not read it.
func (r Reader) ByID(ctx context.Context, id string, includeRevoked bool) (evidenceapi.Evidence, error) {
	v, err := r.open(ctx)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	e, err := r.Store.EvidenceRecords().ByID(ctx, id)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return evidenceapi.Evidence{}, fmt.Errorf("read evidence: %w", err)
	}
	shown := err == nil && (includeRevoked || e.RevokedAt.IsZero())
	if shown {
		if shown, err = v.readable(e); err != nil {
			return evidenceapi.Evidence{}, err
		}
	}
	if !shown {
		return evidenceapi.Evidence{}, fmt.Errorf("evidence %s: %w", id, kernel.ErrNotFound)
	}
	return e, nil
}

// Search fills the page from as many of the store's pages as it takes: a
// record the caller may not read is passed over, not counted, so a page is
// short only at the end of the list. It reads one record past the page to
// learn whether another readable record follows.
func (r Reader) Search(
	ctx context.Context, q evidenceapi.Query, p kernel.Page,
) ([]evidenceapi.Evidence, string, error) {
	v, err := r.open(ctx)
	if err != nil {
		return nil, "", err
	}
	if p, err = p.Normalize(); err != nil {
		return nil, "", fmt.Errorf("evidence page: %w", err)
	}
	var out []evidenceapi.Evidence
	err = v.each(q, p, func(e evidenceapi.Evidence) bool {
		if len(out) == p.Limit {
			return false
		}
		out = append(out, e)
		return true
	})
	if err != nil {
		return nil, "", err
	}
	if v.more {
		return out, port.Cursor(out[len(out)-1]), nil
	}
	return out, "", nil
}

// Count counts the records Search returns over every page.
func (r Reader) Count(ctx context.Context, q evidenceapi.Query) (int, error) {
	v, err := r.open(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	err = v.each(q, kernel.Page{Limit: kernel.MaxLimit}, func(evidenceapi.Evidence) bool {
		n++
		return true
	})
	return n, err
}
