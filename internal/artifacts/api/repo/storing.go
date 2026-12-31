package repo

import "strings"

// storingRepository is the key of the release bundle v2 storing repository
// of no project, and the end of every project's (decision 0046).
const storingRepository = "release-bundles-v2"

// StoringRepositoryKey returns the key of the release bundle v2 storing
// repository of project: "release-bundles-v2", or
// "<project>-release-bundles-v2". The project "default" is no project, as
// the Lifecycle API names it.
func StoringRepositoryKey(project string) string {
	if project == "" || project == "default" {
		return storingRepository
	}
	return project + "-" + storingRepository
}

// IsStoringRepositoryKey reports whether key is "release-bundles-v2" or
// ends in "-release-bundles-v2", without regard to case, as keys are unique
// without it. A project key may hold a hyphen, so the key does not say
// which project the repository belongs to; its configuration does.
func IsStoringRepositoryKey(key string) bool {
	key = strings.ToLower(key)
	return key == storingRepository || strings.HasSuffix(key, "-"+storingRepository)
}

// StoresBundlesV2 reports whether c is a release bundle v2 storing
// repository: a releasebundles repository whose key IsStoringRepositoryKey
// admits. A repository of another package type under such a key is an
// ordinary repository, and every other releasebundles repository, v1's
// release-bundles first, keeps v1's answers.
func (c Config) StoresBundlesV2() bool {
	return c.PackageType == ReleaseBundles && IsStoringRepositoryKey(c.Key)
}
