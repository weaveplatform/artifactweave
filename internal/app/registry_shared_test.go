package app

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// Shared OCI fixture data is used by the checksum and Helm OCI assertions.
func sha256Digest(body string) string { return support.SHA256Digest(body) }

const registryConfig = support.RegistryConfig

var registryLayer = support.RegistryLayer

func registryManifest(note string) string { return support.RegistryManifest(note) }

func webServerStatusRows() []statusCase {
	const route = "GET /artifactory/api/system/configuration/webServer"
	const path = "/artifactory/api/system/configuration/webServer"
	return []statusCase{
		{route, path, "admin", "", 200},
		{route, path, "user", "", 200},
		{route, path, "anonymous", "", 401},
		{route, path, "", "", 401},
		{"POST " + path, path, "admin", webServerFixture, 200},
		{"POST " + path, path, "admin", `{"webServerType":"NGINX","publicAppContext":"artifactory"}`, 400},
		{"POST " + path, path, "user", webServerFixture, 403},
		{"POST " + path, path, "anonymous", webServerFixture, 401},
		{snippet, snippetPath, "admin", "", 200},
		{snippet, snippetPath, "user", "", 403},
		{snippet, snippetPath, "", "", 401},
		{baseURL, baseURLPath, "admin", "https://reg.example.com", 200},
		{baseURL, baseURLPath, "admin", "ftp://reg.example.com", 400},
		{baseURL, baseURLPath, "admin", "", 200},
		{baseURL, baseURLPath, "user", "https://reg.example.com", 403},
		{baseURL, baseURLPath, "", "https://reg.example.com", 401},
	}
}

// webServerFixture is a complete NGINX reverse proxy, as the
// platform_reverse_proxy resource sends one.
const webServerFixture = `{"key":"nginx","webServerType":"NGINX","artifactoryAppContext":"artifactory",` +
	`"publicAppContext":"artifactory","serverName":"reg.example.com","artifactoryServerName":"localhost",` +
	`"dockerReverseProxyMethod":"SUBDOMAIN","useHttp":true,"useHttps":false,"httpPort":80,"httpsPort":443}`

const (
	snippet     = "GET /artifactory/api/system/configuration/reverseProxy/nginx"
	snippetPath = "/artifactory/api/system/configuration/reverseProxy/nginx"
	baseURL     = "PUT /artifactory/api/system/configuration/baseUrl"
	baseURLPath = "/artifactory/api/system/configuration/baseUrl"
)

func webServerMatrixRows() []matrixRow {
	return []matrixRow{
		at("GET /artifactory/api/system/configuration/webServer", "", signedIn, 200),
		at("POST /artifactory/api/system/configuration/webServer", webServerFixture, administrators, 200),
		// A blank body clears urlBase, which leaves the other rows' links as
		// they were.
		at(baseURL, "", administrators, 200),
		at(snippet, "", administrators, 200).seeding(storedReverseProxy),
	}
}

// storedReverseProxy stores the settings the snippet renders, as POST
// webServer would.
func storedReverseProxy(t *testing.T, f *matrixFixture, _ string) {
	t.Helper()
	if err := f.db.Configs().Put(context.Background(), configdoc.ConfigDocument{
		Kind: configdoc.ConfigReverseProxy, Key: "current", Enabled: true,
		Document: []byte(`{"key":"nginx","webServerType":"NGINX","publicAppContext":"artifactory",` +
			`"serverName":"reg.example.com","artifactoryServerName":"localhost"}`),
	}); err != nil {
		t.Fatal(err)
	}
}

func allOf(rules ...rule) rule {
	return func(p matrixPrincipal) int {
		for _, r := range rules {
			if status := r(p); status != 0 {
				return status
			}
		}
		return 0
	}
}

// contentTypeOf decodes a route table's body prefix for all formats.
func contentTypeOf(body string) (contentType, rest string) {
	if b, ok := strings.CutPrefix(body, "text/plain:"); ok {
		return "text/plain", b
	}
	if b, ok := strings.CutPrefix(body, "multipart:"); ok {
		boundary, form, _ := strings.Cut(b, "\n")
		return "multipart/form-data; boundary=" + boundary, form
	}
	if b, ok := strings.CutPrefix(body, "manifest:"); ok {
		return layout.MediaTypeOCIManifest, b
	}
	if b, ok := strings.CutPrefix(body, "form:"); ok {
		return "application/x-www-form-urlencoded", b
	}
	return "application/json", body
}

// A server with an authenticator builds its registry to refuse a request
// that reaches it without a permission decider, so a principal stored
// without one never acts unchecked; a server built without authentication
// lets the same request through to the lookup, which finds no image.
func TestAccRegistryRefusesWithoutDeciderBehindAuthentication(t *testing.T) {
	db := inmem.New()
	c := repo.Config{Key: "docker-local", Class: repo.Local, PackageType: repo.Docker}
	if err := db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		auth   *authn.Authenticator
		status int
	}{
		"with an authenticator": {a, http.StatusUnauthorized},
		"without one":           {nil, http.StatusNotFound},
	} {
		// Bound as NewRouter binds it, since the registry reads the access
		// module.
		cfg := withAccess(RouterConfig{Store: db, Auth: tc.auth})
		r := chi.NewRouter()
		newRegistry(cfg, newKit(cfg)).Register(r)
		rec := do(t, r, http.MethodGet, "/v2/docker-local/app/tags/list", nil, "")
		if rec.Code != tc.status {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, tc.status)
		}
	}
}

// Content type normalization is middleware shared by generated routes and
// registry routes, so this assertion stays in the root server package.
func TestAccRegistryKeepsContentType(t *testing.T) {
	const manifest = "application/vnd.oci.image.manifest.v1+json"
	for path, want := range map[string]string{
		"/v2/r/app/manifests/v1":                        manifest,
		"/artifactory/api/docker/r/v2/app/manifests/v1": manifest,
		"/artifactory/api/repositories/r":               "application/json",
	} {
		var got string
		h := middleware.NormalizeContentType(
			keepContentType,
		)(
			http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = r.Header.Get("Content-Type")
			}),
		)
		do(t, h, http.MethodPut, path, map[string]string{"Content-Type": manifest}, "{}")
		if got != want {
			t.Errorf("%s: Content-Type %q, want %q", path, got, want)
		}
	}
}
