package api_test

import (
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

// TestUnitManifestOf: only "<name>/<version>/release-bundle.json.evd" of a
// storing repository is a version's signed statement.
func TestUnitManifestOf(t *testing.T) {
	const manifest = "app/1.0.0/release-bundle.json.evd"
	for _, repository := range []string{"release-bundles-v2", "alpha-release-bundles-v2", "team-a-release-bundles-v2"} {
		if name, version, ok := artifactsapi.ManifestOf(repository, manifest); !ok || name != "app" || version != "1.0.0" {
			t.Errorf("ManifestOf(%q, %q) = %q, %q, %t", repository, manifest, name, version, ok)
		}
	}
	if got := artifactsapi.ManifestPath("app", "1.0.0"); got != manifest {
		t.Errorf("ManifestPath = %q, want %q", got, manifest)
	}
	for what, c := range map[string][2]string{
		"a repository that stores no bundles":   {"libs-local", manifest},
		"the v1 repository":                     {"release-bundles", manifest},
		"no repository":                         {"", manifest},
		"the repository's root":                 {"release-bundles-v2", ""},
		"a name's folder":                       {"release-bundles-v2", "app"},
		"a version's folder":                    {"release-bundles-v2", "app/1.0.0"},
		"the file one level up":                 {"release-bundles-v2", "app/release-bundle.json.evd"},
		"the file one level down":               {"release-bundles-v2", "app/1.0.0/artifacts/release-bundle.json.evd"},
		"the file at the root":                  {"release-bundles-v2", "release-bundle.json.evd"},
		"a file of the version":                 {"release-bundles-v2", "app/1.0.0/artifacts/generic/a.txt"},
		"the unsigned statement":                {"release-bundles-v2", "app/1.0.0/release-bundle.json"},
		"a draft's statement":                   {"release-bundles-v2", "app/1.0.0/release-bundle.json.draft"},
		"the file's name in another case":       {"release-bundles-v2", "app/1.0.0/Release-Bundle.json.evd"},
		"a name that is empty":                  {"release-bundles-v2", "/1.0.0/release-bundle.json.evd"},
		"a version that is empty":               {"release-bundles-v2", "app//release-bundle.json.evd"},
		"a path that ends in a slash":           {"release-bundles-v2", manifest + "/"},
		"a name that only ends like a manifest": {"release-bundles-v2", "app/1.0.0/not-release-bundle.json.evd"},
	} {
		if name, version, ok := artifactsapi.ManifestOf(c[0], c[1]); ok || name != "" || version != "" {
			t.Errorf("%s: ManifestOf(%q, %q) = %q, %q, %t", what, c[0], c[1], name, version, ok)
		}
	}
}
