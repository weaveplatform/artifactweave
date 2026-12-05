package archive

import (
	"context"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// Stop records a cooperative stop for the named, currently authorized run.
// A repeated stop, including after the worker finishes, is harmless.
func (s Runs) Stop(ctx context.Context, family model.ArchiveFamily, id int64) error {
	return s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		run, err := s.readRun(ctx, a, family, id)
		if err != nil {
			return err
		}
		return s.requestStop(ctx, run.ArchiveExecution)
	})
}

// StopPolicy stops the active run for a saved policy's current lifetime.
func (s Runs) StopPolicy(ctx context.Context, family model.ArchiveFamily, key string) error {
	if !validFamily(family) {
		return kernel.ErrInvalid
	}
	return s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		p, err := s.policyForCaller(ctx, a, family, key)
		if err != nil {
			return err
		}
		run, err := s.activeRun(ctx, p)
		if err != nil || run.ID == 0 {
			return err
		}
		if _, err := s.projectRun(ctx, a, run); err != nil {
			return err
		}
		return s.requestStop(ctx, run)
	})
}

// StopGlobal stops globally scoped smart archive runs. Project runs retain
// their own controls even when the caller is a platform administrator.
func (s Runs) StopGlobal(ctx context.Context) error {
	return s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		if !a.Allows("") {
			return kernel.ErrForbidden
		}
		return s.stopGlobals(ctx)
	})
}

func (s Runs) stopGlobals(ctx context.Context) error {
	global := ""
	page := kernel.Page{Limit: kernel.MaxLimit}
	filter := port.ExecutionFilter{
		PolicyFamily: model.ArchiveSmartV2, ProjectKey: &global, Kind: model.ExecutionArchive, ActiveOnly: true,
	}
	for {
		runs, next, err := s.Store.Archive().Executions(ctx, filter, page)
		if err != nil {
			return fmt.Errorf("list active global archive runs: %w", err)
		}
		for _, run := range runs {
			if err := s.requestStop(ctx, run); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}

func (s Runs) requestStop(ctx context.Context, run model.ArchiveExecution) error {
	if !run.State.Active() {
		return nil
	}
	state, err := s.Store.ArchiveRuns().Run(ctx, run.ID)
	if err != nil {
		return fmt.Errorf("read archive stop state: %w", err)
	}
	if state.Stop {
		return nil
	}
	if s.Queue == nil {
		return fmt.Errorf("archive work queue unavailable: %w", kernel.ErrStore)
	}
	state.Stop = true
	if err := s.Store.ArchiveRuns().UpdateRun(ctx, state); err != nil {
		return fmt.Errorf("persist archive stop request: %w", err)
	}
	now, key := s.now(), workKey(run.ID)
	if err := s.Queue.Enqueue(ctx, WorkKind, key, nil, now); err != nil {
		return fmt.Errorf("enqueue archive stop settlement: %w", err)
	}
	if err := s.Queue.Expedite(ctx, WorkKind, key, now); err != nil {
		return fmt.Errorf("expedite archive stop settlement: %w", err)
	}
	return nil
}
