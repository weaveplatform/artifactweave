package releaseshttp

// ReleaseBundlesAPI is the releases module's part of the Artifactory spec's
// strict server: the release bundle operations under /artifactory/api. It
// serves none yet, so each still answers the generated 501; the tickets
// that serve them add their methods here, and the router composite that
// embeds it does not change.
type ReleaseBundlesAPI struct{}
