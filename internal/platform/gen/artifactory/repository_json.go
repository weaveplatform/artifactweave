package artifactory

import "fmt"

// The plain JSON and remote media type reads of a repository write
// repo.Config's own JSON: environments, repositories and propertySets as []
// when empty. A response type declared as `type X RepositoryReadConfiguration`
// has none of repo.Config's methods, so without these delegations the reads
// leave those fields out. oapi-codegen v2.8.0 generated them because the
// schemas are oneOf; v2.9.0 asks whether the generated Go type has a
// MarshalJSON of its own, and an x-go-type has none it can see (OAS-04,
// #2595). If a later generator writes them again, the duplicate methods
// stop the build, and this file goes.

// MarshalJSON writes the repository as repo.Config does.
func (t GetRepositoryConfiguration200JSONResponse) MarshalJSON() ([]byte, error) {
	return marshalConfig(RepositoryReadConfiguration(t))
}

// MarshalJSON writes the repository as repo.Config does.
func (t GetRepositoryConfigurationV2200JSONResponse) MarshalJSON() ([]byte, error) {
	return marshalConfig(RepositoryReadConfiguration(t))
}

// MarshalJSON writes the repository as repo.Config does.
func (t GetRepositoryConfiguration200ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONResponse) MarshalJSON() ([]byte, error) {
	return marshalConfig(RemoteRepositoryReadConfiguration(t))
}

// MarshalJSON writes the repository as repo.Config does.
func (t GetRepositoryConfigurationV2200ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONResponse) MarshalJSON() ([]byte, error) {
	return marshalConfig(RemoteRepositoryReadConfiguration(t))
}

func marshalConfig(c RepositoryReadConfiguration) ([]byte, error) {
	b, err := c.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("repository configuration: %w", err)
	}
	return b, nil
}
