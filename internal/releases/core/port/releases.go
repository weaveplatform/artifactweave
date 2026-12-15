package port

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// BundleFilter narrows release bundle listings.
type BundleFilter struct {
	Name       string
	Origin     model.BundleOrigin
	ProjectKey string
}

// BundlePage is one window of a newest-first bundle listing, chosen by
// position as Distribution's start_pos chooses it.
type BundlePage struct {
	// Offset is how many matching versions come before the window; a
	// negative one is kernel.ErrInvalid.
	Offset int
	// Limit bounds the window: kernel.DefaultLimit when zero or negative,
	// capped at kernel.MaxLimit.
	Limit int
}

// Normalize applies the default and maximum limit and refuses a negative
// offset, as every store's List does.
func (p BundlePage) Normalize() (BundlePage, error) {
	if p.Offset < 0 {
		return p, fmt.Errorf("bundle list offset %d is negative: %w", p.Offset, kernel.ErrInvalid)
	}
	switch {
	case p.Limit <= 0:
		p.Limit = kernel.DefaultLimit
	case p.Limit > kernel.MaxLimit:
		p.Limit = kernel.MaxLimit
	}
	return p, nil
}

// BundleStore persists release bundles v1 (decision 0023) with their frozen
// artifact lists, retention keep marks and audit, and exports.
type BundleStore interface {
	// LockName serializes source creates and deletes for a bundle name until
	// the current transaction ends, including before its first version exists.
	LockName(ctx context.Context, name string) error
	// HasSourceVersion reports whether the name has any local source version.
	HasSourceVersion(ctx context.Context, name string) (bool, error)
	// Create stores b with its artifacts, whose BundleName and BundleVersion
	// are set from b; kernel.ErrConflict when (name, version) exists or two
	// artifacts share a target path.
	Create(ctx context.Context, b model.ReleaseBundle, artifacts []model.BundleArtifact) error
	// Get returns one bundle version.
	Get(ctx context.Context, name, version string) (model.ReleaseBundle, error)
	// GetForUpdate is Get that, inside a transaction, also locks the
	// version until it ends, so that a change decided on its state (an
	// update of an OPEN version, signing) cannot interleave with another.
	GetForUpdate(ctx context.Context, name, version string) (model.ReleaseBundle, error)
	// Update replaces the bundle's record; its artifacts are unchanged.
	Update(ctx context.Context, b model.ReleaseBundle) error
	// ReplaceArtifacts replaces the artifact list of an open bundle;
	// kernel.ErrConflict once the bundle is signed
	// (model.BundleState.Editable).
	ReplaceArtifacts(
		ctx context.Context,
		name, version string,
		artifacts []model.BundleArtifact,
	) error
	// Delete removes the bundle version with its artifacts, keep mark and
	// export; the audit trail is kept.
	Delete(ctx context.Context, name, version string) error
	// List returns one window of the matching bundles, newest first by
	// Created and then by (name, version), and whether more follow it.
	List(ctx context.Context, f BundleFilter, p BundlePage) ([]model.ReleaseBundle, bool, error)
	// Latest returns name's newest version, the first List would return
	// for it; kernel.ErrNotFound when name has no version.
	Latest(ctx context.Context, name string) (model.ReleaseBundle, error)
	// Artifacts returns a bundle's artifacts ordered by target path;
	// kernel.ErrNotFound when the bundle does not exist.
	Artifacts(ctx context.Context, name, version string) ([]model.BundleArtifact, error)
	// SharedPaths returns, ordered, the target paths of name/version's
	// artifacts that another version of origin also lists: on an edge, the
	// files a remote delete keeps for the received versions still placed
	// there. None when the bundle does not exist.
	SharedPaths(ctx context.Context, name, version string, origin model.BundleOrigin) ([]string, error)

	// SetKeep marks or unmarks a bundle version as kept from retention;
	// marking twice or unmarking an unmarked version is not an error.
	SetKeep(ctx context.Context, name, version string, keep bool) error
	// Kept reports whether a bundle version is marked kept;
	// kernel.ErrNotFound when the bundle does not exist.
	Kept(ctx context.Context, name, version string) (bool, error)
	// AddAudit records a retention operation. The bundle need not exist:
	// the audit outlives the versions retention deletes.
	AddAudit(ctx context.Context, a model.BundleRetentionAudit) error
	// AuditPage returns one window of the retention audit in q's order, and
	// how many entries the audit holds in all; kernel.ErrInvalid for a
	// query Normalize refuses.
	AuditPage(ctx context.Context, q AuditQuery) ([]model.BundleRetentionAudit, int, error)

	// RetentionConfig returns the retention singleton: retention off,
	// nothing automatic, both rules and the deletion cap zero and no cron
	// until PutRetentionConfig first stores it.
	RetentionConfig(ctx context.Context) (model.BundleRetentionConfig, error)
	// PutRetentionConfig replaces the retention singleton.
	PutRetentionConfig(ctx context.Context, c model.BundleRetentionConfig) error
	// Candidates returns one window of the versions q selects and lists,
	// with their keep marks, as SelectCandidates gives it over every stored
	// version, and how many q lists in all; kernel.ErrInvalid for a query
	// Normalize refuses.
	Candidates(ctx context.Context, q CandidateQuery) ([]model.RetentionCandidate, int, error)

	// PutExport creates or replaces a bundle version's export record;
	// kernel.ErrNotFound when the bundle does not exist, an error wrapping
	// kernel.ErrInvalid when e.Status is not Valid.
	PutExport(ctx context.Context, e model.BundleExport) error
	// Export returns a bundle version's export record.
	Export(ctx context.Context, name, version string) (model.BundleExport, error)
	// DeleteExport removes it.
	DeleteExport(ctx context.Context, name, version string) error
}

// DistributionStore persists distribution trackers and their per-target
// jobs.
type DistributionStore interface {
	// CreateTracker stores t with its jobs and returns it with its ID (t.ID
	// when set, else one the store assigns) and its FriendlyID, one more
	// than the highest of its version's trackers; the jobs' TrackerID is set
	// to the ID. kernel.ErrConflict when two jobs name the same peer or the
	// ID is taken.
	CreateTracker(
		ctx context.Context, t model.DistributionTracker, jobs []model.DistributionJob,
	) (model.DistributionTracker, error)
	// Tracker returns the tracker with id.
	Tracker(ctx context.Context, id int64) (model.DistributionTracker, error)
	// UpdateTracker replaces a tracker; its FriendlyID is kept.
	UpdateTracker(ctx context.Context, t model.DistributionTracker) error
	// Trackers returns a bundle version's trackers newest first, by Created
	// and then by FriendlyID and ID. An empty version selects every version
	// of name, and an empty name every bundle.
	Trackers(ctx context.Context, name, version string) ([]model.DistributionTracker, error)
	// JobByStream returns the job whose Stream is stream;
	// kernel.ErrNotFound when none is.
	JobByStream(ctx context.Context, stream string) (model.DistributionJob, error)
	// PutJob creates or replaces the job (j.TrackerID, j.PeerInstanceID);
	// kernel.ErrNotFound when the tracker does not exist.
	PutJob(ctx context.Context, j model.DistributionJob) error
	// Jobs returns a tracker's jobs ordered by peer; kernel.ErrNotFound when
	// the tracker does not exist.
	Jobs(ctx context.Context, trackerID int64) ([]model.DistributionJob, error)
	// JobsForPeer returns a peer's jobs in any of statuses (all when empty),
	// ordered by (tracker, peer).
	JobsForPeer(
		ctx context.Context,
		peer string,
		statuses []model.JobStatus,
	) ([]model.DistributionJob, error)

	// Unfinished returns the trackers without a finish time, oldest first
	// by Created and then by ID: those with a job not yet final.
	Unfinished(ctx context.Context) ([]model.DistributionTracker, error)
	// CreatedBetween returns the trackers created at or after from and
	// before to, oldest first by Created and then by ID.
	CreatedBetween(ctx context.Context, from, to time.Time) ([]model.DistributionTracker, error)

	// PutMaintenanceToken stores an issued maintenance token;
	// kernel.ErrConflict when its hash is stored already.
	PutMaintenanceToken(ctx context.Context, t model.MaintenanceToken) error
	// TakeMaintenanceToken removes the token with hash and returns it, so
	// a second take of it is kernel.ErrNotFound, as is a hash never
	// stored. Expiry is the caller's to check.
	TakeMaintenanceToken(ctx context.Context, hash string) (model.MaintenanceToken, error)
	// PruneMaintenanceTokens removes the tokens that expired before now.
	PruneMaintenanceTokens(ctx context.Context, now time.Time) error
}
