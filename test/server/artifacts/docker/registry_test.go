package docker_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	dockerhttp "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker/http"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// The registry's own routing is tested in
// internal/artifacts/ecosystem/docker/http; these rows and tests cover
// what the server adds: authentication in front of it, the version header
// on the middleware's answers, the mounting under both prefixes and the
// reverse proxy read (#220).

const (
	registryProbe = "GET /v2/"
	prefixProbe   = "GET /artifactory/api/docker/{repoKey}/v2/"
	registryToken = "GET /v2/token"
	prefixToken   = "GET /artifactory/api/docker/{repoKey}/v2/token"
	registryAuth  = "GET /artifactory/api/docker/{repoKey}/v2/auth"
	legacyAuth    = "GET /artifactory/api/docker/{repoKey}/v1/auth"
)

// The blob routes (#222), on the repository path; the router tests in
// internal/artifacts/ecosystem/docker/http cover the other addressing
// forms.
const (
	blobRoute    = "/v2/{repo}/{name}/blobs/{digest}"
	uploadsRoute = "/v2/{repo}/{name}/blobs/uploads/"
	uploadRoute  = "/v2/{repo}/{name}/blobs/uploads/{session}"
	headBlob     = "HEAD " + blobRoute
	getBlob      = "GET " + blobRoute
	deleteBlob   = "DELETE " + blobRoute
	startUpload  = "POST " + uploadsRoute
	appendUpload = "PATCH " + uploadRoute
	finishUpload = "PUT " + uploadRoute
	uploadStatus = "GET " + uploadRoute
	cancelUpload = "DELETE " + uploadRoute
)

// sha256Digest is the registry digest of s.
func sha256Digest(s string) string {
	return support.SHA256Digest(s)
}

// registryLayer is the blob the fixtures store, and chunk what the upload
// rows send.
var (
	registryLayer = support.RegistryLayer
	chunkDigest   = sha256Digest("abc")
)

// seedRegistryStatus gives the status fixture the Docker repository
// docker-blobs, admin-only like the rest, with registryLayer in the image
// app, and admin's upload sessions, one per row that needs one, as
// {upload-<row>} secrets.
func seedRegistryStatus(t *testing.T, db harness.Store, blobs blob.Store, secrets statusSecrets) {
	t.Helper()
	ctx := context.Background()
	c := *repo.Defaults(&repo.Config{Key: "docker-blobs", Class: repo.Local, PackageType: repo.Docker})
	if err := db.Repos().Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := (&item.Service{
		Store: db, Blobs: blobs, Formats: ecosystem.For,
	}).Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: c, Path: "app/v1/sha256__" + registryLayer[7:]},
		Body:   strings.NewReader("registry layer"),
	}); err != nil {
		t.Fatal(err)
	}
	uploads := &registry.Service{Store: db, Blobs: blobs, Formats: ecosystem.For}
	for _, row := range []string{"patch", "put", "mismatch", "get", "delete"} {
		id, err := uploads.Begin(ctx, registry.Owner{Repo: c, Name: "app", By: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		secrets["upload-"+row] = id
	}
}

// registryBlobStatusRows: reads need Read on the image and uploads Deploy,
// which only admin holds on docker-blobs; anonymous is always challenged.
// A session is its opener's, so the rows use admin's.
func registryBlobStatusRows() []statusCase {
	const (
		blobs   = "/v2/docker-blobs/app/blobs/"
		uploads = "/v2/docker-blobs/app/blobs/uploads/"
		nobody  = uploads + "00000000000000000000000000000000"
	)
	layer, other := blobs+registryLayer, blobs+sha256Digest("absent")
	return []statusCase{
		{headBlob, layer, "admin", "", 200},
		{headBlob, other, "admin", "", 404},
		{headBlob, layer, "user", "", 404},
		{headBlob, layer, "anonymous", "", 401},
		{headBlob, layer, "", "", 401},
		{getBlob, layer, "admin", "", 200},
		{getBlob, other, "admin", "", 404},
		{getBlob, blobs + "sha256:zz", "admin", "", 400},
		{getBlob, blobs + "sha512:" + strings.Repeat("a", 128), "admin", "", 404},
		{getBlob, layer, "user", "", 404},
		{getBlob, layer, "anonymous", "", 401},
		{getBlob, layer, "expired", "", 401},
		{deleteBlob, layer, "admin", "", 405},
		{deleteBlob, layer, "anonymous", "", 401},
		{startUpload, uploads, "admin", "", 202},
		{startUpload, uploads + "?digest=" + chunkDigest, "admin", "abc", 201},
		{startUpload, uploads + "?digest=" + chunkDigest, "admin", "xyz", 400},
		{startUpload, uploads + "?digest-algorithm=sha512", "admin", "", 400},
		{
			startUpload,
			uploads + "?mount=" + registryLayer + "&from=docker-blobs/app",
			"admin",
			"",
			201,
		},
		{
			startUpload,
			uploads + "?mount=" + registryLayer + "&from=docker-blobs/none",
			"admin",
			"",
			202,
		},
		{startUpload, uploads, "user", "", 403},
		{startUpload, uploads, "anonymous", "", 401},
		{startUpload, uploads, "", "", 401},
		{appendUpload, uploads + "{upload-patch}", "admin", "abc", 202},
		{appendUpload, nobody, "admin", "abc", 404},
		{appendUpload, uploads + "{upload-patch}", "user", "abc", 403},
		{appendUpload, uploads + "{upload-patch}", "anonymous", "abc", 401},
		{finishUpload, uploads + "{upload-put}?digest=" + chunkDigest, "admin", "abc", 201},
		{finishUpload, uploads + "{upload-mismatch}?digest=" + chunkDigest, "admin", "xyz", 400},
		{finishUpload, uploads + "{upload-get}", "admin", "", 400},
		{finishUpload, nobody + "?digest=" + chunkDigest, "admin", "", 404},
		{finishUpload, uploads + "{upload-get}?digest=" + chunkDigest, "user", "", 403},
		{uploadStatus, uploads + "{upload-get}", "admin", "", 204},
		{uploadStatus, nobody, "admin", "", 404},
		{uploadStatus, uploads + "{upload-get}", "user", "", 403},
		{uploadStatus, uploads + "{upload-get}", "forged", "", 401},
		{cancelUpload, uploads + "{upload-delete}", "admin", "", 204},
		{cancelUpload, uploads + "{upload-delete}", "admin", "", 404},
		{cancelUpload, uploads + "{upload-get}", "user", "", 403},
		{cancelUpload, uploads + "{upload-get}", "anonymous", "", 401},
	}
}

// The matrix's registry repositories: docker-a, which the principals hold
// as they hold libs-local, and docker-b, which only administrators read,
// as a mount's unreadable source.
const (
	dockerA = "docker-a"
	dockerB = "docker-b"
)

func matrixRegistryRepos() []repo.Config {
	return []repo.Config{
		{Key: dockerA, Class: repo.Local, PackageType: repo.Docker},
		{Key: dockerB, Class: repo.Local, PackageType: repo.Docker},
	}
}

// seedMatrixRegistry stores registryLayer in docker-a's image work/app and
// docker-b's image base.
func seedMatrixRegistry(t *testing.T, f *matrixFixture) {
	t.Helper()
	f.deploy(t, dockerA, "work/app/v1/sha256__"+registryLayer[7:], []byte("registry layer"))
	f.deploy(t, dockerB, "base/v1/sha256__"+registryLayer[7:], []byte("registry layer"))
}

// uploadSession seeds, for the principal named p, an upload session to
// docker-a's image work/{p} opened by its user, as the row's {upload}.
func uploadSession(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	ctx := context.Background()
	i := slices.IndexFunc(matrixPrincipals, func(q matrixPrincipal) bool { return q.name == p })
	c, err := f.db.Repos().Get(ctx, dockerA)
	if err != nil {
		t.Fatal(err)
	}
	id, err := (&registry.Service{
		Store: f.db, Blobs: f.items.Blobs, Formats: ecosystem.For,
	}).Begin(ctx, registry.Owner{
		Repo: c, Name: "work/" + p, By: matrixPrincipals[i].user,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.uploads[p] = id
}

// mountRule: a mount needs Deploy on the target, and links the blob (the
// row's ok) only for a caller that may read the source; any other caller
// gets a session, 202.
func mountRule(srcRepo, srcPath string) rule {
	return func(p matrixPrincipal) int {
		if !p.holds(dockerA, "work/", api.ActionWrite) {
			return refuse(p)
		}
		if !p.holds(srcRepo, srcPath, api.ActionRead) {
			return http.StatusAccepted
		}
		return 0
	}
}

// registryBlobMatrix: blob reads need Read on the image, uploads Deploy, and
// a mount Read on its source too (decision 0031). Anonymous is challenged
// whatever it holds. A blob delete is refused, 405, to anyone signed in.
func registryBlobMatrix() []matrixRow {
	const (
		layer   = "/v2/" + dockerA + "/work/app/blobs/"
		uploads = "/v2/" + dockerA + "/work/{p}/blobs/uploads/"
		session = uploads + "{upload}"
	)
	read, write := api.ActionRead, api.ActionWrite
	mount := uploads + "?mount=" + registryLayer + "&from="
	return []matrixRow{
		row(headBlob, layer+registryLayer, "", listed(holds(dockerA, "work/app/", read)), 200),
		row(getBlob, layer+registryLayer, "", listed(holds(dockerA, "work/app/", read)), 200),
		row(deleteBlob, layer+registryLayer, "", signedIn, 405),
		row(startUpload, uploads, "", holds(dockerA, "work/", write), 202),
		// From docker-a, which every caller that may deploy there also reads.
		row(startUpload, mount+dockerA+"/work/app", "", mountRule(dockerA, "work/app/"), 201),
		// From docker-b, which only administrators read.
		row(startUpload, mount+dockerB+"/base", "", mountRule(dockerB, "base/"), 201),
		row(appendUpload, session, "abc", holds(dockerA, "work/", write), 202).
			seeding(uploadSession),
		row(
			finishUpload,
			session+"?digest="+chunkDigest,
			"abc",
			holds(dockerA, "work/", write),
			201,
		).
			seeding(uploadSession),
		row(uploadStatus, session, "", holds(dockerA, "work/", write), 204).seeding(uploadSession),
		row(cancelUpload, session, "", holds(dockerA, "work/", write), 204).seeding(uploadSession),
	}
}

func registryStatusRows() []statusCase {
	const prefixed = "/artifactory/api/docker/libs-local/v2/"
	return []statusCase{
		{registryProbe, "/v2/", "admin", "", 200},
		{registryProbe, "/v2/", "user", "", 200},
		// Challenged even while anonymous access is on (decision 0031).
		{registryProbe, "/v2/", "anonymous", "", 401},
		{registryProbe, "/v2/", "", "", 401},
		{registryProbe, "/v2/", "expired", "", 401},
		{registryProbe, "/v2/", "forged", "", 401},
		{prefixProbe, prefixed, "admin", "", 200},
		{prefixProbe, prefixed, "anonymous", "", 401},
		{prefixProbe, prefixed, "", "", 401},
		// libs-local is a generic repository, which the registry does not
		// serve.
		{registryProbe, "/v2/libs-local/app/manifests/latest", "admin", "", 404},
		{registryProbe, "/v2/libs-local/app/manifests/latest", "anonymous", "", 401},
		// The token endpoint alone lets an anonymous caller through, for
		// its anonymous token (#221).
		{registryToken, "/v2/token", "admin", "", 200},
		{registryToken, "/v2/token?scope=repository:libs-local/app:pull", "user", "", 200},
		{registryToken, "/v2/token", "anonymous", "", 200},
		{registryToken, "/v2/token", "", "", 401},
		{registryToken, "/v2/token", "forged", "", 401},
		{prefixToken, "/artifactory/api/docker/null/v2/token", "admin", "", 200},
		{prefixToken, "/artifactory/api/docker/null/v2/token", "anonymous", "", 200},
		{prefixToken, "/artifactory/api/docker/null/v2/token", "", "", 401},
		{"POST /v2/token", "/v2/token", "admin", "", 405},
		{registryAuth, prefixed + "auth", "admin", "", 200},
		{registryAuth, prefixed + "auth", "anonymous", "", 401},
		{registryAuth, prefixed + "auth", "", "", 401},
		{legacyAuth, "/artifactory/api/docker/libs-local/v1/auth", "admin", "", 200},
		{legacyAuth, "/artifactory/api/docker/libs-local/v1/auth", "anonymous", "", 401},
		{legacyAuth, "/artifactory/api/docker/libs-local/v1/auth", "", "", 401},
	}
}

// registryMatrix: the probe answers any caller with credentials. An
// anonymous one is challenged even while anonymous access is on, and
// fetches an anonymous token instead (decision 0031), which any caller may;
// what a token grants follows from the caller's permissions (#221). The
// auth endpoints answer the caller's own credential, which anonymous has
// none of.
func registryMatrix() []matrixRow {
	const docker = "/artifactory/api/docker/libs-local/"
	return []matrixRow{
		at(registryProbe, "", signedIn, 200),
		row(prefixProbe, docker+"v2/", "", signedIn, 200),
		row(registryToken, "/v2/token?scope=repository:libs-local/app:pull", "", anyone, 200),
		row(prefixToken, docker+"v2/token?scope=repository:app:push", "", anyone, 200),
		row(registryAuth, docker+"v2/auth", "", signedIn, 200),
		row(legacyAuth, docker+"v1/auth", "", signedIn, 200),
	}
}

// A registry client learns it reached a v2 registry from the probe's
// header, on the 401 the authentication middleware writes as well as on
// the 200, and reads the challenge and the OCI envelope from the 401.
func TestAccRegistryProbeHeaders(t *testing.T) {
	h := statusFixture(t, false)
	for path, realm := range map[string]string{
		"/v2/": "null", "/artifactory/api/docker/any/v2/": "any",
	} {
		rec := do(t, h, http.MethodGet, path, nil, "")
		want := `Bearer realm="http://example.com/artifactory/api/docker/` + realm +
			`/v2/token",service="example.com"`
		if rec.Code != http.StatusUnauthorized ||
			rec.Header().Get(dockerhttp.APIVersionHeader) != "registry/2.0" ||
			rec.Header().Get("WWW-Authenticate") != want {
			t.Fatalf("%s: %d %v", path, rec.Code, rec.Header())
		}
		var body struct{ Errors []struct{ Code string } }
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil ||
			len(body.Errors) != 1 || body.Errors[0].Code != dockerhttp.CodeUnauthorized {
			t.Fatalf("%s: %s", path, rec.Body)
		}
		rec = do(t, h, http.MethodGet, path, basic("admin", "pw"), "")
		if rec.Code != http.StatusOK ||
			rec.Header().Get(dockerhttp.APIVersionHeader) != "registry/2.0" ||
			rec.Body.String() != "{}" {
			t.Fatalf("%s as admin: %d %v %s", path, rec.Code, rec.Header(), rec.Body)
		}
	}
	rec := do(t, h, http.MethodGet, "/artifactory/api/system/ping", nil, "")
	if rec.Header().Get(dockerhttp.APIVersionHeader) != "" {
		t.Fatal("a non-registry path carries the registry header")
	}
}

func TestAccReverseProxyConfiguration(t *testing.T) {
	cases := []struct {
		name string
		tune func(*Config)
		// as is the caller, admin when empty.
		as   string
		want map[string]any
	}{
		{
			"repository path, base URL from the request", nil, "",
			map[string]any{
				"key": "nginx", "webServerType": "NGINX", "artifactoryAppContext": "artifactory",
				"publicAppContext": "artifactory", "serverName": "example.com",
				"dockerReverseProxyMethod": "REPOPATHPREFIX",
			},
		},
		// A signed-in user who is no administrator reads the method and
		// the ports alone (getreverseproxyconfiguration.md, #403); this
		// server sets no port.
		{
			"method for a user",
			func(c *Config) { c.BaseURL, c.DockerSubdomainMatch = "https://reg.example.com", true },
			"user",
			map[string]any{"dockerReverseProxyMethod": "SUBDOMAIN"},
		},
		{
			"subdomains under the configured base URL",
			func(c *Config) { c.BaseURL, c.DockerSubdomainMatch = "https://Reg.Example.com:8443/artifactory", true },
			"",
			map[string]any{
				"key":                      "nginx",
				"webServerType":            "NGINX",
				"artifactoryAppContext":    "artifactory",
				"publicAppContext":         "artifactory",
				"serverName":               "reg.example.com",
				"serverNameExpression":     "*.reg.example.com",
				"dockerReverseProxyMethod": "SUBDOMAIN",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var tune []func(*Config)
			if c.tune != nil {
				tune = append(tune, c.tune)
			}
			h := statusFixture(t, false, tune...)
			as := c.as
			if as == "" {
				as = "admin"
			}
			rec := do(t, h, http.MethodGet, "/artifactory/api/system/configuration/webServer",
				basic(as, "pw"), "")
			if rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			var got map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(c.want, got); diff != "" {
				t.Fatal(diff)
			}
		})
	}
}

// The subdomain method reaches the registry through the server, with the
// repository taken from the host the proxy forwarded.
func TestAccRegistrySubdomainThroughServer(t *testing.T) {
	h := statusFixture(t, false, func(c *Config) {
		c.BaseURL, c.DockerSubdomainMatch = "https://reg.example.com", true
	})
	admin := basic("admin", "pw")
	if rec := do(t, h, http.MethodPut, "/artifactory/api/repositories/docker-local", jsonAs(admin),
		`{"rclass":"local","packageType":"docker"}`); rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	// On the repository's subdomain app is the image, which has no such
	// tag; on the parent it would be a repository, which does not exist.
	for host, want := range map[string]string{
		"docker-local.reg.example.com": dockerhttp.CodeManifestUnknown,
		"reg.example.com":              dockerhttp.CodeNameUnknown,
	} {
		headers := basic("admin", "pw")
		headers["X-Forwarded-Host"] = host
		rec := do(t, h, http.MethodGet, "/v2/app/manifests/latest", headers, "")
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s", host, rec.Code, rec.Body)
		}
	}
}

// The JFrog REST operations under /artifactory/api/docker/<repo>/v2/ that
// the generated server owns (parentManifests, promote, and _catalog and
// tags/list until the registry serves them) must still reach
// it: chi prefers their literal and parameter segments to the registry's
// catch-all. Every such operation in the spec is checked, so one added
// later is covered without editing this test.
func TestAccDockerOperationsReachTheGeneratedServer(t *testing.T) {
	mux, ok := testHandler().(chi.Routes)
	if !ok {
		t.Fatal("the handler is not a chi router")
	}
	param := regexp.MustCompile(`\{[^}]+\}`)
	seen := map[string]bool{}
	for path, item := range loadSpec(t, "artifactory.openapi.yaml").Paths.Map() {
		if !strings.HasPrefix(path, "/api/docker/") {
			continue
		}
		for method, op := range item.Operations() {
			if v, ok := op.Extensions["x-handwritten"]; ok && v == true {
				continue
			}
			concrete := "/artifactory" + param.ReplaceAllString(path, "x")
			if got := mux.Find(
				chi.NewRouteContext(),
				method,
				concrete,
			); got != "/artifactory"+path {
				t.Errorf("%s %s reaches %q, not the generated %s", method, concrete, got, path)
			}
			seen[op.OperationID] = true
		}
	}
	for _, id := range []string{"findParentManifestLists", "promoteDockerImage"} {
		if !seen[id] {
			t.Errorf("%s was not checked: %v", id, seen)
		}
	}
	// Over HTTP: the generated server's handler answers, in the Artifactory
	// envelope, without the registry's header or its anonymous challenge.
	h := statusFixture(t, true)
	want := `{"errors":[{"status":404,"message":"Repository 'nope' does not exist"}]}`
	for op, body := range map[string]string{
		"parentManifests": `{"dockerRepository":"app","tag":"v1"}`,
		"promote":         `{"targetRepo":"libs-b","dockerRepository":"app"}`,
	} {
		rec := do(t, h, http.MethodPost, "/artifactory/api/docker/nope/v2/"+op,
			map[string]string{"Content-Type": "application/json"}, body)
		if rec.Code != http.StatusNotFound ||
			rec.Header().Get(dockerhttp.APIVersionHeader) != "" {
			t.Fatalf("%s: %d %v %s", op, rec.Code, rec.Header(), rec.Body)
		}
		if diff := cmp.Diff(decode(t, want), decode(t, rec.Body.String())); diff != "" {
			t.Fatalf("%s: %s", op, diff)
		}
	}
}

// A layer pushed through the registry downloads as a file does, through
// the server's download: a repository with downloadRedirect answers a GET
// with a 302 to a signed URL while HEAD stays local, and a streamed
// download is counted (#222, decision 0029).
func TestAccRegistryBlobsDownloadAsFiles(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	for _, c := range []repo.Config{
		{Key: "docker-local", Class: repo.Local, PackageType: repo.Docker},
		{
			Key: "docker-redirect", Class: repo.Local, PackageType: repo.Docker,
			DownloadRedirect: repo.Flex(true),
		},
	} {
		if err := w.db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	digest := sha256Digest("layer")
	hexSum := digest[7:]
	for _, key := range []string{"docker-local", "docker-redirect"} {
		rec := w.do(http.MethodPost, "/v2/"+key+"/app/blobs/uploads/?digest="+digest, "admin",
			"layer")
		want := "https://reg.example/v2/" + key + "/app/blobs/" + digest
		if rec.Code != http.StatusCreated || rec.Header().Get("Location") != want {
			t.Fatalf("%s: %d %v %s", key, rec.Code, rec.Header(), rec.Body)
		}
	}
	rec := w.do(http.MethodGet, "/v2/docker-local/app/blobs/"+digest, "admin", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "layer" ||
		rec.Header().Get("X-Checksum-Sha256") != hexSum ||
		rec.Header().Get("Docker-Content-Digest") != digest {
		t.Fatalf("streamed: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	it := w.item("docker-local", false, "app/_uploads/sha256__"+hexSum)
	if stats, err := w.db.Items().Stats(ctx, it.ID); err != nil || stats.DownloadCount != 1 {
		t.Fatalf("stats %+v %v", stats, err)
	}
	rec = w.do(http.MethodGet, "/v2/docker-redirect/app/blobs/"+digest, "admin", "")
	if rec.Code != http.StatusFound ||
		!strings.HasPrefix(rec.Header().Get("Location"), "https://storage.example/"+hexSum) ||
		rec.Header().Get("Docker-Content-Digest") != digest {
		t.Fatalf("redirected: %d %v", rec.Code, rec.Header())
	}
	rec = w.do(http.MethodHead, "/v2/docker-redirect/app/blobs/"+digest, "admin", "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Length") != "5" {
		t.Fatalf("HEAD: %d %v", rec.Code, rec.Header())
	}
	// Uploads need Deploy on the image: deployer holds it on libs-local only.
	rec = w.do(http.MethodPost, "/v2/docker-local/app/blobs/uploads/", "deployer", "")
	if rec.Code != http.StatusForbidden ||
		rec.Header().Get(dockerhttp.APIVersionHeader) != "registry/2.0" {
		t.Fatalf("deployer: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

// Through the whole server, a pull the download policy refuses answers 404
// with the policy's message in Artifactory's envelope, an administrator's
// too, and keeps the registry's version header (RTFACT-27234).
func TestAccRegistryPullPolicyThroughServer(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	c := *repo.Defaults(&repo.Config{Key: "docker-local", Class: repo.Local, PackageType: repo.Docker})
	if err := w.db.Repos().Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	digest := sha256Digest("layer")
	target := "/v2/docker-local/app/blobs/" + digest
	if rec := w.do(http.MethodPost, "/v2/docker-local/app/blobs/uploads/?digest="+digest, "admin",
		"layer"); rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	on, excluded := true, "app/**"
	for _, tc := range []struct {
		patch func(*repo.Config)
		msg   string
	}{
		{
			func(c *repo.Config) { c.BlackedOut = &on },
			"The repository 'docker-local' is blacked out and cannot serve artifact " +
				"'docker-local:app/_uploads/sha256__" + digest[7:] + "'.",
		},
		{
			func(c *repo.Config) { c.BlackedOut, c.ExcludesPattern = nil, &excluded },
			"The repository 'docker-local' rejected the artifact 'docker-local:app/_uploads/" +
				"sha256__" + digest[7:] + "' due to its include/exclude pattern settings.",
		},
	} {
		tc.patch(&c)
		if err := w.db.Repos().Update(ctx, c); err != nil {
			t.Fatal(err)
		}
		rec := w.do(http.MethodGet, target, "admin", "")
		want := `{"errors":[{"message":"` + tc.msg + `","status":404}]}` + "\n"
		if rec.Code != http.StatusNotFound || rec.Body.String() != want ||
			rec.Header().Get(dockerhttp.APIVersionHeader) != "registry/2.0" {
			t.Fatalf("%d %v %s, want %s", rec.Code, rec.Header(), rec.Body, want)
		}
	}
}

// Through the whole server, a blacked-out repository refuses an image's
// tags list and referrers with the policy's 404 in Artifactory's envelope,
// naming the image as a blacked-out remote's refusal does. The read
// permission is checked first, and its answer names no blackout: a caller who
// may read no tag is told that the image is unknown, as 7.184.0 tells them
// whatever the repository's settings, and is refused its referrers with 403;
// an anonymous caller is challenged with 401.
func TestAccRegistryBlackedOutListings(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	c := *repo.Defaults(&repo.Config{Key: "docker-local", Class: repo.Local, PackageType: repo.Docker})
	if err := w.db.Repos().Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{registryConfig, "registry layer"} {
		wantStatus(t, w.do(http.MethodPost, "/v2/docker-local/app/blobs/uploads/?digest="+
			sha256Digest(b), "admin", b), http.StatusCreated)
	}
	body := registryManifest("listed")
	wantStatus(t, w.do(http.MethodPut, "/v2/docker-local/app/manifests/v1", "admin", body,
		"Content-Type", layout.MediaTypeOCIManifest), http.StatusCreated)
	targets := []string{
		"/v2/docker-local/app/tags/list",
		"/artifactory/api/docker/docker-local/v2/app/tags/list",
		"/v2/docker-local/app/referrers/" + sha256Digest(body),
	}
	for _, target := range targets {
		wantStatus(t, w.do(http.MethodGet, target, "reader", ""), http.StatusOK)
	}

	on := true
	c.BlackedOut = &on
	if err := w.db.Repos().Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	want := `{"errors":[{"message":"The repository 'docker-local' is blacked out and cannot ` +
		`serve artifact 'docker-local:app'.","status":404}]}` + "\n"
	for _, target := range targets {
		for _, as := range []string{"admin", "reader"} {
			rec := w.do(http.MethodGet, target, as, "")
			if rec.Code != http.StatusNotFound || rec.Body.String() != want ||
				rec.Header().Get(dockerhttp.APIVersionHeader) != "registry/2.0" {
				t.Fatalf("%s as %s: %d %v %s, want %s", target, as, rec.Code, rec.Header(),
					rec.Body, want)
			}
		}
		status, code := http.StatusNotFound, dockerhttp.CodeNameUnknown
		if strings.Contains(target, "/referrers/") {
			status, code = http.StatusForbidden, dockerhttp.CodeUnauthorized
		}
		rec := w.do(http.MethodGet, target, "user", "")
		wantStatus(t, rec, status)
		if body := rec.Body.String(); !strings.Contains(body, `"`+code+`"`) || strings.Contains(body, "blacked out") {
			t.Errorf("%s without Read: %s, want %s alone", target, body, code)
		}
		wantStatus(t, w.do(http.MethodGet, target, "", ""), http.StatusUnauthorized)
	}
}

// A manifest GET goes through the download redirect policy as a layer
// does, as 7.x redirects manifests at or above the minimum size
// (RTFACT-29705): the signed URL carries the manifest's media type, which
// the clients parse the body by, a HEAD stays local, and a manifest under
// the minimum streams. Neither answer counts as a download, as a streamed
// manifest never has.
func TestAccRegistryManifestsRedirect(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	c := repo.Config{
		Key: "docker-redirect", Class: repo.Local, PackageType: repo.Docker,
		DownloadRedirect: repo.Flex(true),
	}
	if err := w.db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	for _, blob := range []string{registryConfig, "registry layer"} {
		rec := w.do(http.MethodPost, "/v2/docker-redirect/app/blobs/uploads/?digest="+
			sha256Digest(blob), "admin", blob)
		wantStatus(t, rec, http.StatusCreated)
	}
	body := registryManifest("r")
	rec := w.do(http.MethodPut, "/v2/docker-redirect/app/manifests/v1", "admin", body,
		"Content-Type", layout.MediaTypeOCIManifest)
	wantStatus(t, rec, http.StatusCreated)
	const target = "/v2/docker-redirect/app/manifests/v1"
	rec = w.do(http.MethodGet, target, "admin", "")
	loc, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil ||
		!strings.HasPrefix(loc.String(), "https://storage.example/"+sha256Digest(body)[7:]) ||
		loc.Query().Get("type") != layout.MediaTypeOCIManifest ||
		rec.Header().Get("Content-Type") != "" ||
		rec.Header().Get("Docker-Content-Digest") != sha256Digest(body) {
		t.Fatalf("GET: %d %v", rec.Code, rec.Header())
	}
	rec = w.do(http.MethodHead, target, "admin", "")
	if rec.Code != http.StatusOK ||
		rec.Header().Get("Content-Type") != layout.MediaTypeOCIManifest ||
		rec.Header().Get("Docker-Content-Digest") != sha256Digest(body) {
		t.Fatalf("HEAD: %d %v", rec.Code, rec.Header())
	}
	it := w.item("docker-redirect", false, "app/v1/manifest.json")
	if stats, err := w.db.Items().Stats(ctx, it.ID); err != nil || stats.DownloadCount != 0 {
		t.Fatalf("stats %+v %v", stats, err)
	}
	w2 := newItemWorld(t, false, func(c *Config) { c.Redirect.MinSize = 1 << 20 })
	if err := w2.db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	for _, blob := range []string{registryConfig, "registry layer"} {
		w2.do(http.MethodPost, "/v2/docker-redirect/app/blobs/uploads/?digest="+
			sha256Digest(blob), "admin", blob)
	}
	wantStatus(t, w2.do(http.MethodPut, target, "admin", body,
		"Content-Type", layout.MediaTypeOCIManifest), http.StatusCreated)
	rec = w2.do(http.MethodGet, target, "admin", "")
	if rec.Code != http.StatusOK || rec.Body.String() != body {
		t.Fatalf("under the minimum: %d %v", rec.Code, rec.Header())
	}
}

// The manifest routes (#223), on the repository path.
const (
	manifestRoute = "/v2/{repo}/{name}/manifests/{reference}"
	headManifest  = "HEAD " + manifestRoute
	getManifest   = "GET " + manifestRoute
	putManifest   = "PUT " + manifestRoute
)

// registryConfig is the config of the images the fixtures push.
const registryConfig = support.RegistryConfig

// registryManifest is an OCI image manifest of registryConfig and
// registryLayer; note varies its digest. A row sends it with the prefix
// manifest:, which sets its Content-Type.
func registryManifest(note string) string {
	return support.RegistryManifest(note)
}

// manifestBody is a row body that sends body as an OCI image manifest.
func manifestBody(body string) string { return "manifest:" + body }

// contentTypeOf takes a row body's prefix off and returns the Content-Type
// it names: a manifest's, a form's, or JSON's.
func contentTypeOf(body string) (contentType, rest string) {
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

// pushImage stores registryConfig in the image name of c and pushes body
// to tag, as a client would after uploading its blobs; registryLayer must
// already be in the image.
func pushImage(
	t *testing.T,
	db harness.Store,
	blobs blob.Store,
	c repo.Config,
	name, tag, body string,
) {
	t.Helper()
	support.PushImage(t, db, blobs, c, name, tag, body)
}

// seedRegistryManifests pushes registryManifest("v1") to docker-blobs'
// image app as v1.
func seedRegistryManifests(t *testing.T, db harness.Store, blobs blob.Store) {
	t.Helper()
	c, err := db.Repos().Get(context.Background(), "docker-blobs")
	if err != nil {
		t.Fatal(err)
	}
	pushImage(t, db, blobs, c, "app", "v1", registryManifest("v1"))
}

// registryManifestStatusRows: pulls need Read on the image and pushes
// Deploy, which only admin holds on docker-blobs; anonymous is always
// challenged.
func registryManifestStatusRows() []statusCase {
	const base = "/v2/docker-blobs/app/manifests/"
	v1, digest := base+"v1", base+sha256Digest(registryManifest("v1"))
	push := manifestBody(registryManifest("v2"))
	return []statusCase{
		{headManifest, v1, "admin", "", 200},
		{headManifest, base + "v9", "admin", "", 404},
		{headManifest, v1, "user", "", 403},
		{headManifest, v1, "anonymous", "", 401},
		{getManifest, v1, "admin", "", 200},
		{getManifest, digest, "admin", "", 200},
		{headManifest, digest, "user", "", 404},
		{getManifest, digest, "user", "", 404},
		{getManifest, base + sha256Digest("absent"), "admin", "", 404},
		{getManifest, base + "sha256:totallywrong", "admin", "", 404},
		{getManifest, v1, "user", "", 403},
		{getManifest, v1, "anonymous", "", 401},
		{getManifest, v1, "", "", 401},
		{getManifest, v1, "expired", "", 401},
		{putManifest, base + "v2", "admin", push, 201},
		// The same push again changes nothing.
		{putManifest, base + "v2", "admin", push, 201},
		{putManifest, base + sha256Digest(registryManifest("v2")), "admin", push, 201},
		{putManifest, base + sha256Digest("other"), "admin", push, 400},
		{putManifest, base + "_uploads", "admin", push, 400},
		{putManifest, base + "v3", "admin", manifestBody("{}"), 400},
		{putManifest, base + "v3", "admin", `{"schemaVersion":2}`, 400},
		{
			putManifest,
			base + "v3",
			"admin",
			manifestBody(
				strings.Replace(registryManifest("v3"), registryLayer, sha256Digest("absent"), 1),
			),
			400,
		},
		{putManifest, base + "v3", "user", push, 403},
		{putManifest, base + "v3", "anonymous", push, 401},
		{putManifest, base + "v3", "", push, 401},
	}
}

// seedMatrixManifests pushes registryManifest("v1") to docker-a's image
// work/app as v1.
func seedMatrixManifests(t *testing.T, f *matrixFixture) {
	t.Helper()
	c, err := f.db.Repos().Get(context.Background(), dockerA)
	if err != nil {
		t.Fatal(err)
	}
	pushImage(t, f.db, f.items.Blobs, c, "work/app", "v1", registryManifest("v1"))
}

// registryManifestMatrix: pulls need Read on the image and pushes Read and Deploy;
// a push over a tag needs Delete too, the manifest it holds included (DV-035),
// and a digest the caller may not read is unknown. Anonymous
// is challenged whatever it holds.
func registryManifestMatrix() []matrixRow {
	const base = "/v2/" + dockerA + "/work/app/manifests/"
	read, write, del := api.ActionRead, api.ActionWrite, api.ActionDelete
	return []matrixRow{
		row(headManifest, base+"v1", "", holds(dockerA, "work/app/", read), 200),
		row(getManifest, base+sha256Digest(registryManifest("v1")), "",
			listed(holds(dockerA, "work/app/", read)), 200),
		// A new tag of the principal's own.
		row(putManifest, base+"{p}", manifestBody(registryManifest("v1")),
			holds(dockerA, "work/app/", read|write), 201),
		row(putManifest, base+"v1", manifestBody(registryManifest("v1")),
			holds(dockerA, "work/app/v1/", read|write|del), 201),
		row(putManifest, base+"v1", manifestBody(registryManifest("other")),
			holds(dockerA, "work/app/v1/", read|write|del), 201).alone(),
	}
}

// The token flow through the server (#221): a token from the realm opens
// the registry and nothing else, and an anonymous one works only while
// anonymous access does.
func TestAccRegistryTokenFlow(t *testing.T) {
	var db harness.Store
	h := statusFixture(t, true, func(c *Config) { db = c.Store })
	admin := basic("admin", "pw")
	if rec := do(t, h, http.MethodPut, "/artifactory/api/repositories/docker-local", jsonAs(admin),
		`{"rclass":"local","packageType":"docker"}`); rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	tokenFor := func(headers map[string]string) string {
		t.Helper()
		rec := do(
			t,
			h,
			http.MethodGet,
			"/v2/token?scope=repository:docker-local/app:pull,push&service=example.com",
			headers,
			"",
		)
		var body struct {
			Token     string `json:"token"`
			ExpiresIn int    `json:"expires_in"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil ||
			body.Token == "" || body.ExpiresIn != 3600 {
			t.Fatalf("token: %d %s", rec.Code, rec.Body)
		}
		return body.Token
	}
	tok := tokenFor(admin)
	for path, want := range map[string]int{
		"/v2/": http.StatusOK,
		"/artifactory/api/docker/docker-local/v2/": http.StatusOK,
		"/artifactory/api/repositories":            http.StatusUnauthorized,
		"/artifactory/api/system/ping":             http.StatusUnauthorized,
	} {
		if rec := do(t, h, http.MethodGet, path, bearerAuth(tok), ""); rec.Code != want {
			t.Errorf("%s with the registry token: %d %s", path, rec.Code, rec.Body)
		}
	}
	anon := tokenFor(nil)
	if rec := do(t, h, http.MethodGet, "/v2/", bearerAuth(anon), ""); rec.Code != http.StatusOK {
		t.Fatalf("anonymous token: %d %s", rec.Code, rec.Body)
	}
	if err := db.Settings().
		Put(context.Background(), settings.SettingAnonymousAccess, false); err != nil {
		t.Fatal(err)
	}
	rec := do(t, h, http.MethodGet, "/v2/", bearerAuth(anon), "")
	if rec.Code != http.StatusUnauthorized ||
		!strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer realm=") {
		t.Fatalf("anonymous token once anonymous access is off: %d %v", rec.Code, rec.Header())
	}
}

// The referrers route (#225), on the repository path.
const getReferrers = "GET /v2/{repo}/{name}/referrers/{digest}"

// registryReferrersStatusRows: the referrers of the manifest the fixture
// pushed, which nothing refers to, are an empty index; reading them needs
// Read on the image, which only admin holds on docker-blobs.
func registryReferrersStatusRows() []statusCase {
	const base = "/v2/docker-blobs/app/referrers/"
	of := base + sha256Digest(registryManifest("v1"))
	return []statusCase{
		{getReferrers, of, "admin", "", 200},
		{getReferrers, of + "?artifactType=application/vnd.example.sig", "admin", "", 200},
		{getReferrers, base + "sha256:totallywrong", "admin", "", 400},
		{getReferrers, of, "user", "", 403},
		{getReferrers, of, "anonymous", "", 401},
		{getReferrers, of, "", "", 401},
		{getReferrers, of, "expired", "", 401},
	}
}

// registryReferrersMatrix: the referrers API needs Read on the image;
// anonymous is challenged whatever it holds.
func registryReferrersMatrix() []matrixRow {
	const base = "/v2/" + dockerA + "/work/app/referrers/"
	return []matrixRow{
		row(getReferrers, base+sha256Digest(registryManifest("v1")), "",
			holds(dockerA, "work/app/", api.ActionRead), 200),
	}
}

// The tags list, catalog and delete routes (#226) on the repository path,
// the JFrog catalog and tags list the registry serves under the prefix,
// and the JFrog multi-architecture tag delete.
const (
	tagsRoute       = "GET /v2/{repo}/{name}/tags/list"
	catalogRoute    = "GET /v2/_catalog"
	repoCatalog     = "GET /v2/{repo}/_catalog"
	delManifest     = "DELETE " + manifestRoute
	jfrogCatalog    = "GET /artifactory/api/docker/{repo-key}/v2/_catalog"
	jfrogTags       = "GET /artifactory/api/docker/{repo-key}/v2/{imageName}/tags/list"
	multiArchDelete = "DELETE /artifactory/api/docker/{repoKey}/v2/delete"
	promoteRoute    = "POST /artifactory/api/docker/{repo-key}/v2/promote"
	parentsRoute    = "POST /artifactory/api/docker/{repo-key}/v2/parentManifests"
)

// seedRegistryDeletes pushes the tags the status rows delete or promote to
// docker-blobs' image app, each with a manifest of its own.
func seedRegistryDeletes(t *testing.T, db harness.Store, blobs blob.Store) {
	t.Helper()
	c, err := db.Repos().Get(context.Background(), "docker-blobs")
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"del-tag", "del-digest", "del-multi", "promo"} {
		pushImage(t, db, blobs, c, "app", tag, registryManifest(tag))
	}
}

// registryListingStatusRows: listings and deletes in docker-blobs, where
// only admin holds anything. A catalog leaves out what the caller cannot
// read rather than refusing, and the tags list of an image of which the
// caller may read no tag is unknown; anonymous is challenged on every registry
// path. The multi-architecture delete is a JFrog REST operation and
// answers as one.
func registryListingStatusRows() []statusCase {
	const (
		tags     = "/v2/docker-blobs/app/tags/list"
		base     = "/v2/docker-blobs/app/manifests/"
		prefixed = "/artifactory/api/docker/docker-blobs/v2/"
		multi    = prefixed + "delete"
		body     = `{"dockerRepository":"app","tag":"del-multi"}`
		promote  = prefixed + "promote"
		promo    = `{"targetRepo":"docker-blobs","dockerRepository":"app","tag":"promo",` +
			`"targetDockerRepository":"copied","copy":true}`
		parents      = prefixed + "parentManifests"
		promoParents = `{"dockerRepository":"app","tag":"promo"}`
	)
	return []statusCase{
		{tagsRoute, tags, "admin", "", 200},
		{tagsRoute, tags + "?n=0", "admin", "", 200},
		{tagsRoute, "/v2/docker-blobs/none/tags/list", "admin", "", 404},
		{tagsRoute, "/v2/libs-local/app/tags/list", "admin", "", 404},
		{tagsRoute, tags, "user", "", 404},
		{tagsRoute, tags, "anonymous", "", 401},
		{tagsRoute, tags, "", "", 401},
		{catalogRoute, "/v2/_catalog", "admin", "", 200},
		{catalogRoute, "/v2/_catalog?n=1", "admin", "", 200},
		{catalogRoute, "/v2/_catalog", "user", "", 200},
		{catalogRoute, "/v2/_catalog", "anonymous", "", 401},
		{catalogRoute, "/v2/_catalog", "", "", 401},
		{repoCatalog, "/v2/docker-blobs/_catalog", "admin", "", 200},
		{repoCatalog, "/v2/libs-local/_catalog", "admin", "", 404},
		{repoCatalog, "/v2/docker-blobs/_catalog", "user", "", 200},
		{repoCatalog, "/v2/docker-blobs/_catalog", "anonymous", "", 401},
		{jfrogCatalog, prefixed + "_catalog", "admin", "", 200},
		{jfrogCatalog, "/artifactory/api/docker/nope/v2/_catalog", "admin", "", 404},
		{jfrogCatalog, prefixed + "_catalog", "user", "", 200},
		{jfrogCatalog, prefixed + "_catalog", "", "", 401},
		{jfrogTags, prefixed + "app/tags/list", "admin", "", 200},
		{jfrogTags, prefixed + "app/tags/list", "user", "", 404},
		{jfrogTags, prefixed + "app/tags/list", "anonymous", "", 401},
		{delManifest, base + "del-tag", "user", "", 403},
		{delManifest, base + "del-tag", "anonymous", "", 401},
		{delManifest, base + "del-tag", "", "", 401},
		{delManifest, base + "del-tag", "admin", "", 202},
		{delManifest, base + "del-tag", "admin", "", 404},
		{delManifest, base + sha256Digest(registryManifest("del-digest")), "admin", "", 202},
		{delManifest, base + sha256Digest(registryManifest("del-digest")), "admin", "", 404},
		{delManifest, base + "sha256:totallywrong", "admin", "", 404},
		{delManifest, base + "_uploads", "admin", "", 404},
		{multiArchDelete, multi, "user", body, 403},
		{multiArchDelete, multi, "anonymous", body, 401},
		{multiArchDelete, multi, "", body, 401},
		{multiArchDelete, multi, "admin", `{"dockerRepository":"app"}`, 400},
		{multiArchDelete, multi, "admin", `{"dockerRepository":"App","tag":"x"}`, 400},
		{multiArchDelete, multi, "admin", `{"dockerRepository":"app","tag":"-x"}`, 400},
		{multiArchDelete, "/artifactory/api/docker/nope/v2/delete", "admin", body, 404},
		{multiArchDelete, "/artifactory/api/docker/libs-local/v2/delete", "admin", body, 404},
		{multiArchDelete, multi, "admin", body, 200},
		{multiArchDelete, multi, "admin", body, 404},
		{promoteRoute, promote, "user", promo, 403},
		{promoteRoute, promote, "anonymous", promo, 401},
		{promoteRoute, promote, "", promo, 401},
		{promoteRoute, promote, "admin", `{"dockerRepository":"app"}`, 400},
		{
			promoteRoute,
			promote,
			"admin",
			`{"targetRepo":"docker-blobs","dockerRepository":"App"}`,
			400,
		},
		{
			promoteRoute,
			promote,
			"admin",
			`{"targetRepo":"docker-blobs","dockerRepository":"app","targetTag":"x"}`,
			400,
		},
		{
			promoteRoute,
			promote,
			"admin",
			`{"targetRepo":"docker-blobs","dockerRepository":"app","tag":"-x"}`,
			400,
		},
		{
			promoteRoute,
			promote,
			"admin",
			`{"targetRepo":"libs-local","dockerRepository":"app","tag":"promo"}`,
			400,
		},
		{
			promoteRoute,
			promote,
			"admin",
			`{"targetRepo":"nope","dockerRepository":"app","tag":"promo"}`,
			404,
		},
		{promoteRoute, "/artifactory/api/docker/nope/v2/promote", "admin", promo, 404},
		{
			promoteRoute,
			promote,
			"admin",
			`{"targetRepo":"docker-blobs","dockerRepository":"app","tag":"absent"}`,
			404,
		},
		{
			promoteRoute,
			promote,
			"admin",
			`{"targetRepo":"docker-blobs","dockerRepository":"none"}`,
			404,
		},
		{
			promoteRoute,
			promote,
			"admin",
			`{"targetRepo":"docker-blobs","dockerRepository":"app","tag":"promo"}`,
			400,
		},
		{promoteRoute, promote, "admin", promo, 200},
		{promoteRoute, promote, "admin", promo, 200},
		{parentsRoute, parents, "user", promoParents, 403},
		{parentsRoute, parents, "anonymous", promoParents, 401},
		{parentsRoute, parents, "admin", `{"dockerRepository":"app"}`, 400},
		{parentsRoute, parents, "admin", `{"dockerRepository":"App","tag":"x"}`, 400},
		{parentsRoute, parents, "admin", `{"dockerRepository":"app","tag":"-x"}`, 400},
		{
			parentsRoute,
			"/artifactory/api/docker/nope/v2/parentManifests",
			"admin",
			promoParents,
			404,
		},
		{parentsRoute, parents, "admin", `{"dockerRepository":"app","tag":"absent"}`, 404},
		{parentsRoute, parents, "admin", promoParents, 200},
	}
}

// taggedFor pushes registryManifest("v1") to docker-a's image work/app as
// the tag t-<p>, the principal's own, for a row that deletes it.
func taggedFor(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	c, err := f.db.Repos().Get(context.Background(), dockerA)
	if err != nil {
		t.Fatal(err)
	}
	pushImage(t, f.db, f.items.Blobs, c, "work/app", "t-"+p, registryManifest("v1"))
}

// registryListingMatrix: a tags list needs Read on a tag of the image, which
// is unknown without it, and a delete Delete; a catalog answers any caller
// with credentials, leaving out what it cannot read. Anonymous is challenged on every registry path, and
// refused the multi-architecture delete as any JFrog operation refuses it.
// A digest delete removes every principal's tag of it, so each principal
// has a fixture of its own.
func registryListingMatrix() []matrixRow {
	const (
		tags     = "/v2/" + dockerA + "/work/app/tags/list"
		base     = "/v2/" + dockerA + "/work/app/manifests/"
		prefixed = "/artifactory/api/docker/" + dockerA + "/v2/"
	)
	read, del := api.ActionRead, api.ActionDelete
	return []matrixRow{
		row(tagsRoute, tags, "", listed(holds(dockerA, "work/app/", read)), 200),
		at(catalogRoute, "", signedIn, 200),
		row(repoCatalog, "/v2/"+dockerA+"/_catalog", "", signedIn, 200),
		row(jfrogCatalog, prefixed+"_catalog", "", signedIn, 200),
		row(jfrogTags, prefixed+"work/app/tags/list", "", listed(holds(dockerA, "work/app/", read)), 200),
		row(delManifest, base+"t-{p}", "", holds(dockerA, "work/app/", del), 202).
			seeding(taggedFor),
		row(delManifest, base+sha256Digest(registryManifest("v1")), "",
			holds(dockerA, "work/app/", del), 202).alone(),
		row(multiArchDelete, prefixed+"delete", `{"dockerRepository":"work/app","tag":"t-{p}"}`,
			holds(dockerA, "work/app/", del), 200).seeding(taggedFor),
		row(
			promoteRoute,
			prefixed+"promote",
			`{"targetRepo":"`+dockerA+`","dockerRepository":"work/app",`+
				`"tag":"t-{p}","targetDockerRepository":"work/promoted-{p}","copy":true}`,
			allOf(
				holds(dockerA, "work/app/", read),
				holds(dockerA, "work/promoted-{p}/", api.ActionWrite|api.ActionAnnotate),
			),
			200,
		).seeding(taggedFor),
		row(
			parentsRoute,
			prefixed+"parentManifests",
			`{"dockerRepository":"work/app","tag":"t-{p}"}`,
			holds(dockerA, "work/app/", read),
			200,
		).seeding(taggedFor),
	}
}

// listed is r for a tags list, which answers 404 where r forbids.
func listed(r rule) rule {
	return func(p matrixPrincipal) int {
		if s := r(p); s != http.StatusForbidden {
			return s
		}
		return http.StatusNotFound
	}
}

// allOf: a caller every rule allows; the first refusal answers.
func allOf(rules ...rule) rule {
	return func(p matrixPrincipal) int {
		for _, r := range rules {
			if s := r(p); s != 0 {
				return s
			}
		}
		return 0
	}
}

// A tags list and catalog answer in the registry's form: the tags of the
// image as the client named it, a page with a Link, and the images of
// every repository as <repo>/<image>.
func TestAccRegistryListings(t *testing.T) {
	h := statusFixture(t, false)
	admin := basic("admin", "pw")
	rec := do(t, h, http.MethodGet, "/v2/docker-blobs/app/tags/list?n=1", admin, "")
	if rec.Code != http.StatusOK ||
		rec.Header().
			Get("Link") !=
			`</v2/docker-blobs/app/tags/list?last=del-digest&n=1>; rel="next"` {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if diff := cmp.Diff(
		decode(t, `{"name":"docker-blobs/app","tags":["del-digest"]}`),
		decode(t, rec.Body.String()),
	); diff != "" {
		t.Fatal(diff)
	}
	for path, want := range map[string]string{
		"/v2/_catalog": `{"repositories":["docker-blobs/app"]}`,
		"/artifactory/api/docker/docker-blobs/v2/_catalog": `{"repositories":["app"]}`,
	} {
		rec := do(t, h, http.MethodGet, path, admin, "")
		if diff := cmp.Diff(decode(t, want), decode(t, rec.Body.String())); diff != "" {
			t.Errorf("%s: %s", path, diff)
		}
		if rec.Header().Get(dockerhttp.APIVersionHeader) != "registry/2.0" {
			t.Errorf("%s: %v", path, rec.Header())
		}
	}
}

// The multi-architecture delete resolves its repository as the registry
// does, refuses remote and virtual repositories, and answers in the
// Artifactory envelope with a sentence on success.
func TestAccMultiArchDelete(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	repos := map[string]repo.Config{}
	for _, c := range []repo.Config{
		{Key: "docker-local", Class: repo.Local, PackageType: repo.Docker},
		{
			Key: "docker-remote", Class: repo.Remote, PackageType: repo.Docker,
			URL: "https://registry.example",
		},
		{
			Key: "docker-virtual", Class: repo.Virtual, PackageType: repo.Docker,
			Repositories: []string{"docker-local"},
		},
	} {
		if err := w.db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
		repos[c.Key] = c
	}
	c, err := w.db.Repos().Get(ctx, "docker-local")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&item.Service{
		Store: w.db, Blobs: w.blobs, Formats: ecosystem.For,
	}).Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: c, Path: "app/v0/sha256__" + registryLayer[7:]},
		Body:   strings.NewReader("registry layer"),
	}); err != nil {
		t.Fatal(err)
	}
	pushImage(t, w.db, w.blobs, c, "app", "multi", registryManifest("multi"))
	const body = `{"dockerRepository":"app","tag":"multi"}`
	rec := w.do(http.MethodDelete, "/artifactory/api/docker/DOCKER-LOCAL/v2/delete", "admin", body,
		"Content-Type", "application/json")
	if rec.Code != http.StatusOK ||
		rec.Body.String() != "Deletion" ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") ||
		rec.Header().Get(dockerhttp.APIVersionHeader) != "" {
		t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	if rec := w.do(http.MethodGet, "/v2/docker-local/app/manifests/multi", "admin", ""); rec.Code !=
		http.StatusNotFound {
		t.Fatalf("still there: %d", rec.Code)
	}
	for key, want := range map[string]string{
		"docker-remote":  `{"errors":[{"status":405,"message":"docker-remote is a remote repository, which the registry does not serve yet"}]}`,
		"docker-virtual": `{"errors":[{"status":400,"message":"Unable to delete a manifest from a virtual repository"}]}`,
		"libs-local":     `{"errors":[{"status":404,"message":"Repository 'libs-local' does not exist"}]}`,
	} {
		rec := w.do(http.MethodDelete, "/artifactory/api/docker/"+key+"/v2/delete", "admin", body,
			"Content-Type", "application/json")
		if diff := cmp.Diff(decode(t, want), decode(t, rec.Body.String())); diff != "" {
			t.Errorf("%s: %d %s", key, rec.Code, diff)
		}
	}
	// A reserved name never reaches the folder it names.
	rec = w.do(http.MethodDelete, "/artifactory/api/docker/docker-local/v2/delete", "admin",
		`{"dockerRepository":"app","tag":"_uploads"}`, "Content-Type", "application/json")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("_uploads: %d %s", rec.Code, rec.Body)
	}
	w.item("docker-local", false, "app/_uploads")
}

// A multi-architecture delete by a caller whose patterns name the tag alone
// removes the tag, leaves its platforms' digest folders and answers 206, and
// with Delete on those removes them as well, as captured on JFrog 7.184.0
// (#2881), texts included. A platform's own tag stays.
func TestAccMultiArchDeleteWithoutThePlatforms(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := t.Context()
	c := *repo.Defaults(&repo.Config{Key: "images", Class: repo.Local, PackageType: repo.Docker})
	if err := w.db.Repos().Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	grant := func(name, include string) {
		t.Helper()
		if err := w.db.Permissions().Create(ctx, accesstest.Permission{
			Name: name, Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{
					"user": api.ActionRead | api.ActionWrite | api.ActionDelete,
				}},
				Targets: map[string]accesstest.Target{"images": {Include: []string{include}}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	platform := registryManifest("platform")
	pushRegistryBlobs(t, w, "images", "app")
	for _, p := range []struct{ tag, body, mediaType string }{
		{"own", platform, layout.MediaTypeOCIManifest},
		{"T1", indexOf(platform), layout.MediaTypeOCIIndex},
	} {
		putRegistryManifest(t, w, "images", "app", p.tag, p.body, p.mediaType)
	}
	remove := func() *httptest.ResponseRecorder {
		return w.do(http.MethodDelete, "/artifactory/api/docker/images/v2/delete", "user",
			`{"dockerRepository":"app","tag":"T1"}`, "Content-Type", "application/json")
	}
	folder := "/artifactory/api/storage/images/app/" + sha256Digest(platform)
	status := func(path string, want int) {
		t.Helper()
		if rec := w.do(http.MethodGet, path, "admin", ""); rec.Code != want {
			t.Fatalf("%s: %d, want %d: %s", path, rec.Code, want, rec.Body)
		}
	}

	grant("tags", "app/T*/**")
	rec := remove()
	if rec.Code != http.StatusPartialContent || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") ||
		rec.Body.String() != "Promotion executed successfully; however, there were not enough permissions "+
			"to delete all artifacts under 'images/app/T1'." {
		t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	status("/v2/images/app/manifests/T1", http.StatusNotFound)
	status(folder, http.StatusOK)

	putRegistryManifest(t, w, "images", "app", "T1", indexOf(platform), layout.MediaTypeOCIIndex)
	grant("digests", "app/sha256*/**")
	if rec := remove(); rec.Code != http.StatusOK || rec.Body.String() != "Deletion" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	status(folder, http.StatusNotFound)
	status("/v2/images/app/manifests/own", http.StatusOK)
}

// pushRegistryBlobs uploads what each registryManifest names to image.
func pushRegistryBlobs(t *testing.T, w *itemWorld, key, image string) {
	t.Helper()
	for _, b := range []string{registryConfig, "registry layer"} {
		wantStatus(t, w.do(http.MethodPost, "/v2/"+key+"/"+image+"/blobs/uploads/?digest="+sha256Digest(b),
			"admin", b), http.StatusCreated)
	}
}

func putRegistryManifest(t *testing.T, w *itemWorld, key, image, ref, body, mediaType string) {
	t.Helper()
	wantStatus(t, w.do(http.MethodPut, "/v2/"+key+"/"+image+"/manifests/"+ref, "admin", body,
		"Content-Type", mediaType), http.StatusCreated)
}

// A push and each delete that would need a digest folder which the item API
// filled with the last copy of another platform answer 409 and say how to
// get out, and the way they name works.
func TestAccMisplacedPlatformAnswers409(t *testing.T) {
	w := newItemWorld(t, false)
	c := *repo.Defaults(&repo.Config{Key: "images", Class: repo.Local, PackageType: repo.Docker})
	if err := w.db.Repos().Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	pushRegistryBlobs(t, w, "images", "app")
	x, y, z := registryManifest("x"), registryManifest("y"), registryManifest("z")
	for _, m := range []string{x, y, z} {
		putRegistryManifest(t, w, "images", "app", sha256Digest(m), m, layout.MediaTypeOCIManifest)
	}
	putRegistryManifest(t, w, "images", "app", "t", x, layout.MediaTypeOCIManifest)
	entry := func(m string) string {
		return fmt.Sprintf(`{"mediaType":%q,"digest":%q,"size":%d}`, layout.MediaTypeOCIManifest, sha256Digest(m), len(m))
	}
	both := `{"schemaVersion":2,"mediaType":"` + layout.MediaTypeOCIIndex + `","manifests":[` + entry(x) + `,` + entry(y) + `]}`
	putRegistryManifest(t, w, "images", "app", "v1", both, layout.MediaTypeOCIIndex)
	// The list as it was stored before pushes kept every platform by digest,
	// then x only in its tag, y in x's folder and z in y's.
	for _, step := range []struct {
		method, path string
		want         int
	}{
		{http.MethodDelete, "/artifactory/api/storage/images/app/v1/list.manifest.json?properties=artifactory.content-type", 204},
		{http.MethodDelete, "/artifactory/images/app/" + sha256Digest(x), 204},
		{http.MethodPost, "/artifactory/api/move/images/app/" + sha256Digest(y) + "?to=/images/app/" + sha256Digest(x), 200},
		{http.MethodPost, "/artifactory/api/move/images/app/" + sha256Digest(z) + "?to=/images/app/" + sha256Digest(y), 200},
	} {
		if rec := w.do(step.method, step.path, "admin", ""); rec.Code != step.want {
			t.Fatalf("%s %s: %d %s", step.method, step.path, rec.Code, rec.Body)
		}
	}
	tag := "/v2/images/app/manifests/t"
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"push": w.do(http.MethodPut, "/v2/images/app/manifests/v2", "admin", indexOf(x),
			"Content-Type", layout.MediaTypeOCIIndex),
		"delete": w.do(http.MethodDelete, tag, "admin", ""),
		"multi-architecture delete": w.do(http.MethodDelete, "/artifactory/api/docker/images/v2/delete", "admin",
			`{"dockerRepository":"app","tag":"t"}`, "Content-Type", "application/json"),
	} {
		if rec.Code != http.StatusConflict ||
			!strings.Contains(rec.Body.String(), "Push "+sha256Digest(y)+" to a new tag and try again.") ||
			name != "multi-architecture delete" && !strings.Contains(rec.Body.String(), `"code":"DENIED"`) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	putRegistryManifest(t, w, "images", "app", "out", y, layout.MediaTypeOCIManifest)
	wantStatus(t, w.do(http.MethodDelete, tag, "admin", ""), http.StatusAccepted)
	for _, m := range []string{x, y} {
		wantStatus(t, w.do(http.MethodGet, "/v2/images/app/manifests/"+sha256Digest(m), "admin", ""), http.StatusOK)
	}
}

// failingGetStore fails reading any item.
type failingGetStore struct{ harness.Store }

func (s failingGetStore) Items() port.ItemStore { return failingGets{s.Store.Items()} }

type failingGets struct{ port.ItemStore }

func (failingGets) Get(context.Context, string, bool, string) (model.Item, error) {
	return model.Item{}, errBoom
}

func TestAccMultiArchDeleteStoreFailures(t *testing.T) {
	const body = `{"dockerRepository":"app","tag":"v1"}`
	for name, tune := range map[string]func(*Config){
		"repository": func(c *Config) {
			c.Store = faultyStore{Store: c.Store.(*inmem.Store), fail: map[string]bool{"get": true}}
		},
		"items": func(c *Config) { c.Store = failingGetStore{c.Store} },
	} {
		t.Run(name, func(t *testing.T) {
			w := newItemWorld(t, false, tune)
			if err := w.db.Repos().Create(context.Background(), *repo.Defaults(&repo.Config{
				Key: "docker-local", Class: repo.Local, PackageType: repo.Docker,
			})); err != nil {
				t.Fatal(err)
			}
			rec := w.do(http.MethodDelete, "/artifactory/api/docker/docker-local/v2/delete",
				"admin", body, "Content-Type", "application/json")
			if rec.Code != http.StatusInternalServerError ||
				strings.Contains(rec.Body.String(), "boom") {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

// TestAccDockerAuthEntryKeepsThePasswordOut: the config.json entry a caller
// gets for its password carries the encrypted password, which logs in to
// the registry, and never the password (captured on JFrog 7.184.0).
func TestAccDockerAuthEntryKeepsThePasswordOut(t *testing.T) {
	h := statusFixture(t, false)
	for _, path := range []string{"v2/auth", "v1/auth"} {
		rec := do(t, h, http.MethodGet, "/artifactory/api/docker/libs-local/"+path, basic("admin", "pw"), "")
		var entries map[string]struct {
			Auth string `json:"auth"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil || rec.Code != http.StatusOK || len(entries) != 1 {
			t.Fatalf("%s: %d %s (%v)", path, rec.Code, rec.Body, err)
		}
		for _, e := range entries {
			raw, err := base64.StdEncoding.DecodeString(e.Auth)
			user, secret, _ := strings.Cut(string(raw), ":")
			if err != nil || user != "admin" || secret == "" || secret == "pw" {
				t.Fatalf("%s: the entry holds %q (%v)", path, raw, err)
			}
			if rec := do(t, h, http.MethodGet, "/v2/", basic(user, secret), ""); rec.Code != http.StatusOK {
				t.Fatalf("%s: the entry does not log in: %d %s", path, rec.Code, rec.Body)
			}
		}
	}
}

// A promotion is decided by the folders of the tags it takes: a caller who
// reads and deletes every file of the image but one tag's may promote the
// others, and is refused that tag, a promotion of every tag, and one that
// replaces that tag.
func TestAccPromotionAsksTheTagFolder(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := t.Context()
	c := *repo.Defaults(&repo.Config{Key: "images", Class: repo.Local, PackageType: repo.Docker})
	if err := w.db.Repos().Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, w.do(http.MethodPost, "/v2/images/app/blobs/uploads/?digest="+sha256Digest("registry layer"),
		"admin", "registry layer"), http.StatusCreated)
	for _, tag := range []string{"1.0", "2.0"} {
		pushImage(t, w.db, w.blobs, c, "app", tag, registryManifest(tag))
	}
	if err := w.db.Permissions().Create(ctx, accesstest.Permission{
		Name: "images", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{
				"user":     api.ActionRead | api.ActionAnnotate | api.ActionWrite | api.ActionDelete,
				"deployer": api.ActionRead | api.ActionWrite | api.ActionDelete,
			}},
			Targets: map[string]accesstest.Target{"images": {
				Include: []string{"app/**", "copied/**"}, Exclude: []string{"app/2.0/*"},
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	promote := func(tag, image, as string, copies bool) int {
		body := fmt.Sprintf(`{"targetRepo":"images","dockerRepository":"app","tag":%q,`+
			`"targetDockerRepository":%q,"targetTag":%q,"copy":%t}`, tag, image, as, copies)
		return w.do(http.MethodPost, "/artifactory/api/docker/images/v2/promote", "user", body,
			"Content-Type", "application/json").Code
	}
	for _, r := range []struct {
		tag, image, as string
		copies         bool
		want           int
	}{
		{"2.0", "copied", "2.0", true, http.StatusForbidden},
		{"2.0", "copied", "2.0", false, http.StatusForbidden},
		{"", "copied", "", true, http.StatusForbidden},
		{"1.0", "app", "2.0", true, http.StatusForbidden},
		{"1.0", "copied", "1.0", true, http.StatusOK},
		{"1.0", "copied", "moved", false, http.StatusOK},
		{"1.0", "copied", "1.0", true, http.StatusNotFound},
	} {
		if got := promote(r.tag, r.image, r.as, r.copies); got != r.want {
			t.Errorf("promote %q to %s:%s, copy %t: %d, want %d", r.tag, r.image, r.as, r.copies, got, r.want)
		}
	}
	// A promotion sets properties on what it lands, so it asks Annotate there.
	rec := w.do(http.MethodPost, "/artifactory/api/docker/images/v2/promote", "deployer",
		`{"targetRepo":"images","dockerRepository":"app","tag":"2.0","targetDockerRepository":"copied","copy":true}`,
		"Content-Type", "application/json")
	if want := "User doesn't have permissions to annotate/write in 'copied/2.0'. Promotion aborted"; rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), want) {
		t.Errorf("without Annotate on the target: %d %s, want %s", rec.Code, rec.Body, want)
	}
	// Without a tag in the request no refusal names one: the source's rights
	// on every tag are asked before Annotate on any target.
	pushImage(t, w.db, w.blobs, c, "app", "1.1", registryManifest("1.1"))
	rec = w.do(http.MethodPost, "/artifactory/api/docker/images/v2/promote", "deployer",
		`{"targetRepo":"images","dockerRepository":"app","targetDockerRepository":"copied","copy":true}`,
		"Content-Type", "application/json")
	if body := rec.Body.String(); rec.Code != http.StatusForbidden || strings.Contains(body, "1.1") ||
		strings.Contains(body, "2.0") || strings.Contains(body, "annotate") {
		t.Errorf("every tag, one unreadable: %d %s", rec.Code, body)
	}
	if w.item("images", false, "app/2.0/manifest.json").Name == "" {
		t.Error("the refused tag is gone")
	}
}
