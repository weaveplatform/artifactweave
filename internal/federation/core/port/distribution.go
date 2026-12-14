package port

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
)

// DistributionStreamStore registers the distribution streams this instance
// exchanges (DIST-04), one row per stream.
type DistributionStreamStore interface {
	// Register records j; kernel.ErrConflict when its stream is registered.
	Register(ctx context.Context, j model.DistributionJob) error
	// Get returns the stream's registration; kernel.ErrNotFound when there
	// is none.
	Get(ctx context.Context, stream string) (model.DistributionJob, error)
	// Lock is Get with the registration locked until commit. Delivery
	// and retirement take this lock before the peer cursor.
	Lock(ctx context.Context, stream string) (model.DistributionJob, error)
	// List returns every registration ordered by stream.
	List(ctx context.Context) ([]model.DistributionJob, error)
	// Close marks the stream closed; kernel.ErrNotFound when it is not
	// registered. Closing a closed stream is not an error.
	Close(ctx context.Context, stream string) error
	// Touch records at as the stream's Touched; a stream not registered
	// is not an error.
	Touch(ctx context.Context, stream string, at time.Time) error
	// Delete removes the registration; none is not an error.
	Delete(ctx context.Context, stream string) error
}
