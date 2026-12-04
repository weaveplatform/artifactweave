package api

import (
	"context"
	"time"
)

// ArchivePurgeProgress is a transaction's delta to the current purge run.
// A shared blob completes with the archived record. A last reference
// completes when every cold copy is gone. A staged orphan counts as one unit.
type ArchivePurgeProgress struct {
	Added, Completed       int64
	AddedBytes, FreedBytes int64
}

// ArchivePurgeChecks joins the collector's transactions to retention's
// execution. Fence runs before mutations. Record commits with each change.
type ArchivePurgeChecks struct {
	Fence  func(context.Context) error
	Record func(context.Context, ArchivePurgeProgress) error
}

// ArchivePurgeFailures reports the cold copies still pending after a failed
// delete attempt in this sweep. Transfers that deferred deletion are excluded.
type ArchivePurgeFailures struct {
	Units, Bytes int64
}

// ArchiveExpiry expires archived records and reclaims cold-only content.
type ArchiveExpiry interface {
	Sweep(ctx context.Context, cutoff time.Time, limit int, checks ArchivePurgeChecks) (ArchivePurgeFailures, error)
}

// ArchiveRestoreSource stages verified cold bytes into the hot tier under
// the same transfer fence the collector observes. A missing record, changed
// digest or busy transfer is recoverable. The caller still publishes the
// warm item through the ordinary hot blob deletion-marker fence.
type ArchiveRestoreSource interface {
	StageRestore(ctx context.Context, archivedID int64, sha256 string) error
}
