package archive

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func (s Runs) processUnit(
	ctx context.Context, previous workState, u model.ArchiveRunUnit, fence func(context.Context) error,
) error {
	if u.Candidate.Version != nil {
		err := s.preparePackage(ctx, previous, &u)
		if err != nil {
			return s.handleUnitError(ctx, u, fence, err)
		}
	}
	if previous.run.DryRun {
		err := s.settleOutsideMover(ctx, u, fence, model.ArchiveUnitDryRun, "")
		return s.handleUnitError(ctx, u, fence, err)
	}
	if s.Move == nil {
		return fmt.Errorf("archive mover unavailable: %w", kernel.ErrStore)
	}
	r := previous.run
	request := api.ArchiveRequest{
		Repository: u.Candidate.Items[0].Repository, Version: u.Candidate.Version,
		PolicyKey: r.PolicyKey, ExecutionID: r.ID, Actor: previous.state.Snapshot.Caller.Name,
		ExpirationMonths: previous.state.Snapshot.Policy.ExpirationMonths,
	}
	if request.Version == nil {
		item := u.Candidate.Items[0]
		request.Item = &api.ArchiveItemRef{ID: item.ID, Path: item.Path, SHA256: item.SHA256, Updated: item.Updated}
	}
	var tokenExpiration time.Time
	result, err := s.Move(ctx, request, previous.state.Snapshot.Policy.SkipTrashcan, api.ArchiveChecks{
		Authorize: func(ctx context.Context) error {
			if err := s.Guard(ctx); err != nil {
				return fmt.Errorf("guard archive publication: %w", err)
			}
			w, a, err := s.currentUnit(ctx, u)
			if err != nil {
				return err
			}
			tokenExpiration = a.TokenExpiration()
			return s.candidateAccess(ctx, a, w.state.Snapshot.Policy, u.Candidate, true)
		},
		Revalidate: func(ctx context.Context) error {
			return s.Selection.Revalidate(ctx, previous.state.Snapshot.Policy, previous.state.Snapshot.SelectedAt, u.Candidate)
		},
		Record: func(ctx context.Context, moved api.ArchiveResult) error {
			w, err := s.currentUnitCursor(ctx, u)
			if err != nil {
				return err
			}
			count, size, err := selectedSize(u.Candidate)
			if err != nil {
				return err
			}
			if moved.Skipped || moved.Files != count || moved.Bytes != size {
				return fmt.Errorf("archive publication differs from the selected unit: %w", kernel.ErrStore)
			}
			publicationFence := func(ctx context.Context) error {
				if err := fence(ctx); err != nil {
					return err
				}
				if !tokenExpiration.IsZero() && !s.now().Before(tokenExpiration) {
					return &runEnded{model.ArchiveAuthorityEnded}
				}
				return nil
			}
			return s.settleUnit(ctx, &w, u, publicationFence, model.ArchiveUnitMoved, "")
		},
	})
	if err != nil {
		return s.handleUnitError(ctx, u, fence, err)
	}
	if result.Skipped {
		return s.settleOutsideMover(ctx, u, fence, model.ArchiveUnitSkipped, "already_archived")
	}
	return nil
}

func (s Runs) preparePackage(ctx context.Context, w workState, u *model.ArchiveRunUnit) error {
	return s.guarded(ctx, func(ctx context.Context) error {
		candidate, err := s.Selection.refreshPackage(ctx, w.state.Snapshot.Policy, w.state.Snapshot.SelectedAt, u.Candidate)
		if err != nil {
			return err
		}
		u.Candidate = candidate
		return nil
	})
}

func (s Runs) currentUnitCursor(ctx context.Context, u model.ArchiveRunUnit) (workState, error) {
	w, err := s.loadWork(ctx, u.RunID)
	if err != nil {
		return workState{}, err
	}
	if !w.run.State.Active() || w.state.NextUnit != u.Ordinal || u.State != model.ArchiveUnitPending {
		return workState{}, fmt.Errorf("%w: %w", errArchiveCursor, kernel.ErrConflict)
	}
	return w, nil
}

func (s Runs) currentUnit(ctx context.Context, u model.ArchiveRunUnit) (workState, RunAuthority, error) {
	w, err := s.currentUnitCursor(ctx, u)
	if err != nil {
		return workState{}, nil, err
	}
	// Step has already admitted this unit. The next Step will observe any
	// stop or deadline, even if this unit has been staging outside the store.
	a, err := s.executionAuthority(ctx, w)
	if err != nil {
		return workState{}, nil, err
	}
	return w, a, nil
}

func (s Runs) settleOutsideMover(
	ctx context.Context, u model.ArchiveRunUnit, fence func(context.Context) error, state model.ArchiveUnitState, reason string,
) error {
	return s.guarded(ctx, func(ctx context.Context) error {
		w, a, err := s.currentUnit(ctx, u)
		if err != nil {
			return err
		}
		if state == model.ArchiveUnitDryRun {
			if err := s.candidateAccess(ctx, a, w.state.Snapshot.Policy, u.Candidate, false); err != nil {
				return err
			}
			if err := s.Selection.Revalidate(ctx, w.state.Snapshot.Policy, w.state.Snapshot.SelectedAt, u.Candidate); err != nil {
				return err
			}
		}
		return s.settleUnit(ctx, &w, u, fence, state, reason)
	})
}

func (s Runs) settleUnit(
	ctx context.Context, w *workState, u model.ArchiveRunUnit, fence func(context.Context) error, state model.ArchiveUnitState, reason string,
) error {
	count, size, err := selectedSize(u.Candidate)
	if err != nil {
		return err
	}
	switch state {
	case model.ArchiveUnitMoved, model.ArchiveUnitDryRun:
		w.run.Completed += count
		w.run.SuccessBytes += size
	case model.ArchiveUnitFailed:
		w.run.Failed += count
		w.run.FailureBytes += size
		w.run.State = model.ExecutionInProgressWithErrors
	}
	u.State, u.Reason = state, reason
	if err := s.Store.ArchiveRuns().SettleUnit(ctx, u); err != nil {
		return fmt.Errorf("record archive unit outcome: %w", err)
	}
	w.state.NextUnit++
	return s.persistWork(ctx, *w, fence)
}

func (s Runs) handleUnitError(ctx context.Context, u model.ArchiveRunUnit, fence func(context.Context) error, cause error) error {
	if cause == nil {
		return nil
	}
	var ended *runEnded
	if ctx.Err() != nil || errors.As(cause, &ended) || errors.Is(cause, errArchiveCursor) || errors.Is(cause, errArchiveLease) ||
		errors.Is(cause, kernel.ErrStore) {
		return cause
	}
	if errors.Is(cause, api.ErrColdTierUnavailable) {
		return &runEnded{model.ArchiveColdUnavailable}
	}
	reason := "move_failed"
	switch {
	case errors.Is(cause, kernel.ErrForbidden):
		reason = "access_denied"
	case errors.Is(cause, kernel.ErrConflict), errors.Is(cause, kernel.ErrNotFound):
		reason = "selection_changed"
	case errors.Is(cause, blob.ErrNotFound):
		reason = "blob_unavailable"
	}
	return s.settleOutsideMover(ctx, u, fence, model.ArchiveUnitFailed, reason)
}
