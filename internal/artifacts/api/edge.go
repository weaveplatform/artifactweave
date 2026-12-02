package api

import "github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"

// EdgeUploadsRepository is the generic local repository an edge
// (distribution.edge_role) creates at start and keeps: the only repository
// that takes a client's direct upload there (decision 0023, "Edge role";
// 7.161.26 SystemRepos.EDGE_UPLOADS_REPO_KEY).
const EdgeUploadsRepository = "artifactory-edge-uploads"

// MsgEdgeUploadsDelete refuses a delete of EdgeUploadsRepository on an edge,
// with 403 (7.161.26 EdgeUploadReposConfigInterceptor.java:86-88).
const MsgEdgeUploadsDelete = "Cannot delete the edge uploads repository"

// MsgEdgeRemote refuses, on an edge, a remote repository that is not a
// Smart Remote: 400 on its create or update, 403 on a request through one
// that predates the role. It is 7.161.26's text for an ordinary upstream
// (UpstreamRepoKind.COMMON).
const MsgEdgeRemote = "Only smart remote repositories are supported with Artifactory Edge license"

// MsgEdgeFederation refuses, with 400, a federated repository's create or
// conversion and the federation operations on an edge (7.161.26
// FederatedRepoResource.java:698-701).
const MsgEdgeFederation = "Federation is not allowed in this Artifactory instance"

// SmartRemote reports whether c is a remote repository an edge allows: one
// whose contentSynchronisation is enabled, the flag artifactweave's Smart
// Remote runtime keys on. 7.x classifies the upstream it detects instead,
// so this mapping is [I] (decision 0023, "Edge role").
func SmartRemote(c repo.Config) bool {
	return c.Class == repo.Remote && c.ContentSynchronisation != nil && c.ContentSynchronisation.Enabled
}

// EdgeUploads is the configuration an edge creates EdgeUploadsRepository
// with: a generic local repository with the simple layout and every other
// setting at its default, as the build-info repository is seeded, under
// 7.161.26 EdgeRepo's description.
func EdgeUploads() repo.Config {
	return *repo.Defaults(&repo.Config{
		Key: EdgeUploadsRepository, Class: repo.Local, PackageType: repo.Generic,
		Description: "A generic repository for uploads", RepoLayoutRef: repo.LayoutSimple,
	})
}

// IsEdgeUploads reports whether c is the repository an edge keeps for
// uploads: EdgeUploadsRepository as a generic local repository. A
// repository of another class or package type under the key is not, and an
// edge then creates none (decision 0023).
func IsEdgeUploads(c repo.Config) bool {
	return c.Key == EdgeUploadsRepository && c.Class == repo.Local && c.PackageType == repo.Generic
}
