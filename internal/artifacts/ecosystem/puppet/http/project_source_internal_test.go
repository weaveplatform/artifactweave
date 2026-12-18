package puppethttp

import (
	"net/url"
	"testing"
)

// TestUnitForgeRelativeFileURI holds how a project-scoped remote reads a
// release's file_uri: a path from the root under /v3/ is under the shared
// repository's Forge root; anything else, and any other remote's file_uri,
// is resolved as written.
func TestUnitForgeRelativeFileURI(t *testing.T) {
	feed, _ := url.Parse("http://project-source.invalid/artifactory/api/puppet/alpha-puppet/v3/releases")
	host, _ := url.Parse("https://forge.example/v3/releases")
	nested, _ := url.Parse("https://forge.example/puppet/v3/releases")
	for _, tc := range []struct {
		feed     *url.URL
		uri, out string
	}{
		{feed, "/v3/files/acme-widget-1.0.0.tar.gz", "/artifactory/api/puppet/alpha-puppet/v3/files/acme-widget-1.0.0.tar.gz"},
		{feed, "/artifactory/api/puppet/alpha-puppet/v3/files/a.tar.gz", "/artifactory/api/puppet/alpha-puppet/v3/files/a.tar.gz"},
		{feed, "/other/a.tar.gz", "/other/a.tar.gz"},
		{feed, "https://elsewhere.example/v3/files/a.tar.gz", "/v3/files/a.tar.gz"},
		{host, "/v3/files/a.tar.gz", "/v3/files/a.tar.gz"},
		{nested, "/v3/files/a.tar.gz", "/v3/files/a.tar.gz"},
	} {
		u, _ := url.Parse(tc.uri)
		if got := forgeRelative(u, tc.feed); got.Path != tc.out {
			t.Errorf("%s under %s = %s, want %s", tc.uri, tc.feed, got.Path, tc.out)
		}
	}
}
