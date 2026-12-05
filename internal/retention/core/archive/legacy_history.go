package archive

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// LegacyHistory returns the complete legacy archive history. The store
// applies family, kind, time and key filters before each bounded read.
func (s Runs) LegacyHistory(ctx context.Context, from, to time.Time, keyContains string) ([]model.ArchiveExecution, error) {
	out := []model.ArchiveExecution{}
	err := s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		if !a.Allows("") {
			return kernel.ErrForbidden
		}
		filter := port.ExecutionFilter{
			PolicyFamily: model.ArchiveRetentionV1, Kind: model.ExecutionArchive,
			StartedFrom: from, StartedTo: to, PolicyKeyContains: keyContains,
		}
		page := kernel.Page{Limit: kernel.MaxLimit}
		for {
			runs, next, err := s.Store.Archive().Executions(ctx, filter, page)
			if err != nil {
				return fmt.Errorf("list legacy archive executions: %w", err)
			}
			out = append(out, runs...)
			if next == "" {
				return nil
			}
			page.After = next
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
