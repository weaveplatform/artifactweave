package releaseshttp

import "github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"

// ReleaseBundlesAPI is the releases module's part of the Artifactory spec's
// strict server: the release bundle operations under /artifactory/api. It
// serves the bundle view (artifactory_bundles.go); the operations it does
// not serve keep the generated 501, and the tickets that serve them add
// their methods here, so the router composite that embeds it does not
// change. Its zero value, which a router built without the module mounts,
// answers 501 too.
type ReleaseBundlesAPI struct {
	View *bundlev1.View
}
