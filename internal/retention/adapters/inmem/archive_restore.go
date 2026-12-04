package inmem

import (
	"context"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// ArchiveRestore returns private archive restore state.
func (s *Store) ArchiveRestore() port.ArchiveRestoreStore { return restoreStore{s} }

type restoreStore struct{ s *Store }

func (r restoreStore) rows() *memtx.Table[int64, model.ArchiveRestoreJob] {
	return memtx.TableOf[int64, model.ArchiveRestoreJob](r.s.Store, "archive_restore_jobs")
}

type restorePosition struct {
	Next, Count int
}

func (r restoreStore) positions() *memtx.Table[int64, restorePosition] {
	return memtx.TableOf[int64, restorePosition](r.s.Store, "archive_restore_progress")
}

func (r restoreStore) Create(ctx context.Context, job model.ArchiveRestoreJob) error {
	if !r.s.InTx(ctx) || job.NextUnit != 0 {
		return fmt.Errorf("archive restore plan requires transactional admission at its first unit: %w", kernel.ErrInvalid)
	}
	if err := job.Validate(); err != nil {
		return fmt.Errorf("validate archive restore plan: %w", err)
	}
	return r.s.Do(ctx, func() error {
		if _, err := r.s.Archive().Execution(ctx, job.ExecutionID); err != nil {
			return fmt.Errorf("read archive restore execution: %w", err)
		}
		if r.rows().Has(job.ExecutionID) {
			return memtx.Conflict("archive restore job", job.ExecutionID)
		}
		r.rows().Put(job.ExecutionID, job)
		r.positions().Put(job.ExecutionID, restorePosition{Count: len(job.Units)})
		return nil
	})
}

func (r restoreStore) Job(ctx context.Context, id int64) (model.ArchiveRestoreJob, error) {
	var job model.ArchiveRestoreJob
	err := r.s.Do(ctx, func() error {
		var ok bool
		job, ok = r.rows().Get(id)
		position, progress := r.positions().Get(id)
		if !ok || !progress {
			return memtx.NotFound("archive restore job", id)
		}
		job.NextUnit = position.Next
		return nil
	})
	return job, err
}

func (r restoreStore) Advance(ctx context.Context, id int64, expected int) error {
	if !r.s.InTx(ctx) {
		return fmt.Errorf("archive restore progress requires a transaction: %w", kernel.ErrInvalid)
	}
	return r.s.Do(ctx, func() error {
		position, ok := r.positions().Get(id)
		if !ok || position.Next != expected || expected >= position.Count {
			return memtx.Conflict("archive restore job position", id)
		}
		position.Next++
		r.positions().Put(id, position)
		return nil
	})
}
