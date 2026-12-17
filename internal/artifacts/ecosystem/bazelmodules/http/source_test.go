package bazelmoduleshttp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

func TestUnitSourceRegistryRootAndScopedPrefix(t *testing.T) {
	for _, tc := range []struct {
		name, root, archive string
		allowed             bool
	}{
		{"empty root path", "https://registry.example", "https://registry.example/source.tar.gz", true},
		{"explicit root slash", "https://registry.example/", "https://registry.example/source.tar.gz", true},
		{"scoped base", "https://registry.example/registry", "https://registry.example/registry/source.tar.gz", true},
		{"scoped base slash", "https://registry.example/registry/", "https://registry.example/registry/source.tar.gz", true},
		{"sibling prefix", "https://registry.example/registry", "https://registry.example/registry-other/source.tar.gz", false},
		{"outside scoped base", "https://registry.example/registry", "https://registry.example/source.tar.gz", false},
		{"foreign origin", "https://registry.example", "https://other.example/source.tar.gz", false},
		{"explicit matching port", "https://registry.example:8443", "https://registry.example:8443/source.tar.gz", true},
		{"foreign port", "https://registry.example:8443", "https://registry.example:9443/source.tar.gz", false},
		{"scheme downgrade", "https://registry.example", "http://registry.example/source.tar.gz", false},
		{"embedded credential", "https://registry.example", "https://secret@registry.example/source.tar.gz", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := allowSourceURL(repo.Config{URL: tc.root}, tc.archive); (err == nil) != tc.allowed {
				t.Fatalf("source URL allowed=%v; want %v: %v", err == nil, tc.allowed, err)
			}
		})
	}
}

func TestUnitSourceRejectsUnapprovedOriginsAndInvalidIntegrity(t *testing.T) {
	c := repo.Config{URL: "https://bcr.example/registry"}
	sum := sha256.Sum256([]byte("archive"))
	doc := sourceDocument{
		Type:      "archive",
		URL:       "https://bcr.example/registry/download/hello.tar.gz",
		Integrity: "sha256-" + base64.StdEncoding.EncodeToString(sum[:]),
	}
	body, _ := json.Marshal(doc)
	parsed, err := parseSource(body, c)
	if err != nil || parsed.sha256() == "" || parsed.archiveFile() != "source.tar.gz" {
		t.Fatal(parsed, err)
	}
	for _, mutate := range []func(*sourceDocument){
		func(d *sourceDocument) { d.URL = "https://evil.example/archive.tar.gz" },
		func(d *sourceDocument) { d.URL = "http://bcr.example/registry/archive.tar.gz" },
		func(d *sourceDocument) { d.URL = "https://user:secret@bcr.example/registry/archive.tar.gz" },
		func(d *sourceDocument) { d.URL = "https://bcr.example/registry/../private/archive.tar.gz" },
		func(d *sourceDocument) { d.Integrity = "sha256-bad" },
		func(d *sourceDocument) { d.Type = "git_repository" },
	} {
		bad := doc
		mutate(&bad)
		raw, _ := json.Marshal(bad)
		if _, err := parseSource(raw, c); err == nil {
			t.Errorf("invalid source admitted: %s", strings.TrimSpace(string(raw)))
		}
	}
	enabled := true
	c.ExternalDependenciesEnabled = &enabled
	c.ExternalDependenciesPatterns = []string{"https://github.com/**"}
	doc.URL = "https://github.com/example/hello/archive/v1.0.0.tar.gz"
	body, _ = json.Marshal(doc)
	if _, err := parseSource(body, c); err != nil {
		t.Fatal(err)
	}
}

func TestUnitMetadataVersionsAreBoundedAndUnique(t *testing.T) {
	for _, body := range []string{`{}`, `{"versions":["1.0.0","1.0.0"]}`, `{"versions":["../evil"]}`, `{"versions":"1.0.0"}`} {
		if _, err := parseMetadata([]byte(body)); err == nil {
			t.Errorf("admitted %s", body)
		}
	}
	metadata, err := parseMetadata(
		[]byte(
			`{"versions":["1.0.0","2.0.0"],"yanked_versions":{"1.0.0":"security fix"},"deprecated":"use replacement"}`,
		),
	)
	if err != nil || len(metadata.Versions) != 2 {
		t.Fatal(metadata, err)
	}
	filtered := metadata.only([]string{"1.0.0"})
	if filtered.YankedVersions["1.0.0"] != "security fix" ||
		filtered.Deprecated != "use replacement" {
		t.Fatalf("yank/deprecation lost: %+v", filtered)
	}
	filtered = metadata.only([]string{"2.0.0"})
	if len(filtered.YankedVersions) != 0 {
		t.Fatalf("hidden version leaked yank data: %+v", filtered)
	}
	for _, body := range []string{
		`{"versions":["1.0.0"],"yanked_versions":{"2.0.0":"not listed"}}`,
		`{"versions":["1.0.0"],"yanked_versions":{"../escape":"unsafe"}}`,
	} {
		if _, err := parseMetadata([]byte(body)); err == nil {
			t.Errorf("invalid yank metadata accepted: %s", body)
		}
	}
}

func TestUnitSourcePatchAndMirrorPolicy(t *testing.T) {
	c := repo.Config{URL: "https://bcr.example/registry"}
	sum := sha256.Sum256([]byte("archive"))
	sri := "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
	doc := sourceDocument{
		Type:       "archive",
		URL:        "https://bcr.example/registry/hello.tar.gz",
		Integrity:  sri,
		Patches:    map[string]string{"fix.patch": sri},
		MirrorURLs: []string{"https://bcr.example/registry/mirror.tar.gz"},
	}
	body, _ := json.Marshal(doc)
	parsed, err := parseSource(body, c)
	if err != nil || len(parsed.Patches) != 1 || len(parsed.MirrorURLs) != 0 {
		t.Fatalf("valid patch/mirror metadata %v %+v", err, parsed)
	}
	for _, change := range []func(*sourceDocument){
		func(d *sourceDocument) { d.Patches = map[string]string{"../escape.patch": sri} },
		func(d *sourceDocument) { d.Patches = map[string]string{"fix.patch": "sha256-bad"} },
		func(d *sourceDocument) { d.MirrorURLs = []string{"https://evil.example/archive.tar.gz"} },
		func(d *sourceDocument) { d.StripPrefix = "../escape" },
		func(d *sourceDocument) { d.ArchiveType = "rar" },
	} {
		bad := doc
		change(&bad)
		raw, _ := json.Marshal(bad)
		if _, err := parseSource(raw, c); err == nil {
			t.Errorf("unsafe source accepted: %s", raw)
		}
	}
}

// A .tgz archive is stored as source.tar.gz, whether the archive type
// names it or only the URL's suffix does, so both spellings share a path.
func TestUnitSourceArchiveFileNamesTgzAsTarGz(t *testing.T) {
	for _, d := range []sourceDocument{
		{ArchiveType: "tgz", URL: "https://registry.example/a"},
		{URL: "https://registry.example/a.tgz"},
	} {
		if got := d.archiveFile(); got != "source.tar.gz" {
			t.Errorf("%+v: %q", d, got)
		}
	}
}

// A redirect may not downgrade an https source URL to http, and a missing
// target is refused rather than allowed.
func TestUnitSourceURLGuardRefusesDowngradeAndNil(t *testing.T) {
	guard := sourceURLGuard(repo.Config{}, "https://registry.example/a.tar.gz")
	if err := guard(t.Context(), nil); err == nil {
		t.Error("a nil target was allowed")
	}
	if err := guard(t.Context(), &url.URL{Scheme: "http", Host: "registry.example", Path: "/a.tar.gz"}); err == nil {
		t.Error("an https to http redirect was allowed")
	}
}
