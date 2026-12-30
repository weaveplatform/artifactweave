package item

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
)

type archiveStore interface {
	Store
	InTx(context.Context) bool
	ArchivedItems() port.ArchivedItemStore
	ColdBlobs() port.BlobIndex
}

type archiveMover struct {
	store archiveStore
	items *Service
	cold  blob.Store
	log   *slog.Logger
}

// NewArchiveMover binds the archive tier to the same metadata and hot item
// services the rest of the artifacts module uses.
func NewArchiveMover(store archiveStore, items *Service, cold blob.Store, log *slog.Logger) artapi.ArchiveMover {
	if log == nil {
		log = slog.Default()
	}
	return archiveMover{store: store, items: items, cold: cold, log: log}
}

func validateArchiveRequest(req artapi.ArchiveRequest, checks artapi.ArchiveChecks) error {
	if req.Repository == "" || req.Namespace == "" || req.PolicyKey == "" || req.ExecutionID <= 0 ||
		(req.Item == nil) == (req.Version == nil) {
		return fmt.Errorf("archive needs a repository, namespace, policy, execution and one target: %w", kernel.ErrInvalid)
	}
	if req.ExpirationMonths < 0 || req.ExpirationMonths > 0 && !req.ExpiresAt.IsZero() {
		return fmt.Errorf("archive expiry needs a non-negative month count or an explicit timestamp: %w", kernel.ErrInvalid)
	}
	if checks.Authorize == nil || checks.Record == nil {
		return fmt.Errorf("archive needs authority and progress callbacks: %w", kernel.ErrInvalid)
	}
	if item := req.Item; item != nil {
		if item.ID <= 0 || strings.Trim(item.Path, "/") != item.Path {
			return fmt.Errorf("invalid archive item identity: %w", kernel.ErrInvalid)
		}
		if _, _, _, err := kernel.SplitItemPath(item.Path); err != nil {
			return fmt.Errorf("archive item path: %w: %w", kernel.ErrInvalid, err)
		}
		if err := blob.ValidateSHA256(item.SHA256); err != nil {
			return fmt.Errorf("archive item digest: %w: %w", kernel.ErrInvalid, err)
		}
	}
	if v := req.Version; v != nil &&
		(v.ID <= 0 || v.Package.ID <= 0 || v.Package.Repository.Key != req.Repository ||
			v.Package.Repository.PackageType == "" || v.Package.Name == "" || v.Version == "" || v.MutationRevision == "") {
		return fmt.Errorf("invalid archive version identity: %w", kernel.ErrInvalid)
	}
	return nil
}

func (m archiveMover) Move(
	ctx context.Context, req artapi.ArchiveRequest, skipTrashcan bool, checks artapi.ArchiveChecks,
) (artapi.ArchiveResult, error) {
	if m.cold == nil {
		return artapi.ArchiveResult{}, artapi.ErrColdTierUnavailable
	}
	if m.store.InTx(ctx) || m.items.Blobs == nil {
		return artapi.ArchiveResult{}, fmt.Errorf("archive requires a hot store and its own metadata transactions: %w", kernel.ErrStore)
	}
	if err := validateArchiveRequest(req, checks); err != nil {
		return artapi.ArchiveResult{}, err
	}
	var snap archiveSnapshot
	var result artapi.ArchiveResult
	err := m.store.Tx(ctx, func(ctx context.Context) error {
		if err := m.authorize(ctx, checks); err != nil {
			return err
		}
		_, incarnation, err := m.archiveRepository(ctx, req.Repository)
		if err != nil {
			return err
		}
		result.Skipped, err = m.alreadyArchived(ctx, req)
		if err != nil || result.Skipped {
			return err
		}
		snap, err = m.loadArchiveUnit(ctx, req)
		snap.repository = incarnation
		return err
	})
	if err != nil {
		return artapi.ArchiveResult{}, fmt.Errorf("snapshot archive unit: %w", err)
	}
	if result.Skipped {
		m.logSkip(ctx, req)
		return result, nil
	}
	coldIndex := m.store.ColdBlobs()
	staged, err := stageArchiveBlobs(
		ctx, m.cold, m.items.Blobs, coldIndex, cold.Transfers{Leases: m.store.Leases()}, slices.Concat(snap.files, snap.evidence),
	)
	if err != nil {
		return artapi.ArchiveResult{}, err
	}
	err = m.store.Tx(ctx, func(ctx context.Context) error {
		if err := m.authorize(ctx, checks); err != nil {
			return err
		}
		cfg, incarnation, err := m.archiveRepository(ctx, req.Repository)
		if err != nil {
			return changedArchiveUnit(err)
		}
		if incarnation != snap.repository {
			return fmt.Errorf("archive repository was replaced: %w", kernel.ErrConflict)
		}
		result.Skipped, err = m.alreadyArchived(ctx, req)
		if err != nil || result.Skipped {
			return err
		}
		current, err := m.loadArchiveUnit(ctx, req)
		if err != nil {
			return changedArchiveUnit(err)
		}
		current.repository = incarnation
		// Evidence created, revoked or removed since the unit was staged
		// has no verified copy, or one too many: the unit is tried again.
		if !sameArchiveFiles(snap.files, current.files) || !sameArchiveFiles(snap.evidence, current.evidence) {
			return fmt.Errorf("archive file set changed during staging: %w", kernel.ErrConflict)
		}
		if checks.Revalidate != nil {
			if err := checks.Revalidate(ctx); err != nil {
				return fmt.Errorf("revalidate archive selection: %w", err)
			}
		}
		result, err = m.publishArchive(ctx, req, cfg, current, staged, skipTrashcan)
		if err != nil {
			return err
		}
		if err := checks.Record(ctx, result); err != nil {
			return fmt.Errorf("record committed archive unit: %w", err)
		}
		return nil
	})
	if err != nil {
		return artapi.ArchiveResult{}, fmt.Errorf("publish archive unit: %w", err)
	}
	if result.Skipped {
		m.logSkip(ctx, req)
	}
	return result, nil
}

func (m archiveMover) authorize(ctx context.Context, checks artapi.ArchiveChecks) error {
	if m.items.GuardAuthority != nil {
		if err := m.items.GuardAuthority(ctx); err != nil {
			return fmt.Errorf("guard archive authority: %w", err)
		}
	}
	if err := checks.Authorize(ctx); err != nil {
		return fmt.Errorf("authorize archive unit: %w", err)
	}
	return nil
}

func (m archiveMover) logSkip(ctx context.Context, req artapi.ArchiveRequest) {
	if req.Version != nil {
		m.log.InfoContext(ctx, "retaining existing archived package version", "repository", req.Repository, "package", req.Version.Package.Name, "version", req.Version.Version)
		return
	}
	m.log.InfoContext(ctx, "retaining existing archived item", "repository", req.Repository, "path", req.Item.Path)
}
