package repo

import "testing"

// The storing repository's key is release-bundles-v2, with the project's
// key before it; "default" is no project. A key is a storing repository's
// when it is that key or ends with it after a hyphen, in any case, and a
// repository is one when it is also a releasebundles repository.
func TestUnitStoringRepositoryKey(t *testing.T) {
	for project, want := range map[string]string{
		"":        "release-bundles-v2",
		"default": "release-bundles-v2",
		"p":       "p-release-bundles-v2",
		"my-proj": "my-proj-release-bundles-v2",
		// Only the exact name is no project.
		"Default": "Default-release-bundles-v2",
	} {
		if got := StoringRepositoryKey(project); got != want {
			t.Errorf("StoringRepositoryKey(%q) = %q, want %q", project, got, want)
		}
		if !IsStoringRepositoryKey(StoringRepositoryKey(project)) {
			t.Errorf("IsStoringRepositoryKey(StoringRepositoryKey(%q)) = false", project)
		}
	}
	for key, want := range map[string]bool{
		"release-bundles-v2":         true,
		"p-release-bundles-v2":       true,
		"my-proj-release-bundles-v2": true,
		"Release-Bundles-V2":         true,
		"P-RELEASE-BUNDLES-V2":       true,
		"release-bundles":            false,
		"release-bundles-v1":         false,
		"release-bundles-v2-copy":    false,
		"xrelease-bundles-v2":        false,
		"-release-bundles-v2":        true,
		"p_release-bundles-v2":       false,
		"release-bundles-v2/":        false,
		"":                           false,
	} {
		if got := IsStoringRepositoryKey(key); got != want {
			t.Errorf("IsStoringRepositoryKey(%q) = %t, want %t", key, got, want)
		}
	}
	for _, c := range []struct {
		c    Config
		want bool
	}{
		{Config{Key: "release-bundles-v2", PackageType: ReleaseBundles}, true},
		{Config{Key: "p-release-bundles-v2", PackageType: ReleaseBundles, Class: Federated}, true},
		{Config{Key: "x-release-bundles-v2", PackageType: Generic}, false},
		{Config{Key: "release-bundles", PackageType: ReleaseBundles}, false},
		{Config{Key: "rb", PackageType: ReleaseBundles}, false},
		{Config{}, false},
	} {
		if got := c.c.StoresBundlesV2(); got != c.want {
			t.Errorf("StoresBundlesV2(%s, %s) = %t, want %t", c.c.Key, c.c.PackageType, got, c.want)
		}
	}
}
