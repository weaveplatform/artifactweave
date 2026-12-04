package archive

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

var (
	errArchiveCursor = errors.New("archive run cursor changed")
	errArchiveLease  = errors.New("archive work lease lost")
)

type runEnded struct{ reason model.ArchiveRunReason }

func (e *runEnded) Error() string { return "archive execution ended: " + string(e.reason) }

type unitDenied struct{ cause error }

func (e *unitDenied) Error() string { return "archive unit denied: " + e.cause.Error() }
func (e *unitDenied) Unwrap() error { return e.cause }

type workState struct {
	run   model.ArchiveExecution
	state model.ArchiveRunState
}

func (s Runs) loadWork(ctx context.Context, id int64) (workState, error) {
	state, err := s.Store.ArchiveRuns().Run(ctx, id)
	if err != nil {
		return workState{}, fmt.Errorf("read archive run: %w", err)
	}
	run, err := s.Store.Archive().Execution(ctx, id)
	if err != nil {
		return workState{}, fmt.Errorf("read archive execution: %w", err)
	}
	p := state.Snapshot.Policy
	if run.Kind != model.ExecutionArchive || run.PolicyFamily != p.Family || run.PolicyKey != p.Key ||
		run.PolicyGeneration != p.Generation || run.ProjectKey != p.ProjectKey {
		return workState{}, fmt.Errorf("archive execution disagrees with admission: %w", kernel.ErrStore)
	}
	return workState{run, state}, nil
}

func (s Runs) leaseFence(item work.WorkItem) func(context.Context) error {
	return func(ctx context.Context) error {
		until, err := s.Queue.GuardLease(ctx, item.Kind, item.Key, item.Generation)
		if err != nil {
			return fmt.Errorf("%w: %w", errArchiveLease, err)
		}
		if !until.After(s.now()) {
			return fmt.Errorf("%w: expired: %w", errArchiveLease, kernel.ErrConflict)
		}
		return ctx.Err()
	}
}

// Execute resumes the leased execution at its next unsettled unit.
func (s Runs) Execute(ctx context.Context, item work.WorkItem) error {
	id, err := strconv.ParseInt(item.Key, 10, 64)
	if item.Kind != WorkKind || err != nil || id <= 0 || workKey(id) != item.Key {
		return fmt.Errorf("invalid archive work reference: %w", work.ErrPermanent)
	}
	if s.Queue == nil {
		return fmt.Errorf("archive work queue unavailable: %w", kernel.ErrStore)
	}
	fence := s.leaseFence(item)
	for {
		done, err := s.Step(ctx, id, fence)
		if err != nil {
			return s.executionFailure(ctx, id, fence, item.FinalAttempt, err)
		}
		if done {
			return nil
		}
	}
}

func (s Runs) executionFailure(
	ctx context.Context, id int64, fence func(context.Context) error, last bool, cause error,
) error {
	if ctx.Err() != nil {
		return cause
	}
	if errors.Is(cause, errArchiveLease) || errors.Is(cause, errArchiveCursor) {
		// An expired generation may still be in the queue before another
		// worker claims it. Even on the final attempt, keep the run recoverable.
		return fmt.Errorf("archive execution needs a current worker: %w", errors.Join(work.ErrUnsettled, cause))
	}
	var stop *runEnded
	switch {
	case errors.As(cause, &stop):
		if err := s.finish(ctx, id, fence, stop.reason); err != nil {
			return fmt.Errorf("settle archive termination: %w", errors.Join(work.ErrUnsettled, cause, err))
		}
	case errors.Is(cause, kernel.ErrInvalid) || last:
		if err := s.finish(ctx, id, fence, model.ArchiveExecutionError); err != nil {
			return fmt.Errorf("settle archive failure: %w", errors.Join(work.ErrUnsettled, cause, err))
		}
	default:
		return cause
	}
	return nil
}

// Step discovers a stable candidate plan or executes one of its units. No
// object I/O runs in a metadata transaction. The final callback writes each
// successful unit and its counts inside the mover's publication transaction.
func (s Runs) Step(ctx context.Context, id int64, fence func(context.Context) error) (bool, error) {
	if fence == nil || s.Store == nil {
		return false, fmt.Errorf("archive execution requires storage and a lease fence: %w", kernel.ErrStore)
	}
	if s.Store.InTx(ctx) {
		return false, fmt.Errorf("archive execution owns its transaction boundaries: %w", kernel.ErrInvalid)
	}
	var snapshot workState
	var unit model.ArchiveRunUnit
	var done bool
	err := s.guarded(ctx, func(ctx context.Context) error {
		var err error
		snapshot, err = s.loadWork(ctx, id)
		if err != nil {
			return err
		}
		done = !snapshot.run.State.Active()
		if done {
			return nil
		}
		if snapshot.state.Selected && snapshot.state.NextUnit > snapshot.state.UnitCount {
			done = true
			return s.finishWork(ctx, &snapshot, fence, "")
		}
		if err := s.mayStart(snapshot); err != nil {
			return err
		}
		a, err := s.executionAuthority(ctx, snapshot)
		if err != nil {
			return err
		}
		if !snapshot.state.Selected {
			return s.discover(ctx, &snapshot, a, fence)
		}
		unit, err = s.Store.ArchiveRuns().Unit(ctx, id, snapshot.state.NextUnit)
		if err != nil {
			return fmt.Errorf("read next archive unit: %w", err)
		}
		if err := unit.ValidateSelection(); err != nil {
			return fmt.Errorf("validate pending archive unit: %w: %w", kernel.ErrStore, err)
		}
		return fence(ctx)
	})
	if err != nil || done || unit.Ordinal == 0 {
		return done, err
	}
	return false, s.processUnit(ctx, snapshot, unit, fence)
}

func (s Runs) mayStart(w workState) error {
	switch {
	case w.state.Stop:
		return &runEnded{model.ArchiveStopped}
	case w.state.Snapshot.Policy.DurationMinutes > 0 && !w.run.Started.IsZero() &&
		int64(s.now().Sub(w.run.Started)/time.Minute) >= int64(w.state.Snapshot.Policy.DurationMinutes):
		return &runEnded{model.ArchiveDurationExceeded}
	case !w.run.DryRun && !s.ColdAvailable:
		return &runEnded{model.ArchiveColdUnavailable}
	default:
		return nil
	}
}

func (s Runs) executionAuthority(ctx context.Context, w workState) (RunAuthority, error) {
	snap := w.state.Snapshot
	a, err := s.authority(ctx, &snap.Caller)
	if err != nil {
		if deniedAuthority(err) {
			return nil, &runEnded{model.ArchiveAuthorityEnded}
		}
		return nil, err
	}
	if !allowsRunScope(a, snap.Policy.Family, snap.Policy.ProjectKey) {
		return nil, &runEnded{model.ArchiveAuthorityEnded}
	}
	current, err := currentProject(ctx, snap.Policy.ProjectKey, s.ProjectIncarnation)
	if errors.Is(err, kernel.ErrNotFound) || err == nil && current != snap.ProjectIncarnation {
		return nil, &runEnded{model.ArchiveAuthorityEnded}
	}
	if err != nil {
		return nil, err
	}
	if err := s.checkPolicy(ctx, w); err != nil {
		return nil, err
	}
	return a, nil
}

func deniedAuthority(err error) bool {
	return errors.Is(err, kernel.ErrUnauthenticated) || errors.Is(err, kernel.ErrForbidden) ||
		errors.Is(err, kernel.ErrBadCredentials) || errors.Is(err, kernel.ErrPasswordExpired) ||
		errors.Is(err, kernel.ErrAPIRestricted)
}

func (s Runs) checkPolicy(ctx context.Context, w workState) error {
	old := w.state.Snapshot.Policy
	p, err := s.Store.Archive().Policy(ctx, old.Family, old.Key)
	if errors.Is(err, kernel.ErrNotFound) {
		return &runEnded{model.ArchivePolicyChanged}
	}
	if err != nil {
		return fmt.Errorf("read current archive policy: %w", err)
	}
	if p.ProjectKey != old.ProjectKey || p.Generation != old.Generation {
		return &runEnded{model.ArchivePolicyChanged}
	}
	return nil
}

func (s Runs) discover(
	ctx context.Context, w *workState, a RunAuthority, fence func(context.Context) error,
) error {
	if w.run.Started.IsZero() {
		w.run.Started = s.now()
	}
	ordinal := int64(1)
	err := s.Selection.Walk(ctx, w.state.Snapshot.Policy, w.state.Snapshot.SelectedAt, func(c Candidate) error {
		if err := s.candidateAccess(ctx, a, w.state.Snapshot.Policy, c, false); err != nil {
			var denied *unitDenied
			if errors.As(err, &denied) {
				return nil
			}
			return err
		}
		count, size, err := selectedSize(c)
		if err != nil {
			return err
		}
		if ordinal == math.MaxInt64 || w.run.Total > math.MaxInt64-count || w.run.TotalBytes > math.MaxInt64-size {
			return fmt.Errorf("archive selection totals overflow: %w", kernel.ErrStore)
		}
		u := model.ArchiveRunUnit{
			RunID: w.run.ID, Ordinal: ordinal, Candidate: c, State: model.ArchiveUnitPending,
		}
		if err := s.Store.ArchiveRuns().CreateUnit(ctx, u); err != nil {
			return fmt.Errorf("persist selected archive unit: %w", err)
		}
		ordinal++
		w.run.Total += count
		w.run.TotalBytes += size
		return nil
	})
	if err != nil {
		return fmt.Errorf("freeze archive candidates: %w", err)
	}
	w.run.State = model.ExecutionInProgress
	w.state.Selected, w.state.UnitCount = true, ordinal-1
	return s.persistWork(ctx, *w, fence)
}

func selectedSize(c Candidate) (int64, int64, error) {
	var size int64
	for _, file := range c.Items {
		if file.Size < 0 || size > math.MaxInt64-file.Size {
			return 0, 0, fmt.Errorf("invalid archive candidate size: %w", kernel.ErrStore)
		}
		size += file.Size
	}
	return int64(len(c.Items)), size, nil
}

func (s Runs) candidateAccess(
	ctx context.Context, a RunAuthority, p model.ArchivePolicy, c Candidate, deleteFiles bool,
) error {
	if s.Repositories == nil || len(c.Items) == 0 {
		return fmt.Errorf("archive candidate authorization unavailable: %w", kernel.ErrStore)
	}
	key := c.Items[0].Repository
	r, err := s.Repositories.ProjectRepository(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return &unitDenied{err}
	}
	if err != nil {
		return fmt.Errorf("read current archive repository: %w", err)
	}
	if p.ProjectKey != "" && p.ProjectKey != r.ProjectKey ||
		c.Version != nil && c.Version.Package.Repository.Project != r.ProjectKey {
		return &unitDenied{kernel.ErrConflict}
	}
	for _, file := range c.Items {
		if file.Repository != r.Key || !a.CanRead(r, file.Path) || deleteFiles && !a.CanDelete(r, file.Path) {
			return &unitDenied{kernel.ErrForbidden}
		}
	}
	return nil
}

func (s Runs) persistWork(ctx context.Context, w workState, fence func(context.Context) error) error {
	if err := s.Store.ArchiveRuns().UpdateRun(ctx, w.state); err != nil {
		return fmt.Errorf("write archive run cursor: %w", err)
	}
	if err := s.Store.Archive().UpdateExecution(ctx, w.run); err != nil {
		return fmt.Errorf("write archive execution progress: %w", err)
	}
	if err := tx.CheckPublication(ctx); err != nil {
		return fmt.Errorf("settle archive publication: %w", err)
	}
	if err := tx.BeforeCommit(ctx, fence); err != nil {
		return fmt.Errorf("register archive publication fence: %w", err)
	}
	return nil
}

func (s Runs) finish(
	ctx context.Context, id int64, fence func(context.Context) error, reason model.ArchiveRunReason,
) error {
	return s.guarded(ctx, func(ctx context.Context) error {
		w, err := s.loadWork(ctx, id)
		if err != nil || !w.run.State.Active() {
			return err
		}
		return s.finishWork(ctx, &w, fence, reason)
	})
}

func (s Runs) finishWork(
	ctx context.Context, w *workState, fence func(context.Context) error, reason model.ArchiveRunReason,
) error {
	w.run.Finished, w.state.Reason = s.now(), reason
	if w.run.Started.IsZero() {
		w.run.Started = w.run.Finished
	}
	switch reason {
	case model.ArchiveStopped, model.ArchiveDurationExceeded, "":
		w.run.State = model.ExecutionComplete
		if w.run.Failed != 0 {
			w.run.State = model.ExecutionCompleteWithErrors
		}
	default:
		w.run.State = model.ExecutionFailed
	}
	return s.persistWork(ctx, *w, fence)
}
