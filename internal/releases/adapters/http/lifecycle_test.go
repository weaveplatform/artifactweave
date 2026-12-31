package releaseshttp

import "testing"

// TestUnitLifecycleScope holds the storing repository and the project every
// Lifecycle handler works in to the two query parameters as they were sent.
func TestUnitLifecycleScope(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name                   string
		project, repositoryKey *string
		repository, projectKey string
	}{
		{name: "neither", repository: "release-bundles-v2"},
		{name: "the default project", project: str("default"), repository: "release-bundles-v2"},
		{name: "an empty project", project: str(""), repository: "release-bundles-v2"},
		{name: "a project", project: str("alpha"), repository: "alpha-release-bundles-v2", projectKey: "alpha"},
		{
			name: "a project whose key holds a hyphen", project: str("team-a"),
			repository: "team-a-release-bundles-v2", projectKey: "team-a",
		},
		{
			// The key reads as a project's repository, and no project comes of it.
			name: "a repository key alone", repositoryKey: str("team-a-release-bundles-v2"),
			repository: "team-a-release-bundles-v2",
		},
		{
			name: "a repository key that is no storing repository", repositoryKey: str("libs-local"),
			repository: "libs-local",
		},
		{
			name: "a repository key beside a project", project: str("alpha"), repositoryKey: str("beta-release-bundles-v2"),
			repository: "beta-release-bundles-v2", projectKey: "alpha",
		},
		{
			name: "a repository key beside the default project", project: str("default"),
			repositoryKey: str("alpha-release-bundles-v2"), repository: "alpha-release-bundles-v2",
		},
		{name: "an empty repository key", project: str("alpha"), repositoryKey: str(""), repository: "alpha-release-bundles-v2", projectKey: "alpha"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repository, projectKey := LifecycleAPI{}.scope(tc.project, tc.repositoryKey)
			if repository != tc.repository || projectKey != tc.projectKey {
				t.Fatalf("scope = %q, %q; want %q, %q", repository, projectKey, tc.repository, tc.projectKey)
			}
		})
	}
}
