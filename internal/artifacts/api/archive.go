package api

import (
	"context"
	"errors"
	"time"
)

// ErrColdTierUnavailable means the server has no cold blob store configured.
var ErrColdTierUnavailable = errors.New("cold storage is not configured")

// ErrArchiveRestoreLimit marks a restore plan whose selection expands past its
// file bound; the planner also wraps kernel.ErrInvalid with it.
var ErrArchiveRestoreLimit = errors.New("archive restore exceeds its file limit")

// ArchiveItemRef identifies the selected hot file. A deploy may reuse the
// item ID, so callers also carry the digest and last update from selection.
type ArchiveItemRef struct {
	ID      int64
	Path    string
	SHA256  string
	Updated time.Time
}

// ArchiveRequest supplies exactly one hot item or one complete indexed
// package version, and the policy/run metadata to record with the files.
type ArchiveRequest struct {
	Repository string
	Item       *ArchiveItemRef
	Version    *IndexVersion

	Namespace   string
	PolicyKey   string
	ExecutionID int64
	Actor       string
	// ExpirationMonths is UTC calendar months from committed ArchivedAt.
	// Zero leaves expiry unset unless a caller supplies ExpiresAt.
	ExpirationMonths int
	// ExpiresAt is the explicit timestamp for callers without a policy.
	// Supply at most one expiry input.
	ExpiresAt time.Time
}

// ArchiveResult describes this call's committed move. A replay or a package
// collision returns Skipped with zero files and bytes.
type ArchiveResult struct {
	Files   int64
	Bytes   int64
	Skipped bool
}

// ArchiveChecks supplies the policy executor's authority, selection and
// progress checks. All callbacks join the transaction passed in their ctx
// and perform only metadata operations. Authorize runs before each snapshot
// or publication read. Revalidate runs under the publication locks before
// writes. Record runs for a newly published unit before commit and can
// roll it back, for example when the worker lost its lease.
type ArchiveChecks struct {
	Authorize  func(context.Context) error
	Revalidate func(context.Context) error
	Record     func(context.Context, ArchiveResult) error
}

// ArchiveMover stages and verifies bytes outside the metadata transaction,
// then publishes the archive unit atomically. Call it outside a transaction.
type ArchiveMover interface {
	Move(ctx context.Context, request ArchiveRequest, skipTrashcan bool, checks ArchiveChecks) (ArchiveResult, error)
}
