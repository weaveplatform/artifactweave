package generic

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// FindLead returns the bytewise first file directly in <name>/<version>/
// (format.LeadFinder). 7.x was captured with one file there; the choice
// between several is [I].
//
// Every format that embeds Handler has this method too, which is why
// format.LeadFinder is asked only of a type classified format.LeadFound.
func (Handler) FindLead(ctx context.Context, q format.LeadQuery) (string, error) {
	return q.First(ctx, q.Name+"/"+q.Version, //nolint:wrapcheck // the query names the folder
		func(context.Context, model.Item) (bool, error) { return true, nil })
}
