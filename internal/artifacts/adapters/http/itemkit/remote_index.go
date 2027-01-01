package itemkit

import (
	"context"
	"io"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/gems"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/helm"
)

// remoteIndexFile reports whether p is an index a Helm or RubyGems remote c
// reads from <url>/<p> on the item route, so that a client given
// /artifactory/<remote> works before the native route has filled the cache
// (captured on JFrog 7.184.0). A virtual repository's walk does not take
// it: a member's index would stand for the merged one.
func remoteIndexFile(c repo.Config, cached bool, p string) bool {
	return c.Class == repo.Remote && !cached &&
		(c.PackageType == repo.Helm && p == helm.IndexPath ||
			c.PackageType == repo.Gems && gems.RemoteIndexPath(p))
}

// indexSourceRequest reads the index as metadata, which goes stale with the
// retrieval cache period. An artifact read would keep the first copy for
// good.
func indexSourceRequest(q source.Request) source.Request {
	p := q.Resource.Path
	check := func(r io.Reader, size int64) error { return gems.CheckIndex(p, r, size) }
	if q.Repo.PackageType == repo.Helm {
		check = helm.CheckIndex
	}
	q.Resource.Kind = source.ResourceKindMetadata
	q.Resource.RepositoryFile = true
	q.Resource.Variant = "index-file-v1"
	q.Resource.ValidateMetadata = func(_ context.Context, r io.ReadSeeker, size int64, _ source.MetadataResponse) error {
		if check(r, size) != nil {
			return &source.HTTPError{Status: http.StatusBadGateway, Kind: source.FailureKindIntegrity}
		}
		return nil
	}
	return q
}
