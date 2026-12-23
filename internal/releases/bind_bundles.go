package releases

import (
	"context"

	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
)

// BundlesOf returns the BundleReader over st alone, for the artifacts
// module's AQL release domains: app builds the artifacts module before this
// one, so the reader cannot come from a Module. It reads the versions the
// Artifactory bundle view holds, with the view's status, which reads the
// store jobs through st's work queue. The errors are the store's.
func BundlesOf(st Store) releasesapi.BundleReader {
	return bundleReader{st: st}
}

type bundleReader struct {
	st Store
}

// reader is built per read, not in BundlesOf, because app binds the reader
// while it assembles the modules, when no store method may be called yet.
func (r bundleReader) reader() bundlev1.Reader {
	return bundlev1.Reader{View: bundlev1.View{Store: r.st, Work: r.st.WorkQueue()}}
}

// Releases is core/bundlev1's Reader.Releases over the store.
func (r bundleReader) Releases(ctx context.Context, after string, limit int) ([]releasesapi.ReleaseRow, string, error) {
	return r.reader().Releases(ctx, after, limit) //nolint:wrapcheck // the core answer, unchanged: a binding adds no context
}

// ReleaseArtifacts is core/bundlev1's Reader.ReleaseArtifacts over the store.
func (r bundleReader) ReleaseArtifacts(
	ctx context.Context,
	name, version string,
) ([]releasesapi.ReleaseArtifactRow, error) {
	return r.reader().ReleaseArtifacts(ctx, name, version) //nolint:wrapcheck // the core answer, unchanged: a binding adds no context
}
