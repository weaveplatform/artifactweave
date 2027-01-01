package releaseshttp

import (
	"context"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// storingRepository is the repository that holds the release bundle v2
// versions of no project; a project's is this name after "<project>-"
// (research 47, "Snapshot and storing repository").
const storingRepository = "release-bundles-v2"

// defaultProject is the project key the Lifecycle answers give a release
// bundle that belongs to no project, and that a request may send to mean
// none.
const defaultProject = "default"

// LifecycleAPI is the releases module's part of the Lifecycle spec's strict
// server: the release bundle v2 operations under /lifecycle/api/v2. Each
// P24 ticket adds the handlers of the operations it owns as methods in a
// file lifecycle_<area>.go; an operation without one keeps the generated
// 501, and the router composite that embeds the type does not change. Its
// zero value, which a router built without the module mounts, answers 501
// for every operation: a handler finds what it needs nil.
type LifecycleAPI struct {
	// Authority judges every operation on the bundle it names.
	Authority authority.Authority
	// Items reads and writes the storing repository; nil without the
	// artifacts module's port.
	Items artifactsapi.BundleItems
	// Bundles creates and reads versions; nil without the ports a create
	// needs, and then its operations answer 501.
	Bundles *bundlev2.Service
	// Promotions promotes versions and reads their promotions; nil without
	// the ports a promotion needs, and then its operations answer 501.
	Promotions *lifecycle.Service
}

// scope resolves the two query parameters every Lifecycle operation takes
// to the storing repository and the project the caller named.
//
// repository_key wins when it is given, and is returned as sent. The project
// is never read out of it: a project key may itself hold a hyphen, so
// "a-b-release-bundles-v2" does not say whether the project is "a-b", and a
// handler that needs the repository's project reads it from the repository.
// It creates nothing.
func (LifecycleAPI) scope(project, repositoryKey *string) (repository, projectKey string) {
	if project != nil && *project != defaultProject {
		projectKey = *project
	}
	switch {
	case repositoryKey != nil && *repositoryKey != "":
		repository = *repositoryKey
	case projectKey != "":
		repository = projectKey + "-" + storingRepository
	default:
		repository = storingRepository
	}
	return repository, projectKey
}

// allow asks the authority for op on the version k by the request's
// decider. The authority only says no; which no a client gets is the split
// every other route makes: a request without a user, anonymous included, is
// told to authenticate (401), and a user without the permission is refused
// (403). Either way nothing about k has been read.
func (a LifecycleAPI) allow(ctx context.Context, k model.VersionKey, op authority.Operation) error {
	err := a.Authority.Allow(ctx, k, op)
	if err == nil {
		return nil
	}
	if _, authErr := kernel.RequireAuthenticated(ctx); authErr != nil {
		return authErr //nolint:wrapcheck // the typed refusal carries its status
	}
	return err //nolint:wrapcheck // as above
}
