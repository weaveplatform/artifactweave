package remote

import (
	"net/url"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// ProjectSourceHost is the host of a project-scoped remote's upstream URL.
// The name is reserved (RFC 2606), so no resolver answers it: a request for
// it that left the in-process transport would fail rather than reach
// another server.
const ProjectSourceHost = "project-source.invalid"

// ProjectSourceBase is the base URL the shared repository's own routes
// write into what they answer a project-scoped remote, which the in-process
// transport sends as the base URL override, so that links in metadata lead
// back to the transport.
const ProjectSourceBase = "http://" + ProjectSourceHost

// SourceURL is the upstream URL a remote reads: its configured url, or for a
// project-scoped remote, which has none, the route of the shared repository
// on this server under ProjectSourceBase. npm clients read a repository
// under /artifactory/api/npm/<key> and registry clients under
// /artifactory/api/docker/<key>, below which the remote's client adds
// /v2/; Maven-family and generic clients, and every other type here, under
// /artifactory/<key>. npm, Maven and generic are covered natively and
// Docker at the service level (owner decision 11, #487); another type's own
// client root is not mapped [I].
func SourceURL(c repo.Config) string {
	if !c.ProjectScoped() {
		return c.URL
	}
	prefix := "/artifactory/"
	switch c.PackageType {
	case repo.NPM:
		prefix += "api/npm/"
	case repo.Docker, repo.OCI, repo.HelmOCI:
		prefix += "api/docker/"
	}
	return ProjectSourceBase + prefix + url.PathEscape(c.UpstreamRepoKey)
}
