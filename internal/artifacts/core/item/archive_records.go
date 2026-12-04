package item

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func (m archiveMover) archiveRecords(
	ctx context.Context, req artapi.ArchiveRequest, files []model.Item, at time.Time,
) ([]model.ArchivedItem, error) {
	expiry, err := archiveExpiry(req, at)
	if err != nil {
		return nil, err
	}
	var pkgType, pkgName, pkgVersion string
	if v := req.Version; v != nil {
		pkgType, pkgName, pkgVersion = string(v.Package.Repository.PackageType), v.Package.Name, v.Version
	}
	records := make([]model.ArchivedItem, 0, len(files))
	items := m.store.Items()
	for _, it := range files {
		props, err := items.Properties(ctx, it.ID)
		if err != nil {
			return nil, fmt.Errorf("archive properties of %s: %w", it.FullPath(), err)
		}
		stats, err := items.Stats(ctx, it.ID)
		if err != nil {
			return nil, fmt.Errorf("archive statistics of %s: %w", it.FullPath(), err)
		}
		records = append(records, model.ArchivedItem{
			Namespace: req.Namespace, Item: it, Properties: props, Stats: stats,
			PackageType: pkgType, PackageName: pkgName, PackageVersion: pkgVersion,
			PolicyKey: req.PolicyKey, ExecutionID: req.ExecutionID, ArchivedAt: at, ExpiresAt: expiry,
			ColdBlobSHA256: it.Actual.SHA256,
		})
	}
	return records, nil
}

// persistArchiveRecords runs in the publication transaction. The cold index
// locks rows on Ref, so take those locks in digest order across repositories.
func (m archiveMover) persistArchiveRecords(
	ctx context.Context, records []model.ArchivedItem, staged map[string]stagedArchiveBlob,
) (artapi.ArchiveResult, error) {
	cold := m.store.ColdBlobs()
	ordered := slices.Clone(records)
	slices.SortStableFunc(ordered, func(a, b model.ArchivedItem) int {
		return strings.Compare(a.ColdBlobSHA256, b.ColdBlobSHA256)
	})
	for _, record := range ordered {
		b, ok := staged[record.ColdBlobSHA256]
		if !ok || b.size != record.Item.Size {
			return artapi.ArchiveResult{}, fmt.Errorf("archive item %s has no verified copy: %w", record.Item.FullPath(), kernel.ErrStore)
		}
		if err := b.reference(ctx, cold, record.Item, record.ArchivedAt); err != nil {
			return artapi.ArchiveResult{}, err
		}
	}
	archived := m.store.ArchivedItems()
	var result artapi.ArchiveResult
	for _, record := range records {
		if _, err := archived.AddItem(ctx, record); err != nil {
			return artapi.ArchiveResult{}, fmt.Errorf("archive record for %s: %w", record.Item.FullPath(), err)
		}
		if record.Item.Size < 0 || record.Item.Size > math.MaxInt64-result.Bytes {
			return artapi.ArchiveResult{}, fmt.Errorf("archive unit size exceeds byte counter: %w", kernel.ErrStore)
		}
		result.Files++
		result.Bytes += record.Item.Size
	}
	return result, nil
}
