package artifacts_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// projectSourceWorld is two projects, alpha owning the shared repositories
// and beta owning the project-scoped remotes that read them, over an
// application runtime whose router project-scoped remotes read through.
// bob reads beta's remotes only: he holds no permission on alpha's
// repositories.
type projectSourceWorld struct {
	t        *testing.T
	h        *projectRouter
	upstream *fakeupstream.Server
	store    harness.Store
}

type projectRouter struct {
	serve func(method, path, user, body string) (int, string)
	h     http.Handler
}

func newProjectSourceWorld(t *testing.T) *projectSourceWorld {
	t.Helper()
	return newProjectSourceWorldOn(t, "sqlite")
}

func newProjectSourceWorldOn(t *testing.T, backend string) *projectSourceWorld {
	t.Helper()
	rt := harness.App(t, func(cfg *config.Config) {
		cfg.Bootstrap.AdminPassword = "pw"
		if backend == "postgres" {
			cfg.Database.Driver = backend
			cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
		}
	})
	up := fakeupstream.New(t, fakeupstream.Options{})
	for _, name := range []string{"bob", "carol", "alice"} {
		if err := rt.Store.Users().Create(t.Context(), accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
	}
	// bob reads and fills beta's remotes; carol only reads them.
	if err := rt.Store.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "beta-remotes", Resources: map[api.ResourceType]accesstest.Resource{
			api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{
					"bob": api.ActionRead | api.ActionWrite, "carol": api.ActionRead,
				}},
				Targets: map[string]accesstest.Target{"beta-generic": {}, "beta-remote": {}, "beta-docker": {}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	projectSourceReaders(t, rt.Store)
	h := harness.Router(harness.Config{
		Store: rt.Store, Blobs: rt.Blobs, Work: rt.Work, Auth: rt.Auth, Tokens: rt.Tokens, Keys: rt.Keys,
		RemoteSources: rt.Artifacts.RemoteSources(), RegistrySources: rt.Artifacts.RegistrySources(),
		RemoteHTTP:   rt.Artifacts.RemoteHTTP(),
		VirtualCache: rt.Artifacts.VirtualCache(), Logger: slog.New(slog.DiscardHandler),
	})
	rt.Artifacts.SetProjectSourceHandler(h)
	w := &projectSourceWorld{t: t, upstream: up, store: rt.Store, h: &projectRouter{serve: func(method, path, user, body string) (int, string) {
		headers := map[string]string{"Content-Type": "application/json"}
		if user != "" {
			headers = support.Basic(user, "pw")
			headers["Content-Type"] = "application/json"
		}
		rec := support.Do(t, h, method, path, headers, body)
		return rec.Code, rec.Body.String()
	}, h: h}}
	for _, key := range []string{"alpha", "beta"} {
		w.want("POST", "/access/api/v1/projects", "admin", `{"project_key":"`+key+`","display_name":"Project `+key+`"}`, 201)
	}
	return w
}

func (w *projectSourceWorld) want(method, path, user, body string, status int) string {
	w.t.Helper()
	got, out := w.h.serve(method, path, user, body)
	if got != status {
		w.t.Fatalf("%s %s as %q: %d %s, want %d", method, path, user, got, out, status)
	}
	return out
}

func (w *projectSourceWorld) object(method, path, user, body string, status int) map[string]any {
	w.t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(w.want(method, path, user, body, status)), &out); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *projectSourceWorld) share(key, mode string) {
	w.t.Helper()
	w.want("PUT", "/access/api/v1/projects/_/share/repositories/"+key+"/beta?mode="+mode, "admin", "", 204)
}

func (w *projectSourceWorld) unshare(key string) {
	w.t.Helper()
	w.want("DELETE", "/access/api/v1/projects/_/share/repositories/"+key+"/beta", "admin", "", 204)
}

// detach takes each of repos out of its project, as a project's deletion asks
// for first.
func (w *projectSourceWorld) detach(repos ...string) {
	w.t.Helper()
	for _, key := range repos {
		w.want("DELETE", "/access/api/v1/projects/_/attach/repositories/"+key, "admin", "", 204)
	}
}

const scopedGeneric = `{"rclass":"remote","packageType":"generic","projectKey":"beta","projectScopedReadUpstream":true,` +
	`"upstreamRepoKey":"alpha-generic","url":"https://example.invalid/","username":"u","password":"p"}`

// TestAccProjectScopedRemoteReadsThroughTheShare holds #487's matrix for a
// local producer: discovery, the remote's fields and their conversion, the
// read through the share as the caller, revocation while warm, and the
// source deleted and created again.
func TestAccProjectScopedRemoteReadsThroughTheShare(t *testing.T) {
	w := newProjectSourceWorld(t)
	w.want("PUT", "/artifactory/api/repositories/alpha-generic", "admin",
		`{"rclass":"local","packageType":"generic","projectKey":"alpha"}`, 200)
	w.want("PUT", "/artifactory/alpha-generic/dir/file.txt", "admin", "shared bytes", 201)

	// Not shared yet: nothing is connectable, and a remote cannot connect.
	if got := w.object("GET", "/artifactory/api/admin/projects/beta/connectableRepos", "admin", "", 200); len(got["repos"].([]any)) != 0 {
		t.Fatalf("connectable before a share: %v", got)
	}
	if body := w.want("PUT", "/artifactory/api/repositories/beta-generic", "admin", scopedGeneric, 400); !strings.Contains(body, "not a connectable repository") {
		t.Fatalf("unshared upstream refusal: %s", body)
	}
	// A direct share connects nothing either.
	w.share("alpha-generic", "READ_ONLY")
	w.want("PUT", "/artifactory/api/repositories/beta-generic", "admin", scopedGeneric, 400)
	w.unshare("alpha-generic")

	w.share("alpha-generic", "READ_ONLY_PROXIED")
	got := w.object("GET", "/artifactory/api/admin/projects/beta/connectableRepos?targetPackageType=Generic&keySearch=ALPHA", "admin", "", 200)
	if repos := got["repos"].([]any); len(repos) != 1 || repos[0].(map[string]any)["repoKey"] != "alpha-generic" {
		t.Fatalf("connectable repositories: %v", got)
	}
	if got := w.object("GET", "/artifactory/api/admin/projects/beta/connectableRepos?targetPackageType=npm", "admin", "", 200); len(got["repos"].([]any)) != 0 {
		t.Fatalf("connectable npm repositories: %v", got)
	}
	w.want("GET", "/artifactory/api/admin/projects/beta/connectableRepos", "bob", "", 403)
	w.want("GET", "/artifactory/api/admin/projects/beta/connectableRepos", "", "", 401)
	w.want("GET", "/artifactory/api/admin/projects/beta/connectableRepos?limit=0", "admin", "", 400)
	w.want("GET", "/artifactory/api/admin/projects/absent/connectableRepos", "admin", "", 400)

	w.want("PUT", "/artifactory/api/repositories/beta-generic", "admin", scopedGeneric, 200)
	read := w.object("GET", "/artifactory/api/repositories/beta-generic", "admin", "", 200)
	if read["url"] != "" || read["upstreamRepoKey"] != "alpha-generic" || read["upstreamProjectKey"] != "alpha" ||
		read["projectScopedReadUpstream"] != true || read["username"] != "" {
		t.Fatalf("project-scoped remote read: %v", read)
	}
	w.want("POST", "/artifactory/api/repositories/beta-generic", "admin", `{"upstreamProjectKey":"beta"}`, 400)

	var rows []map[string]any
	if err := json.Unmarshal([]byte(w.want("GET", "/artifactory/api/repositories", "admin", "", 200)), &rows); err != nil {
		t.Fatal(err)
	}
	// Only the project-scoped remote's row names upstreamRepoKey; every
	// other row leaves it out rather than writing null (repoEntry).
	for _, row := range rows {
		v, ok := row["upstreamRepoKey"]
		if row["key"] != "beta-generic" {
			if ok {
				t.Errorf("list row %v: upstreamRepoKey %v, want it absent", row["key"], v)
			}
			continue
		}
		if row["url"] != "" || v != "alpha-generic" {
			t.Errorf("project-scoped list row: url %v, upstreamRepoKey %v", row["url"], v)
		}
	}

	consumers := w.object("GET", "/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers", "admin", "", 200)
	list := consumers["consumers"].([]any)
	if len(list) != 1 {
		t.Fatalf("consumers: %v", consumers)
	}
	row := list[0].(map[string]any)
	if row["repoKey"] != "beta-generic" || row["projectKey"] != "beta" || row["projectName"] != "Project beta" ||
		row["created"].(float64) <= 0 || len(row["stages"].([]any)) != 1 {
		t.Fatalf("consumer row: %v", row)
	}
	w.want("GET", "/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers?projectKey=beta", "bob", "", 403)
	w.want("GET", "/artifactory/api/admin/repositories/absent/projectScopedConsumers", "admin", "", 400)
	if got := w.object(
		"GET",
		"/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers?projectKey=beta&limit=5",
		"admin",
		"",
		200,
	); len(
		got["consumers"].([]any),
	) != 1 {
		t.Fatalf("consumers of beta: %v", got)
	}
	if got := w.object("GET", "/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers?projectKey=alpha", "admin", "", 200); len(got["consumers"].([]any)) != 0 {
		t.Fatalf("consumers of alpha: %v", got)
	}
	w.want("GET", "/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers?projectKey=absent", "admin", "", 400)
	w.want("GET", "/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers?limit=0", "admin", "", 400)
	w.want("GET", "/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers", "", "", 401)

	// A second shared repository: limit keeps the first in key order.
	w.want("PUT", "/artifactory/api/repositories/alpha-two", "admin",
		`{"rclass":"local","packageType":"generic","projectKey":"alpha"}`, 200)
	w.share("alpha-two", "READ_WRITE_PROXIED")
	if got := w.object("GET", "/artifactory/api/admin/projects/beta/connectableRepos", "admin", "", 200); len(got["repos"].([]any)) != 2 {
		t.Fatalf("two connectable repositories: %v", got)
	}
	got = w.object("GET", "/artifactory/api/admin/projects/beta/connectableRepos?limit=1", "admin", "", 200)
	if repos := got["repos"].([]any); len(repos) != 1 || repos[0].(map[string]any)["repoKey"] != "alpha-generic" {
		t.Fatalf("limited connectable repositories: %v", got)
	}
	if got := w.object("GET", "/artifactory/api/admin/projects/beta/connectableRepos?keySearch=zzz", "admin", "", 200); len(got["repos"].([]any)) != 0 {
		t.Fatalf("no key matches: %v", got)
	}

	// bob reads through the share, as himself, though he holds nothing on
	// alpha-generic.
	if body := w.want("GET", "/artifactory/beta-generic/dir/file.txt", "bob", "", 200); body != "shared bytes" {
		t.Fatalf("read through the share: %q", body)
	}
	if status, _ := w.h.serve("GET", "/artifactory/alpha-generic/dir/file.txt", "bob", ""); status < 400 {
		t.Fatalf("bob reads alpha-generic directly: %d", status)
	}
	w.want("GET", "/artifactory/beta-generic/dir/absent.txt", "bob", "", 404)
	w.want("PUT", "/artifactory/api/repositories/beta-virtual", "admin",
		`{"rclass":"virtual","packageType":"generic","projectKey":"beta","repositories":["beta-generic"]}`, 200)
	if body := w.want("GET", "/artifactory/beta-virtual/dir/file.txt", "bob", "", 200); body != "shared bytes" {
		t.Fatalf("read through a virtual over the remote: %q", body)
	}

	// Revoked while warm: the cached copy is refused with 403 (owner
	// decision 5), through a virtual too, whose cache step would otherwise
	// serve it, and served again once shared again.
	w.unshare("alpha-generic")
	w.want("GET", "/artifactory/beta-generic/dir/file.txt", "bob", "", 403)
	w.want("GET", "/artifactory/beta-virtual/dir/file.txt", "bob", "", 403)
	w.want("GET", "/artifactory/beta-virtual/dir/file.txt", "admin", "", 403)
	if got := w.object("GET", "/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers", "admin", "", 200); len(got["consumers"].([]any)) != 0 {
		t.Fatalf("a disconnected consumer is listed: %v", got)
	}
	w.share("alpha-generic", "READ_WRITE_PROXIED")
	if body := w.want("GET", "/artifactory/beta-generic/dir/file.txt", "carol", "", 200); body != "shared bytes" {
		t.Fatalf("read after the share is made again: %q", body)
	}

	// The source deleted and created again under its key: nothing the old
	// one gave is served.
	w.want("DELETE", "/artifactory/api/repositories/alpha-generic", "admin", "", 200)
	w.want("GET", "/artifactory/beta-generic/dir/file.txt", "bob", "", 403)
	w.want("PUT", "/artifactory/api/repositories/alpha-generic", "admin",
		`{"rclass":"local","packageType":"generic","projectKey":"alpha"}`, 200)
	w.share("alpha-generic", "READ_ONLY_PROXIED")
	w.want("GET", "/artifactory/beta-generic/dir/file.txt", "bob", "", 404)

	// Turned into an ordinary remote it keeps no connection.
	w.want("POST", "/artifactory/api/repositories/beta-generic", "admin",
		`{"projectScopedReadUpstream":false,"url":"`+w.upstream.URL+`"}`, 200)
	read = w.object("GET", "/artifactory/api/repositories/beta-generic", "admin", "", 200)
	if _, ok := read["upstreamRepoKey"]; ok || read["url"] != w.upstream.URL {
		t.Fatalf("converted remote: %v", read)
	}
}

// TestAccProjectScopedRemoteRefusesEveryReadOnceRevoked holds two rows of
// #487's matrix over SQLite and PostgreSQL. After an unshare, no form of a
// read of the remote's own path is served from its warm copy: HEAD, a
// range, a conditional request and a checksum file are refused as the GET
// is. And the shared repository's project deleted and created again is
// another project. The repository keeps its shares, as when it is detached,
// but connects no remote while it has no project. Once it is attached to the
// new one, the copy cached under the old one is not served.
func TestAccProjectScopedRemoteRefusesEveryReadOnceRevoked(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testProjectScopedRemoteRevoked(t, backend) })
	}
}

func testProjectScopedRemoteRevoked(t *testing.T, backend string) {
	w := newProjectSourceWorldOn(t, backend)
	w.want("PUT", "/artifactory/api/repositories/alpha-generic", "admin",
		`{"rclass":"local","packageType":"generic","projectKey":"alpha"}`, 200)
	w.want("PUT", "/artifactory/alpha-generic/dir/file.txt", "admin", "shared bytes", 201)
	w.share("alpha-generic", "READ_ONLY_PROXIED")
	w.want("PUT", "/artifactory/api/repositories/beta-generic", "admin", scopedGeneric, 200)

	const file = "/artifactory/beta-generic/dir/file.txt"
	warm := support.Do(t, w.h.h, http.MethodGet, file, support.Basic("bob", "pw"), "")
	if warm.Code != http.StatusOK || warm.Body.String() != "shared bytes" || warm.Header().Get("ETag") == "" {
		t.Fatalf("warm read: %d %s, ETag %q", warm.Code, warm.Body, warm.Header().Get("ETag"))
	}
	refused := func(when string) {
		t.Helper()
		for _, tc := range []struct{ name, method, path, header, value string }{
			{"GET", http.MethodGet, file, "", ""},
			{"HEAD", http.MethodHead, file, "", ""},
			{"range", http.MethodGet, file, "Range", "bytes=0-3"},
			{"conditional", http.MethodGet, file, "If-None-Match", warm.Header().Get("ETag")},
			{"checksum file", http.MethodGet, file + ".sha256", "", ""},
		} {
			headers := support.Basic("bob", "pw")
			if tc.header != "" {
				headers[tc.header] = tc.value
			}
			rec := support.Do(t, w.h.h, tc.method, tc.path, headers, "")
			if rec.Code != http.StatusForbidden || rec.Header().Get("X-Checksum-Sha256") != "" || strings.Contains(rec.Body.String(), "shared bytes") {
				t.Errorf("%s, %s: %d %s %v", when, tc.name, rec.Code, rec.Body, rec.Header())
			}
		}
	}
	w.unshare("alpha-generic")
	refused("after the unshare")
	w.share("alpha-generic", "READ_ONLY_PROXIED")
	if body := w.want("GET", file, "bob", "", 200); body != "shared bytes" {
		t.Fatalf("read after the share is made again: %q", body)
	}

	w.detach("alpha-generic")
	refused("after the shared repository is detached")
	w.want("DELETE", "/access/api/v1/projects/alpha", "admin", "", 204)
	refused("after the project's deletion")
	// The deleted project leaves its build-info repository behind, whose
	// key the new project needs.
	w.want("DELETE", "/artifactory/api/repositories/alpha-build-info", "admin", "", 200)
	w.want("POST", "/access/api/v1/projects", "admin", `{"project_key":"alpha","display_name":"Another alpha"}`, 201)
	w.want("PUT", "/access/api/v1/projects/_/attach/repositories/alpha-generic/alpha", "admin", "", 204)
	w.want("PUT", "/artifactory/alpha-generic/dir/file.txt", "admin", "bytes of the new project", 201)
	if body := w.want("GET", file, "bob", "", 200); body != "bytes of the new project" {
		t.Fatalf("read through the new project's share: %q", body)
	}
}

// TestAccProjectScopedRemoteNetworkFollowsTheMode holds the proxied modes'
// difference for a remote producer: READ_ONLY_PROXIED serves only what the
// shared remote has cached, READ_WRITE_PROXIED lets a caller who may fill
// the project-scoped remote reach the shared remote's upstream.
func TestAccProjectScopedRemoteNetworkFollowsTheMode(t *testing.T) {
	w := newProjectSourceWorld(t)
	w.upstream.Set("/pkg/one.txt", fakeupstream.Resource{Body: []byte("upstream one")})
	w.upstream.Set("/pkg/two.txt", fakeupstream.Resource{Body: []byte("upstream two")})
	w.want("PUT", "/artifactory/api/repositories/alpha-remote", "admin",
		`{"rclass":"remote","packageType":"generic","projectKey":"alpha","url":"`+w.upstream.URL+`"}`, 200)
	w.share("alpha-remote", "READ_ONLY_PROXIED")
	w.want("PUT", "/artifactory/api/repositories/beta-remote", "admin",
		`{"rclass":"remote","packageType":"generic","projectKey":"beta","projectScopedReadUpstream":true,"upstreamRepoKey":"alpha-remote"}`, 200)

	// Read-only: an uncached file of the shared remote is not found, and
	// the shared remote did not fetch it.
	w.want("GET", "/artifactory/beta-remote/pkg/one.txt", "bob", "", 404)
	if n := w.upstream.Count("GET", "/pkg/one.txt"); n != 0 {
		t.Fatalf("a read-only share reached the upstream %d times", n)
	}
	// Cached by its own reader, it is served, and the miss before was not
	// remembered against it.
	w.want("GET", "/artifactory/alpha-remote/pkg/one.txt", "admin", "", 200)
	if body := w.want("GET", "/artifactory/beta-remote/pkg/one.txt", "bob", "", 200); body != "upstream one" {
		t.Fatalf("cached file through a read-only share: %q", body)
	}

	w.unshare("alpha-remote")
	w.share("alpha-remote", "READ_WRITE_PROXIED")
	// carol may not fill beta-remote, so the shared remote may not fetch.
	w.want("GET", "/artifactory/beta-remote/pkg/two.txt", "carol", "", 404)
	if body := w.want("GET", "/artifactory/beta-remote/pkg/two.txt", "bob", "", 200); body != "upstream two" {
		t.Fatalf("fetched through a read-write share: %q", body)
	}

	// Revoked in flight: the share goes while the shared remote waits on
	// its upstream, and neither remote delivers or keeps the bytes.
	held := &fakeupstream.Barrier{}
	w.upstream.Set("/pkg/slow.txt", fakeupstream.Resource{Body: []byte("upstream slow"), Fault: fakeupstream.Fault{BeforeHeaders: held}})
	done := make(chan [2]any, 1)
	go func() {
		status, body := w.h.serve("GET", "/artifactory/beta-remote/pkg/slow.txt", "bob", "")
		done <- [2]any{status, body}
	}()
	<-held.Reached()
	w.unshare("alpha-remote")
	held.Release()
	got := <-done
	if got[0] != 403 || strings.Contains(got[1].(string), "upstream slow") {
		t.Fatalf("a read revoked in flight answered %v %v", got[0], got[1])
	}
	w.share("alpha-remote", "READ_ONLY_PROXIED")
	w.want("GET", "/artifactory/beta-remote/pkg/slow.txt", "bob", "", 404)
}

// TestAccProjectScopedRemoteRefusesCycles holds owner decision 12 over
// HTTP: a remote that would read itself through another is refused.
func TestAccProjectScopedRemoteRefusesCycles(t *testing.T) {
	w := newProjectSourceWorld(t)
	w.want("PUT", "/artifactory/api/repositories/alpha-generic", "admin",
		`{"rclass":"local","packageType":"generic","projectKey":"alpha"}`, 200)
	w.share("alpha-generic", "READ_ONLY_PROXIED")
	w.want("PUT", "/artifactory/api/repositories/beta-generic", "admin", scopedGeneric, 200)
	w.want("PUT", "/access/api/v1/projects/_/share/repositories/beta-generic/alpha?mode=READ_ONLY_PROXIED", "admin", "", 204)
	w.want("DELETE", "/artifactory/api/repositories/alpha-generic", "admin", "", 200)
	body := w.want("PUT", "/artifactory/api/repositories/alpha-generic", "admin",
		`{"rclass":"remote","packageType":"generic","projectKey":"alpha","projectScopedReadUpstream":true,"upstreamRepoKey":"beta-generic"}`, 400)
	if !strings.Contains(body, "would read itself") {
		t.Fatalf("cycle refusal: %s", body)
	}

	// A batch update that would close the loop is refused too, and saves
	// nothing.
	w.want("PUT", "/artifactory/api/repositories/alpha-remote", "admin",
		`{"rclass":"remote","packageType":"generic","projectKey":"alpha","url":"`+w.upstream.URL+`"}`, 200)
	w.share("alpha-remote", "READ_ONLY_PROXIED")
	w.want("POST", "/artifactory/api/repositories/beta-generic", "admin", `{"upstreamRepoKey":"alpha-remote"}`, 200)
	status, out := w.h.serve("POST", "/artifactory/api/v2/repositories/batch", "admin",
		`[{"key":"alpha-remote","rclass":"remote","packageType":"generic","projectKey":"alpha","projectScopedReadUpstream":true,"upstreamRepoKey":"beta-generic"}]`)
	if status != 400 || !strings.Contains(out, "would read itself") {
		t.Fatalf("batch cycle: %d %s", status, out)
	}
	if read := w.object("GET", "/artifactory/api/repositories/alpha-remote", "admin", "", 200); read["url"] != w.upstream.URL {
		t.Fatalf("a refused batch changed alpha-remote: %v", read)
	}
}

// TestAccProjectScopedDockerRemotePullsThroughTheShare is owner decision
// 11's service-level Docker case: a project-scoped Docker remote pulls a
// manifest and a blob another project's local Docker repository holds,
// through the registry API, as its caller.
func TestAccProjectScopedDockerRemotePullsThroughTheShare(t *testing.T) {
	w := newProjectSourceWorld(t)
	w.want("PUT", "/artifactory/api/repositories/alpha-docker", "admin",
		`{"rclass":"local","packageType":"docker","projectKey":"alpha"}`, 200)
	config := `{"architecture":"amd64","os":"linux"}`
	layer := "shared docker layer"
	for _, blob := range []string{config, layer} {
		rec := support.Do(t, w.h.h, http.MethodPost,
			"/v2/alpha-docker/app/blobs/uploads/?digest="+support.SHA256Digest(blob), support.Basic("admin", "pw"), blob)
		if rec.Code != http.StatusCreated {
			t.Fatalf("blob upload: %d %s", rec.Code, rec.Body)
		}
	}
	manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"` + support.SHA256Digest(config) +
		`","size":` + strconv.Itoa(len(config)) + `},"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip",` +
		`"digest":"` + support.SHA256Digest(layer) + `","size":` + strconv.Itoa(len(layer)) + `}]}`
	headers := support.Basic("admin", "pw")
	headers["Content-Type"] = "application/vnd.oci.image.manifest.v1+json"
	if rec := support.Do(t, w.h.h, http.MethodPut, "/v2/alpha-docker/app/manifests/v1", headers, manifest); rec.Code != http.StatusCreated {
		t.Fatalf("manifest push: %d %s", rec.Code, rec.Body)
	}
	w.share("alpha-docker", "READ_ONLY_PROXIED")
	w.want("PUT", "/artifactory/api/repositories/beta-docker", "admin",
		`{"rclass":"remote","packageType":"docker","projectKey":"beta","projectScopedReadUpstream":true,"upstreamRepoKey":"alpha-docker"}`, 200)

	pull := support.Basic("bob", "pw")
	pull["Accept"] = "application/vnd.oci.image.manifest.v1+json"
	rec := support.Do(t, w.h.h, http.MethodGet, "/v2/beta-docker/app/manifests/v1", pull, "")
	if rec.Code != http.StatusOK || rec.Body.String() != manifest {
		t.Fatalf("manifest through the share: %d %s", rec.Code, rec.Body)
	}
	rec = support.Do(t, w.h.h, http.MethodGet, "/v2/beta-docker/app/blobs/"+support.SHA256Digest(layer), support.Basic("bob", "pw"), "")
	if rec.Code != http.StatusOK || rec.Body.String() != layer {
		t.Fatalf("blob through the share: %d %s", rec.Code, rec.Body)
	}
	w.unshare("alpha-docker")
	if rec := support.Do(t, w.h.h, http.MethodGet, "/v2/beta-docker/app/manifests/v1", pull, ""); rec.Code < 400 {
		t.Fatalf("manifest after the unshare: %d", rec.Code)
	}
}
