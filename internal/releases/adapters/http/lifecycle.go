package releaseshttp

// storingRepository is the repository that holds the release bundle v2
// versions of no project; a project's is this name after "<project>-"
// (research 47, "Snapshot and storing repository").
const storingRepository = "release-bundles-v2"

// defaultProject is the project key the Lifecycle answers give a release
// bundle that belongs to no project, and that a request may send to mean
// none.
const defaultProject = "default"

// LifecycleAPI is the releases module's part of the Lifecycle spec's strict
// server: the release bundle v2 operations under /lifecycle/api/v2. It
// serves no operation yet, so every one keeps the generated 501; each P24
// ticket adds the handlers of the operations it owns as methods in a file
// lifecycle_<area>.go, and the router composite that embeds it does not
// change. Its zero value, which a router built without the module mounts,
// answers 501 too.
type LifecycleAPI struct{}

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
