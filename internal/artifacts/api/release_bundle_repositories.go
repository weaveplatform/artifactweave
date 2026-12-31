package api

import (
	"context"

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
