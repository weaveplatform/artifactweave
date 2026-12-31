package api

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitBuildOfDocument: a build-info document's path gives the build's
// name and number with the CLI's escapes reversed, a number keeps its own
// hyphens, and a path that is no document's gives nothing.
func TestUnitBuildOfDocument(t *testing.T) {
	for _, tc := range []struct{ path, name, number string }{
		{"app/42-1700000000000.json", "app", "42"},
		{"/app/42-1700000000000.json", "app", "42"},
		{"my app/1.0-rc-1-1700000000000.json", "my app", "1.0-rc-1"},
		{"team%2Fapp/a%3Ab%3Bc-17.json", "team/app", "a:b;c"},
		{"a%5Cb%7Cc%2Ad%3Fe%22f%25g/1-2.json", `a\b|c*d?e'f%g`, "1"},
		{"a%2F%20b/n%20%2Fm-5.json", "a/ b", "n /m"},
	} {
		name, number, ok := BuildOfDocument(tc.path)
		if !ok || name != tc.name || number != tc.number {
			t.Errorf("BuildOfDocument(%q) = %q, %q, %v; want %q, %q", tc.path, name, number, ok, tc.name, tc.number)
		}
	}
	for _, path := range []string{
		"", "app", "app/42.json", "app/42-1700000000000.txt", "app/42-.json", "app/42-17x.json",
		"app/sub/42-17.json", "app/-17.json", "/42-17.json", "app%2/42-17.json", "app%41/42-17.json",
		"app/4%-17.json", "app/%2", "app/42-17.json/more",
	} {
		if name, number, ok := BuildOfDocument(path); ok {
			t.Errorf("BuildOfDocument(%q) = %q, %q; want no build", path, name, number)
		}
	}
}

// TestUnitBuildDocumentPath: the path of a run's document is its encoded
// name, its encoded number and its start in milliseconds, and
// BuildOfDocument reads the name and number back, for white space, a slash
// beside a space and each character AQL treats specially.
func TestUnitBuildDocumentPath(t *testing.T) {
	started := time.Date(2026, 12, 30, 19, 20, 0, 0, time.UTC)
	const millis = "1798658400000"
	for _, tc := range []struct{ name, number, want string }{
		{"example", "1", "example/1-" + millis + ".json"},
		{"team/app", "1.0-rc-1", "team%2Fapp/1.0-rc-1-" + millis + ".json"},
		{"a / b", "n /m", "a%20%2F%20b/n%20%2Fm-" + millis + ".json"},
		{`a\b|c*d?e'f:g;h%i`, "7", "a%5Cb%7Cc%2Ad%3Fe%22f%3Ag%3Bh%25i/7-" + millis + ".json"},
		{"two  words", "x/ y", "two  words/x%2F%20y-" + millis + ".json"},
	} {
		got := BuildDocumentPath(tc.name, tc.number, started)
		if got != tc.want {
			t.Errorf("BuildDocumentPath(%q, %q) = %q, want %q", tc.name, tc.number, got, tc.want)
		}
		name, number, ok := BuildOfDocument(got)
		if !ok || name != tc.name || number != tc.number {
			t.Errorf("BuildOfDocument(%q) = %q, %q, %v; want %q, %q", got, name, number, ok, tc.name, tc.number)
		}
	}
	// Every white-space rune is written as a space, which is what reads back.
	tabbed := BuildDocumentPath("a\tb", "1\n2", started)
	if name, number, ok := BuildOfDocument(tabbed); !ok || name != "a b" || number != "1 2" {
		t.Errorf("BuildOfDocument(%q) = %q, %q, %v", tabbed, name, number, ok)
	}
}

// TestUnitProjectOfBuildRepository: a build-info repository key names its
// project: none for artifactory-build-info, and the key a project's
// segment decodes to for <segment>-build-info. A key that no project's
// repository has is refused, so a request cannot reach the default
// project's builds by another name, nor a project's by a second spelling.
func TestUnitProjectOfBuildRepository(t *testing.T) {
	for _, tc := range []struct {
		key, project string
		ok           bool
	}{
		{"artifactory-build-info", "", true},
		{"p1-build-info", "p1", true},
		{"my-team-build-info", "my-team", true},
		{"a%2Fb-build-info", "a/b", true},
		{"default-build-info", "", false},
		{"-build-info", "", false},
		{"build-info", "", false},
		{"libs-local", "", false},
		{"", "", false},
		{"p1-build-info-copy", "", false},
		// An escape the encoder never writes, a cut one, and a character it
		// would have escaped.
		{"a%41b-build-info", "", false},
		{"a%2-build-info", "", false},
		{"a%2fb-build-info", "", false},
		{"a %2Fb-build-info", "", false},
	} {
		project, ok := ProjectOfBuildRepository(tc.key)
		if project != tc.project || ok != tc.ok {
			t.Errorf("ProjectOfBuildRepository(%q) = %q, %v; want %q, %v", tc.key, project, ok, tc.project, tc.ok)
		}
	}
}

// TestUnitBundleSourceIsManifest: a registry manifest is a manifest.json
// or list.manifest.json of a docker, oci or helmoci repository; it is a
// Docker one when it was stored with a Docker media type and an OCI one
// otherwise, without a media type too.
func TestUnitBundleSourceIsManifest(t *testing.T) {
	file := func(packageType, path, mediaType string) BundleSource {
		f := BundleSource{BundleItem: BundleItem{Path: path}}
		f.PackageType = repo.PackageType(packageType)
		if mediaType != "" {
			f.Properties = map[string][]string{"docker.manifest.type": {mediaType}}
		}
		return f
	}
	for name, tc := range map[string]struct {
		file             BundleSource
		manifest, docker bool
	}{
		"a Docker image":         {file("docker", "app/v1/manifest.json", "application/vnd.docker.distribution.manifest.v2+json"), true, true},
		"a Docker list":          {file("docker", "app/v1/list.manifest.json", "application/vnd.docker.distribution.manifest.list.v2+json"), true, true},
		"an OCI image":           {file("docker", "app/v1/manifest.json", "application/vnd.oci.image.manifest.v1+json"), true, false},
		"an OCI index":           {file("oci", "app/v1/list.manifest.json", "application/vnd.oci.image.index.v1+json"), true, false},
		"a chart":                {file("helmoci", "chart/1.0.0/manifest.json", ""), true, false},
		"a manifest at the root": {file("oci", "manifest.json", ""), true, false},
		"a layer":                {file("docker", "app/v1/sha256__abc", ""), false, false},
		"a file of a generic":    {file("generic", "app/v1/manifest.json", "application/vnd.docker.distribution.manifest.v2+json"), false, false},
		"a file named nearly so": {file("docker", "app/v1/my.manifest.json", ""), false, false},
	} {
		manifest, docker := tc.file.IsManifest()
		if manifest != tc.manifest || docker != tc.docker {
			t.Errorf("%s: IsManifest = %v, %v; want %v, %v", name, manifest, docker, tc.manifest, tc.docker)
		}
	}
}

// TestUnitBundleSourceErrors: the errors of a source read keep what they
// are for a caller that asks no more.
func TestUnitBundleSourceErrors(t *testing.T) {
	missing := error(&MissingLinkedFileError{Repository: "docker-local", Path: "app/v1/sha256__abc"})
	if !errors.Is(missing, kernel.ErrNotFound) || !strings.Contains(missing.Error(), "docker-local") ||
		!strings.Contains(missing.Error(), "app/v1/sha256__abc") {
		t.Errorf("a missing linked file is %v", missing)
	}
	wrong := error(&PackageTypeError{Type: repo.PackageType("npm")})
	if !errors.Is(wrong, ErrPackageType) || !errors.Is(wrong, kernel.ErrInvalid) || !strings.Contains(wrong.Error(), "npm") {
		t.Errorf("a wrong package type is %v", wrong)
	}
}
