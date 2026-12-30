package item

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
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
	if pkgName != "" && len(records) != 0 {
		if err := m.allocateManifest(ctx, records); err != nil {
			return nil, err
		}
	}
	return records, nil
}

// allocateManifest names the version's Smart Archiving manifest after the
// shape JFrog's published OpenAPI draft shows, <last name segment>-<version>-<archive
// millis>.json (base-java11-2022.10.6-1684150761917.json) [I]. Names stay unique
// per namespace: on a collision the archive time moves forward 1 ms, so the
// name keeps matching the archivingTime the search shows. A concurrent
// publication that takes the name first fails on the unique index instead.
func (m archiveMover) allocateManifest(ctx context.Context, records []model.ArchivedItem) error {
	reader, ok := m.store.ArchivedItems().(port.ArchivedRestoreReader)
	if !ok {
		return fmt.Errorf("archived manifest lookup unavailable: %w", kernel.ErrStore)
	}
	first := records[0]
	segment := first.PackageName[strings.LastIndexAny(first.PackageName, "/:")+1:]
	at := first.ArchivedAt
	for range maxManifestShifts {
		name := fmt.Sprintf("%s-%s-%d.json", segment, first.PackageVersion, at.UnixMilli())
		_, err := reader.Manifest(ctx, first.Namespace, name)
		if errors.Is(err, kernel.ErrNotFound) {
			for i := range records {
				records[i].ArchivedAt = at
			}
			records[0].ManifestName = name
			return nil
		}
		if err != nil {
			return fmt.Errorf("check archived manifest name: %w", err)
		}
		at = at.Add(time.Millisecond)
	}
	return fmt.Errorf("no free archived manifest name: %w", kernel.ErrConflict)
}

// maxManifestShifts bounds the collision search; each shift is one
// millisecond, so this only runs out under a pathological clash.
const maxManifestShifts = 1000

// persistArchiveRecords runs in the publication transaction. The cold index
// locks rows on Ref, so take those locks in digest order across repositories.
//
// companions are the records of the unit's evidence. They are referenced
// and stored with the unit's and left out of the result: the run refuses a
// unit whose result differs from what it selected, and a run's reported
// size excludes evidence, as 7.x's does.
func (m archiveMover) persistArchiveRecords(
	ctx context.Context, records, companions []model.ArchivedItem, staged map[string]stagedArchiveBlob,
) (artapi.ArchiveResult, error) {
	cold := m.store.ColdBlobs()
	ordered := slices.Concat(records, companions)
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
	for _, record := range companions {
		if _, err := archived.AddItem(ctx, record); err != nil {
			return artapi.ArchiveResult{}, fmt.Errorf("archive record for %s: %w", record.Item.FullPath(), err)
		}
	}
	return result, nil
}
