package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// ArchiveRestore returns private archive restore state.
func (s *Store) ArchiveRestore() port.ArchiveRestoreStore { return restoreStore{s} }

type restoreStore struct{ s *Store }

func (r restoreStore) Create(ctx context.Context, job model.ArchiveRestoreJob) error {
	if !r.s.InTx(ctx) || job.NextUnit != 0 {
		return fmt.Errorf("archive restore plan requires transactional admission at its first unit: %w", kernel.ErrInvalid)
	}
	if err := job.Validate(); err != nil {
		return fmt.Errorf("validate archive restore plan: %w", err)
	}
	plan, err := dialect.ToJSON(job)
	if err != nil {
		return err
	}
	if _, err := r.s.Exec(ctx, "create archive restore job",
		"INSERT INTO archive_restore_jobs (execution_id, plan) VALUES (?, ?)", job.ExecutionID, plan); err != nil {
		return err
	}
	_, err = r.s.Exec(ctx, "create archive restore progress",
		"INSERT INTO archive_restore_progress (execution_id, unit_count) VALUES (?, ?)", job.ExecutionID, len(job.Units))
	return err
}

func (r restoreStore) Job(ctx context.Context, id int64) (model.ArchiveRestoreJob, error) {
	var job model.ArchiveRestoreJob
	var plan sql.NullString
	var next int
	q := r.s.Dialect().Rebind("SELECT plan, next_unit FROM archive_restore_jobs JOIN archive_restore_progress USING (execution_id) WHERE execution_id = ?")
	err := r.s.Q(ctx).QueryRowContext(ctx, q, id).Scan(&plan, &next)
	if err != nil {
		return job, r.s.Wrap("read archive restore job", err)
	}
	if err := dialect.FromJSON(plan, &job); err != nil {
		return job, err
	}
	job.ExecutionID, job.NextUnit = id, next
	return job, nil
}

func (r restoreStore) Advance(ctx context.Context, id int64, expected int) error {
	if !r.s.InTx(ctx) {
		return fmt.Errorf("archive restore progress requires a transaction: %w", kernel.ErrInvalid)
	}
	err := r.s.ExecOne(ctx, "advance archive restore job",
		"UPDATE archive_restore_progress SET next_unit = next_unit + 1 WHERE execution_id = ? AND next_unit = ? AND next_unit < unit_count",
		id, expected)
	if errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("stale archive restore position: %w", kernel.ErrConflict)
	}
	return err
}

func (r restoreStore) Fail(ctx context.Context, id int64, failure model.ArchiveRestoreFailure) error {
	if !r.s.InTx(ctx) {
		return fmt.Errorf("archive restore failure requires a transaction: %w", kernel.ErrInvalid)
	}
	if err := failure.Validate(); err != nil {
		return err //nolint:wrapcheck // the model names the invalid failure
	}
	// The unit must already be behind the cursor, so a reason is only ever
	// kept for a unit whose failed outcome commits with it.
	err := r.s.ExecOne(ctx, "record archive restore failure",
		`INSERT INTO archive_restore_failures (execution_id, unit, reason)
		SELECT execution_id, ?, ? FROM archive_restore_progress WHERE execution_id = ? AND next_unit > ?`,
		failure.Unit, failure.Reason, id, failure.Unit)
	if errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("archive restore unit %d is not settled: %w", failure.Unit, kernel.ErrConflict)
	}
	return err
}

func (r restoreStore) Failures(ctx context.Context, id int64) ([]model.ArchiveRestoreFailure, error) {
	var out []model.ArchiveRestoreFailure
	err := r.s.Rows(ctx, "list archive restore failures",
		"SELECT unit, reason FROM archive_restore_failures WHERE execution_id = ? ORDER BY unit", []any{id},
		func(row *sql.Rows) error {
			var f model.ArchiveRestoreFailure
			if err := row.Scan(&f.Unit, &f.Reason); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out = append(out, f)
			return nil
		})
	return out, err
}
