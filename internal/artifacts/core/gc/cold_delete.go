package gc

import (
	"context"
	"errors"
	"fmt"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
)

func (c *Cold) finishColdDeletes(
	ctx context.Context, limit int, checks artapi.ArchivePurgeChecks,
) (artapi.ArchivePurgeFailures, error) {
	page := kernel.Page{Limit: limit}
	var failures artapi.ArchivePurgeFailures
	var errs []error
	for {
		rows, next, err := c.Store.ColdBlobs().Deleting(ctx, page)
		if err != nil {
			errs = append(errs, fmt.Errorf("list deleting cold blobs: %w", err))
			return failures, errors.Join(errs...)
		}
		for _, row := range rows {
			if err := c.finishColdDelete(ctx, row, checks); err != nil {
				failures.Units++
				failures.Bytes += row.Size
				errs = append(errs, err)
			}
		}
		if next == "" {
			return failures, errors.Join(errs...)
		}
		page.After = next
	}
}

func (c *Cold) finishColdDelete(ctx context.Context, deleting blob.Blob, checks artapi.ArchivePurgeChecks) error {
	sha := deleting.Checksums.SHA256
	// A delete attempt and its short metadata transactions must end well
	// before the transfer lease can expire and allow another owner in.
	ctx, cancel := context.WithTimeout(ctx, coldDeleteTimeout)
	defer cancel()
	transfers := cold.Transfers{Leases: c.Store.Leases()}
	err := transfers.With(ctx, sha, func(ctx context.Context) error {
		if err := c.fencedColdDelete(ctx, deleting, checks.Fence); err != nil {
			return err
		}
		// Mirror replica outcomes commit independently, even when the
		// last member fails and this deleting row needs another attempt.
		if err := c.deleteColdCopies(ctx, sha); err != nil {
			return err
		}
		return c.fencedColdDelete(ctx, deleting, func(ctx context.Context) error {
			if err := checks.Fence(ctx); err != nil {
				return fmt.Errorf("check cold deletion lease: %w", err)
			}
			at := c.now()
			if at.Before(deleting.Deleted) {
				at = deleting.Deleted
			}
			if err := c.Store.ColdBlobs().FinishDelete(ctx, sha, at); err != nil {
				return fmt.Errorf("finish cold deletion: %w", err)
			}
			return checks.Record(ctx, artapi.ArchivePurgeProgress{Completed: 1, FreedBytes: deleting.Size})
		})
	})
	if errors.Is(err, cold.ErrTransferBusy) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete cold blob %s: %w", sha, err)
	}
	return nil
}

func (c *Cold) fencedColdDelete(ctx context.Context, expected blob.Blob, fn func(context.Context) error) error {
	err := c.Store.Tx(ctx, func(ctx context.Context) error {
		cur, err := c.Store.ColdBlobs().Get(ctx, expected.Checksums.SHA256)
		if err != nil {
			return fmt.Errorf("read cold deletion generation: %w", err)
		}
		if cur.State != blob.BlobDeleting || cur.Refs != 0 || !cur.Deleted.Equal(expected.Deleted) {
			return fmt.Errorf("cold deletion generation changed: %w", kernel.ErrConflict)
		}
		return fn(ctx)
	})
	if err != nil {
		return fmt.Errorf("check cold deletion fence: %w", err)
	}
	return nil
}

func (c *Cold) deleteColdCopies(ctx context.Context, sha string) error {
	remove := c.Blobs.Delete
	if store, ok := c.Blobs.(interface {
		DeleteForCollection(context.Context, string) error
	}); ok {
		remove = store.DeleteForCollection
	}
	if err := remove(ctx, sha); err != nil && !errors.Is(err, blob.ErrNotFound) {
		return fmt.Errorf("remove cold object: %w", err)
	}
	replicas, err := c.Store.ColdReplicas().ForBlob(ctx, sha)
	if err != nil {
		return fmt.Errorf("verify cold replica deletion: %w", err)
	}
	if len(replicas) != 0 {
		return fmt.Errorf("cold replicas remain on %s: %q: %w", replicas[0].Member, replicas[0].LastError, kernel.ErrStore)
	}
	return nil
}
