package terraformhttp

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	tf "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func TestUnitRemoteModuleSourceGrammar(t *testing.T) {
	c := repo.Config{
		URL:                  "https://up.example/storage",
		TerraformRegistryURL: "https://up.example/registry",
	}
	base := "https://up.example/registry/ns/name/aws/1.0.0/download"
	for _, tc := range []struct{ raw, archive, subdir, target string }{
		{"/storage/archive.zip", "zip", "", "https://up.example/storage/archive.zip"},
		{"../../../../../storage/archive.tgz//root/demo", "tar.gz", "root/demo", "https://up.example/storage/archive.tgz"},
		{"https::https://up.example/storage/archive?archive=tar.xz&token=abc", "tar.xz", "", "https://up.example/storage/archive?token=abc"},
		{"/storage/archive.tbz2//*", "tar.bz2", "*", "https://up.example/storage/archive.tbz2"},
		{"/storage/archive.txz", "tar.xz", "", "https://up.example/storage/archive.txz"},
		{"/storage/archive.tar.tbz2", "tar.bz2", "", "https://up.example/storage/archive.tar.tbz2"},
	} {
		s, e := parseModuleSource(tc.raw, base, c)
		if e != nil || s.Archive != tc.archive || s.Subdir != tc.subdir || s.Target != tc.target {
			t.Fatalf("%s: %+v %v", tc.raw, s, e)
		}
	}
	for _, raw := range []string{"", "\n", strings.Repeat("x", 8193), "/storage\\archive.zip", "file::/archive.zip", "ssh::git@github.com:repo", "file:///tmp/archive.zip", "https://user:pass@up.example/storage/archive.zip", "https://up.example/storage/archive.zip#fragment", "http://up.example/storage/archive.zip", "https://other.example/archive.zip", "/storage/archive.zip?archive=zip&archive=tar", "/storage/archive.zip?checksum=xx&checksum=yy", "/storage/archive.zip?bad=%zz", "/storage/archive.zip?archive=unsupported", "/storage/archive.zip?checksum=sha256:123", "/storage/archive.zip//../bad", "/storage/archive.zip//[bad", "/storage/archive.zip//root/%2e%2e", "/storage/archive.zip//root#fragment", "/storage/archive.zip//root//child", "/storage/%2e%2e/archive.zip", "git::https://gitlab.com/org/repo?ref=v1"} {
		if s, e := parseModuleSource(raw, base, c); e == nil {
			t.Errorf("admitted %q: %+v", raw, s)
		}
	}
	for _, kind := range []string{"zip", "tar", "tar.gz", "tar.bz2", "tar.xz", "gz", "bz2", "xz"} {
		if s, e := parseModuleSource(
			"/storage/module?archive="+kind,
			base,
			c,
		); e != nil ||
			s.Archive != kind {
			t.Fatal(kind, s, e)
		}
	}
}

// The operations guide names these source families as not admitted. The
// configuration is GitHub storage with every external dependency allowed, so
// each refusal comes from the family itself rather than from origin policy.
func TestUnitRemoteModuleUnqualifiedSourceFamilies(t *testing.T) {
	on := true
	c := repo.Config{
		URL:                          "https://api.github.com",
		TerraformRegistryURL:         "https://registry.terraform.io",
		ExternalDependenciesEnabled:  &on,
		ExternalDependenciesPatterns: []string{"**"},
	}
	base := "https://registry.terraform.io/v1/modules/ns/name/aws/1.0.0/download"
	const transport = "upstream Terraform module source transport is not qualified"
	const scm = "upstream Terraform SCM source is not a qualified GitHub HTTPS archive"
	const invalid = "invalid upstream Terraform module metadata or archive"
	for _, tc := range []struct{ raw, message string }{
		{"hg::https://hg.example/repo", transport},
		{"s3::https://s3.amazonaws.com/bucket/module.zip", transport},
		{"gcs::https://www.googleapis.com/storage/v1/bucket/module.zip", transport},
		{"oci://registry.example/module", invalid},
		{"oci::registry.example/module", transport},
		{"file::/srv/module.zip", transport},
		{"git::ssh://git@github.com/org/repo.git?ref=v1", invalid},
		{"git@github.com:org/repo.git?ref=v1", invalid},
		{"bitbucket.org/org/repo", invalid},
		{"git::https://bitbucket.org/org/repo.git?ref=v1", scm},
		{"git::https://gitlab.com/org/repo.git?ref=v1", scm},
		{"https://github.com/org/repo/archive/v1.tar.gz?archive=zst", invalid},
		{"https://github.com/org/repo/archive/v1.tar.gz?archive=tar.zst", invalid},
		{"https://github.com/org/repo/archive/v1.tar.gz?archive=tzst", invalid},
	} {
		_, err := parseModuleSource(tc.raw, base, c)
		var api *apierror.Error
		if !errors.As(err, &api) || api.Status != 502 || api.Message != tc.message {
			t.Errorf("%s: %v", tc.raw, err)
		}
	}
	// Neither pinned client maps a Zstandard suffix to a decompressor, so the
	// native getter fetches such a URL as a vanity document, and so does this one.
	s, err := parseModuleSource("https://github.com/org/repo/releases/download/v1/module.tar.zst", base, c)
	if err != nil || !s.Vanity || s.Archive != "" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestUnitRemoteGitHubModuleSources(t *testing.T) {
	c := repo.Config{
		URL:                  "https://api.github.com",
		TerraformRegistryURL: "https://registry.terraform.io",
	}
	base := "https://registry.terraform.io/v1/modules/ns/name/aws/1.0.0/download"
	for _, raw := range []string{"git::https://github.com/org/repo.git//modules/demo?ref=v1.0&depth=1", "github.com/org/repo//modules/demo?ref=v1.0"} {
		s, e := parseModuleSource(raw, base, c)
		// The cache path is the VCS tag path (vcs-default layout).
		if e != nil || s.Target != "https://github.com/org/repo/archive/v1.0.tar.gz" ||
			s.Subdir != "*/modules/demo" || s.Path != "org/repo/tags/v1.0/repo-v1.0.tar.gz" {
			t.Fatal(s, e)
		}
	}
	s, e := parseModuleSource("git::https://github.com/org/repo", base, c)
	if e != nil || !strings.HasSuffix(s.Target, "/HEAD.tar.gz") || s.Subdir != "*" ||
		s.Path != "org/repo/tags/HEAD/repo-HEAD.tar.gz" {
		t.Fatal(s, e)
	}
	for _, raw := range []string{"git::http://github.com/org/repo", "git::https://github.com/org/repo/more", "git::https://github.com/org/.git", "git::https://github.com/org/repo?ref=../x", "git::https://github.com/org/repo?ref=-x", "git::https://github.com/org/repo?ref=x//y", "git::https://github.com/org/repo?depth=0", "git::https://github.com/org/repo?depth=no", "git::https://github.com/org/repo?depth=1&depth=2", "git::https://github.com/org/repo?other=1"} {
		if _, e = parseModuleSource(raw, base, c); e == nil {
			t.Error(raw)
		}
	}
	c.URL = "https://storage.example"
	if _, e = parseModuleSource("github.com/org/repo", base, c); e == nil {
		t.Fatal("unconfigured github allowed")
	}
	on := true
	c.ExternalDependenciesEnabled = &on
	c.ExternalDependenciesPatterns = []string{"", "https://github.com/org/**"}
	if _, e = parseModuleSource("github.com/org/repo", base, c); e != nil {
		t.Fatal(e)
	}
}

func TestUnitRemoteModuleChecksums(t *testing.T) {
	for _, tc := range []struct {
		algorithm string
		length    int
	}{{"md5", 32}, {"sha1", 40}, {"sha256", 64}, {"sha512", 128}} {
		for _, prefix := range []string{"", tc.algorithm + ":"} {
			sum, e := moduleChecksum(prefix + strings.Repeat("A", tc.length))
			if e != nil || !strings.Contains(sum.MD5+sum.SHA1+sum.SHA256+sum.SHA512, "aaa") {
				t.Fatal(sum, e)
			}
		}
	}
	for _, raw := range []string{"sha384:" + strings.Repeat("a", 96), "sha256:bad", "xxx", "file:/checksum", "sha1:" + strings.Repeat("g", 40)} {
		if _, e := moduleChecksum(raw); e == nil {
			t.Fatal(raw)
		}
	}
	if _, e := moduleChecksum(""); e != nil {
		t.Fatal(e)
	}
}

func TestUnitRemoteModuleDocuments(t *testing.T) {
	m, _ := tf.ParseModule("ns/name/aws/1.0.0.zip")
	for _, raw := range []string{`null`, `{}`, `{"modules":[]}`, `{"modules":[{},{}]}`, `{"modules":[{}]}`, `{"modules":[{"versions":[{"version":"v1.0.0"}]}]}`, `{"modules":[{"versions":[{"version":"1.0.0"},{"version":"1.0.0"}]}]}`, `{"modules":[{"versions":[]}] } trailing`} {
		if _, e := parseModuleVersions(strings.NewReader(raw), m); e == nil {
			t.Fatal(raw)
		}
	}
	if versions, e := parseModuleVersions(
		strings.NewReader(`{"modules":[{"versions":[]}]}`),
		m,
	); e != nil ||
		len(versions) != 0 {
		t.Fatal(versions, e)
	}
	for _, raw := range []string{`null`, `{}`, `{"modules.v1":3}`, `{"modules.v1":"/v1/modules"}`, `{"modules.v1":"/v1/modules/?q=1"}`, `{"modules.v1":"http://example/v1/"}`} {
		if _, e := parseModuleDiscovery(
			strings.NewReader(raw),
			"https://up.example/discovery",
		); e == nil {
			t.Fatal(raw)
		}
	}
	if target, e := parseModuleDiscovery(
		strings.NewReader(`{"modules.v1":"../v1/modules/","future":true}`),
		"https://up.example/actual/discovery",
	); e != nil ||
		target != "https://up.example/v1/modules/" {
		t.Fatal(target, e)
	}
	c := repo.Config{URL: "https://up.example"}
	for _, raw := range []string{`null`, `{}`, `{"source":"/archive.zip","unexpected":"field"}`, `{"source":2}`} {
		if _, e := parseModuleLocation(strings.NewReader(raw), c.URL, c); e == nil {
			t.Fatal(raw)
		}
	}
	if _, e := parseModuleLocation(
		strings.NewReader(`{"source":"/archive.zip"}`),
		c.URL,
		c,
	); e != nil {
		t.Fatal(e)
	}
	var doc any
	if readModuleJSON(
		bytes.NewReader(bytes.Repeat([]byte(" "), moduleMetadataLimit+1)),
		&doc,
	) == nil {
		t.Fatal("oversize")
	}
	if readModuleJSON(brokenModuleReader{}, &doc) == nil {
		t.Fatal("read error")
	}
	for _, base := range []string{"https://%zz", ":bad"} {
		if _, e := moduleURL(base, "/archive.zip"); e == nil {
			t.Fatal(base)
		}
	}
}

type brokenModuleReader struct{}

func (brokenModuleReader) Read([]byte) (int, error) { return 0, errors.New("fixture read failure") }

var _ io.Reader = brokenModuleReader{}

func TestUnitModuleRedirectURLGuard(t *testing.T) {
	for _, initial := range []string{
		"https://github.com/acme/module/archive/v1.tar.gz",
		"https://api.github.com/repos/acme/module/tarball/v1",
	} {
		guard := moduleURLGuard(repo.Config{URL: "https://api.github.com"}, initial)
		for _, raw := range []string{
			initial,
			"https://codeload.github.com/acme/module/legacy.tar.gz/refs/tags/v1",
			"https://codeload.github.com/acme/module/tar.gz/v1",
		} {
			target, _ := url.Parse(raw)
			if err := guard(t.Context(), target); err != nil {
				t.Fatalf("allow %s: %v", raw, err)
			}
		}
		for _, raw := range []string{
			"http://codeload.github.com/acme/module/tar.gz/v1",
			"https://codeload.github.com:443/acme/module/tar.gz/v1",
			"https://codeload.github.com/other/module/tar.gz/v1",
			"https://codeload.github.com/acme/module2/tar.gz/v1",
			"https://codeload.github.com/acme/module/contents/v1",
			"https://evil.example/acme/module/tar.gz/v1",
		} {
			target, _ := url.Parse(raw)
			if err := guard(t.Context(), target); err == nil {
				t.Fatalf("allowed %s", raw)
			}
		}
	}
	target, _ := url.Parse("https://codeload.github.com/acme/module/tar.gz/v1")
	for _, configured := range []string{"https://storage.example", "http://github.com"} {
		if moduleURLGuard(
			repo.Config{URL: configured},
			"https://github.com/acme/module/archive/v1.tar.gz",
		)(
			t.Context(),
			target,
		) == nil {
			t.Fatal("unconfigured GitHub CDN allowed")
		}
	}
	if moduleURLGuard(
		repo.Config{URL: "https://api.github.com"},
		"https://api.github.com/discovery",
	)(
		t.Context(),
		target,
	) == nil {
		t.Fatal("nonarchive GitHub redirect allowed")
	}
	if moduleURLGuard(repo.Config{}, "")(t.Context(), nil) == nil {
		t.Fatal("nil redirect allowed")
	}
}
