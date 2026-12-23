package artifacts

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
)

// bundleQueries is BundleQueries over the module's store, the access
// module's authorizer and the AQL settings POST /api/search/aql runs
// under, so a bundle query and the endpoint agree on what a caller sees.
type bundleQueries struct {
	query search.BundleQuery
}

func newBundleQueries(st Store, az accessapi.Authorizer, s Settings) bundleQueries {
	return bundleQueries{query: search.BundleQuery{
		Store: st, Authorizer: az,
		MaxResults: s.AQLMaxResults, ScanFactor: s.AQLScanFactor, Timeout: s.AQLTimeout,
	}}
}

func (b bundleQueries) Resolve(ctx context.Context, aql string) ([]artifactsapi.BundleItem, error) {
	hits, err := b.query.Files(ctx, aql)
	if err != nil {
		return nil, err //nolint:wrapcheck // its text is the client's message
	}
	out := make([]artifactsapi.BundleItem, 0, len(hits))
	for _, h := range hits {
		out = append(out, artifactsapi.BundleItem{
			Repository: h.Item.ReportedRepoKey(),
			Path:       h.Item.FullPath(),
			Checksums:  h.Item.Actual,
			Size:       h.Item.Size,
			Properties: h.Properties,
		})
	}
	return out, nil
}
