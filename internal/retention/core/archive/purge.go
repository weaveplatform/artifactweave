package archive

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

const (
	purgeLeaseName = "cold-archive-purge"
	purgeLeaseTTL  = 5 * time.Minute
)

// PurgeStore is the retention metadata and distributed lease used by purge.
type PurgeStore interface {
	port.Store
	Leases() work.LeaseStore
}

// Purger coordinates one durable cold purge execution across sweeps.
type Purger struct {
	Store    PurgeStore
	Expiry   artapi.ArchiveExpiry
	PageSize int
	Now      func() time.Time
}

func (p Purger) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC().Truncate(time.Microsecond)
	}
	return time.Now().UTC().Truncate(time.Microsecond)
}

// Run resumes the existing purge or starts a run when the first unit is
// found. Each sweep has one strict cutoff, so a failed delete does not hold
// back records whose expiry passes while the run is pending.
func (p Purger) Run(ctx context.Context) error {
	if p.Expiry == nil {
		return artapi.ErrColdTierUnavailable
	}
	start := p.now()
	holder := rand.Text()
	leaseUntil, err := p.acquire(ctx, holder)
	if err != nil || leaseUntil.IsZero() {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = p.Store.Leases().Release(cleanup, purgeLeaseName, holder)
	}()
	fence := func(ctx context.Context) error {
		if !time.Now().Before(leaseUntil) {
			return errPurgeLeaseLost
		}
		renewed, err := p.acquire(ctx, holder)
		if err != nil {
			return err
		}
		if renewed.IsZero() {
			return errPurgeLeaseLost
		}
		p.Store.AfterCommit(ctx, func() { leaseUntil = renewed })
		return nil
	}
	failures, sweepErr := p.Expiry.Sweep(ctx, start, p.PageSize, artapi.ArchivePurgeChecks{
		Fence: fence,
		Record: func(ctx context.Context, change artapi.ArchivePurgeProgress) error {
			return p.record(ctx, start, change)
		},
	})
	return errors.Join(sweepErr, p.finish(ctx, fence, failures, sweepErr))
}

var errPurgeLeaseLost = fmt.Errorf("cold purge lease lost: %w", kernel.ErrConflict)

func (p Purger) acquire(ctx context.Context, holder string) (time.Time, error) {
	now := time.Now()
	expires := now.Add(purgeLeaseTTL)
	held, err := p.Store.Leases().Acquire(ctx, work.Lease{
		Name: purgeLeaseName, Holder: holder, Task: "cold archive purge",
		Acquired: now, Expires: expires,
	}, now)
	if err != nil {
		return time.Time{}, fmt.Errorf("acquire cold purge: %w", err)
	}
	if !held {
		return time.Time{}, nil
	}
	return expires, nil
}

func (p Purger) active(ctx context.Context) (model.ArchiveExecution, error) {
	rows, _, err := p.Store.Archive().Executions(ctx, port.ExecutionFilter{
		ActiveOnly: true, Kind: model.ExecutionPurge,
	}, kernel.Page{Limit: 1})
	if err != nil {
		return model.ArchiveExecution{}, fmt.Errorf("find active cold purge: %w", err)
	}
	if len(rows) == 0 {
		return model.ArchiveExecution{}, nil
	}
	return rows[0], nil
}

func (p Purger) record(ctx context.Context, start time.Time, change artapi.ArchivePurgeProgress) error {
	run, err := p.active(ctx)
	if err != nil {
		return err
	}
	if run.ID == 0 {
		if change.Added <= 0 {
			return fmt.Errorf("cold deletion lacks an active purge execution: %w", kernel.ErrStore)
		}
		_, err := p.Store.Archive().CreateExecution(ctx, model.ArchiveExecution{
			Kind: model.ExecutionPurge, State: model.ExecutionInProgress,
			Started: start, Total: change.Added, Completed: change.Completed,
			TotalBytes: change.AddedBytes, SuccessBytes: change.FreedBytes,
		})
		if err != nil {
			return fmt.Errorf("start cold purge execution: %w", err)
		}
		return nil
	}
	run.Total += change.Added
	run.Completed += change.Completed
	run.TotalBytes += change.AddedBytes
	run.SuccessBytes += change.FreedBytes
	if run.Completed > run.Total || run.SuccessBytes > run.TotalBytes {
		return fmt.Errorf("cold purge execution counters are inconsistent: %w", kernel.ErrStore)
	}
	if err := p.Store.Archive().UpdateExecution(ctx, run); err != nil {
		return fmt.Errorf("record cold purge progress: %w", err)
	}
	return nil
}

func (p Purger) finish(
	ctx context.Context, fence func(context.Context) error, failures artapi.ArchivePurgeFailures, sweepErr error,
) error {
	err := p.Store.Tx(ctx, func(ctx context.Context) error {
		if err := fence(ctx); err != nil {
			return err
		}
		run, err := p.active(ctx)
		if err != nil || run.ID == 0 {
			return err
		}
		run.Failed, run.FailureBytes = failures.Units, failures.Bytes
		switch {
		case sweepErr != nil:
			run.State = model.ExecutionInProgressWithErrors
		case run.Completed == run.Total:
			run.State, run.Finished = model.ExecutionComplete, p.now()
		default:
			run.State = model.ExecutionInProgress
		}
		return p.Store.Archive().UpdateExecution(ctx, run)
	})
	if err != nil {
		return fmt.Errorf("finish cold purge sweep: %w", err)
	}
	return nil
}
