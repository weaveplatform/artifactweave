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
