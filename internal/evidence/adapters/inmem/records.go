package inmem

import (
	"context"
	"fmt"
	"slices"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// EvidenceRecords returns the evidence store: records with their verdicts
// and attachments, which the one row holds.
func (s *Store) EvidenceRecords() port.EvidenceStore { return evidenceStore{s} }

type evidenceStore struct{ s *Store }

func (e evidenceStore) table() *memtx.Table[string, evidenceapi.Evidence] {
	return memtx.TableOf[string, evidenceapi.Evidence](e.s.Store, "evidence_records")
}

func (e evidenceStore) Create(ctx context.Context, ev evidenceapi.Evidence) error {
	//nolint:wrapcheck // Conflict's error wraps kernel.ErrConflict
	return e.s.Do(ctx, func() error {
		if e.table().Has(ev.ID) {
			return memtx.Conflict("create evidence", ev.ID)
		}
		if len(ev.Attachments) == 0 {
			// What the SQL store reads back for a record without attachments.
			ev.Attachments = nil
		}
		e.table().Put(ev.ID, ev)
		return nil
	})
}

func (e evidenceStore) ByID(ctx context.Context, id string) (evidenceapi.Evidence, error) {
	var out evidenceapi.Evidence
	//nolint:wrapcheck // NotFound's error wraps kernel.ErrNotFound
	err := e.s.Do(ctx, func() error {
		var ok bool
		if out, ok = e.table().Get(id); !ok {
			return memtx.NotFound("get evidence", id)
		}
		return nil
	})
	return out, err
}

// selects reports whether q's filters keep ev, as the SQL store's WHERE
// clause does.
func selects(q evidenceapi.Query, ev evidenceapi.Evidence) bool {
	s := ev.Subject
	for _, f := range [][2]string{
		{q.Repository, s.Repository},
		{q.Path, s.Path},
		{q.SHA256, s.SHA256},
		{q.Name, port.SubjectFile(s.Path)},
		{q.EntityType, s.EntityType},
		{q.EntityID, s.EntityID},
		{q.Project, s.Project},
		{q.Application, s.Application},
		{q.DocumentSHA256, ev.SHA256},
		{q.DocumentName, ev.Name},
		{q.PredicateType, ev.PredicateType},
		{q.PredicateSlug, ev.PredicateSlug},
		{q.CreatedBy, ev.CreatedBy},
		{q.ProviderID, ev.ProviderID},
		{q.Stage, ev.Stage},
	} {
		if f[0] != "" && f[0] != f[1] {
			return false
		}
	}
	// The bounds are compared in microseconds, the precision SQL keeps.
	at := ev.CreatedAt.UnixMicro()
	switch {
	case q.Folder != nil && port.SubjectFolder(s.Path) != *q.Folder,
		len(q.Subjects) > 0 && !slices.Contains(q.Subjects, evidenceapi.SubjectRef{Repository: s.Repository, Path: s.Path, SHA256: s.SHA256}),
		len(q.PredicateCategories) > 0 && !slices.Contains(q.PredicateCategories, ev.PredicateCategory),
		len(q.Types) > 0 && !slices.Contains(q.Types, s.Type),
		q.Verified != nil && ev.Verdict.Verified() != *q.Verified,
		!q.CreatedAfter.IsZero() && at < q.CreatedAfter.UnixMicro(),
		!q.CreatedBefore.IsZero() && at > q.CreatedBefore.UnixMicro(),
		!q.IncludeRevoked && !ev.RevokedAt.IsZero():
		return false
	}
	return true
}

func (e evidenceStore) Search(
	ctx context.Context, q evidenceapi.Query, p kernel.Page,
) ([]evidenceapi.Evidence, string, error) {
	p, err := p.Normalize()
	if err != nil {
		return nil, "", fmt.Errorf("evidence page: %w", err)
	}
	pos, continued, err := port.After(p, q.Order)
	if err != nil {
		return nil, "", fmt.Errorf("evidence cursor: %w", err)
	}
	keep := func(_ string, ev evidenceapi.Evidence) bool {
		return selects(q, ev) && (!continued || pos.Beyond(q.Order, ev))
	}
	inOrder := func(a, b evidenceapi.Evidence) int { return port.Compare(q.Order, a, b) }
	var out []evidenceapi.Evidence
	//nolint:wrapcheck // the function returns no error
	err = e.s.Do(ctx, func() error {
		out = e.table().First(keep, inOrder, p.Limit+1)
		return nil
	})
	if err != nil || len(out) <= p.Limit {
		return out, "", err
	}
	out = out[:p.Limit]
	return out, port.Cursor(q.Order, out[len(out)-1]), nil
}

func (e evidenceStore) Revoke(ctx context.Context, id, by string, at time.Time) error {
	if at.IsZero() {
		// The zero time is what "not revoked" is stored as.
		return fmt.Errorf("revoke evidence %s at the zero time: %w", id, kernel.ErrInvalid)
	}
	//nolint:wrapcheck // NotFound's error wraps kernel.ErrNotFound
	return e.s.Do(ctx, func() error {
		ev, ok := e.table().Get(id)
		if !ok {
			return memtx.NotFound("revoke evidence", id)
		}
		if ev.RevokedAt.IsZero() {
			ev.RevokedAt, ev.RevokedBy = at, by
			e.table().Put(id, ev)
		}
		return nil
	})
}

func (e evidenceStore) Reactivate(ctx context.Context, id string, v evidenceapi.Verdict) error {
	//nolint:wrapcheck // NotFound's error wraps kernel.ErrNotFound
	return e.s.Do(ctx, func() error {
		ev, ok := e.table().Get(id)
		if !ok {
			return memtx.NotFound("reactivate evidence", id)
		}
		if ev.RevokedAt.IsZero() {
			return fmt.Errorf("reactivate evidence %s: it is not revoked: %w", id, kernel.ErrConflict)
		}
		ev.RevokedAt, ev.RevokedBy, ev.Verdict = time.Time{}, "", v
		e.table().Put(id, ev)
		return nil
	})
}

func (e evidenceStore) Delete(ctx context.Context, id string) error {
	//nolint:wrapcheck // NotFound's error wraps kernel.ErrNotFound
	return e.s.Do(ctx, func() error {
		if !e.table().Del(id) {
			return memtx.NotFound("delete evidence", id)
		}
		return nil
	})
}
