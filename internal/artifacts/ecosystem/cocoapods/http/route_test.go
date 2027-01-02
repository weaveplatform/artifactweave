package cocoapodshttp

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	podfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/cocoapods"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

type routeFixture struct {
	t      *testing.T
	router http.Handler
	db     *inmem.Store
	up     *fakeupstream.Server
	kit    *pkgroute.Kit
	source *source.Service
	blobs  *fs.Store
	// faults are the errors the router kit logged as unexpected.
	faults []error
	// logs holds what the router kit logged, its warnings for a virtual
	// repository's failing member among them.
	logs *bytes.Buffer
}

type brokenCDNBody struct{}

func (brokenCDNBody) Read([]byte) (int, error) { return 0, errors.New("upstream stream broke") }

func newRouteFixture(t *testing.T) *routeFixture {
	t.Helper()
	db := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queue, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	items := &item.Service{Store: db, Blobs: blobs, Work: queue, Formats: ecosystem.For}
	if err := items.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	up := fakeupstream.New(t, fakeupstream.Options{})
	enabled := true
	for _, c := range []repo.Config{
		{Key: "pods-local", Class: repo.Local, PackageType: repo.CocoaPods},
		{
			Key: "pods-remote", Class: repo.Remote, PackageType: repo.CocoaPods,
			URL: up.URL, PodsCdnURL: up.URL, ExternalDependenciesEnabled: &enabled,
			ExternalDependenciesPatterns: []string{up.URL + "/**"},
		},
		{
			Key: "pods-virtual", Class: repo.Virtual, PackageType: repo.CocoaPods,
			Repositories: []string{"pods-local", "pods-remote"},
		},
	} {
		if err := db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	key := []byte(strings.Repeat("k", 32))
	resolver, err := upstream.NewResolver(db, nil, upstream.ResolverOptions{
		RevisionKey: key, AllowedPrivateOrigins: []string{up.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	pool := new(upstream.Pool)
	policy := &remote.Policy{
		Store: db, Blobs: blobs, Items: items,
		Pool: pool, Options: resolver.Options, Key: key,
		GitFetch: podfmt.FetchCocoaPodsGit,
	}
	t.Cleanup(pool.Close)
	service := &source.Service{
		HTTP: policy, Cache: policy,
		Resolve: func(ctx context.Context, c repo.Config) (artmodel.SourceIdentity, error) {
			return db.RemoteCache().Source(ctx, c.Key)
		},
	}
	r := chi.NewRouter()
	r.Use(baseurl.Middleware(""))
	r.Use(accesstest.Over(t, db).Middleware(t, true, func(r *http.Request) kernel.Principal {
		name := r.Header.Get("X-User")
		if name == "" {
			name = "admin"
		}
		return kernel.Principal{Name: name, Admin: name == "admin"}
	}))
	f := &routeFixture{t: t, router: r, db: db, up: up, source: service, blobs: blobs, logs: new(bytes.Buffer)}
	f.kit = pkgroute.Mount(r, pkgroute.Options{
		Store: db, Items: func() *item.Service { return items },
		Logger: slog.New(slog.NewTextHandler(f.logs, nil)),
		Fault:  func(_ *http.Request, err error) { f.faults = append(f.faults, err) },
		ServeItem: func(w http.ResponseWriter, r *http.Request, _ repo.Config, it artmodel.Item) {
			body, _, err := blobs.Open(r.Context(), it.Actual.SHA256)
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			if r.Method != http.MethodHead {
				if _, err := io.Copy(w, body); err != nil {
					t.Fatal(err)
				}
			}
		},
	}, Protocol(Options{RemoteSources: service}))
	return f
}

func (f *routeFixture) get(key, path string) *httptest.ResponseRecorder {
	return f.getAs("admin", key, path)
}

func (f *routeFixture) getAs(user, key, path string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/artifactory/api/pods/"+key+"/"+path, nil)
	r.Header.Set("X-User", user)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	return w
}

func (f *routeFixture) seedLocal(name, version string) {
	f.t.Helper()
	ctx := f.t.Context()
	p, err := f.db.Packages().
		Ensure(ctx, artmodel.Package{RepoKey: "pods-local", Type: repo.CocoaPods, Name: name})
	if err != nil {
		f.t.Fatal(err)
	}
	metadata, err := json.Marshal(podfmt.Archive{
		Name: name, Version: version,
		Spec: []byte(`{"name":"` + name + `","version":"` + version + `"}`),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.db.Packages().PutVersion(ctx, artmodel.PackageVersion{
		PackageID: p.ID, Version: version, Metadata: metadata,
	}); err != nil {
		f.t.Fatal(err)
	}
}

func sourceTar(t *testing.T) []byte {
	t.Helper()
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	tw := tar.NewWriter(gz)
	data := []byte("source code")
	if err := tw.WriteHeader(
		&tar.Header{Name: "Sources/RemotePod.m", Mode: 0o644, Size: int64(len(data))},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func (f *routeFixture) seedRemote(t *testing.T) {
	f.up.Set("/all_pods.txt", fakeupstream.Resource{Body: []byte("RemotePod\n")})
	f.up.Set(
		"/"+podfmt.ShardFile("RemotePod"),
		fakeupstream.Resource{Body: []byte("RemotePod/2.0.0\n")},
	)
	f.up.Set("/"+podfmt.SpecPath("RemotePod", "2.0.0"), fakeupstream.Resource{Body: []byte(
		`{"name":"RemotePod","version":"2.0.0","source":{"http":"` + f.up.URL + `/RemotePod.tar.gz"}}`,
	)})
	f.up.Set("/RemotePod.tar.gz", fakeupstream.Resource{Body: sourceTar(t)})
}

func TestUnitRemoteCDNVersionYAMLMediaTypeAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, media, body string
		expected          int
	}{
		{
			name: "standard yaml media type", media: "application/yaml",
			body:     "---\nmin: 1.0.0\nlast: 1.17.0\nprefix_lengths:\n- 1\n- 1\n- 1\n",
			expected: http.StatusOK,
		},
		{
			name: "legacy yaml media type", media: "application/x-yaml",
			body:     "---\nmin: 1.0.0\nlast: 1.17.0\nprefix_lengths:\n- 1\n- 1\n- 1\n",
			expected: http.StatusOK,
		},
		{
			name: "invalid yaml metadata", media: "application/yaml",
			body: "---\nunsafe: true\n", expected: http.StatusBadGateway,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t)
			f.up.Set("/CocoaPods-version.yml", fakeupstream.Resource{
				Body: []byte(tc.body), Header: http.Header{"Content-Type": {tc.media}},
			})
			resp := f.get("pods-remote", "CocoaPods-version.yml")
			if resp.Code != tc.expected {
				t.Fatalf(
					"remote CDN version: status %d, want %d: %s",
					resp.Code,
					tc.expected,
					resp.Body.String(),
				)
			}
			if got := f.up.Count(http.MethodGet, "/CocoaPods-version.yml"); got != 1 {
				t.Fatalf("upstream version GET count %d, want 1", got)
			}
		})
	}
}

func TestUnitVirtualComposesLocalAndRemoteCDNRoutes(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	f.seedRemote(t)
	for _, tc := range []struct {
		path, contains string
	}{
		{"CocoaPods-version.yml", "prefix_lengths"},
		{"deprecated_podspecs.txt", ""},
		{"all_pods.txt", "RemotePod"},
		{podfmt.ShardFile("LocalPod"), "LocalPod/1.0.0"},
		{podfmt.ShardFile("RemotePod"), "RemotePod/2.0.0"},
		{podfmt.SpecPath("LocalPod", "1.0.0"), `"name":"LocalPod"`},
		{podfmt.SpecPath("RemotePod", "2.0.0"), `"name":"RemotePod"`},
		{"sources/RemotePod/2.0.0/source.tar.gz", ""},
	} {
		resp := f.get("pods-virtual", tc.path)
		if resp.Code != http.StatusOK ||
			(tc.path != "deprecated_podspecs.txt" && resp.Body.Len() == 0) ||
			!strings.Contains(resp.Body.String(), tc.contains) {
			t.Errorf("virtual %q: %d %s", tc.path, resp.Code, resp.Body.String())
		}
	}
	for _, path := range []string{
		podfmt.SpecPath("AbsentPod", "1.0.0"),
		"sources/RemotePod/2.0.0/source.zip",
		"packages/AbsentPod/1.0.0/AbsentPod-1.0.0.tar.gz",
		"bad/request",
	} {
		resp := f.get("pods-virtual", path)
		if resp.Code != http.StatusNotFound {
			t.Errorf("virtual absence %q: %d %s", path, resp.Code, resp.Body.String())
		}
	}
}

func TestUnitRemoteCDNRouteBoundaries(t *testing.T) {
	f := newRouteFixture(t)
	f.seedRemote(t)
	for _, tc := range []struct {
		path     string
		expected int
	}{
		{"all_pods.txt", http.StatusOK},
		{podfmt.ShardFile("RemotePod"), http.StatusOK},
		{podfmt.SpecPath("RemotePod", "2.0.0"), http.StatusOK},
		{"sources/RemotePod/2.0.0/source.tar.gz", http.StatusOK},
		{"all_pods.txt?source=https://evil.example/", http.StatusBadRequest},
		{"bad/request", http.StatusNotFound},
		{"sources/RemotePod/2.0.0/source.zip", http.StatusNotFound},
	} {
		resp := f.get("pods-remote", tc.path)
		if resp.Code != tc.expected {
			t.Errorf(
				"remote %q: %d %s; want %d",
				tc.path,
				resp.Code,
				resp.Body.String(),
				tc.expected,
			)
		}
	}
	if got := f.up.Count(http.MethodGet, "/bad/request"); got != 0 {
		t.Errorf("invalid remote route fetched upstream %d times", got)
	}
}

func TestUnitVirtualRemoteAbsenceFallsThroughToLocal(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	c, err := f.db.Repos().Get(t.Context(), "pods-virtual")
	if err != nil {
		t.Fatal(err)
	}
	c.Repositories = []string{"pods-remote", "pods-local"}
	if err := f.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{podfmt.ShardFile("LocalPod"), podfmt.SpecPath("LocalPod", "1.0.0")} {
		resp := f.get("pods-virtual", path)
		if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), "LocalPod") {
			t.Errorf("remote 404 blocked local member %q: %d %s", path, resp.Code, resp.Body)
		}
	}
	for _, path := range []string{
		"CocoaPods-version.yml", "deprecated_podspecs.txt", "all_pods.txt",
		"packages/AbsentPod/1.0.0/AbsentPod-1.0.0.tar.gz",
	} {
		resp := f.get("pods-local", path)
		if path == "packages/AbsentPod/1.0.0/AbsentPod-1.0.0.tar.gz" &&
			resp.Code != http.StatusNotFound {
			t.Errorf("missing local package %q: %d %s", path, resp.Code, resp.Body)
		} else if path != "packages/AbsentPod/1.0.0/AbsentPod-1.0.0.tar.gz" &&
			resp.Code != http.StatusOK {
			t.Errorf("local CDN route %q: %d %s", path, resp.Code, resp.Body)
		}
	}
}

func TestUnitRemoteRejectsMalformedOrUnapprovedCDNResponses(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		body func(*routeFixture) []byte
	}{
		{"git source", podfmt.SpecPath("RemotePod", "2.0.0"), func(f *routeFixture) []byte {
			return []byte(`{"name":"RemotePod","version":"2.0.0","source":{"git":"ssh://git.example/repo.git"}}`)
		}},
		{"unapproved source", podfmt.SpecPath("RemotePod", "2.0.0"), func(_ *routeFixture) []byte {
			return []byte(`{"name":"RemotePod","version":"2.0.0","source":{"http":"https://unapproved.example.org/pod.tar.gz"}}`)
		}},
		{"invalid name index", "all_pods.txt", func(_ *routeFixture) []byte { return []byte("../escape\n") }},
		{"wrong shard index", podfmt.ShardFile("RemotePod"), func(_ *routeFixture) []byte { return []byte("WrongPod/2.0.0\n") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t)
			f.seedRemote(t)
			f.up.Set("/"+tc.path, fakeupstream.Resource{Body: tc.body(f)})
			resp := f.get("pods-remote", tc.path)
			if resp.Code == http.StatusOK {
				t.Fatalf("unsafe CDN response served: %s", resp.Body)
			}
			if tc.name == "unapproved source" {
				if got := f.up.Count(http.MethodGet, "/pod.tar.gz"); got != 0 {
					t.Errorf("unapproved source fetched %d times", got)
				}
			}
		})
	}
}

func TestUnitRemoteRejectsCorruptSourceBeforeCachePublication(t *testing.T) {
	f := newRouteFixture(t)
	f.seedRemote(t)
	f.up.Set("/RemotePod.tar.gz", fakeupstream.Resource{Body: []byte("corrupt archive")})
	path := "sources/RemotePod/2.0.0/source.tar.gz"
	for range 2 {
		resp := f.get("pods-remote", path)
		if resp.Code == http.StatusOK {
			t.Fatal("corrupt source was served or cached")
		}
	}
	if got := f.up.Count(http.MethodGet, "/RemotePod.tar.gz"); got != 2 {
		t.Errorf("corrupt source unexpectedly cached: %d upstream requests", got)
	}
}

func TestUnitLocalCDNListsOnlyIndexedPodVersions(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	f.seedLocal("LocalPod", "1.1.0")
	for _, tc := range []struct {
		path, contains string
		expected       int
	}{
		{"all_pods.txt", "LocalPod\n", http.StatusOK},
		{podfmt.ShardFile("LocalPod"), "LocalPod/1.0.0/1.1.0", http.StatusOK},
		{podfmt.SpecPath("LocalPod", "1.0.0"), `"name":"LocalPod"`, http.StatusOK},
		{podfmt.SpecPath("LocalPod", "1.1.0"), `"version":"1.1.0"`, http.StatusOK},
		{podfmt.SpecPath("LocalPod", "2.0.0"), "", http.StatusNotFound},
		{"all_pods_versions_0_0_0.txt", "", http.StatusNotFound},
		{"packages/LocalPod/1.0.0/wrong.tar.gz", "", http.StatusNotFound},
		{"bad/request", "", http.StatusNotFound},
		{"all_pods.txt?index=other", "", http.StatusBadRequest},
	} {
		resp := f.get("pods-local", tc.path)
		if resp.Code != tc.expected || !strings.Contains(resp.Body.String(), tc.contains) {
			t.Errorf(
				"local route %q: %d %s; want %d and %q",
				tc.path,
				resp.Code,
				resp.Body,
				tc.expected,
				tc.contains,
			)
		}
	}
}

// A duplicate member, the virtual repository as its own member and a cycle
// through a nested virtual repository are skipped by the shared walk, and
// the index lists each pod once rather than answering 400 (decision 0008,
// R2).
func TestUnitVirtualSkipsDuplicateSelfAndCycleMembers(t *testing.T) {
	for _, members := range [][]string{
		{"pods-local", "pods-local"},
		{"pods-virtual", "pods-local"},
		{"pods-nested", "pods-local"},
	} {
		t.Run(strings.Join(members, ","), func(t *testing.T) {
			f := newRouteFixture(t)
			f.seedLocal("LocalPod", "1.0.0")
			nested := repo.Config{
				Key: "pods-nested", Class: repo.Virtual, PackageType: repo.CocoaPods,
				Repositories: []string{"pods-virtual"},
			}
			if err := f.db.Repos().Create(t.Context(), *repo.Defaults(&nested)); err != nil {
				t.Fatal(err)
			}
			c, err := f.db.Repos().Get(t.Context(), "pods-virtual")
			if err != nil {
				t.Fatal(err)
			}
			c.Repositories = members
			if err := f.db.Repos().Update(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			resp := f.get("pods-virtual", "all_pods.txt")
			if resp.Code != http.StatusOK || resp.Body.String() != "LocalPod\n" {
				t.Errorf("virtual index over %v = %d %q", members, resp.Code, resp.Body)
			}
		})
	}
}

func TestUnitVirtualSourceSelectsMemberWithMatchingArchive(t *testing.T) {
	f := newRouteFixture(t)
	f.seedRemote(t)
	second := repo.Config{
		Key: "pods-remote-second", Class: repo.Remote, PackageType: repo.CocoaPods,
		URL: f.up.URL, PodsCdnURL: f.up.URL + "/second",
	}
	enabled := true
	second.ExternalDependenciesEnabled = &enabled
	second.ExternalDependenciesPatterns = []string{f.up.URL + "/**"}
	if err := f.db.Repos().Create(t.Context(), *repo.Defaults(&second)); err != nil {
		t.Fatal(err)
	}
	firstSpec := podfmt.SpecPath("RemotePod", "2.0.0")
	f.up.Set("/"+firstSpec, fakeupstream.Resource{Body: []byte(
		`{"name":"RemotePod","version":"2.0.0","source":{"http":"` + f.up.URL + `/RemotePod.zip"}}`,
	)})
	f.up.Set("/second/"+firstSpec, fakeupstream.Resource{Body: []byte(
		`{"name":"RemotePod","version":"2.0.0","source":{"http":"` + f.up.URL + `/RemotePod.tar.gz"}}`,
	)})
	c, err := f.db.Repos().Get(t.Context(), "pods-virtual")
	if err != nil {
		t.Fatal(err)
	}
	c.Repositories = []string{"pods-remote", "pods-remote-second"}
	if err := f.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	resp := f.get("pods-virtual", "sources/RemotePod/2.0.0/source.tar.gz")
	if resp.Code != http.StatusOK || !bytes.Equal(resp.Body.Bytes(), sourceTar(t)) {
		t.Fatalf("virtual source did not select matching remote: %d %s", resp.Code, resp.Body)
	}
	if got := f.up.Count(http.MethodGet, "/RemotePod.zip"); got != 0 {
		t.Errorf("wrong source member fetched %d times", got)
	}
}

// A remote member whose upstream answers an invalid index or a 5xx is
// passed over, as 7.x's walk passes over every member that does not serve
// the request [I] (decision 0008, R3): the hosted member answers. Each
// pass-over of the fault is logged as a warning naming the member and the
// virtual repository (pkgroute.Kit.WarnPassedOver).
func TestUnitVirtualPassesOverFailingRemoteMember(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	f.up.Set("/all_pods.txt", fakeupstream.Resource{Body: []byte("../escape\n")})
	resp := f.get("pods-virtual", "all_pods.txt")
	if resp.Code != http.StatusOK || resp.Body.String() != "LocalPod\n" {
		t.Fatalf("index over an invalid upstream index = %d %q", resp.Code, resp.Body)
	}
	f.wantWarned("index")
	f.up.Set(
		"/"+podfmt.SpecPath("LocalPod", "1.0.0"),
		fakeupstream.Resource{Status: http.StatusServiceUnavailable},
	)
	c, err := f.db.Repos().Get(t.Context(), "pods-virtual")
	if err != nil {
		t.Fatal(err)
	}
	c.Repositories = []string{"pods-remote", "pods-local"}
	if err := f.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	resp = f.get("pods-virtual", podfmt.SpecPath("LocalPod", "1.0.0"))
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(),
		"/artifactory/api/pods/pods-virtual/packages/LocalPod/1.0.0/") {
		t.Fatalf("spec over a failing remote member = %d %s", resp.Code, resp.Body)
	}
	f.logs.Reset()
	// Locals come before remotes (R1), so only a pod the hosted member
	// lacks reaches the failing remote.
	f.up.Set("/"+podfmt.SpecPath("RemotePod", "2.0.0"), fakeupstream.Resource{Status: http.StatusServiceUnavailable})
	resp = f.get("pods-virtual", podfmt.SpecPath("RemotePod", "2.0.0"))
	if resp.Code != http.StatusNotFound || !strings.Contains(resp.Body.String(), "CocoaPods resource not found") {
		t.Fatalf("spec only a failing remote member holds = %d %s", resp.Code, resp.Body)
	}
	f.wantWarned("spec")
}

// wantWarned checks that the request just made logged the warning for the
// failing member pods-remote of pods-virtual, and clears the log.
func (f *routeFixture) wantWarned(what string) {
	f.t.Helper()
	got := f.logs.String()
	f.logs.Reset()
	for _, want := range []string{
		"level=WARN", `msg="virtual repository passed over a failing member"`,
		"member=pods-remote", "virtual=pods-virtual",
	} {
		if !strings.Contains(got, want) {
			f.t.Fatalf("%s: log %q lacks %q", what, got, want)
		}
	}
}

func TestUnitRemoteAndVirtualDoNotDiscloseForbiddenSource(t *testing.T) {
	f := newRouteFixture(t)
	f.seedRemote(t)
	if err := f.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "podspec-only",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"partial": api.ActionRead}},
			Targets: map[string]accesstest.Target{
				"pods-remote":  {Include: []string{"RemotePod/2.0.0/safe.txt"}},
				"pods-virtual": {Include: []string{"RemotePod/2.0.0/safe.txt"}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	// Deploy/Cache on the whole remote, without Read, so the spec is
	// fetched into the cache (7.x fills it only for a caller with
	// Deploy/Cache, #1587) and Read alone decides what is disclosed.
	if err := f.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "fill-cache",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"partial": api.ActionWrite}},
			Targets: map[string]accesstest.Target{"pods-remote": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"pods-remote", "pods-virtual"} {
		spec := f.getAs("partial", key, podfmt.SpecPath("RemotePod", "2.0.0"))
		if spec.Code == http.StatusOK || strings.Contains(spec.Body.String(), f.up.URL) {
			t.Errorf("%s disclosed source without artifact READ: %d %s", key, spec.Code, spec.Body)
		}
		archive := f.getAs("partial", key, "sources/RemotePod/2.0.0/source.tar.gz")
		if archive.Code == http.StatusOK {
			t.Errorf("%s served source without artifact READ", key)
		}
	}
	if got := f.up.Count(http.MethodGet, "/RemotePod.tar.gz"); got != 0 {
		t.Errorf("denied source reached upstream %d times", got)
	}
	if got := f.up.Count(http.MethodGet, "/"+podfmt.SpecPath("RemotePod", "2.0.0")); got == 0 {
		t.Fatal("permission scenario never reached the CDN spec")
	}
}

// TestUnitRemoteRefusedFillNeedsReadOnTheArchive: a caller who may not fill
// the cache is told so for an archive they may read. One who may read
// another version alone gets the 404 of a spec the remote lacks (#2878).
func TestUnitRemoteRefusedFillNeedsReadOnTheArchive(t *testing.T) {
	f := newRouteFixture(t)
	f.seedRemote(t)
	for user, version := range map[string]string{"exact": "2.0.0", "other": "1.0.0"} {
		if err := f.db.Permissions().Create(t.Context(), accesstest.Permission{
			Name: user,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{user: api.ActionRead}},
				Targets: map[string]accesstest.Target{
					"pods-remote": {Include: []string{"RemotePod/" + version + "/**"}},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	const archive = "sources/RemotePod/2.0.0/source.tar.gz"
	const reason = "not permitted to deploy 'RemotePod/2.0.0/source.tar.gz'"
	if got := f.getAs("exact", "pods-remote", archive); got.Code != http.StatusForbidden ||
		!strings.Contains(got.Body.String(), reason) {
		t.Errorf("Read on the archive: %d %s, want 403 %s", got.Code, got.Body, reason)
	}
	if got := f.getAs("other", "pods-remote", archive); got.Code != http.StatusNotFound ||
		strings.Contains(got.Body.String(), "not permitted") {
		t.Errorf("Read on another version: %d %s, want a plain 404", got.Code, got.Body)
	}
}

func TestUnitLocalRefusesCorruptIndexedPodspec(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	p, err := f.db.Packages().Ensure(t.Context(), artmodel.Package{
		RepoKey: "pods-local", Type: repo.CocoaPods, Name: "LocalPod",
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.db.Packages().Version(t.Context(), p.ID, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	v.Metadata = []byte("broken")
	if _, err := f.db.Packages().PutVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"all_pods.txt", "packages/" + podfmt.Path("LocalPod", "1.0.0")} {
		resp := f.get("pods-local", path)
		if resp.Code == http.StatusOK {
			t.Errorf("corrupt local index was served through %q", path)
		}
	}
	archive, err := json.Marshal(podfmt.Archive{
		Name: "LocalPod", Version: "1.0.0", Spec: []byte(`{"name":"LocalPod"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	v.Metadata = archive
	if _, err := f.db.Packages().PutVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	resp := f.get("pods-local", podfmt.SpecPath("LocalPod", "1.0.0"))
	if resp.Code != http.StatusOK {
		t.Fatalf("valid index failed to serve: %d %s", resp.Code, resp.Body)
	}
	// Valid metadata can still contain an unreadable stored podspec when a
	// backend is corrupted. It must fail closed at the CDN projection.
	v.Metadata = []byte(`{"name":"LocalPod","version":"1.0.0","spec":"bm90LWpzb24="}`)
	if _, err := f.db.Packages().PutVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"pods-local", "pods-virtual"} {
		resp = f.get(key, podfmt.SpecPath("LocalPod", "1.0.0"))
		if resp.Code == http.StatusOK {
			t.Errorf("%s served a corrupt indexed podspec", key)
		}
	}
}

// A member no repository has and a member of another package type are
// passed over by the shared walk (decision 0008, R2, R11).
func TestUnitVirtualSkipsMissingAndWrongFormatMembers(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	c, err := f.db.Repos().Get(t.Context(), "pods-virtual")
	if err != nil {
		t.Fatal(err)
	}
	c.Repositories = []string{"missing-member", "pods-local"}
	if err := f.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	resp := f.get("pods-virtual", "all_pods.txt")
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), "LocalPod") {
		t.Fatalf("missing member masked healthy member: %d %s", resp.Code, resp.Body)
	}
	other := repo.Config{Key: "npm-member", Class: repo.Local, PackageType: repo.NPM}
	if err := f.db.Repos().Create(t.Context(), *repo.Defaults(&other)); err != nil {
		t.Fatal(err)
	}
	c.Repositories = []string{"npm-member", "pods-local"}
	if err := f.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	resp = f.get("pods-virtual", "all_pods.txt")
	if resp.Code != http.StatusOK || resp.Body.String() != "LocalPod\n" {
		t.Fatalf("wrong-format virtual member = %d %q", resp.Code, resp.Body)
	}
}

func TestUnitCDNRejectsAmbiguousRequestPaths(t *testing.T) {
	f := newRouteFixture(t)
	for _, path := range []string{
		"all_pods.txt/", "all_pods.txt;property=value", "Specs/../all_pods.txt",
		"all_pods.txt//extra", "",
	} {
		resp := f.get("pods-local", path)
		if resp.Code == http.StatusOK {
			t.Errorf("ambiguous CDN path %q was served", path)
		}
	}
}

func TestUnitRemoteSourceRequiresAvailableApprovedSpec(t *testing.T) {
	t.Run("missing spec", func(t *testing.T) {
		f := newRouteFixture(t)
		resp := f.get("pods-remote", "sources/AbsentPod/1.0.0/source.tar.gz")
		if resp.Code != http.StatusNotFound {
			t.Errorf("source without CDN spec: %d %s", resp.Code, resp.Body)
		}
	})
	t.Run("unapproved source", func(t *testing.T) {
		f := newRouteFixture(t)
		f.seedRemote(t)
		f.up.Set("/"+podfmt.SpecPath("RemotePod", "2.0.0"), fakeupstream.Resource{Body: []byte(
			`{"name":"RemotePod","version":"2.0.0","source":{"http":"https://unapproved.example.org/archive.tar.gz"}}`,
		)})
		resp := f.get("pods-remote", "sources/RemotePod/2.0.0/source.tar.gz")
		if resp.Code == http.StatusOK || f.up.Count(http.MethodGet, "/RemotePod.tar.gz") != 0 {
			t.Errorf("unapproved source reached archive: %d %s", resp.Code, resp.Body)
		}
	})
	t.Run("invalid cdn origin", func(t *testing.T) {
		f := newRouteFixture(t)
		c, err := f.db.Repos().Get(t.Context(), "pods-remote")
		if err != nil {
			t.Fatal(err)
		}
		c.PodsCdnURL = "ftp://unapproved.example.org/"
		if err := f.db.Repos().Update(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		resp := f.get("pods-remote", "all_pods.txt")
		if resp.Code == http.StatusOK || f.up.Count(http.MethodGet, "/all_pods.txt") != 0 {
			t.Errorf("invalid CDN origin fetched: %d %s", resp.Code, resp.Body)
		}
	})
}

func TestUnitVirtualSourceDoesNotIgnoreUpstreamOutage(t *testing.T) {
	f := newRouteFixture(t)
	f.up.Set("/"+podfmt.SpecPath("RemotePod", "2.0.0"), fakeupstream.Resource{
		Status: http.StatusServiceUnavailable,
	})
	resp := f.get("pods-virtual", "sources/RemotePod/2.0.0/source.tar.gz")
	if resp.Code == http.StatusOK {
		t.Fatal("virtual source treated upstream outage as a missing pod")
	}
}

func TestUnitMalformedStoredSpecIsNotProjected(t *testing.T) {
	_, err := specFor("https://registry.example.org", "pods-local", podfmt.Archive{
		Name: "LocalPod", Version: "1.0.0", Spec: []byte("not JSON"),
	})
	if err == nil {
		t.Fatal("malformed stored podspec was projected")
	}
}

func TestUnitEmptyRemoteIndexesAndAbsentVirtualSource(t *testing.T) {
	f := newRouteFixture(t)
	f.up.Set("/all_pods.txt", fakeupstream.Resource{Body: []byte{}})
	f.up.Set("/"+podfmt.ShardFile("RemotePod"), fakeupstream.Resource{Body: []byte("\n")})
	for _, path := range []string{"all_pods.txt", podfmt.ShardFile("RemotePod")} {
		resp := f.get("pods-remote", path)
		if resp.Code != http.StatusOK || resp.Body.Len() != 0 {
			t.Errorf("empty valid CDN index %q: %d %s", path, resp.Code, resp.Body)
		}
	}
	resp := f.get("pods-virtual", "sources/AbsentPod/1.0.0/source.tar.gz")
	if resp.Code != http.StatusNotFound {
		t.Errorf("absent virtual source: %d %s", resp.Code, resp.Body)
	}
}

func TestUnitVirtualRejectsCorruptMemberIndexOnEveryProjection(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	p, err := f.db.Packages().Find(t.Context(), "pods-local", "LocalPod")
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.db.Packages().Version(t.Context(), p.ID, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	v.Metadata = []byte("corrupt indexed archive")
	if _, err := f.db.Packages().PutVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"all_pods.txt", podfmt.SpecPath("LocalPod", "1.0.0"),
		"packages/" + podfmt.Path("LocalPod", "1.0.0"),
	} {
		resp := f.get("pods-virtual", path)
		if resp.Code == http.StatusOK || strings.Contains(resp.Body.String(), "LocalPod") {
			t.Errorf("corrupt member disclosed through %q: %d %s", path, resp.Code, resp.Body)
		}
	}
	resp := f.get("pods-virtual", "all_pods_versions_0_0_0.txt")
	if resp.Code == http.StatusOK {
		t.Errorf("empty virtual shard was served: %d %s", resp.Code, resp.Body)
	}
}

func TestUnitLocalCDNOmitsMalformedIndexedPackageNames(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	if _, err := f.db.Packages().Ensure(t.Context(), artmodel.Package{
		RepoKey: "pods-local", Type: repo.CocoaPods, Name: "../escape",
	}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"pods-local", "pods-virtual"} {
		resp := f.get(key, "all_pods.txt")
		if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), "LocalPod") ||
			strings.Contains(resp.Body.String(), "escape") {
			t.Errorf("%s advertised a malformed indexed name: %d %s", key, resp.Code, resp.Body)
		}
	}
}

func TestUnitLocalCDNRequiresRepositoryReadBeforeListing(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	resp := f.getAs("unprivileged", "pods-local", "all_pods.txt")
	if resp.Code == http.StatusOK || strings.Contains(resp.Body.String(), "LocalPod") {
		t.Fatalf("unprivileged caller saw local pod index: %d %s", resp.Code, resp.Body)
	}
}

func TestUnitLocalCDNPaginatesPackageIndex(t *testing.T) {
	f := newRouteFixture(t)
	for i := 0; i <= 1000; i++ {
		f.seedLocal(fmt.Sprintf("Pod%04d", i), "1.0.0")
	}
	for _, key := range []string{"pods-local", "pods-virtual"} {
		resp := f.get(key, "all_pods.txt")
		if resp.Code != http.StatusOK || strings.Count(resp.Body.String(), "\n") != 1001 ||
			!strings.Contains(resp.Body.String(), "Pod1000\n") {
			t.Errorf("%s lost a package after the first index page: %d rows=%d", key,
				resp.Code, strings.Count(resp.Body.String(), "\n"))
		}
	}
}

func TestUnitVirtualDoesNotExposeUnreadablePodArchiveOrShard(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	if err := f.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "pod-next-version-only",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"partial": api.ActionRead}},
			Targets: map[string]accesstest.Target{
				"pods-local":   {Include: []string{"LocalPod/2.0.0/**"}},
				"pods-virtual": {Include: []string{"LocalPod/2.0.0/**"}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"packages/" + podfmt.Path("LocalPod", "1.0.0"),
		podfmt.ShardFile("LocalPod"),
	} {
		resp := f.getAs("partial", "pods-virtual", path)
		if resp.Code == http.StatusOK || strings.Contains(resp.Body.String(), "LocalPod/1.0.0") {
			t.Errorf("unreadable pod disclosed through %q: %d %s", path, resp.Code, resp.Body)
		}
	}
	missing := f.get("pods-virtual", "all_pods_versions_0_0_0.txt")
	if missing.Code == http.StatusOK {
		t.Errorf("empty virtual shard was served: %d %s", missing.Code, missing.Body)
	}
}

func TestUnitRemoteRetainsSourceChecksumInRewrittenSpec(t *testing.T) {
	f := newRouteFixture(t)
	f.seedRemote(t)
	checksum := strings.Repeat("a", 64)
	f.up.Set("/"+podfmt.SpecPath("RemotePod", "2.0.0"), fakeupstream.Resource{Body: []byte(
		`{"name":"RemotePod","version":"2.0.0","source":{"http":"` + f.up.URL + `/RemotePod.tar.gz","sha256":"` + checksum + `"}}`,
	)})
	for _, key := range []string{"pods-remote", "pods-virtual"} {
		resp := f.get(key, podfmt.SpecPath("RemotePod", "2.0.0"))
		if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), checksum) ||
			strings.Contains(resp.Body.String(), f.up.URL) {
			t.Errorf("%s lost checksum or disclosed upstream: %d %s", key, resp.Code, resp.Body)
		}
	}
}

func TestUnitCDNHandlersRejectPostFetchCorruption(t *testing.T) {
	f := newRouteFixture(t)
	h := handler{k: f.kit}
	r := httptest.NewRequest(http.MethodGet, "/artifactory/api/pods/pods-remote/all_pods.txt", nil)
	if _, err := h.remoteResult(r, "not-a-CDN-resource", false); err == nil {
		t.Fatal("invalid CDN resource reached the upstream reader")
	}
	bad := source.Result{
		Stream: &source.Stream{Body: io.NopCloser(strings.NewReader("../escape\n"))},
	}
	if rows, err := h.remoteIndexRows(
		r,
		bad,
		"all_pods_versions_0_0_0.txt",
	); err != nil ||
		len(rows) != 0 {
		t.Fatalf("invalid post-fetch index row was disclosed: %v, %v", rows, err)
	}
	failed := httptest.NewRecorder()
	h.remoteIndex(failed, r, source.Result{Stream: &source.Stream{
		Body: io.NopCloser(brokenCDNBody{}),
	}}, "all_pods.txt")
	if failed.Code == http.StatusOK {
		t.Fatalf("broken CDN stream was published as an index: %s", failed.Body.String())
	}
	failed = httptest.NewRecorder()
	h.remoteSpec(failed, r, source.Result{Stream: &source.Stream{
		Body: io.NopCloser(brokenCDNBody{}),
	}}, "RemotePod", "2.0.0", "pods-remote")
	if failed.Code == http.StatusOK {
		t.Fatalf("broken CDN stream was published as a podspec: %s", failed.Body.String())
	}
	for _, tc := range []struct {
		name  string
		body  string
		serve func(http.ResponseWriter, *http.Request, source.Result)
	}{
		{"spec", "not JSON", func(w http.ResponseWriter, r *http.Request, result source.Result) {
			h.remoteSpec(w, r, result, "RemotePod", "2.0.0", "pods-remote")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			result := source.Result{
				Stream: &source.Stream{Body: io.NopCloser(strings.NewReader(tc.body))},
			}
			tc.serve(w, r, result)
			if w.Code == http.StatusOK || strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("corrupt post-fetch %s disclosed: %d %s", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

// A virtual repository takes its members from the shared walk (decision
// 0008, R1 to R3): a local member reached through a nested virtual
// repository resolves, a cycle and a repeated member are skipped, a remote
// member whose upstream fails is passed over, and a caller who may read
// only the local member resolves through the virtual repository, with the
// unreadable remote member passed over.
func TestUnitVirtualResolvesThroughTheSharedWalk(t *testing.T) {
	f := newRouteFixture(t)
	f.seedLocal("LocalPod", "1.0.0")
	shard := podfmt.ShardFile("LocalPod")
	spec := podfmt.SpecPath("LocalPod", "1.0.0")
	for _, path := range []string{"all_pods.txt", shard, spec} {
		f.up.Set("/"+path, fakeupstream.Resource{Status: http.StatusServiceUnavailable})
	}
	nested := repo.Config{
		Key: "pods-nested", Class: repo.Virtual, PackageType: repo.CocoaPods,
		Repositories: []string{"pods-local", "pods-virtual"},
	}
	if err := f.db.Repos().Create(t.Context(), *repo.Defaults(&nested)); err != nil {
		t.Fatal(err)
	}
	c, err := f.db.Repos().Get(t.Context(), "pods-virtual")
	if err != nil {
		t.Fatal(err)
	}
	c.Repositories = []string{"pods-remote", "pods-nested", "pods-virtual", "pods-remote"}
	if err := f.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "local-only",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"member": api.ActionRead}},
			Targets: map[string]accesstest.Target{"pods-local": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"admin", "member"} {
		for path, want := range map[string]string{
			"all_pods.txt":          "LocalPod\n",
			shard:                   "LocalPod/1.0.0\n",
			"CocoaPods-version.yml": "prefix_lengths",
		} {
			if rec := f.getAs(user, "pods-virtual", path); rec.Code != http.StatusOK ||
				!strings.Contains(rec.Body.String(), want) {
				t.Fatalf("%s %s: %d %q", user, path, rec.Code, rec.Body)
			}
		}
		rec := f.getAs(user, "pods-virtual", spec)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(),
			"/artifactory/api/pods/pods-virtual/packages/LocalPod/1.0.0/LocalPod-1.0.0.tar.gz") {
			t.Fatalf("%s spec: %d %s", user, rec.Code, rec.Body)
		}
		rec = f.getAs(user, "pods-virtual", podfmt.SpecPath("LocalPod", "9.0.0"))
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(),
			"CocoaPods resource not found") {
			t.Fatalf("%s missing spec: %d %s", user, rec.Code, rec.Body)
		}
	}
	// A caller who may read no member is refused a document of the whole
	// repository at the root gate (RequireRoot), and gets the CDN's
	// not-found for a pod's spec; a hosted archive's path without its
	// packages/ prefix is not found (R3).
	for _, path := range []string{"all_pods.txt", shard, "CocoaPods-version.yml", "deprecated_podspecs.txt"} {
		if rec := f.getAs("nobody", "pods-virtual", path); rec.Code != http.StatusForbidden ||
			strings.TrimSpace(rec.Body.String()) != `{"errors":[{"message":"Forbidden","status":403}]}` {
			t.Fatalf("nobody %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	for user, path := range map[string]string{
		"nobody": spec,
		"admin":  "LocalPod/1.0.0/LocalPod-1.0.0.tar.gz",
	} {
		if rec := f.getAs(user, "pods-virtual", path); rec.Code != http.StatusNotFound ||
			!strings.Contains(rec.Body.String(), "CocoaPods resource not found") {
			t.Fatalf("%s %s: %d %s", user, path, rec.Code, rec.Body)
		}
	}
}
