package npm_test

// This file holds the npm route's answers to a caller who may read a
// remote but not fill its cache (#1587) and to a remote whose upstream is
// assumed offline (#1601).

import (
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// npmRemoteWorld is the harness's remote world with an npm remote over its
// upstream, and the user "viewer", password "pw", who may read the remote
// and nothing more.
func npmRemoteWorld(t *testing.T) *harness.RemoteWorld {
	t.Helper()
	w := harness.NewRemoteWorld(t)
	w.Repo = *repo.Defaults(&repo.Config{
		Key: "remote", Class: repo.Remote, PackageType: repo.NPM, URL: w.Upstream.URL,
	})
	w.Update()
	ctx := t.Context()
	if err := w.Runtime.Store.Users().
		Create(ctx, accesstest.User{Name: "viewer", PasswordHash: support.CheapHash}); err != nil {
		t.Fatal(err)
	}
	if err := w.Runtime.Store.Permissions().Create(ctx, accesstest.Permission{
		Name: "remote-view",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"viewer": api.ActionRead}},
			Targets: map[string]accesstest.Target{"remote": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

// TestAccNPMRemoteReadAloneMisses (#1587, #2878): a package document the
// upstream holds and the cache does not answers 404 to a caller with Read
// alone, and its tarball 403 with the missing right, as captured on JFrog
// 7.184.0. JFrog's KB says such installs "fail with a 404 instead of a
// 403", which holds for the document only. The upstream is asked for the
// document's info, never its body, and a caller with Deploy/Cache is served
// it.
func TestAccNPMRemoteReadAloneMisses(t *testing.T) {
	w := npmRemoteWorld(t)
	doc := `{"name":"left","versions":{"1.0.0":{"name":"left","version":"1.0.0",` +
		`"dist":{"tarball":"` + w.Upstream.URL + `/left/-/left-1.0.0.tgz"}}},"dist-tags":{"latest":"1.0.0"}}`
	w.Upstream.Set("/left", fakeupstream.Resource{
		Body: []byte(doc), Header: http.Header{"Content-Type": {"application/json"}},
	})
	w.Upstream.Set("/left/-/left-1.0.0.tgz", fakeupstream.Resource{Body: []byte("tarball")})
	const tarball = npmBase + "remote/left/-/left-1.0.0.tgz"
	refused := `{"error":"Rejected artifact download request: User viewer is not permitted to deploy ` +
		`'left/-/left-1.0.0.tgz' into 'remote-cache:left/-/left-1.0.0.tgz'."}` + "\n"
	for _, c := range []struct {
		path   string
		status int
		body   string
	}{
		{npmBase + "remote/left", http.StatusNotFound, `{"error":"Not Found"}` + "\n"},
		{tarball, http.StatusForbidden, refused},
	} {
		rec := w.Request(http.MethodGet, c.path, "viewer", "")
		if rec.Code != c.status || rec.Body.String() != c.body {
			t.Fatalf("%s: %d %q, want %d %q", c.path, rec.Code, rec.Body, c.status, c.body)
		}
	}
	if n := w.Upstream.Count(http.MethodGet, ""); n != 0 {
		t.Fatalf("a read-only caller downloaded: %v", w.Upstream.Requests())
	}
	harness.WantStatus(
		t,
		w.Request(http.MethodGet, "/artifactory/api/npm/remote/left", "reader", ""),
		http.StatusOK,
	)
	// With the document cached, only the tarball's own fill is refused.
	if rec := w.Request(http.MethodGet, tarball, "viewer", ""); rec.Code != http.StatusForbidden ||
		rec.Body.String() != refused {
		t.Fatalf("tarball with a cached document: %d %q", rec.Code, rec.Body)
	}
	harness.WantStatus(t, w.Request(http.MethodGet, tarball, "reader", ""), http.StatusOK)
	harness.WantStatus(t, w.Request(http.MethodGet, tarball, "viewer", ""), http.StatusOK)
}

// A virtual repository passes over the member whose cache the caller may
// not fill and serves the tarball from the next one. When no member serves
// it, the answer is the virtual repository's own 404, which names no member.
func TestAccNPMVirtualPassesOverARefusedFill(t *testing.T) {
	w := npmRemoteWorld(t)
	ctx := t.Context()
	for _, c := range []repo.Config{
		{Key: "second", Class: repo.Remote, PackageType: repo.NPM, URL: w.Upstream.URL},
		{Key: "both", Class: repo.Virtual, PackageType: repo.NPM, Repositories: []string{"remote", "second"}},
		{Key: "first-only", Class: repo.Virtual, PackageType: repo.NPM, Repositories: []string{"remote"}},
	} {
		if err := w.Runtime.Store.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Runtime.Store.Permissions().Create(ctx, accesstest.Permission{
		Name: "second-fill",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"viewer": api.ActionRead | api.ActionWrite}},
			Targets: map[string]accesstest.Target{"second": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	w.Upstream.Set("/left", fakeupstream.Resource{
		Body: []byte(`{"name":"left","versions":{"1.0.0":{"name":"left","version":"1.0.0",` +
			`"dist":{"tarball":"` + w.Upstream.URL + `/left/-/left-1.0.0.tgz"}}},"dist-tags":{"latest":"1.0.0"}}`),
		Header: http.Header{"Content-Type": {"application/json"}},
	})
	w.Upstream.Set("/left/-/left-1.0.0.tgz", fakeupstream.Resource{Body: []byte("tarball")})
	if rec := w.Request(http.MethodGet, npmBase+"both/left/-/left-1.0.0.tgz", "viewer", ""); rec.Code != http.StatusOK ||
		rec.Body.String() != "tarball" {
		t.Fatalf("second member: %d %q", rec.Code, rec.Body)
	}
	rec := w.Request(http.MethodGet, npmBase+"first-only/left/-/left-1.0.0.tgz", "viewer", "")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "not permitted to deploy") {
		t.Fatalf("no member serves it: %d %q", rec.Code, rec.Body)
	}
}

// TestAccNPMRemoteAssumedOfflineMisses (#1601): once connection failures
// have the upstream assumed offline, a package document the cache does not
// hold answers the npm route's own 404 [I], as 7.x's internalGetInfo
// answers it not found without asking the upstream. Before, 502 "Bad
// Gateway".
func TestAccNPMRemoteAssumedOfflineMisses(t *testing.T) {
	w := npmRemoteWorld(t)
	w.Upstream.Set("/down", fakeupstream.Resource{Fault: fakeupstream.Fault{DropConnection: true}})
	for range 10 {
		harness.WantStatus(
			t,
			w.Request(http.MethodGet, "/artifactory/api/npm/remote/down", "reader", ""),
			http.StatusBadGateway,
		)
	}
	asked := len(w.Upstream.Requests())
	rec := w.Request(http.MethodGet, "/artifactory/api/npm/remote/other", "reader", "")
	if rec.Code != http.StatusNotFound || rec.Body.String() != `{"error":"Not Found"}`+"\n" {
		t.Fatalf("assumed offline: %d %q", rec.Code, rec.Body)
	}
	if len(w.Upstream.Requests()) != asked {
		t.Fatalf("an assumed-offline upstream was asked: %v", w.Upstream.Requests()[asked:])
	}
}

// A package the upstream deletes stays installable from the copies the
// remote holds, directly and through a virtual repository, and a package
// the cache never held is not found, as captured on JFrog 7.184.0.
func TestAccNPMRemoteKeepsADeletedPackage(t *testing.T) {
	w := npmRemoteWorld(t)
	w.Repo.RetrievalCachePeriodSecs = new(0)
	w.Update()
	if err := w.Runtime.Store.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
		Key: "virtual", Class: repo.Virtual, PackageType: repo.NPM, Repositories: []string{"remote"},
		VirtualRetrievalCachePeriodSecs: new(0),
	})); err != nil {
		t.Fatal(err)
	}
	doc := `{"name":"left","versions":{"1.0.0":{"name":"left","version":"1.0.0",` +
		`"dist":{"tarball":"` + w.Upstream.URL + `/left/-/left-1.0.0.tgz"}}},"dist-tags":{"latest":"1.0.0"}}`
	w.Upstream.Set("/left", fakeupstream.Resource{
		Body: []byte(doc), Header: http.Header{"Content-Type": {"application/json"}},
	})
	keys := []string{"remote", "virtual"}
	for _, key := range keys {
		harness.WantStatus(t, w.Request("GET", npmBase+key+"/left", "admin", ""), http.StatusOK)
	}
	w.Upstream.Delete("/left")
	for range 2 {
		for _, key := range keys {
			rec := w.Request("GET", npmBase+key+"/left", "admin", "")
			harness.WantStatus(t, rec, http.StatusOK)
			if !strings.Contains(rec.Body.String(), `"1.0.0"`) {
				t.Fatalf("%s lost the version: %s", key, rec.Body)
			}
		}
	}
	harness.WantStatus(t, w.Request("GET", npmBase+"remote/right", "admin", ""), http.StatusNotFound)
}
