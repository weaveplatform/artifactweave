package bazelmodules

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// FindLead returns the version's MODULE.bazel (format.LeadFinder): the one
// file every version has, where its archive's name is the publisher's [I].
func (Handler) FindLead(ctx context.Context, q format.LeadQuery) (string, error) {
	if !ValidName(q.Name) || !ValidVersion(q.Version) {
		return "", kernel.ErrNotFound
	}
	return q.File(ctx, "modules/"+q.Name+"/"+q.Version+"/MODULE.bazel") //nolint:wrapcheck // the query names the file
}
