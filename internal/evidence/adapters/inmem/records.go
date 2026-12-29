package inmem

import (
	"cmp"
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

// newestFirst is Search's order: creation time descending, then id
// ascending.
func newestFirst(a, b evidenceapi.Evidence) int {
	return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(a.ID, b.ID))
}

func (e evidenceStore) Search(
	ctx context.Context, q evidenceapi.Query, p kernel.Page,
) ([]evidenceapi.Evidence, string, error) {
	p, err := p.Normalize()
	if err != nil {
		return nil, "", fmt.Errorf("evidence page: %w", err)
	}
	created, id, continued, err := port.After(p)
	if err != nil {
		return nil, "", fmt.Errorf("evidence cursor: %w", err)
	}
	keep := func(_ string, ev evidenceapi.Evidence) bool {
		s := ev.Subject
		switch {
		case q.Repository != "" && s.Repository != q.Repository,
			q.Path != "" && s.Path != q.Path,
			q.SHA256 != "" && s.SHA256 != q.SHA256,
			q.DocumentSHA256 != "" && ev.SHA256 != q.DocumentSHA256,
			len(q.PredicateCategories) > 0 && !slices.Contains(q.PredicateCategories, ev.PredicateCategory),
			!q.IncludeRevoked && !ev.RevokedAt.IsZero():
			return false
		}
		at := ev.CreatedAt.UnixMicro()
		return !continued || at < created || at == created && ev.ID > id
	}
	var out []evidenceapi.Evidence
	//nolint:wrapcheck // the function returns no error
	err = e.s.Do(ctx, func() error {
		out = e.table().First(keep, newestFirst, p.Limit+1)
		return nil
	})
	if err != nil || len(out) <= p.Limit {
		return out, "", err
	}
	out = out[:p.Limit]
	return out, port.Cursor(out[len(out)-1]), nil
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

func (e evidenceStore) Delete(ctx context.Context, id string) error {
	//nolint:wrapcheck // NotFound's error wraps kernel.ErrNotFound
	return e.s.Do(ctx, func() error {
		if !e.table().Del(id) {
			return memtx.NotFound("delete evidence", id)
		}
		return nil
	})
}
