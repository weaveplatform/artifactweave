package cargo

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// FindLead returns the crate archive of the version (format.LeadFinder).
func (Handler) FindLead(ctx context.Context, q format.LeadQuery) (string, error) {
	if !ValidName(q.Name) || !ValidVersion(q.Version) {
		return "", kernel.ErrNotFound
	}
	return q.File(ctx, CratePath(q.Name, q.Version)) //nolint:wrapcheck // the query names the file
}
