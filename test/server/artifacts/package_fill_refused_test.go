package artifacts_test

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// fillRefusedWorld is a remote of type pt whose cache is empty, with
// anonymous access on and the user viewer, both of whom may read the remote
// and not fill its cache. denied may not read it.
func fillRefusedWorld(t *testing.T, pt repo.PackageType) *harness.RemoteWorld {
	t.Helper()
	w := harness.NewRemoteWorld(t)
	w.Repo = *repo.Defaults(&repo.Config{
		Key: "remote", Class: repo.Remote, PackageType: pt, URL: w.Upstream.URL,
	})
	if pt == repo.PyPI {
		w.Repo.PyPIRegistryURL = w.Upstream.URL
	}
	w.Update()
	ctx := t.Context()
	if err := w.Runtime.Store.Users().
		Create(ctx, accesstest.User{Name: "viewer", PasswordHash: support.CheapHash}); err != nil {
		t.Fatal(err)
	}
	if err := w.Runtime.Store.Permissions().Create(ctx, accesstest.Permission{
		Name: "remote-view",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{
				"viewer": api.ActionRead, kernel.AnonymousUser: api.ActionRead,
			}},
			Targets: map[string]accesstest.Target{"remote": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Runtime.Store.Settings().
		Put(ctx, settings.SettingAnonymousAccess, true); err != nil {
		t.Fatal(err)
	}
	rt := w.Runtime
	w.H = harness.Router(harness.Config{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens, Keys: rt.Keys,
		RemoteSources:   rt.Artifacts.RemoteSources(),
		RemoteHTTP:      rt.Artifacts.RemoteHTTP(),
		RegistrySources: rt.Artifacts.RegistrySources(),
		VirtualCache:    rt.Artifacts.VirtualCache(),
		FormatSettings:  rt.Artifacts.FormatSettings(),
		Logger:          slog.New(slog.DiscardHandler),
	})
	return w
}

// TestAccPackageFileRefusedWithoutCacheRight (#2878): a package file, a
// Docker manifest and an index that the upstream holds and the cache does
// not answer a caller with Read alone 403 with the missing right, as
// captured on JFrog 7.184.0, and download nothing. A caller without Read
// learns nothing of it, and a file the upstream lacks stays 404.
func TestAccPackageFileRefusedWithoutCacheRight(t *testing.T) {
	const item = "/artifactory/remote/"
	for _, c := range []struct {
		name string
		pt   repo.PackageType
		// url is what the client asks for, upstream the document its answer
		// starts from, and path the file the refusal names.
		url, upstream, path string
		header              http.Header
	}{
		{
			name: "PyPI file", pt: repo.PyPI, upstream: "/simple/left/", path: "left/1.0/left-1.0.tar.gz",
			url:    "/artifactory/api/pypi/remote/left/1.0/left-1.0.tar.gz",
			header: http.Header{"Content-Type": {"text/html"}},
		},
		{
			name: "gem", pt: repo.Gems, upstream: "/versions", path: "gems/rake-12.3.1.gem",
			url: "/artifactory/api/gems/remote/gems/rake-12.3.1.gem",
		},
		{
			name: "Docker manifest", pt: repo.Docker, upstream: "/v2/team/image/manifests/latest",
			path: "team/image/latest/manifest.json", url: "/v2/remote/team/image/manifests/latest",
			header: http.Header{"Content-Type": {"application/vnd.oci.image.manifest.v1+json"}},
		},
		{
			name: "RPM index", pt: repo.RPM, upstream: "/repodata/repomd.xml",
			path: "repodata/repomd.xml", url: item + "repodata/repomd.xml",
		},
		{
			name: "Helm index", pt: repo.Helm, upstream: "/index.yaml", path: "index.yaml",
			url:    "/artifactory/api/helm/remote/index.yaml",
			header: http.Header{"Content-Type": {"text/yaml"}},
		},
		{
			name: "Alpine index", pt: repo.Alpine, upstream: "/v3.20/main/x86_64/APKINDEX.tar.gz",
			path: "v3.20/main/x86_64/APKINDEX.tar.gz", url: item + "v3.20/main/x86_64/APKINDEX.tar.gz",
		},
		{
			name: "Debian index", pt: repo.Debian, upstream: "/dists/stable/main/binary-amd64/Packages",
			path: "dists/stable/main/binary-amd64/Packages", url: item + "dists/stable/main/binary-amd64/Packages",
		},
		{
			name: "opkg index", pt: repo.Opkg, upstream: "/feed/Packages", path: "feed/Packages",
			url: item + "feed/Packages",
		},
		{
			name: "CRAN index", pt: repo.Cran, upstream: "/src/contrib/PACKAGES",
			path: "src/contrib/PACKAGES", url: item + "src/contrib/PACKAGES",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := fillRefusedWorld(t, c.pt)
			w.Upstream.Set(c.upstream, fakeupstream.Resource{Body: []byte("upstream bytes"), Header: c.header})
			reason := "Rejected artifact download request: User viewer is not permitted to deploy '" +
				c.path + "' into 'remote-cache:" + c.path + "'."
			if rec := w.Request(http.MethodGet, c.url, "viewer", ""); rec.Code != http.StatusForbidden ||
				!strings.Contains(rec.Body.String(), reason) {
				t.Errorf("read alone: %d %s, want 403 %s", rec.Code, rec.Body, reason)
			}
			if c.pt != repo.Docker {
				// A registry client asks for a token first; its anonymous
				// answer is TestUnitRemoteErrorEnvelopes'.
				if rec := w.Request(http.MethodGet, c.url, "", ""); rec.Code != http.StatusUnauthorized ||
					rec.Header().Get("WWW-Authenticate") == "" {
					t.Errorf("anonymous: %d %s, want a challenge", rec.Code, rec.Body)
				}
			}
			if n := w.Upstream.Count(http.MethodGet, c.upstream); n != 0 {
				t.Errorf("a caller who may not fill the cache downloaded it %d times", n)
			}
			asked := len(w.Upstream.Requests())
			for _, hide := range []bool{false, true} {
				if err := w.Runtime.Store.Settings().
					Put(t.Context(), settings.SettingHideUnauthorizedResources, hide); err != nil {
					t.Fatal(err)
				}
				rec := w.Request(http.MethodGet, c.url, "denied", "")
				// The item route and the registry hide their refusal; a
				// package API keeps its 403.
				hidden := hide && (strings.HasPrefix(c.url, item) || c.pt == repo.Docker)
				if hidden != (rec.Code == http.StatusNotFound) ||
					!hidden && rec.Code != http.StatusForbidden ||
					strings.Contains(rec.Body.String(), "not permitted to deploy") {
					t.Errorf("without Read, hidden %t: %d %s", hide, rec.Code, rec.Body)
				}
			}
			if n := len(w.Upstream.Requests()); n != asked {
				t.Errorf("a caller without Read asked the upstream %d times", n-asked)
			}
		})
		t.Run(c.name+" the upstream lacks", func(t *testing.T) {
			w := fillRefusedWorld(t, c.pt)
			harness.WantStatus(t, w.Request(http.MethodGet, c.url, "viewer", ""), http.StatusNotFound)
		})
	}
}
