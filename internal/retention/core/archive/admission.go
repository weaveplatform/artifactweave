package archive

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// ManualRun admits one asynchronous archive run for the authorized policy.
func (s Runs) ManualRun(ctx context.Context, family model.ArchiveFamily, key string, dryRun bool) (RunDetails, error) {
	if !validFamily(family) || dryRun && family != model.ArchiveSmartV2 {
		return RunDetails{}, kernel.ErrInvalid
	}
	var out RunDetails
	err := s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		p, err := s.policyForCaller(ctx, a, family, key)
		if err != nil {
			return err
		}
		if !p.Enabled || p.Generation == "" {
			return fmt.Errorf("archive policy is disabled or has no current generation: %w", kernel.ErrInvalid)
		}
		project, err := currentProject(ctx, p.ProjectKey, s.ProjectIncarnation)
		if err != nil {
			return err
		}
		out, err = s.admitRun(ctx, p, a, project, "", dryRun)
		return err
	})
	if err != nil {
		return RunDetails{}, err
	}
	return out, nil
}

// ScheduledRun restores the last verified schedule editor, checks the exact
// schedule revision under the same guard as policy edits, and admits one run.
func (s Runs) ScheduledRun(ctx context.Context, trigger schedule.Trigger) (RunDetails, error) {
	var family model.ArchiveFamily
	switch trigger.Reference.Kind {
	case RetentionScheduleKind:
		family = model.ArchiveRetentionV1
	case SmartScheduleKind:
		family = model.ArchiveSmartV2
	default:
		return RunDetails{}, kernel.ErrInvalid
	}
	if trigger.ID == "" || trigger.Revision == "" || trigger.Fire.IsZero() || trigger.Fence == nil {
		return RunDetails{}, fmt.Errorf("invalid archive schedule occurrence: %w", kernel.ErrInvalid)
	}
	var out RunDetails
	err := s.guarded(ctx, func(ctx context.Context) error {
		p, a, incarnation, err := s.scheduledAuthority(ctx, family, trigger)
		if err != nil {
			return err
		}
		if a != nil {
			out, err = s.admitOccurrence(ctx, p, a, incarnation, trigger.ID)
			if err != nil {
				return err
			}
		}
		if err := tx.CheckPublication(ctx); err != nil {
			return fmt.Errorf("settle archive occurrence admission: %w", err)
		}
		if err := tx.BeforeCommit(ctx, trigger.Fence); err != nil {
			return fmt.Errorf("fence archive occurrence admission: %w", err)
		}
		return nil
	})
	if err != nil {
		return RunDetails{}, err
	}
	return out, nil
}

func (s Runs) policyForCaller(ctx context.Context, a RunAuthority, family model.ArchiveFamily, key string) (model.ArchivePolicy, error) {
	if family == model.ArchiveRetentionV1 && !a.Allows("") {
		return model.ArchivePolicy{}, kernel.ErrForbidden
	}
	p, err := s.Store.Archive().Policy(ctx, family, key)
	if err != nil {
		return model.ArchivePolicy{}, fmt.Errorf("read archive policy for run: %w", err)
	}
	if !allowsRunScope(a, family, p.ProjectKey) {
		return model.ArchivePolicy{}, kernel.ErrForbidden
	}
	return p, nil
}

func (s Runs) scheduledAuthority(
	ctx context.Context, family model.ArchiveFamily, trigger schedule.Trigger,
) (model.ArchivePolicy, RunAuthority, string, error) {
	p, err := s.Store.Archive().Policy(ctx, family, trigger.Reference.Key)
	if errors.Is(err, kernel.ErrNotFound) || err == nil && (!p.Enabled || p.Generation == "") {
		return model.ArchivePolicy{}, nil, "", nil
	}
	if err != nil {
		return model.ArchivePolicy{}, nil, "", fmt.Errorf("read scheduled archive policy: %w", err)
	}
	owner, err := s.Store.ArchiveRuns().ScheduleOwner(ctx, family, p.Key)
	if errors.Is(err, kernel.ErrNotFound) {
		return p, nil, "", nil
	}
	if err != nil {
		return p, nil, "", fmt.Errorf("read scheduled archive owner: %w", err)
	}
	if owner.Revision != trigger.Revision || owner.PolicyGeneration != p.Generation {
		return p, nil, "", nil
	}
	incarnation, err := currentProject(ctx, p.ProjectKey, s.ProjectIncarnation)
	if errors.Is(err, kernel.ErrNotFound) || err == nil && incarnation != owner.ProjectIncarnation {
		return p, nil, "", nil
	}
	if err != nil {
		return p, nil, "", err
	}
	a, err := s.authority(ctx, &owner.Caller)
	if deniedAuthority(err) || err == nil && !allowsRunScope(a, family, p.ProjectKey) {
		return p, nil, "", nil
	}
	return p, a, incarnation, err
}

func (s Runs) admitOccurrence(ctx context.Context, p model.ArchivePolicy, a RunAuthority, project, occurrence string) (RunDetails, error) {
	id, err := s.Store.ArchiveRuns().RunForOccurrence(ctx, occurrence)
	switch {
	case err == nil:
		return s.readRun(ctx, a, p.Family, id)
	case !errors.Is(err, kernel.ErrNotFound):
		return RunDetails{}, fmt.Errorf("read archive occurrence: %w", err)
	}
	details, err := s.admitRun(ctx, p, a, project, occurrence, false)
	if errors.Is(err, errArchiveActive) {
		return RunDetails{}, nil
	}
	return details, err
}

var errArchiveActive = errors.New("archive policy already has an active run")

func (s Runs) activeRun(ctx context.Context, p model.ArchivePolicy) (model.ArchiveExecution, error) {
	runs, _, err := s.Store.Archive().Executions(ctx, port.ExecutionFilter{
		Kind: model.ExecutionArchive, PolicyKey: p.Key, PolicyFamily: p.Family,
		ProjectKey: &p.ProjectKey, PolicyGeneration: &p.Generation, ActiveOnly: true,
	}, kernel.Page{Limit: 1})
	if err != nil {
		return model.ArchiveExecution{}, fmt.Errorf("list active archive runs: %w", err)
	}
	if len(runs) == 0 {
		return model.ArchiveExecution{}, nil
	}
	return runs[0], nil
}

func (s Runs) admitRun(ctx context.Context, p model.ArchivePolicy, a RunAuthority, project, occurrence string, dryRun bool) (RunDetails, error) {
	ref := a.Credential()
	if err := model.ValidateArchiveCredential(ref); err != nil {
		return RunDetails{}, fmt.Errorf("verify archive admission caller: %w", err)
	}
	if ref.Name != a.Name() {
		return RunDetails{}, kernel.ErrBadCredentials
	}
	active, err := s.activeRun(ctx, p)
	if err != nil {
		return RunDetails{}, err
	}
	if active.ID != 0 {
		return RunDetails{}, fmt.Errorf("%w: %w", errArchiveActive, kernel.ErrInvalid)
	}
	at := s.now()
	run := model.ArchiveExecution{
		PolicyKey: p.Key, PolicyFamily: p.Family, ProjectKey: p.ProjectKey, PolicyGeneration: p.Generation,
		DryRun: dryRun, Kind: model.ExecutionArchive, State: model.ExecutionPending, TriggeredBy: ref.Name,
	}
	var reason model.ArchiveRunReason
	if !dryRun && !s.ColdAvailable {
		run.State, run.Started, run.Finished = model.ExecutionFailed, at, at
		reason = model.ArchiveColdUnavailable
	}
	run, err = s.Store.Archive().CreateExecution(ctx, run)
	if err != nil {
		return RunDetails{}, fmt.Errorf("persist archive execution: %w", err)
	}
	state := model.ArchiveRunState{
		RunID: run.ID, Occurrence: occurrence, NextUnit: 1, Reason: reason,
		Snapshot: model.ArchiveRunSnapshot{Policy: p, Caller: ref, ProjectIncarnation: project, SelectedAt: at},
	}
	if err := s.Store.ArchiveRuns().CreateRun(ctx, state); err != nil {
		return RunDetails{}, fmt.Errorf("persist archive admission: %w", err)
	}
	if run.State.Active() {
		if s.Queue == nil {
			return RunDetails{}, fmt.Errorf("archive work queue unavailable: %w", kernel.ErrStore)
		}
		if err := s.Queue.Enqueue(ctx, WorkKind, workKey(run.ID), nil, at); err != nil {
			return RunDetails{}, fmt.Errorf("enqueue archive execution: %w", err)
		}
	}
	return RunDetails{ArchiveExecution: run, Reason: reason}, nil
}
