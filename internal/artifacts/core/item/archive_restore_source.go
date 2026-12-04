package item

import (
	"context"
	"fmt"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
)

// NewArchiveRestoreSource binds the verified byte transfer used by restore.
func NewArchiveRestoreSource(store archiveStore, hot, archived blob.Store) artapi.ArchiveRestoreSource {
	return archiveRestoreSource{store: store, hot: hot, archived: archived}
}

type archiveRestoreSource struct {
	store         archiveStore
	hot, archived blob.Store
}

func (s archiveRestoreSource) StageRestore(ctx context.Context, id int64, sha string) error {
	if s.archived == nil {
		return artapi.ErrColdTierUnavailable
	}
	if s.store.InTx(ctx) || s.hot == nil {
		return fmt.Errorf("restore staging needs a hot store and no metadata transaction: %w", kernel.ErrStore)
	}
	transfer := cold.Transfers{Leases: s.store.Leases()}
	err := transfer.With(ctx, sha, func(ctx context.Context) error {
		record, err := s.store.ArchivedItems().Item(ctx, id)
		if err != nil {
			return fmt.Errorf("read archived item %d: %w", id, err)
		}
		if record.ColdBlobSHA256 != sha {
			return fmt.Errorf("archived item %d changed cold digest: %w", id, kernel.ErrConflict)
		}
		if err := cold.CopyVerified(ctx, s.hot, s.archived, sha, record.Item.Size); err != nil {
			return fmt.Errorf("stage restore of archived item %d: %w", id, err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("restore archive source: %w", err)
	}
	return nil
}
