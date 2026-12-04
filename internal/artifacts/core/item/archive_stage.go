package item

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
)

type stagedArchiveBlob struct {
	size    int64
	deleted time.Time
}

// stageArchiveBlobs runs between the metadata transactions. Keep the previous
// deletion marker across both the copy and verification, so publication can
// detect cold collection that finished in the meantime.
func stageArchiveBlobs(
	ctx context.Context, dst, src blob.Store, index port.BlobIndex, transfers cold.Transfers, files []model.Item,
) (map[string]stagedArchiveBlob, error) {
	staged := make(map[string]stagedArchiveBlob, len(files))
	for _, file := range files {
		sha := file.Actual.SHA256
		if prior, ok := staged[sha]; ok {
			if prior.size != file.Size {
				return nil, fmt.Errorf("archive item %s: inconsistent size for %s: %w", file.FullPath(), sha, kernel.ErrConflict)
			}
			continue
		}
		err := transfers.With(ctx, sha, func(ctx context.Context) error {
			row, err := stageArchiveBlob(ctx, dst, src, index, file)
			if err == nil {
				staged[sha] = stagedArchiveBlob{size: file.Size, deleted: row.Deleted}
			}
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("stage archive item %s: %w", file.FullPath(), err)
		}
	}
	return staged, nil
}

func stageArchiveBlob(
	ctx context.Context, dst, src blob.Store, index port.BlobIndex, file model.Item,
) (blob.Blob, error) {
	sha := file.Actual.SHA256
	row, err := index.Get(ctx, sha)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return blob.Blob{}, fmt.Errorf("read cold reference for %s: %w", sha, err)
	}
	if row.State == blob.BlobDeleting {
		return blob.Blob{}, fmt.Errorf("cold blob %s: %w", sha, port.ErrDeleting)
	}
	if err := cold.CopyVerified(ctx, dst, src, sha, file.Size); err != nil {
		return blob.Blob{}, fmt.Errorf("copy cold blob %s: %w", sha, err)
	}
	return row, nil
}

// reference acquires a cold reference in the publication transaction. Ref
// locks the index row against cold collection. A stale marker invalidates the
// copied bytes and the caller rolls back the new reference and any item writes.
func (b stagedArchiveBlob) reference(ctx context.Context, index port.BlobIndex, file model.Item, at time.Time) error {
	ref, err := index.Ref(ctx, blob.Blob{Checksums: file.Actual, Size: file.Size, Created: at}, 1)
	if err != nil {
		return fmt.Errorf("reference cold blob %s: %w", file.Actual.SHA256, err)
	}
	if !ref.Deleted.Equal(b.deleted) {
		return fmt.Errorf("cold blob %s changed during archive staging: %w", file.Actual.SHA256, kernel.ErrConflict)
	}
	return nil
}
