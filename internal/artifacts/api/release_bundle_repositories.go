package api

import (
	"context"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// StoringRepositoryKey returns the key of the release bundle v2 storing
// repository of project: "release-bundles-v2", or
// "<project>-release-bundles-v2". The project "default" is no project.
func StoringRepositoryKey(project string) string { return repo.StoringRepositoryKey(project) }

// IsStoringRepositoryKey reports whether key is "release-bundles-v2" or
// ends in "-release-bundles-v2", without regard to case.
func IsStoringRepositoryKey(key string) bool { return repo.IsStoringRepositoryKey(key) }

// ReleaseBundleRepositories gives the releases module the storing
// repositories of release bundles v2 (decision 0046): the whole of what it
// may ask about repositories of its own. A project is named by its key, ""
// or "default" for none.
type ReleaseBundleRepositories interface {
	// Ensure returns the storing repository of project, creating it when
	// absent. kernel.ErrNotFound for an unknown project; kernel.ErrConflict
	// when the key is held by a repository that is not a local or federated
	// releasebundles one, or that belongs to another project or, for a
	// project, to none.
	//
	// Ensure runs in a transaction of its own, so a caller invokes it
	// before it opens its own: called inside one it answers kernel.ErrStore,
	// because the create a concurrent caller wins fails, and on PostgreSQL
	// nothing can be read after that in the same transaction.
	Ensure(ctx context.Context, project string) (repo.Config, error)
	// Find is Ensure without the create: kernel.ErrNotFound when absent.
	Find(ctx context.Context, project string) (repo.Config, error)
}

// manifestName is the file that holds a release bundle v2 version's signed
// statement. It must equal the releases module's model.ManifestName, which
// this package cannot import; the releases module's tests hold the two
// together.
const manifestName = "release-bundle.json.evd"

// ManifestAnnotations decides a client's property change on
// <name>/<version>/release-bundle.json.evd of a storing repository, the one
// path of such a repository a client may annotate (decision 0046). The
// releases module binds it. It is asked inside the transaction that changes
// the properties, and answers nil, a typed refusal, or kernel.ErrNotFound
// for a version that is not recorded.
type ManifestAnnotations interface {
	AllowAnnotation(ctx context.Context, repository, name, version string) error
}

// ManifestPath is the path of the signed statement of the version of the
// bundle name in its storing repository, which ManifestOf splits again.
func ManifestPath(name, version string) string { return name + "/" + version + "/" + manifestName }

// ManifestOf reports whether path of repository is the signed statement of
// a release bundle v2 version, and then which: true only for
// "<name>/<version>/release-bundle.json.evd" in a repository
// IsStoringRepositoryKey accepts.
func ManifestOf(repository, path string) (name, version string, ok bool) {
	if !IsStoringRepositoryKey(repository) {
		return "", "", false
	}
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] != manifestName {
		return "", "", false
	}
	return parts[0], parts[1], true
}
