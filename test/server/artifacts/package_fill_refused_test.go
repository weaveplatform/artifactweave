package artifacts_test

import (
	"errors"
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
	switch pt {
	case repo.PyPI:
		w.Repo.PyPIRegistryURL = w.Upstream.URL
	case repo.NuGet:
		w.Repo.V3FeedURL = w.Upstream.URL + "/v3/index.json"
	case repo.Bower:
		// Another Artifactory's Bower repository, rather than Git and a registry.
		w.Repo.VCSGitProvider = repo.ArtifactoryVCS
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
// captured on JFrog 7.184.0, and keep nothing. The upstream is asked about the
// file alone, with a HEAD, or for a registry with one GET whose body is closed
// unread. A caller without Read learns nothing of it, and a file the upstream
// lacks stays 404.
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
		{
			name: "Maven metadata", pt: repo.Maven, upstream: "/org/example/lib/maven-metadata.xml",
			path: "org/example/lib/maven-metadata.xml", url: item + "org/example/lib/maven-metadata.xml",
		},
		{
			name: "Maven POM", pt: repo.Maven, upstream: "/org/example/lib/1.0/lib-1.0.pom",
			path: "org/example/lib/1.0/lib-1.0.pom", url: item + "org/example/lib/1.0/lib-1.0.pom",
		},
		{
			name: "Maven JAR", pt: repo.Maven, upstream: "/org/example/lib/1.0/lib-1.0.jar",
			path: "org/example/lib/1.0/lib-1.0.jar", url: item + "org/example/lib/1.0/lib-1.0.jar",
		},
		{
			name: "Cargo index", pt: repo.Cargo, upstream: "/he/ll/hello", path: "index/he/ll/hello",
			url: "/artifactory/api/cargo/remote/index/he/ll/hello",
		},
		{
			name: "crate", pt: repo.Cargo, upstream: "/config.json", path: "crates/hello/hello-1.0.0.crate",
			url: "/artifactory/api/cargo/remote/api/v1/crates/hello/1.0.0/download",
		},
		{
			name: "NuGet package", pt: repo.NuGet, upstream: "/v3/index.json", path: "left/1.0.0/left.1.0.0.nupkg",
			url:    "/artifactory/api/nuget/v3/remote/flatcontainer/left/1.0.0/left.1.0.0.nupkg",
			header: http.Header{"Content-Type": {"application/json"}},
		},
		{
			name: "Conda package", pt: repo.Conda, upstream: "/noarch/repodata.json",
			path: "noarch/hello-1.0-0.conda", url: "/artifactory/api/conda/remote/noarch/hello-1.0-0.conda",
			header: http.Header{"Content-Type": {"application/json"}},
		},
		{
			name: "Bower archive", pt: repo.Bower, upstream: "/refs/remote/hello",
			path: "hello/1.0.0/bower-archive.tar.gz",
			url:  "/artifactory/api/bower/remote/binaries/remote/hello.git/v1.0.0",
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
			// The registry transport sends a GET for every exchange
			// (docker.RegistryContent), the one that only asks about the file
			// too, so one GET is that exchange and a second is a download.
			gets := 0
			if c.pt == repo.Docker {
				gets = 1
			}
			if n := w.Upstream.Count(http.MethodGet, c.upstream); n != gets {
				t.Errorf("a caller who may not fill the cache sent the upstream %d GETs, want %d: %v",
					n, gets, w.Upstream.Requests())
			}
			if _, err := w.Runtime.Store.Items().Get(t.Context(), "remote", true, c.path); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("a caller who may not fill the cache left the file in it: %v", err)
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

// TestAccPackageDocumentMissedWithoutCacheRight (#2878): a document that the
// upstream holds and the cache does not is 404 to a caller with Read alone,
// and names no right, where JFrog 7.184.0 answers so: NuGet's service index
// and registration, and Conda's repodata.json. The Bower package document and
// tag list follow them [I]. NuGet's documents challenge an anonymous caller
// [I], since its client sends credentials only after a 401.
func TestAccPackageDocumentMissedWithoutCacheRight(t *testing.T) {
	jsonType := http.Header{"Content-Type": {"application/json"}}
	for _, c := range []struct {
		name          string
		pt            repo.PackageType
		url, upstream string
		header        http.Header
	}{
		{
			name: "NuGet service index", pt: repo.NuGet, upstream: "/v3/index.json",
			url: "/artifactory/api/nuget/v3/remote/index.json", header: jsonType,
		},
		{
			name: "NuGet registration", pt: repo.NuGet, upstream: "/v3/index.json",
			url: "/artifactory/api/nuget/v3/remote/registration/left/index.json", header: jsonType,
		},
		{
			name: "Conda repodata", pt: repo.Conda, upstream: "/noarch/repodata.json",
			url: "/artifactory/api/conda/remote/noarch/repodata.json", header: jsonType,
		},
		{
			name: "Bower package", pt: repo.Bower, upstream: "/refs/remote/hello",
			url: "/artifactory/api/bower/remote/packages/hello",
		},
		{
			name: "Bower tags", pt: repo.Bower, upstream: "/refs/remote/hello",
			url: "/artifactory/api/bower/remote/refs/remote/hello",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := fillRefusedWorld(t, c.pt)
			w.Upstream.Set(c.upstream, fakeupstream.Resource{Body: []byte("upstream bytes"), Header: c.header})
			rec := w.Request(http.MethodGet, c.url, "viewer", "")
			if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "not permitted to deploy") {
				t.Errorf("read alone: %d %s, want a plain 404", rec.Code, rec.Body)
			}
			// The upstream was asked, so the 404 is the refusal's.
			if w.Upstream.Count(http.MethodHead, c.upstream) == 0 ||
				w.Upstream.Count(http.MethodGet, c.upstream) != 0 {
				t.Errorf("upstream requests: %v, want a HEAD and no GET", w.Upstream.Requests())
			}
			anonymous := http.StatusNotFound
			if c.pt == repo.NuGet {
				anonymous = http.StatusUnauthorized
			}
			rec = w.Request(http.MethodGet, c.url, "", "")
			if rec.Code != anonymous ||
				(rec.Header().Get("WWW-Authenticate") != "") != (anonymous == http.StatusUnauthorized) {
				t.Errorf("anonymous: %d %v %s, want %d", rec.Code, rec.Header(), rec.Body, anonymous)
			}
			harness.WantStatus(t, w.Request(http.MethodGet, c.url, "denied", ""), http.StatusForbidden)
		})
	}
}

// TestAccNuGetRegistrationRefusedBehindACachedIndex (#2878): with the service
// index in the cache, the registration is what a caller with Read alone may
// not fetch. It is still 404 on its own, and the package found through it
// still answers 403 naming the package.
func TestAccNuGetRegistrationRefusedBehindACachedIndex(t *testing.T) {
	w := fillRefusedWorld(t, repo.NuGet)
	header := http.Header{"Content-Type": {"application/json"}}
	w.Upstream.Set("/v3/index.json", fakeupstream.Resource{Header: header, Body: []byte(
		`{"version":"3.0.0","resources":[{"@id":"` + w.Upstream.URL +
			`/v3/registration/","@type":"RegistrationsBaseUrl/3.6.0"}]}`,
	)})
	const registration = "/v3/registration/left/index.json"
	w.Upstream.Set(registration, fakeupstream.Resource{Header: header, Body: []byte("{}")})
	const base = "/artifactory/api/nuget/v3/remote/"
	harness.WantStatus(t, w.Request(http.MethodGet, base+"index.json", "reader", ""), http.StatusOK)
	harness.WantStatus(t, w.Request(http.MethodGet, base+"index.json", "viewer", ""), http.StatusOK)
	rec := w.Request(http.MethodGet, base+"registration-semver2/left/index.json", "viewer", "")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "not permitted to deploy") {
		t.Errorf("registration: %d %s, want a plain 404", rec.Code, rec.Body)
	}
	rec = w.Request(http.MethodGet, base+"registration-semver2/left/index.json", "", "")
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("anonymous registration: %d %s, want a challenge", rec.Code, rec.Body)
	}
	const path = "left/1.0.0/left.1.0.0.nupkg"
	rec = w.Request(http.MethodGet, base+"flatcontainer/"+path, "viewer", "")
	if rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "deploy '"+path+"' into 'remote-cache:"+path+"'.") {
		t.Errorf("package: %d %s, want 403 naming it", rec.Code, rec.Body)
	}
	if w.Upstream.Count(http.MethodHead, registration) == 0 ||
		w.Upstream.Count(http.MethodGet, registration) != 0 {
		t.Errorf("upstream requests: %v, want a HEAD of the registration and no GET", w.Upstream.Requests())
	}
}

// TestAccCargoConfigServedWithoutCacheRight (#2878): a Cargo remote's
// config.json is this server's own document, so a caller who may not fill the
// cache gets it, as on JFrog 7.184.0. An upstream without one is still 404.
func TestAccCargoConfigServedWithoutCacheRight(t *testing.T) {
	const url = "/artifactory/api/cargo/remote/index/config.json"
	w := fillRefusedWorld(t, repo.Cargo)
	w.Upstream.Set("/config.json", fakeupstream.Resource{Body: []byte(`{"dl":"` + w.Upstream.URL + `/dl"}`)})
	rec := w.Request(http.MethodGet, url, "viewer", "")
	if rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "/artifactory/api/cargo/remote/api/v1/crates") {
		t.Errorf("read alone: %d %s, want this server's config.json", rec.Code, rec.Body)
	}
	if n := w.Upstream.Count(http.MethodGet, "/config.json"); n != 0 {
		t.Errorf("a caller who may not fill the cache downloaded it %d times", n)
	}
	harness.WantStatus(t, w.Request(http.MethodGet, url, "denied", ""), http.StatusForbidden)
	harness.WantStatus(t, fillRefusedWorld(t, repo.Cargo).Request(http.MethodGet, url, "viewer", ""), http.StatusNotFound)
}
