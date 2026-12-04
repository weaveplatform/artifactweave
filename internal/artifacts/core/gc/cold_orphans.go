package gc

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
)

func (c *Cold) markOrphans(ctx context.Context, limit int, checks artapi.ArchivePurgeChecks) error {
	now := c.now()
	cutoff := now.Add(-cmp.Or(c.Grace, DefaultGrace))
	if err := c.markIndexedOrphans(ctx, limit, cutoff, checks); err != nil {
		return err
	}
	// A cold copy may have reached object storage before its archive
	// transaction failed. Like hot GC, require observations separated by
	// the grace period for objects with no live index row.
	observed := make(map[string]time.Time)
	err := c.Blobs.Walk(ctx, func(info blob.Info) error {
		sha := info.Digests.SHA256
		row, err := c.Store.ColdBlobs().Get(ctx, sha)
		switch {
		case err == nil && row.State != blob.BlobDeleted:
			return nil
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("inspect cold orphan %s: %w", sha, err)
		}
		first := c.orphans[sha]
		if first.IsZero() || first.After(cutoff) {
			observed[sha] = cmp.Or(first, now)
			return nil
		}
		b := blob.Blob{Checksums: kernel.Checksums(info.Digests), Size: info.Size, Created: first}
		marked, err := c.markOrphan(ctx, b, cutoff, checks)
		if !marked {
			observed[sha] = first
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("inspect cold orphans: %w", err)
	}
	c.orphans = observed
	return nil
}

func (c *Cold) markIndexedOrphans(
	ctx context.Context, limit int, cutoff time.Time, checks artapi.ArchivePurgeChecks,
) error {
	page := kernel.Page{Limit: limit}
	for {
		rows, next, err := c.Store.ColdBlobs().Unreferenced(ctx, page)
		if err != nil {
			return fmt.Errorf("list indexed cold orphans: %w", err)
		}
		for _, row := range rows {
			if !row.Created.After(cutoff) {
				if _, err := c.markOrphan(ctx, row, cutoff, checks); err != nil {
					return err
				}
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}

func (c *Cold) markOrphan(
	ctx context.Context, candidate blob.Blob, cutoff time.Time, checks artapi.ArchivePurgeChecks,
) (bool, error) {
	sha := candidate.Checksums.SHA256
	transfers := cold.Transfers{Leases: c.Store.Leases()}
	var marked, referenced bool
	err := transfers.With(ctx, sha, func(ctx context.Context) error {
		return c.Store.Tx(ctx, func(ctx context.Context) error {
			if err := checks.Fence(ctx); err != nil {
				return fmt.Errorf("check cold orphan lease: %w", err)
			}
			cur, err := c.Store.ColdBlobs().Get(ctx, sha)
			switch {
			case errors.Is(err, kernel.ErrNotFound):
				cur = candidate
			case err != nil:
				return fmt.Errorf("verify cold orphan: %w", err)
			case cur.Refs != 0 || cur.State == blob.BlobDeleting ||
				(cur.State == blob.BlobLive && cur.Created.After(cutoff)):
				return nil
			}
			if err := c.markColdDelete(ctx, cur); err != nil {
				referenced = errors.Is(err, kernel.ErrConflict)
				return err
			}
			marked = true
			return checks.Record(ctx, artapi.ArchivePurgeProgress{Added: 1, AddedBytes: cur.Size})
		})
	})
	if errors.Is(err, cold.ErrTransferBusy) || referenced {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("mark orphan cold blob %s: %w", sha, err)
	}
	return marked, nil
}
