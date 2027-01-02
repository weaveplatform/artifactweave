package bundlev1

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// StoreKind is the work queue kind of the job that copies a signed
// version into its storing repository (RB-05), keyed by StoreKey. The view
// reads it to tell a version still being stored from one whose storing
// failed.
const StoreKind = "releases.store-bundle"

// StoreKey is name/version's StoreKind key: the version's folder under its
// storing repository, which is also what the job fills. It is not cleaned
// as a path, so a ".." in either part reaches the item path check and is
// refused there rather than naming another folder.
func StoreKey(name, version string) string { return name + "/" + version }

// ViewStatus is a version's state in Artifactory's bundle view.
type ViewStatus string

// View statuses. COMPLETE is the only value JFrog documents; IN_PROGRESS
// and FAILED are artifactweave's (research 17 §5).
const (
	ViewComplete   ViewStatus = "COMPLETE"
	ViewInProgress ViewStatus = "IN_PROGRESS"
	ViewFailed     ViewStatus = "FAILED"
)

// ViewEntry is one version in a listing of the view.
type ViewEntry struct {
	Bundle model.ReleaseBundle
	Status ViewStatus
}

// View is Artifactory's view of release bundles v1 (decision 0023,
// "Artifactory side"): the source versions this instance signed and the
// versions it received. Callers authorise before calling it.
type View struct {
	Metrics Metrics
	Store   port.Store
	// Work reads the store jobs; without it no storing failure is seen,
	// so a signed version reads IN_PROGRESS until it is stored.
	Work work.WorkQueue
	// Items removes a deleted source version's folder from its storing
	// repository.
	Items artifactsapi.BundleItems
	// ExportDir is the export directory a deleted version's archive is
	// removed from (Service.ExportDir).
	ExportDir string
}

// visible reports whether b is part of the view. An OPEN source version
// is not: only signing records a bundle in a storing repository, which is
// what Artifactory lists as a source bundle.
func visible(b model.ReleaseBundle) bool {
	switch b.Origin {
	case model.BundleReceived:
		return true
	case model.BundleSource:
		return b.State != model.BundleOpen
	}
	return false
}

// status is b's view status. A received version is recorded only once its
// placement finished (DIST-03), so it is COMPLETE; a source version is
// COMPLETE once STORED and, while SIGNED, FAILED when its store job was
// parked after failing and IN_PROGRESS otherwise.
func (v View) status(ctx context.Context, b model.ReleaseBundle) (ViewStatus, error) {
	if b.Origin == model.BundleReceived || b.State == model.BundleStored {
		return ViewComplete, nil
	}
	if v.Work == nil {
		return ViewInProgress, nil
	}
	it, err := v.Work.Get(ctx, StoreKind, StoreKey(b.Name, b.Version))
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return ViewInProgress, nil
	case err != nil:
		return "", fmt.Errorf("release bundle %s/%s store job: %w", b.Name, b.Version, err)
	case it.State == work.WorkParked:
		return ViewFailed, nil
	}
	return ViewInProgress, nil
}

// entries reads every version f selects that the view holds, newest first,
// with its status, in one transaction.
func (v View) entries(ctx context.Context, f port.BundleFilter) ([]ViewEntry, error) {
	var out []ViewEntry
	err := v.Store.ReadTx(ctx, func(ctx context.Context) error {
		out = nil
		// The view answers every version at once (the spec pages none), so
		// it walks the store's newest-first windows to the end.
		for p := (port.BundlePage{Limit: kernel.MaxLimit}); ; p.Offset += kernel.MaxLimit {
			page, more, err := v.Store.Bundles().List(ctx, f, p)
			if err != nil {
				return err //nolint:wrapcheck // a store sentinel
			}
			for _, b := range page {
				if !visible(b) {
					continue
				}
				s, err := v.status(ctx, b)
				if err != nil {
					return err
				}
				out = append(out, ViewEntry{Bundle: b, Status: s})
			}
			if !more {
				return nil
			}
		}
	})
	return out, err //nolint:wrapcheck // a store sentinel or a named store job error
}

// List returns the view's versions of origin, newest first: the signed
// and stored source versions, or the received ones.
func (v View) List(ctx context.Context, origin model.BundleOrigin) ([]ViewEntry, error) {
	return v.entries(ctx, port.BundleFilter{Origin: origin})
}

// Versions returns name's versions in the view from either side, newest
// first; kernel.ErrNotFound when it holds none.
func (v View) Versions(ctx context.Context, name string) ([]ViewEntry, error) {
	out, err := v.entries(ctx, port.BundleFilter{Name: name})
	if err == nil && len(out) == 0 {
		err = fmt.Errorf("release bundle %s: %w", name, kernel.ErrNotFound)
	}
	return out, err
}

// Window returns up to limit of the view's versions from either side,
// newest first, reading the store's listing from offset on, and the
// offset after the last version it read; more is false once the listing
// has no version after it. The offsets count the store's versions, OPEN
// ones included, so a caller pages by passing next back. Each store window
// is read on its own, so a change between calls can shift a version across
// the boundary, as any offset paging does. A limit of zero or less is
// kernel.DefaultLimit.
func (v View) Window(ctx context.Context, offset, limit int) (out []ViewEntry, next int, more bool, err error) {
	if limit <= 0 {
		limit = kernel.DefaultLimit
	}
	for {
		page, pageMore, err := v.Store.Bundles().List(ctx, port.BundleFilter{},
			port.BundlePage{Offset: offset, Limit: limit})
		if err != nil {
			return nil, 0, false, err //nolint:wrapcheck // a store sentinel
		}
		for i, b := range page {
			if !visible(b) {
				continue
			}
			s, err := v.status(ctx, b)
			if err != nil {
				return nil, 0, false, err
			}
			out = append(out, ViewEntry{Bundle: b, Status: s})
			if len(out) == limit {
				return out, offset + i + 1, i+1 < len(page) || pageMore, nil
			}
		}
		offset += len(page)
		if !pageMore || len(page) == 0 {
			return out, offset, false, nil
		}
	}
}

// Get returns one version of the view with its artifact list;
// kernel.ErrNotFound when the view does not hold it.
func (v View) Get(ctx context.Context, name, version string) (Version, error) {
	got, err := Service{Store: v.Store}.Get(ctx, name, version)
	if err != nil {
		return Version{}, err
	}
	if !visible(got.Bundle) {
		return Version{}, fmt.Errorf("release bundle %s/%s: %w", name, version, kernel.ErrNotFound)
	}
	return got, nil
}

// Delete removes a signed source version: its folder in its storing
// repository, which holds the signed manifest and the stored copies, and
// then its record through the version service, in one transaction, so no
// record is left naming removed content and no content outlives a refused
// record delete. The artifacts it pinned in their own repositories and
// the copies on edges stay. An unknown, OPEN or received version is
// kernel.ErrNotFound.
func (v View) Delete(ctx context.Context, name, version string) error {
	return v.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the sentinels pass through
		b, err := v.Store.Bundles().Get(ctx, name, version)
		if err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if b.Origin != model.BundleSource || !visible(b) {
			return fmt.Errorf("source release bundle %s/%s: %w", name, version, kernel.ErrNotFound)
		}
		return Service{Metrics: v.Metrics, Store: v.Store, Items: v.Items, ExportDir: v.ExportDir}.Delete(ctx, name, version, false)
	})
}

// RemoveStored deletes, in ctx's transaction, the folder a signed source
// version b fills in its storing repository: the signed manifest and the
// copies Storer made, or the part of them a store still running has made.
// An OPEN or received version has none here and is left alone.
// Service.Delete and DeleteAll, which every delete passes through, call
// it under the version's lock before the record goes, so no content
// outlives the record that names it.
func RemoveStored(ctx context.Context, items artifactsapi.BundleItems, b model.ReleaseBundle) error {
	if b.Origin != model.BundleSource || b.State == model.BundleOpen {
		return nil
	}
	storing := b.StoringRepository
	if storing == "" {
		storing = accessapi.ReleaseBundlesRepository
	}
	// A storing repository removed since signing holds nothing of the
	// version's, which is not a reason to keep its record.
	if err := items.DeleteFolder(ctx, storing, StoreKey(b.Name, b.Version)); err != nil &&
		!errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("release bundle %s/%s folder in %s: %w", b.Name, b.Version, storing, err)
	}
	return nil
}
