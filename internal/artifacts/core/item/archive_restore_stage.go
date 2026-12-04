package item

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

type restoreBlob struct {
	size    int64
	deleted time.Time
}

type stagedRestoreFile struct {
	record model.ArchivedItem
	target Target
	env    format.Env
	blob   restoreBlob
}

// stageRestoreContent verifies the cold bytes under the digest transfer lease,
// outside the publication transaction. The hot deletion marker fences publication.
func (m archiveRestorer) stageRestoreContent(ctx context.Context, record model.ArchivedItem) (restoreBlob, error) {
	index := m.store.Blobs()
	sha := record.ColdBlobSHA256
	row, err := index.Get(ctx, sha)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return restoreBlob{}, fmt.Errorf("read staged restore's hot reference: %w", err)
	}
	if row.State == blob.BlobDeleting {
		return restoreBlob{}, fmt.Errorf("stage archive restore for %s: %w", sha, port.ErrDeleting)
	}
	source := archiveRestoreSource{store: m.store, hot: m.items.Blobs, archived: m.cold}
	if err := source.StageRestore(ctx, record.ID, sha); err != nil {
		return restoreBlob{}, fmt.Errorf("verify warm copy for archive file %d: %w", record.ID, err)
	}
	return restoreBlob{size: record.Item.Size, deleted: row.Deleted}, nil
}

func (m archiveRestorer) stageRestoreUnit(
	ctx context.Context, target artapi.ArchiveRestoreDestination, cfg repo.Config, records []model.ArchivedItem, actor string,
) ([]stagedRestoreFile, error) {
	verified := make(map[string]restoreBlob)
	files := make([]stagedRestoreFile, 0, len(records))
	for _, record := range records {
		sha := record.ColdBlobSHA256
		byteState, ok := verified[sha]
		if !ok {
			var err error
			byteState, err = m.stageRestoreContent(ctx, record)
			if err != nil {
				return nil, err
			}
			verified[sha] = byteState
		}
		if byteState.size != record.Item.Size {
			return nil, fmt.Errorf("archive restore file %d has inconsistent size: %w", record.ID, kernel.ErrStore)
		}
		target := Target{Repo: cfg, Path: path.Join(target.Prefix, record.Item.FullPath())}
		env, err := m.items.inspected(ctx, Deploy{Target: target, By: actor, Properties: record.Properties}, record.Item.Actual, record.Item.Size)
		if err != nil {
			return nil, fmt.Errorf("prepare format index for %s: %w", target.Path, err)
		}
		files = append(files, stagedRestoreFile{record: record, target: target, env: env, blob: byteState})
	}
	return files, nil
}

func (b restoreBlob) reference(ctx context.Context, index port.BlobIndex, file model.Item, at time.Time) error {
	ref, err := index.Ref(ctx, blob.Blob{Checksums: file.Actual, Size: file.Size, Created: at}, 1)
	if err != nil {
		return fmt.Errorf("reference restored blob %s: %w", file.Actual.SHA256, err)
	}
	if !ref.Deleted.Equal(b.deleted) {
		return fmt.Errorf("hot blob %s changed during restore staging: %w", file.Actual.SHA256, ErrCollected)
	}
	return nil
}
