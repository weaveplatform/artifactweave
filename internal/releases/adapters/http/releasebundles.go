package releaseshttp

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

// ReleaseBundlesAPI is the releases module's part of the Artifactory spec's
// strict server: the release bundle operations under /artifactory/api. It
// serves the bundle view (artifactory_bundles.go), bundle retention v1
// (retention.go) and the import (export.go); the operations it does not serve keep the generated 501,
// and the tickets that serve them add their methods here, so the router
// composite that embeds it does not change. Its zero value, which a router
// built without the module mounts, answers 501 too.
type ReleaseBundlesAPI struct {
	ManagementBodyLimit int64
	View                *bundlev1.View
	Retention           *retention.Service
	Imports             *bundlev1.Importer
}

// retention returns the retention service for an administrator: every
// retention operation is one, since the spec names no other permission
// for the reads, keep marks and report (baseline rule 10).
func (s ReleaseBundlesAPI) retention(ctx context.Context) (*retention.Service, error) {
	if s.Retention == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	return s.Retention, nil
}
