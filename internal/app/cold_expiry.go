package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
)

func scheduledColdPurge(store *appsql.Store, coldBlobs blob.Store, grace time.Duration) func(context.Context) error {
	if coldBlobs == nil {
		return nil
	}
	purge := archive.Purger{
		Store: store, Expiry: &gc.Cold{Store: store, Blobs: coldBlobs, Grace: grace},
	}
	return purge.Run
}

func guardColdRepair(
	index artport.BlobIndex, leases work.LeaseStore,
) func(context.Context, string, func(context.Context) error) error {
	transfers := cold.Transfers{Leases: leases}
	return func(ctx context.Context, sha string, repair func(context.Context) error) error {
		err := transfers.With(ctx, sha, func(ctx context.Context) error {
			row, err := index.Get(ctx, sha)
			if errors.Is(err, kernel.ErrNotFound) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("inspect cold blob before mirror repair: %w", err)
			}
			if row.State != blob.BlobLive || row.Refs == 0 {
				return nil
			}
			return repair(ctx)
		})
		if errors.Is(err, cold.ErrTransferBusy) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cold mirror repair of %s: %w", sha, err)
		}
		return nil
	}
}
