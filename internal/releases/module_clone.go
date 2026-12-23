package releases

import (
	"context"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
)

// PrepareClone is the releases module's clone hook, in the transaction ctx
// carries: app calls the root, so the name stays here and the decisions are
// core/distribution's PrepareClone.
func PrepareClone(ctx context.Context, st Store, items artifactsapi.BundleItems, r *instance.CloneReport) error {
	return distribution.PrepareClone(ctx, st, items, r) //nolint:wrapcheck // the core answer, unchanged: a binding adds no context
}
