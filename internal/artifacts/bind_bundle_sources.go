package artifacts

import (
	"context"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
)

// bundleSources is BundleSources over the query BundleQueries runs, so a
// release bundle v2 and a v1 query agree on what a caller may read.
type bundleSources struct {
	query search.BundleQuery
}

func (b bundleSources) File(ctx context.Context, repository, path string) (artifactsapi.BundleSource, error) {
	f, err := b.query.File(ctx, repository, path)
	if err != nil {
		return artifactsapi.BundleSource{}, err //nolint:wrapcheck // the core names the file
	}
	return bundleSource(f), nil
}

func (b bundleSources) Query(ctx context.Context, aql string) ([]artifactsapi.BundleSource, error) {
	files, err := b.query.Sources(ctx, aql)
	if err != nil {
		return nil, err //nolint:wrapcheck // its text is the client's message
	}
	out := make([]artifactsapi.BundleSource, 0, len(files))
	for _, f := range files {
		out = append(out, bundleSource(f))
	}
	return out, nil
}

func bundleSource(f search.SourceFile) artifactsapi.BundleSource {
	return artifactsapi.BundleSource{
		BundleItem: artifactsapi.BundleItem{
			Repository: f.Hit.Item.ReportedRepoKey(),
			Path:       f.Hit.Item.FullPath(),
			Checksums:  f.Hit.Item.Actual,
			Size:       f.Hit.Item.Size,
			Properties: f.Hit.Properties,
		},
		PackageType: f.Repo.PackageType,
		Class:       f.Repo.Class,
		Modified:    f.Hit.Item.Modified,
	}
}
