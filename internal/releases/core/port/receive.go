package port

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// ReceiveStore persists what an edge receives of distribution jobs
// (DIST-03): the staged manifest and artifacts of each job, keyed by the
// source (origin) and the stream, until the job completes, and the job's
// receipt after it. Every method joins the transaction ctx carries.
type ReceiveStore interface {
	// Staged returns origin's staged job on stream, locking it until the
	// transaction ctx carries ends; kernel.ErrNotFound when none is staged.
	Staged(ctx context.Context, origin, stream string) (model.StagedBundle, error)
	// PutStaged creates or replaces the staged job (b.Origin, b.Stream).
	PutStaged(ctx context.Context, b model.StagedBundle) error
	// StageArtifact creates or replaces the staged artifact (a.Origin,
	// a.Stream, a.Repository, a.Path); kernel.ErrNotFound when the job is
	// not staged.
	StageArtifact(ctx context.Context, a model.StagedArtifact) error
	// StagedArtifacts returns the job's staged artifacts ordered by
	// repository and path; none when the job is not staged.
	StagedArtifacts(ctx context.Context, origin, stream string) ([]model.StagedArtifact, error)
	// WaitingOn returns the staged artifacts of stream, from any origin,
	// that are not held and whose content is sha256, ordered by origin,
	// repository and path.
	WaitingOn(ctx context.Context, stream, sha256 string) ([]model.StagedArtifact, error)
	// ClearStaging removes the staged job with its artifacts; nothing
	// staged is not an error.
	ClearStaging(ctx context.Context, origin, stream string) error

	// Receipt returns the receipt of origin's job on stream;
	// kernel.ErrNotFound when it has none.
	Receipt(ctx context.Context, origin, stream string) (model.BundleReceipt, error)
	// PutReceipt creates or replaces the receipt (r.Origin, r.Stream); an
	// error wrapping kernel.ErrInvalid when r.Status is not Valid.
	PutReceipt(ctx context.Context, r model.BundleReceipt) error
	// DeleteReceipt removes the receipt; none is not an error.
	DeleteReceipt(ctx context.Context, origin, stream string) error

	// Jobs lists every job that is staged or has a receipt, once each,
	// ordered by model.CompareReceivedJobs.
	Jobs(ctx context.Context) ([]model.ReceivedJob, error)
}
