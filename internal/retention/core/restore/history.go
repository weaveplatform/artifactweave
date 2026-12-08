package restore

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// History pages the newest-first restore history in the inclusive time
// window. The store applies the kind and time bounds before pagination.
func (s Service) History(from, to time.Time) (*kernel.Pages[model.ArchiveExecution], error) {
	if !from.IsZero() && !to.IsZero() && from.After(to) {
		return nil, fmt.Errorf("restore history start follows its end: %w", model.ErrInvalidRestore)
	}
	f := port.ExecutionFilter{Kind: model.ExecutionRestore, StartedFrom: from, StartedTo: to}
	return kernel.NewPages(func(ctx context.Context, p kernel.Page) ([]model.ArchiveExecution, string, error) {
		rows, next, err := s.Store.Archive().Executions(ctx, f, p)
		if err != nil {
			return nil, "", fmt.Errorf("read archive restore history page: %w", err)
		}
		return rows, next, nil
	}, kernel.DefaultLimit), nil
}

// FailedUnit is a failed restore unit: its archived files, each
// <repository>/<path>, and why it failed.
type FailedUnit struct {
	Items  []string
	Reason string
}

// Failures lists an execution's failed units in plan order, none for an
// execution that has no failure. The plan names each unit's files.
func (s Service) Failures(ctx context.Context, id int64) ([]FailedUnit, error) {
	failures, err := s.Store.ArchiveRestore().Failures(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read archive restore failures: %w", err)
	}
	if len(failures) == 0 {
		return nil, nil
	}
	job, err := s.Store.ArchiveRestore().Job(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read archive restore plan for its failures: %w", err)
	}
	out := make([]FailedUnit, 0, len(failures))
	for _, f := range failures {
		if f.Unit >= len(job.Units) {
			return nil, fmt.Errorf("archive restore failure names unit %d beyond its plan: %w", f.Unit, kernel.ErrStore)
		}
		files := job.Units[f.Unit].Files
		unit := FailedUnit{Items: make([]string, 0, len(files)), Reason: f.Reason}
		for _, file := range files {
			unit.Items = append(unit.Items, file.Path)
		}
		out = append(out, unit)
	}
	return out, nil
}
