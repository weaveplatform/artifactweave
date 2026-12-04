package gc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

const coldDeleteTimeout = 30 * time.Second

// ColdStore is the archive indexes and unit of work needed for cold GC.
type ColdStore interface {
	tx.Runner
	ArchivedItems() port.ArchivedItemStore
	ColdBlobs() port.BlobIndex
	ColdReplicas() port.ReplicaIndex
	Leases() work.LeaseStore
}

// Cold collects the archive tier independently from the hot collector.
type Cold struct {
	Store ColdStore
	Blobs blob.Store
	Grace time.Duration
	// Now supplies the clock for grace and deletion markers.
	Now func() time.Time

	mu      sync.Mutex
	orphans map[string]time.Time
}

func (c *Cold) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC().Truncate(time.Microsecond)
	}
	return time.Now().UTC().Truncate(time.Microsecond)
}

// Sweep drains strict expiry pages, marks orphaned content after its grace
// period, and tries each durable deleting row once. The run's checked
// progress commits with the associated mutation.
func (c *Cold) Sweep(ctx context.Context, cutoff time.Time, limit int, checks artapi.ArchivePurgeChecks) (artapi.ArchivePurgeFailures, error) {
	if c.Blobs == nil {
		return artapi.ArchivePurgeFailures{}, artapi.ErrColdTierUnavailable
	}
	if checks.Fence == nil || checks.Record == nil {
		return artapi.ArchivePurgeFailures{}, fmt.Errorf("cold GC needs execution checks: %w", kernel.ErrInvalid)
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	expiryErr := c.expire(ctx, cutoff, limit, checks)
	orphanErr := c.markOrphans(ctx, limit, checks)
	failures, deletionErr := c.finishColdDeletes(ctx, limit, checks)
	return failures, errors.Join(expiryErr, orphanErr, deletionErr)
}

func (c *Cold) expire(ctx context.Context, cutoff time.Time, limit int, checks artapi.ArchivePurgeChecks) error {
	for {
		items, err := c.Store.ArchivedItems().ExpiredItems(ctx, cutoff, limit)
		if err != nil {
			return fmt.Errorf("list expired archive records: %w", err)
		}
		if len(items) == 0 {
			return nil
		}
		// Successful transactions remove records from the front of the
		// ordered set. Offset pagination would skip the next page.
		for _, item := range items {
			if err := c.expireItem(ctx, item.ID, cutoff, checks); err != nil {
				return err
			}
		}
	}
}

func (c *Cold) expireItem(
	ctx context.Context, id int64, cutoff time.Time, checks artapi.ArchivePurgeChecks,
) error {
	err := c.Store.Tx(ctx, func(ctx context.Context) error {
		if err := checks.Fence(ctx); err != nil {
			return fmt.Errorf("check archive expiry lease: %w", err)
		}
		archived := c.Store.ArchivedItems()
		item, err := archived.Item(ctx, id)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read archived item: %w", err)
		}
		if !item.Expired(cutoff) {
			return nil
		}
		if err := archived.DeleteItem(ctx, id); err != nil {
			return fmt.Errorf("remove archived item: %w", err)
		}
		progress, err := c.releaseReference(ctx, item)
		if err != nil {
			return err
		}
		return checks.Record(ctx, progress)
	})
	if err != nil {
		return fmt.Errorf("expire archived item %d: %w", id, err)
	}
	return nil
}

func (c *Cold) releaseReference(ctx context.Context, item model.ArchivedItem) (artapi.ArchivePurgeProgress, error) {
	index := c.Store.ColdBlobs()
	row, err := index.Get(ctx, item.ColdBlobSHA256)
	if err != nil {
		return artapi.ArchivePurgeProgress{}, fmt.Errorf("read archived blob reference: %w", err)
	}
	if row.State != blob.BlobLive || row.Refs <= 0 || row.Size != item.Item.Size {
		return artapi.ArchivePurgeProgress{}, fmt.Errorf("archive item lacks a live cold reference: %w", kernel.ErrStore)
	}
	row, err = index.Unref(ctx, item.ColdBlobSHA256, 1)
	if err != nil {
		return artapi.ArchivePurgeProgress{}, fmt.Errorf("release archived blob reference: %w", err)
	}
	progress := artapi.ArchivePurgeProgress{Added: 1, AddedBytes: row.Size}
	if row.Refs > 0 {
		progress.Completed = 1
		return progress, nil
	}
	if err := c.markColdDelete(ctx, row); err != nil {
		return artapi.ArchivePurgeProgress{}, err
	}
	return progress, nil
}

func (c *Cold) markColdDelete(ctx context.Context, row blob.Blob) error {
	// A new generation must differ even with a frozen clock or a clock
	// that moved backwards. MoveArchive compares this marker on publish.
	marker := c.now()
	if !marker.After(row.Deleted) {
		marker = row.Deleted.Add(time.Microsecond)
	}
	if _, err := c.Store.ColdBlobs().MarkDeleting(ctx, row, marker); err != nil {
		return fmt.Errorf("mark cold blob %s deleting: %w", row.Checksums.SHA256, err)
	}
	return nil
}
