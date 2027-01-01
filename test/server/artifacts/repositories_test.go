package artifacts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
)

// faultyStore fails the repository operations named in fail with errBoom.
type faultyStore struct {
	*inmem.Store
	fail map[string]bool
}

var errBoom = errors.New("boom")

func (f faultyStore) Repos() artport.RepoStore {
	return faultyRepos{RepoStore: f.Store.Repos(), fail: f.fail}
}

func (f faultyStore) Permissions() accesstest.PermissionStore {
	if f.fail["permissions"] {
		return failingPermissionStore{f.Store.Permissions()}
	}
	return f.Store.Permissions()
}

type failingPermissionStore struct{ accesstest.PermissionStore }

func (failingPermissionStore) ForPrincipal(
	context.Context,
	string,
	[]string,
) ([]accesstest.Permission, error) {
	return nil, errBoom
}

func (f faultyRepos) Including(ctx context.Context, key string) ([]string, error) {
	if f.fail["including"] {
		return nil, errBoom
	}
	return f.RepoStore.Including(ctx, key) //nolint:wrapcheck // test double
}

type faultyRepos struct {
	artport.RepoStore
	fail map[string]bool
}

func (f faultyRepos) List(ctx context.Context, rf artport.RepoFilter) ([]repo.Config, error) {
	if f.fail["list"] {
		return nil, errBoom
	}
	return f.RepoStore.List(ctx, rf) //nolint:wrapcheck // test double
}

// Page fails under "list" too: Get Repositories reads its window there.
func (f faultyRepos) Page(ctx context.Context, l artport.RepoListing) (artport.RepoPage, error) {
	if f.fail["list"] {
		return artport.RepoPage{}, errBoom
	}
	return f.RepoStore.Page(ctx, l) //nolint:wrapcheck // test double
}

// Get fails for every key under "get", or for one key under "get:<key>".
func (f faultyRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if f.fail["get"] || f.fail["get:"+key] {
		return repo.Config{}, errBoom
	}
	return f.RepoStore.Get(ctx, key) //nolint:wrapcheck // test double
}

func (f faultyRepos) Create(ctx context.Context, c repo.Config) error {
	if f.fail["create"] {
		return errBoom
	}
	return f.RepoStore.Create(ctx, c) //nolint:wrapcheck // test double
}

func (f faultyRepos) Update(ctx context.Context, c repo.Config) error {
	if f.fail["update"] {
		return errBoom
	}
	return f.RepoStore.Update(ctx, c) //nolint:wrapcheck // test double
}

func (f faultyRepos) Delete(ctx context.Context, key string) error {
	if f.fail["delete"] {
		return errBoom
	}
	return f.RepoStore.Delete(ctx, key) //nolint:wrapcheck // test double
}

func jsonBody(t *testing.T, rec *httptest.ResponseRecorder, into any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
}

func TestAccListRepositories(t *testing.T) {
	w := newRepoWorld(t)
	w.create(
		repo.Config{
			Key:         "maven-local",
			Class:       repo.Local,
			PackageType: repo.Maven,
			Description: "jars",
		},
		repo.Config{
			Key: "npm-remote", Class: repo.Remote, PackageType: repo.NPM, URL: "https://r.example",
			ProjectKey: "proj", Environments: []string{"DEV"},
		},
	)
	type entry struct {
		Key, Type, PackageType, URL, Description string
	}
	var got []entry
	rec := w.do("GET", "/artifactory/api/repositories?type=local&packageType=MAVEN", "admin", "")
	jsonBody(t, rec, &got)
	if rec.Code != 200 || len(got) != 1 || got[0] != (entry{
		Key: "maven-local", Type: "LOCAL", PackageType: "Maven",
		URL: "https://reg.example/artifactory/maven-local", Description: "jars",
	}) {
		t.Fatalf("filtered list %d %+v", rec.Code, got)
	}
	// The list spells each type as Artifactory's RepoType names it, rpm as
	// YUM, and a filter matches either spelling without case.
	w.create(repo.Config{Key: "rpm-local", Class: repo.Local, PackageType: repo.RPM})
	for _, filter := range []string{"rpm", "yum", "YUM"} {
		jsonBody(
			t,
			w.do("GET", "/artifactory/api/repositories?packageType="+filter, "admin", ""),
			&got,
		)
		if len(got) != 1 || got[0].Key != "rpm-local" || got[0].PackageType != "YUM" {
			t.Fatalf("packageType=%s: %+v", filter, got)
		}
	}
	jsonBody(
		t,
		w.do("GET", "/artifactory/api/repositories?packageType=BuildInfo", "admin", ""),
		&got,
	)
	if len(got) != 1 || got[0].Key != "artifactory-build-info" ||
		got[0].PackageType != "BuildInfo" {
		t.Fatalf("build-info: %+v", got)
	}
	jsonBody(
		t,
		w.do("GET", "/artifactory/api/repositories?packageType=ReleaseBundles", "admin", ""),
		&got,
	)
	if len(got) != 1 || got[0] != (entry{
		Key: "release-bundles", Type: "LOCAL", PackageType: "ReleaseBundles",
		URL: "https://reg.example/artifactory/release-bundles", Description: "Release Bundles repository",
	}) {
		t.Fatalf("release bundles: %+v", got)
	}
	jsonBody(t, w.do("GET", "/artifactory/api/repositories?project=proj", "admin", ""), &got)
	if len(got) != 1 || got[0].Key != "npm-remote" {
		t.Fatalf("project filter %+v", got)
	}
	if rec := w.do(
		"GET",
		"/artifactory/api/repositories?type=distribution",
		"admin",
		"",
	); rec.Body.String() != "[]\n" {
		t.Fatalf("distribution %s", rec.Body)
	}
	rec = w.do("GET", "/artifactory/api/repositories", "reader", "", "Accept", mediaDetails)
	jsonBody(t, rec, &got)
	// The four readable: the two created, and the build-info and release
	// bundles system repositories.
	if rec.Header().Get("Content-Type") != mediaDetails || len(got) != 5 {
		t.Fatalf("reader with vendor type: %s %+v", rec.Header().Get("Content-Type"), got)
	}
	w.fail["list"] = true
	if rec := w.do("GET", "/artifactory/api/repositories", "admin", ""); rec.Code != 500 ||
		strings.Contains(rec.Body.String(), "boom") {
		t.Fatalf("store failure %d %s", rec.Code, rec.Body)
	}
}

// A remote's entry carries its upstream URL and, when the remote shares its
// configuration, where to read it; no other entry has a configuration
// (7.161.26's RepositoriesResource.addRemoteRepoDetails and
// RepositoriesUtils.addNonRemoteRepoConfigDetails) (#1493). The streamed
// and the paged list build the same entries.
func TestAccListRemoteEntries(t *testing.T) {
	w := newRepoWorld(t)
	w.create(
		repo.Config{
			Key: "shared", Class: repo.Remote, URL: "https://up.example/m2",
			ShareConfiguration: new(true),
		},
		repo.Config{Key: "private", Class: repo.Remote, URL: "https://up.example/npm"},
		repo.Config{Key: "jars", Class: repo.Local, ShareConfiguration: new(true)},
	)
	want := map[string]map[string]any{
		"shared": {
			"key":           "shared",
			"type":          "REMOTE",
			"packageType":   "Generic",
			"url":           "https://up.example/m2",
			"configuration": "https://reg.example/artifactory/api/repositories/shared/configuration",
		},
		"private": {
			"key": "private", "type": "REMOTE", "packageType": "Generic",
			"url": "https://up.example/npm",
		},
		"jars": {
			"key": "jars", "type": "LOCAL", "packageType": "Generic",
			"url": "https://reg.example/artifactory/jars",
		},
	}
	for _, query := range []string{"", "?limit=100"} {
		var got []map[string]any
		jsonBody(t, w.do("GET", "/artifactory/api/repositories"+query, "reader", ""), &got)
		seen := 0
		for _, e := range got {
			key, _ := e["key"].(string)
			if entry, ok := want[key]; ok {
				seen++
				if !reflect.DeepEqual(e, entry) {
					t.Errorf("%q %s: %v, want %v", query, key, e, entry)
				}
			}
		}
		if seen != len(want) {
			t.Errorf("%q: %d of %d entries in %v", query, seen, len(want), got)
		}
	}
}

// A remote created or updated with a user name and password in its URL
// keeps them as its username and password, through the single and batch
// create and update alike: every read gives the URL without them, and
// without the query and fragment that go with them, the username, and no
// password. A URL with a user name only is kept as it was sent (#1510).
func TestAccRemoteURLCredentialsMoveOnSave(t *testing.T) {
	w := newRepoWorld(t)
	const plain = `{"rclass":"remote","packageType":"generic","url":"https://up.example/plain"}`
	for _, step := range []struct{ method, path, body string }{
		{
			"PUT", "/artifactory/api/repositories/zz-private",
			`{"rclass":"remote","packageType":"generic","url":"https://u:p@up.example/private"}`,
		},
		{
			"PUT", "/artifactory/api/repositories/zz-user",
			`{"rclass":"remote","packageType":"generic","url":"https://u@up.example/private"}`,
		},
		{
			"PUT", "/artifactory/api/v2/repositories/batch",
			`[{"key":"zz-batch","rclass":"remote","packageType":"generic",` +
				`"url":"https://b:q@up.example/batch?x=1#f"}]`,
		},
		{"PUT", "/artifactory/api/repositories/zz-updated", plain},
		{
			"POST", "/artifactory/api/repositories/zz-updated",
			`{"url":"https://c:r@up.example/updated","username":"other","password":"secret"}`,
		},
		{"PUT", "/artifactory/api/repositories/zz-batch-updated", plain},
		{
			"POST", "/artifactory/api/v2/repositories/batch",
			`[{"key":"zz-batch-updated","url":"https://d:s@up.example/batch-updated"}]`,
		},
	} {
		if rec := w.do(step.method, step.path, "admin", step.body); rec.Code/100 != 2 {
			t.Fatalf("%s %s: %d %s", step.method, step.path, rec.Code, rec.Body)
		}
	}
	type saved struct{ url, username, password string }
	want := map[string]saved{
		"zz-private":       {"https://up.example/private", "u", "p"},
		"zz-user":          {"https://u@up.example/private", "", ""},
		"zz-batch":         {"https://up.example/batch", "b", "q"},
		"zz-updated":       {"https://up.example/updated", "c", "r"},
		"zz-batch-updated": {"https://up.example/batch-updated", "d", "s"},
	}
	var configurations map[string][]map[string]any
	jsonBody(
		t,
		w.do("GET", "/artifactory/api/repositories/configurations", "admin", ""),
		&configurations,
	)
	var batch map[string]map[string]any
	jsonBody(t, w.do("GET", "/artifactory/api/v2/repositories/batch?names="+
		strings.Join(slices.Collect(maps.Keys(want)), ","), "admin", ""), &batch)
	var list []map[string]any
	jsonBody(t, w.do("GET", "/artifactory/api/repositories", "reader", ""), &list)
	for key, want := range want {
		c := w.stored(key)
		if got := (saved{c.URL, c.Username, c.Password}); got != want {
			t.Errorf("%s stored %+v, want %+v", key, got, want)
		}
		reads := map[string]map[string]any{"batch": batch[key]}
		for name, path := range map[string]string{
			"v1": "/artifactory/api/repositories/", "v2": "/artifactory/api/v2/repositories/",
		} {
			var doc map[string]any
			jsonBody(t, w.do("GET", path+key, "admin", ""), &doc)
			reads[name] = doc
		}
		for _, doc := range configurations["REMOTE"] {
			if doc["key"] == key {
				reads["configurations"] = doc
			}
		}
		for name, doc := range reads {
			username, _ := doc["username"].(string)
			if doc["url"] != want.url || username != want.username {
				t.Errorf("%s %s: url %v username %v, want %+v", key, name, doc["url"],
					doc["username"], want)
			}
			if _, ok := doc["password"]; ok && want.password != "" {
				t.Errorf("%s %s: password %v", key, name, doc["password"])
			}
		}
		if len(reads) != 4 || reads["batch"] == nil {
			t.Errorf("%s: read by %v only", key, slices.Collect(maps.Keys(reads)))
		}
		i := slices.IndexFunc(list, func(e map[string]any) bool { return e["key"] == key })
		if i < 0 || list[i]["url"] != want.url {
			t.Errorf("%s listed %v, want url %s", key, list, want.url)
		}
	}
}

func TestAccGetRepository(t *testing.T) {
	w := newRepoWorld(t)
	w.create(repo.Config{
		Key: "up", Class: repo.Remote, URL: "https://up.example", Username: "u", Password: "secret",
		CustomHTTPHeaders: []repo.CustomHTTPHeader{{Name: "X-Key", Value: "k", Sensitive: true}},
	})
	rec := w.do("GET", "/artifactory/api/repositories/up", "admin", "", "Accept", mediaRemote)
	var full map[string]any
	jsonBody(t, rec, &full)
	if rec.Header().Get("Content-Type") != mediaRemote || full["username"] != "u" ||
		full["password"] != nil || !strings.Contains(rec.Body.String(), `"value":""`) {
		t.Fatalf("admin view %s %s", rec.Header().Get("Content-Type"), rec.Body)
	}
	var public map[string]any
	jsonBody(t, w.do("GET", "/artifactory/api/repositories/up", "reader", ""), &public)
	if public["key"] != "up" || public["url"] != nil || public["username"] != nil ||
		public["description"] != "" || public["notes"] != "" {
		t.Fatalf("reader view %v", public)
	}
	// v2 keeps only the fields of the package type: generic has no Maven
	// fields, which v1 fills by default. Both send an empty description,
	// notes and property sets rather than leaving them out.
	w.create(repo.Config{Key: "gen", Class: repo.Local})
	var v1, v2 map[string]any
	jsonBody(t, w.do("GET", "/artifactory/api/repositories/gen", "admin", ""), &v1)
	jsonBody(t, w.do("GET", "/artifactory/api/v2/repositories/gen", "admin", ""), &v2)
	if v1["handleReleases"] == nil || v2["handleReleases"] != nil || v2["key"] != "gen" ||
		v1["checksumPolicyType"] == nil || v2["checksumPolicyType"] != nil ||
		v1["forceMetadataNameVersion"] == nil || v2["forceMetadataNameVersion"] != nil {
		t.Fatalf("v1 %v\nv2 %v", v1, v2)
	}
	for name, doc := range map[string]map[string]any{"v1": v1, "v2": v2} {
		if sets, ok := doc["propertySets"].([]any); !ok || len(sets) != 0 ||
			doc["description"] != "" || doc["notes"] != "" {
			t.Fatalf("%s empty fields %v", name, doc)
		}
	}
	for class, media := range map[repo.Class]string{
		repo.Local: mediaLocal, repo.Remote: mediaRemote, repo.Virtual: mediaVirtual,
		repo.Federated: mediaFederated,
	} {
		key := "m-" + string(class)
		c := repo.Config{
			Key:          key,
			Class:        class,
			URL:          "https://u.example",
			Repositories: []string{"gen"},
		}
		w.create(c)
		for _, path := range []string{"/artifactory/api/repositories/", "/artifactory/api/v2/repositories/"} {
			if rec := w.do(
				"GET",
				path+key,
				"admin",
				"",
				"Accept",
				media,
			); rec.Header().
				Get("Content-Type") !=
				media {
				t.Errorf("%s%s: %s", path, key, rec.Header().Get("Content-Type"))
			}
		}
	}
	w.fail["get"] = true
	if rec := w.do("GET", "/artifactory/api/repositories/gen", "admin", ""); rec.Code != 500 {
		t.Fatalf("store failure %d", rec.Code)
	}
}

// A repository without environments reads "environments":[]. That comes
// from repo.Config's MarshalJSON, which the plain JSON and remote media type
// responses reach only through a generated delegation (oapi-codegen v2.9.0
// stopped generating it, OAS-04, #2595); without it the field is left out.
func TestAccGetRepositoryWritesEmptyEnvironments(t *testing.T) {
	w := newRepoWorld(t)
	w.create(
		repo.Config{Key: "gen", Class: repo.Local},
		repo.Config{Key: "up", Class: repo.Remote, URL: "https://up.example"},
	)
	for _, path := range []string{"/artifactory/api/repositories/", "/artifactory/api/v2/repositories/"} {
		for _, read := range []struct{ key, accept string }{{"gen", ""}, {"up", ""}, {"up", mediaRemote}} {
			headers := []string{}
			if read.accept != "" {
				headers = []string{"Accept", read.accept}
			}
			rec := w.do("GET", path+read.key, "admin", "", headers...)
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"environments":[]`) {
				t.Errorf("%s%s %q: %d %s", path, read.key, read.accept, rec.Code, rec.Body)
			}
		}
	}
}

func TestAccAllConfigurationsAndExistence(t *testing.T) {
	w := newRepoWorld(t)
	w.create(
		repo.Config{Key: "a", Class: repo.Local, PackageType: repo.NPM},
		repo.Config{Key: "b", Class: repo.Remote, URL: "https://u.example", Password: "secret"},
		repo.Config{Key: "c", Class: repo.Virtual, Repositories: []string{"a"}},
		repo.Config{Key: "d", Class: repo.Federated},
	)
	var groups map[string][]map[string]any
	rec := w.do(
		"GET",
		"/artifactory/api/repositories/configurations",
		"admin",
		"",
		"Accept",
		mediaConfigs,
	)
	jsonBody(t, rec, &groups)
	// The seeded build-info and release bundles repositories are local as
	// well; RELEASE_BUNDLE stays empty [I].
	if rec.Header().Get("Content-Type") != mediaConfigs || len(groups["LOCAL"]) != 3 ||
		len(groups["REMOTE"]) != 1 || groups["REMOTE"][0]["password"] != nil ||
		len(
			groups["VIRTUAL"],
		) != 1 || len(groups["FEDERATED"]) != 1 || groups["RELEASE_BUNDLE"] == nil ||
		len(groups["RELEASE_BUNDLE"]) != 0 {
		t.Fatalf("groups %s", rec.Body)
	}
	// Each entry has the v2 read's fields for its package type (#457).
	for _, c := range groups["FEDERATED"] {
		if _, ok := c["checksumPolicyType"]; ok {
			t.Errorf("a generic repository lists Maven fields: %v", c)
		}
		if c["includesPattern"] != "**/*" || c["propertySets"] == nil {
			t.Errorf("common fields missing: %v", c)
		}
	}
	jsonBody(
		t,
		w.do(
			"GET",
			"/artifactory/api/repositories/configurations?packageType=npm&repoType=local",
			"admin",
			"",
		),
		&groups,
	)
	if len(groups["LOCAL"]) != 1 || len(groups["REMOTE"]) != 0 {
		t.Fatalf("filtered groups %v", groups)
	}

	type existence struct {
		Exists            bool
		MatchingRepoTypes []string
		ProjectKey        *string
	}
	var e existence
	jsonBody(
		t,
		w.do(
			"GET",
			"/artifactory/api/repositories/existence?type=virtual&type=releaseBundle",
			"admin",
			"",
		),
		&e,
	)
	if !e.Exists || !slices.Equal(e.MatchingRepoTypes, []string{"VIRTUAL", "RELEASE_BUNDLE"}) {
		t.Fatalf("existence %+v", e)
	}
	jsonBody(
		t,
		w.do("GET", "/artifactory/api/repositories/existence?projectKey=none", "admin", ""),
		&e,
	)
	if e.Exists || len(e.MatchingRepoTypes) != 4 || e.ProjectKey == nil || *e.ProjectKey != "none" {
		t.Fatalf("existence in a project %+v", e)
	}
	w.fail["list"] = true
	for _, path := range []string{
		"/artifactory/api/repositories/configurations", "/artifactory/api/repositories/existence",
	} {
		if rec := w.do("GET", path, "admin", ""); rec.Code != 500 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

// The shared remote configuration is the remote's masked descriptor, the
// same for every signed-in caller: 7.161.26's RepositoriesResource admits
// ROLE_ADMIN and ROLE_USER alike, and RepoConfigurationResource answers
// the HttpRepoDescriptor with its credentials, proxy, local address and
// property sets cleared (maskData) (#1493).
func TestAccSharedRemoteConfiguration(t *testing.T) {
	w := newRepoWorld(t)
	w.create(repo.Config{
		Key: "up", Class: repo.Remote, URL: "https://up.example", Username: "u", Password: "p",
		ShareConfiguration: new(true), Proxy: "corp", LocalAddress: "10.0.0.1",
		PropertySets: []string{"artifactory"},
		CustomHTTPHeaders: []repo.CustomHTTPHeader{
			{Name: "X-Token", Value: "secret", Sensitive: true}, {Name: "X-Team", Value: "build"},
		},
	})
	want := `{"@class": "org.artifactory.descriptor.repo.HttpRepoDescriptor", "key": "up",
		"allowAnyHostAuth": false, "socketTimeoutMillis": 15000,
		"enableCookieManagement": false, "enableTokenAuthentication": false,
		"disableProxy": false, "propagateQueryParams": false,
		"disableUrlNormalization": false, "retrieveSha256FromServer": false,
		"customHttpHeader": [{"name": "X-Token", "value": "", "sensitive": true},
			{"name": "X-Team", "value": "build", "sensitive": false}],
		"type": "Generic", "includesPattern": "**/*", "dockerApiVersion": "V2",
		"forceNugetAuthentication": false, "forceConanAuthentication": false,
		"ddebSupported": false, "signedUrlTtl": 90, "blackedOut": false,
		"handleReleases": true, "handleSnapshots": true, "maxUniqueSnapshots": 0,
		"maxUniqueTags": 0, "blockPushingSchema1": true, "suppressPomConsistencyChecks": true,
		"archiveBrowsingEnabled": false, "priorityResolution": false,
		"storeArtifactsLocally": true, "fetchJarsEagerly": false, "fetchSourcesEagerly": false,
		"shareConfiguration": true, "url": "https://up.example", "hardFail": false,
		"offline": false, "retrievalCachePeriodSecs": 7200, "metadataRetrievalTimeoutSecs": 60,
		"assumedOfflinePeriodSecs": 300, "missedRetrievalCachePeriodSecs": 1800,
		"unusedArtifactsCleanupPeriodHours": 0, "synchronizeProperties": false,
		"listRemoteFolderItems": false, "bypassHeadRequests": false, "rejectInvalidJars": false,
		"blockMismatchingMimeTypes": true, "repoLayoutRef": "maven-2-default",
		"xray": {"enabled": false, "dataTtl": 90, "xrayNotAvailableMode": null},
		"downloadRedirect": {"enabled": false}, "cdnRedirect": {"enabled": false},
		"remoteRepoChecksumPolicyType": "GEN_IF_ABSENT",
		"contentSynchronisation": {"enabled": false, "statistics": {"enabled": false},
			"properties": {"enabled": false}, "source": {"originAbsenceDetection": false}}}`
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(want)); err != nil {
		t.Fatal(err)
	}
	const path = "/artifactory/api/repositories/up/configuration"
	for _, tc := range []struct{ as, accept, media string }{
		{"reader", mediaShared, mediaShared},
		{"reader", "", "application/json"},
		{"admin", "", "application/json"},
	} {
		rec := w.do("GET", path, tc.as, "", "Accept", tc.accept)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != tc.media ||
			rec.Body.String() != compact.String()+"\n" {
			t.Errorf("%s %q: %d %s\n%s", tc.as, tc.accept, rec.Code,
				rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	w.fail["get"] = true
	if rec := w.do("GET", path, "admin", ""); rec.Code != 500 {
		t.Fatalf("store failure %d", rec.Code)
	}
}

// A key that names no remote, or a remote that does not share its
// configuration, answers 404 to every caller, administrators included:
// getRemoteDescriptor answers Response.status(SC_NOT_FOUND) for anything but
// a shared remote, and RestResponseFilter gives that entity-less response
// the error envelope with the reason phrase (#1493).
func TestAccSharedRemoteConfigurationNotFound(t *testing.T) {
	w := newRepoWorld(t)
	w.create(
		repo.Config{Key: "private", Class: repo.Remote, URL: "https://up.example"},
		repo.Config{
			Key: "off", Class: repo.Remote, URL: "https://up.example",
			ShareConfiguration: new(false),
		},
		repo.Config{Key: "local", Class: repo.Local, ShareConfiguration: new(true)},
	)
	for _, key := range []string{"private", "off", "local", "missing"} {
		for _, as := range []string{"admin", "reader"} {
			rec := w.do("GET", "/artifactory/api/repositories/"+key+"/configuration", as, "")
			if rec.Code != http.StatusNotFound ||
				rec.Body.String() != `{"errors":[{"message":"Not Found","status":404}]}`+"\n" ||
				rec.Header().Get("Content-Type") != "application/json" {
				t.Errorf("%s as %s: %d %q %s", key, as, rec.Code,
					rec.Header().Get("Content-Type"), rec.Body)
			}
		}
	}
}

func TestAccBatchRead(t *testing.T) {
	w := newRepoWorld(t)
	w.create(repo.Config{Key: "a", Class: repo.Local}, repo.Config{Key: "b", Class: repo.Local})
	var got map[string]map[string]any
	rec := w.do(
		"GET",
		"/artifactory/api/v2/repositories/batch?names=a,missing&names=b&names=a",
		"reader",
		"",
	)
	jsonBody(t, rec, &got)
	// JFrog's batchByName sample sends the empty description and notes.
	if len(got) != 2 || got["a"]["key"] != "a" || got["a"]["handleReleases"] != nil ||
		got["a"]["description"] != "" || got["a"]["notes"] != "" {
		t.Fatalf("batch %s", rec.Body)
	}
	names := make([]string, 0, repoBatchLimit+1)
	for i := range repoBatchLimit + 1 {
		names = append(
			names,
			"r"+strings.Repeat("x", i%3)+string(rune('a'+i%26))+string(rune('a'+i/26)),
		)
	}
	if rec := w.do(
		"GET",
		"/artifactory/api/v2/repositories/batch?names="+strings.Join(names, ","),
		"admin",
		"",
	); rec.Code != 400 {
		t.Fatalf("over the limit %d", rec.Code)
	}
	w.fail["get"] = true
	if rec := w.do(
		"GET",
		"/artifactory/api/v2/repositories/batch?names=a",
		"admin",
		"",
	); rec.Code != 500 {
		t.Fatalf("store failure %d", rec.Code)
	}
}

func TestAccCreateRepository(t *testing.T) {
	w := newRepoWorld(t)
	rec := w.do("PUT", "/artifactory/api/repositories/from-path", "admin",
		`{"key":"from-body","rclass":"local","packageType":"npm"}`)
	if rec.Code != 200 || rec.Body.String() != "Successfully created repository 'from-path'" ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("create %d %q %s", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
	c := w.stored("from-path")
	if c.PackageType != repo.NPM || c.IncludesPattern == nil || *c.IncludesPattern != "**/*" {
		t.Fatalf("stored %+v", c)
	}
	// A vendor media type is accepted as the body type.
	if rec := w.do("PUT", "/artifactory/api/repositories/vendor", "admin", `{"rclass":"local"}`,
		"Content-Type", mediaLocal); rec.Code != 200 {
		t.Fatalf("vendor body %d %s", rec.Code, rec.Body)
	}
	if rec := w.do("PUT", "/artifactory/api/repositories/virt", "admin",
		`{"rclass":"virtual","repositories":["from-path"]}`); rec.Code != 200 {
		t.Fatalf("virtual %d %s", rec.Code, rec.Body)
	}
	var e struct {
		Errors []struct{ Message string }
	}
	jsonBody(
		t,
		w.do("PUT", "/artifactory/api/repositories/FROM-PATH", "admin", `{"rclass":"local"}`),
		&e,
	)
	if e.Errors[0].Message != msgKeyExists {
		t.Fatalf("exists %+v", e)
	}
	if rec := w.do("PUT", "/artifactory/api/repositories/nobody", "admin", ""); rec.Code != 400 {
		t.Fatalf("no body %d %s", rec.Code, rec.Body)
	}
	w.fail["create"] = true
	if rec := w.do(
		"PUT",
		"/artifactory/api/repositories/x",
		"admin",
		`{"rclass":"local"}`,
	); rec.Code != 500 {
		t.Fatalf("store failure %d", rec.Code)
	}
	w.fail["list"] = true
	if rec := w.do(
		"PUT",
		"/artifactory/api/repositories/y",
		"admin",
		`{"rclass":"local"}`,
	); rec.Code != 500 {
		t.Fatalf("list failure %d", rec.Code)
	}
}

// Each class accepts the package types 7.x does and stores them with no
// handler behind them; the fields the clients send are kept and read back;
// the documented defaults and minimums apply (#396).
func TestAccRepositoriesAs7x(t *testing.T) {
	w := newRepoWorld(t)
	create := func(key, body string, want int) {
		t.Helper()
		if rec := w.do(
			"PUT",
			"/artifactory/api/repositories/"+key,
			"admin",
			body,
		); rec.Code != want {
			t.Errorf("create %s: %d %s", key, rec.Code, rec.Body)
		}
	}
	create("hex-local", `{"rclass":"local","packageType":"hex"}`, 200)
	create("nix-local", `{"rclass":"local","packageType":"nix"}`, 200)
	create("ml-local", `{"rclass":"local","packageType":"machinelearning"}`, 200)
	create(
		"bazel-remote",
		`{"rclass":"remote","packageType":"bazelmodules","url":"https://bcr.bazel.build"}`,
		200,
	)
	create(
		"ide-remote",
		`{"rclass":"remote","packageType":"jetbrainsplugins","url":"https://plugins.jetbrains.com"}`,
		200,
	)
	create("pods-virtual", `{"rclass":"virtual","packageType":"cocoapods"}`, 200)
	create(
		"p2-virtual",
		`{"rclass":"virtual","packageType":"p2","p2Urls":["https://p2.example"]}`,
		200,
	)
	create("swift-federated", `{"rclass":"federated","packageType":"swift"}`, 200)
	create(
		"tf-federated",
		`{"rclass":"federated","packageType":"terraform","terraformType":"module"}`,
		200,
	)
	create(
		"ml-remote",
		`{"rclass":"remote","packageType":"machinelearning","url":"https://x"}`,
		400,
	)
	create("hex-federated", `{"rclass":"federated","packageType":"hex"}`, 200)
	// A client may federate build info, as the federated package-type page
	// lists buildinfo; 6.20 refuses a remote or virtual build-info
	// repository and a second local one, and 7.x creates the local ones
	// itself (#2583).
	create("builds-federated", `{"rclass":"federated","packageType":"buildinfo"}`, 200)
	create("builds-local", `{"rclass":"local","packageType":"buildinfo"}`, 400)
	create(
		"builds-remote",
		`{"rclass":"remote","packageType":"buildinfo","url":"https://up.example"}`,
		400,
	)
	create("builds-virtual", `{"rclass":"virtual","packageType":"buildinfo"}`, 400)
	type listed struct{ Key, Type, PackageType string }
	var builds []listed
	jsonBody(
		t,
		w.do("GET", "/artifactory/api/repositories?packageType=buildinfo", "admin", ""),
		&builds,
	)
	if !slices.Equal(builds, []listed{
		{api.BuildInfoRepository, "LOCAL", "BuildInfo"},
		{"builds-federated", "FEDERATED", "BuildInfo"},
	}) {
		t.Errorf("build-info list %+v", builds)
	}
	if c := w.stored("tf-federated"); c.TerraformType != repo.TerraformModule {
		t.Errorf("federated terraformType %q", c.TerraformType)
	}
	if c := w.stored("p2-virtual"); len(c.P2URLs) != 1 {
		t.Errorf("p2Urls %v", c.P2URLs)
	}

	// The documented string spelling is read; reads write a boolean.
	create(
		"gen-remote",
		`{"rclass":"remote","url":"https://up.example","listRemoteFolderItems":"false",`+
			`"curated":true,"passThrough":false,"propagateQueryParams":true,"retrieveSha256FromServer":true}`,
		200,
	)
	var got map[string]any
	jsonBody(t, w.do("GET", "/artifactory/api/repositories/gen-remote", "admin", ""), &got)
	for field, want := range map[string]any{
		"listRemoteFolderItems": false, "curated": true, "passThrough": false,
		"propagateQueryParams": true, "retrieveSha256FromServer": true,
	} {
		if got[field] != want {
			t.Errorf("%s = %v, want %v", field, got[field], want)
		}
	}

	// Each ecosystem's documented upstream and layout fill an omitted field.
	create(
		"bower-remote",
		`{"rclass":"remote","packageType":"bower","url":"https://up.example"}`,
		200,
	)
	create(
		"tf-remote",
		`{"rclass":"remote","packageType":"terraform","url":"https://up.example"}`,
		200,
	)
	create("sbt-local", `{"rclass":"local","packageType":"sbt"}`, 200)
	if c := w.stored("bower-remote"); c.BowerRegistryURL != repo.DefaultBowerRegistryURL {
		t.Errorf("bower %q", c.BowerRegistryURL)
	}
	if c := w.stored("tf-remote"); c.TerraformRegistryURL != repo.DefaultTerraformRegistryURL ||
		c.TerraformProvidersURL != repo.DefaultTerraformProvidersURL {
		t.Errorf("terraform %q %q", c.TerraformRegistryURL, c.TerraformProvidersURL)
	}
	if c := w.stored("sbt-local"); c.RepoLayoutRef != repo.LayoutSBT {
		t.Errorf("sbt layout %q", c.RepoLayoutRef)
	}

	// 30 seconds at least, on create and update, except on a smart remote.
	create(
		"fast-remote",
		`{"rclass":"remote","url":"https://up.example","retrievalCachePeriodSecs":29}`,
		400,
	)
	create("smart-remote", `{"rclass":"remote","url":"https://other.example/artifactory/libs",`+
		`"retrievalCachePeriodSecs":0,"contentSynchronisation":{"enabled":true}}`, 200)
	rec := w.do("POST", "/artifactory/api/repositories/gen-remote", "admin",
		`{"retrievalCachePeriodSecs":10}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "at least 30 seconds") {
		t.Errorf("update under the minimum %d %s", rec.Code, rec.Body)
	}
}

// An update never changes a key: a body key that differs from the path's in
// case answers the key mismatch's 400 on every package type, not a 500, and
// the seeded build-info repository takes updates (#472).
func TestAccUpdateKeepsTheKey(t *testing.T) {
	w := newRepoWorld(t)
	w.create(
		repo.Config{Key: "libs-local", Class: repo.Local, PackageType: repo.Maven},
		repo.Config{Key: "npm-local", Class: repo.Local, PackageType: repo.NPM},
	)
	var e struct {
		Errors []struct{ Message string }
	}
	for _, path := range []string{"libs-local", "npm-local"} {
		rec := w.do("POST", "/artifactory/api/repositories/"+path, "admin",
			`{"key":"`+strings.ToUpper(path)+`","description":"x"}`)
		jsonBody(t, rec, &e)
		if rec.Code != 400 || e.Errors[0].Message != "The repository key cannot be changed" {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	rec := w.do("POST", "/artifactory/api/v2/repositories/batch", "admin",
		`[{"key":"libs-local","description":"x"},{"key":"NPM-LOCAL","description":"x"}]`)
	if rec.Code != 404 {
		t.Errorf("batch with a respelled key: %d %s", rec.Code, rec.Body)
	}
	if c := w.stored("libs-local"); c.Description != "" {
		t.Errorf("a refused batch changed libs-local: %q", c.Description)
	}
	rec = w.do("POST", "/artifactory/api/repositories/"+api.BuildInfoRepository, "admin",
		`{"description":"builds","xrayIndex":true}`)
	if rec.Code != 200 {
		t.Fatalf("build-info update %d %s", rec.Code, rec.Body)
	}
	if c := w.stored(api.BuildInfoRepository); c.PackageType != repo.BuildInfo ||
		c.Description != "builds" || !*c.XrayIndex {
		t.Errorf("build-info %+v", c)
	}
	rec = w.do("POST", "/artifactory/api/v2/repositories/batch", "admin",
		`[{"key":"artifactory-build-info","packageType":"buildinfo","notes":"n"}]`)
	if rec.Code != 200 || w.stored(api.BuildInfoRepository).Notes != "n" {
		t.Errorf("build-info batch update %d %s", rec.Code, rec.Body)
	}
}

// The package type enumerations the OpenAPI document gives each class are
// the types internal/artifacts/api/repo accepts for it, in its order.
func TestAccPackageTypeEnumsMatchTheAcceptedTypes(t *testing.T) {
	doc := loadSpec(t, "artifactory.openapi.yaml")
	for class, name := range map[repo.Class]string{
		repo.Local: "PackageTypeLocal", repo.Remote: "PackageTypeRemote",
		repo.Virtual: "PackageTypeVirtual", repo.Federated: "PackageTypeFederated",
	} {
		var got, want []string
		for _, v := range doc.Components.Schemas[name].Value.Enum {
			s, _ := v.(string)
			got = append(got, s)
		}
		for _, pt := range repo.AllowedPackageTypes(class) {
			want = append(want, string(pt))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

func TestAccUpdateRepositoryMerges(t *testing.T) {
	w := newRepoWorld(t)
	inc := "libs/**"
	w.create(repo.Config{
		Key: "up", Class: repo.Remote, URL: "https://up.example", Description: "keep me",
		Notes: "old", IncludesPattern: &inc, Password: "secret",
		CustomHTTPHeaders: []repo.CustomHTTPHeader{{Name: "X-Key", Value: "k", Sensitive: true}},
	})
	// Read the masked configuration and write it back with one change: the
	// secrets survive, absent fields keep their values, null resets.
	var doc map[string]any
	jsonBody(t, w.do("GET", "/artifactory/api/repositories/up", "admin", ""), &doc)
	doc["notes"] = "new"
	doc["includesPattern"] = nil
	delete(doc, "description")
	body, _ := json.Marshal(doc)
	rec := w.do("POST", "/artifactory/api/repositories/up", "admin", string(body))
	if rec.Code != 200 || rec.Body.String() != "Successfully updated repository 'up'" {
		t.Fatalf("update %d %s", rec.Code, rec.Body)
	}
	c := w.stored("up")
	if c.Notes != "new" || c.Description != "keep me" || *c.IncludesPattern != "**/*" ||
		c.Password != "secret" || c.CustomHTTPHeaders[0].Value != "k" {
		t.Fatalf("merged %+v", c)
	}
	for name, patch := range map[string]string{
		"key":          `{"key":"other"}`,
		"package type": `{"packageType":"maven"}`,
		"class":        `{"rclass":42}`,
		"not json":     `{`,
		"not object":   `[]`,
		"invalid":      `{"url":null}`,
		"wrong type":   `{"description":7}`,
	} {
		if rec := w.do(
			"POST",
			"/artifactory/api/repositories/up",
			"admin",
			patch,
		); rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// A null immutable field is ignored rather than reset.
	if rec := w.do(
		"POST",
		"/artifactory/api/repositories/up",
		"admin",
		`{"rclass":null}`,
	); rec.Code != 200 {
		t.Fatalf("null class %d %s", rec.Code, rec.Body)
	}
	w.create(repo.Config{Key: "v", Class: repo.Virtual, Repositories: []string{"up"}})
	if rec := w.do(
		"POST",
		"/artifactory/api/repositories/v",
		"admin",
		`{"repositories":["ghost"]}`,
	); rec.Code != 400 {
		t.Fatalf("virtual member %d", rec.Code)
	}
	w.fail["update"] = true
	if rec := w.do(
		"POST",
		"/artifactory/api/repositories/up",
		"admin",
		`{"notes":"x"}`,
	); rec.Code != 500 {
		t.Fatalf("store failure %d", rec.Code)
	}
	w.fail["get"] = true
	if rec := w.do(
		"POST",
		"/artifactory/api/repositories/up",
		"admin",
		`{"notes":"x"}`,
	); rec.Code != 500 {
		t.Fatalf("get failure %d", rec.Code)
	}
}

func TestAccBatchCreateAndUpdate(t *testing.T) {
	w := newRepoWorld(t)
	w.create(repo.Config{Key: "existing", Class: repo.Local})
	// One bad entry leaves the whole batch unapplied.
	if rec := w.do("PUT", "/artifactory/api/v2/repositories/batch", "admin",
		`[{"key":"ok","rclass":"local"},{"key":"bad","rclass":"remote"}]`); rec.Code != 400 {
		t.Fatalf("bad batch %d", rec.Code)
	}
	if _, err := w.db.Repos().Get(context.Background(), "ok"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a rejected batch created a repository: %v", err)
	}
	for name, body := range map[string]string{
		"no key":          `[{"rclass":"local"}]`,
		"unknown member":  `[{"key":"vv","rclass":"virtual","repositories":["ghost"]}]`,
		"not a list":      `{}`,
		"repeated in one": `[{"key":"dup","rclass":"local"},{"key":"DUP","rclass":"local"}]`,
	} {
		if rec := w.do(
			"PUT",
			"/artifactory/api/v2/repositories/batch",
			"admin",
			body,
		); rec.Code/100 != 4 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// A virtual repository may list a member created in the same batch.
	rec := w.do(
		"PUT",
		"/artifactory/api/v2/repositories/batch",
		"admin",
		`[{"key":"m1","rclass":"local"},{"key":"vm","rclass":"virtual","repositories":["m1","existing"]}]`,
	)
	if rec.Code != 201 || rec.Body.String() !=
		"Successfully created repository 'm1'\nSuccessfully created repository 'vm'" {
		t.Fatalf("batch %d %q", rec.Code, rec.Body)
	}
	many := make([]string, repoBatchLimit+1)
	for i := range many {
		many[i] = `{"key":"k` + strings.Repeat("x", i) + `","rclass":"local"}`
	}
	if rec := w.do(
		"PUT",
		"/artifactory/api/v2/repositories/batch",
		"admin",
		"["+strings.Join(many, ",")+"]",
	); rec.Code != 400 {
		t.Fatalf("over the limit %d", rec.Code)
	}

	rec = w.do("POST", "/artifactory/api/v2/repositories/batch", "admin",
		`[{"key":"m1","notes":"one"},{"key":"existing","notes":"two"}]`)
	if rec.Code != 200 || w.stored("m1").Notes != "one" || w.stored("existing").Notes != "two" {
		t.Fatalf("batch update %d %s", rec.Code, rec.Body)
	}
	for name, body := range map[string]string{
		"invalid entry":  `[{"key":"m1","rclass":"remote"}]`,
		"unknown member": `[{"key":"vm","repositories":["ghost"]}]`,
		"not a list":     `{}`,
		"empty":          `[]`,
	} {
		if rec := w.do(
			"POST",
			"/artifactory/api/v2/repositories/batch",
			"admin",
			body,
		); rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	w.fail["update"] = true
	if rec := w.do(
		"POST",
		"/artifactory/api/v2/repositories/batch",
		"admin",
		`[{"key":"m1"}]`,
	); rec.Code != 500 {
		t.Fatalf("update failure %d", rec.Code)
	}
	w.fail["create"] = true
	if rec := w.do(
		"PUT",
		"/artifactory/api/v2/repositories/batch",
		"admin",
		`[{"key":"n1","rclass":"local"}]`,
	); rec.Code != 500 {
		t.Fatalf("create failure %d", rec.Code)
	}
	w.fail["get"] = true
	if rec := w.do(
		"POST",
		"/artifactory/api/v2/repositories/batch",
		"admin",
		`[{"key":"m1"}]`,
	); rec.Code != 500 {
		t.Fatalf("get failure %d", rec.Code)
	}
	w.fail["list"] = true
	if rec := w.do(
		"PUT",
		"/artifactory/api/v2/repositories/batch",
		"admin",
		`[{"key":"n2","rclass":"local"}]`,
	); rec.Code != 500 {
		t.Fatalf("list failure %d", rec.Code)
	}
}

// seedContent puts one file in key (in its cache when cached) referencing a
// blob, and a package.
func seedContent(t *testing.T, db *inmem.Store, key string, cached bool) {
	t.Helper()
	ctx := context.Background()
	sha := strings.Repeat("ab", 32)
	if _, err := db.Blobs().
		Ref(ctx, blob.Blob{Checksums: kernel.Checksums{SHA256: sha}, Size: 3}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Items().Put(ctx, artmodel.Item{
		RepoKey: key, Cached: cached, Name: "f.txt", Size: 3,
		Actual: kernel.Checksums{SHA256: sha},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Packages().
		Ensure(ctx, artmodel.Package{RepoKey: key, Type: repo.Generic, Name: "p"}); err != nil {
		t.Fatal(err)
	}
}

// buildInfoBlocked is JFrog's buildInfoBlocked example, spelled out rather
// than built from msgBuildInfo so a wrong format string fails the tests.
const buildInfoBlocked = "Deletion of Build Info repository artifactory-build-info is not allowed."

// TestAccDeleteRepositoryForgetsGrants: deleting a repository takes its key
// out of every permission target, so a repository created again under the
// key gives none of the old grants (#2509, 7.161.26's
// RepositoryServiceImpl.deleteRepoFromAllRelatedRepoAcls). The permission
// stays, naming no repository.
func TestAccDeleteRepositoryForgetsGrants(t *testing.T) {
	w := newItemWorld(t, false)
	const js = "Content-Type"
	create := func() {
		t.Helper()
		if rec := w.do("PUT", "/artifactory/api/repositories/lib", "admin",
			`{"rclass":"local","packageType":"generic"}`, js, "application/json"); rec.Code != 200 {
			t.Fatalf("create lib %d %s", rec.Code, rec.Body)
		}
		if rec := w.do("PUT", "/artifactory/lib/org/a.txt", "admin", "x"); rec.Code != 201 {
			t.Fatalf("deploy %d %s", rec.Code, rec.Body)
		}
	}
	create()
	if rec := w.do("POST", "/artifactory/api/v2/security/permissions/lib-readers", "admin",
		`{"name":"lib-readers","repo":{"repositories":["lib"],"include-patterns":["org/**"],`+
			`"actions":{"users":{"user":["read"]}}}}`, js, "application/json"); rec.Code != 201 {
		t.Fatalf("create permission %d %s", rec.Code, rec.Body)
	}
	if rec := w.do("GET", "/artifactory/lib/org/a.txt", "user", ""); rec.Code != 200 {
		t.Fatalf("user before the delete %d", rec.Code)
	}
	if rec := w.do("DELETE", "/artifactory/api/repositories/lib", "admin", ""); rec.Code != 200 {
		t.Fatalf("delete lib %d %s", rec.Code, rec.Body)
	}
	create()
	if rec := w.do("GET", "/artifactory/lib/org/a.txt", "user", ""); rec.Code != 403 {
		t.Fatalf("user on the recreated repository %d %s", rec.Code, rec.Body)
	}
	var perm struct {
		Repo struct {
			Repositories    []string `json:"repositories"`
			IncludePatterns []string `json:"include-patterns"`
			ExcludePatterns []string `json:"exclude-patterns"`
			Actions         struct{ Users map[string][]string }
		}
	}
	rec := w.do("GET", "/artifactory/api/v2/security/permissions/lib-readers", "admin", "")
	jsonBody(t, rec, &perm)
	// The patterns go with the last target (DV-218), where 7.x keeps
	// "org/**": the permission matches nothing either way.
	if rec.Code != 200 || perm.Repo.Repositories == nil || len(perm.Repo.Repositories) != 0 ||
		!slices.Equal(perm.Repo.IncludePatterns, []string{"**"}) || len(perm.Repo.ExcludePatterns) != 0 ||
		!slices.Equal(perm.Repo.Actions.Users["user"], []string{"read"}) {
		t.Fatalf("the permission after the delete %d %s", rec.Code, rec.Body)
	}
}

func TestAccDeleteRepository(t *testing.T) {
	w := newRepoWorld(t)
	ctx := context.Background()
	w.create(
		repo.Config{Key: "up", Class: repo.Remote, URL: "https://up.example"},
		repo.Config{Key: "lib", Class: repo.Local},
		repo.Config{
			Key: "v", Class: repo.Virtual, Repositories: []string{"up", "lib"},
			DefaultDeploymentRepo: "lib",
		},
	)
	seedContent(t, w.db, "up", true)
	seedContent(t, w.db, "lib", false)
	remoteConfig := w.stored("up")
	oldClient, err := w.remoteHTTP.Client(remoteConfig, remote.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		RepoKey               string
		StatusMsg             string
		DeletedArtifactsCount int64
		Success               bool
	}
	rec := w.do("DELETE", "/artifactory/api/repositories/up", "admin", "")
	jsonBody(t, rec, &report)
	if rec.Code != 200 || !report.Success || report.DeletedArtifactsCount != 1 ||
		report.StatusMsg != "Repository 'up' and all its content have been removed successfully." {
		t.Fatalf("delete %d %+v", rec.Code, report)
	}
	newClient, err := w.remoteHTTP.Client(remoteConfig, remote.Options{})
	if err != nil || newClient == oldClient {
		t.Fatalf("deleted repository reused its client: %v", err)
	}
	if _, err := w.db.Items().Get(ctx, "up", true, "f.txt"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the cache survived: %v", err)
	}
	if pkgs, _, _ := w.db.Packages().List(ctx, "up", kernel.Page{}); len(pkgs) != 0 {
		t.Fatalf("packages survived: %v", pkgs)
	}
	// The cache's reference is released; lib still references the blob.
	if v := w.stored("v"); !slices.Equal(v.Repositories, []string{"lib"}) {
		t.Fatalf("virtual members %v", v.Repositories)
	}
	sha := strings.Repeat("ab", 32)
	if b, err := w.db.Blobs().Get(ctx, sha); err != nil || b.Refs != 1 {
		t.Fatalf("blob after the remote %+v %v", b, err)
	}
	// Deleting lib moves its file to the trash can, whose entry keeps the
	// last reference until it is purged (#504).
	if rec := w.do("DELETE", "/artifactory/api/repositories/lib", "admin", ""); rec.Code != 200 {
		t.Fatalf("delete lib %d", rec.Code)
	}
	if b, err := w.db.Blobs().Get(ctx, sha); err != nil || b.Refs != 1 {
		t.Fatalf("blob after lib %+v %v", b, err)
	}
	if kept, err := w.db.Trash().
		Find(ctx, "lib", "f.txt"); err != nil || len(kept) != 1 || kept[0].DeletedBy != "admin" {
		t.Fatalf("trashed %+v %v", kept, err)
	}
	if rec := w.do("POST", "/artifactory/api/trash/empty", "admin", ""); rec.Code != 202 {
		t.Fatalf("empty %d", rec.Code)
	}
	if b, err := w.db.Blobs().Get(ctx, sha); err != nil || b.Refs != 0 {
		t.Fatalf("blob after emptying %+v %v", b, err)
	}
	if v := w.stored("v"); len(v.Repositories) != 0 || v.DefaultDeploymentRepo != "" {
		t.Fatalf("virtual %+v", v)
	}
	var failure struct {
		StatusMsg string
		Success   bool
		Errors    []any
	}
	jsonBody(t, w.do("DELETE", "/artifactory/api/repositories/v", "reader", ""), &failure)
	if failure.Success || failure.Errors == nil || failure.StatusMsg !=
		"Cannot delete repository: 'v', Reason: User: ('reader') has insufficient permission to delete repositories: v" {
		t.Fatalf("forbidden %+v", failure)
	}
	// The build-info repository is a 403 in any spelling, named by its key;
	// the trash can, the support bundle and the release bundles repositories
	// are a 400.
	for _, c := range []struct {
		key  string
		code int
		msg  string
	}{
		{api.BuildInfoRepository, 403, buildInfoBlocked},
		{"Artifactory-Build-Info", 403, buildInfoBlocked},
		{"auto-trashcan", 400, msgProtected},
		{"JFrog-Support-Bundle", 400, msgProtected},
		{api.ReleaseBundlesRepository, 400, msgProtected},
		{"Release-Bundles", 400, msgProtected},
	} {
		rec := w.do("DELETE", "/artifactory/api/repositories/"+c.key, "admin", "")
		jsonBody(t, rec, &failure)
		if rec.Code != c.code || failure.Success || failure.StatusMsg != c.msg {
			t.Fatalf("%s: %d %s", c.key, rec.Code, rec.Body)
		}
	}
	w.fail["delete"] = true
	if rec := w.do("DELETE", "/artifactory/api/repositories/v", "admin", ""); rec.Code != 500 ||
		strings.Contains(rec.Body.String(), "boom") {
		t.Fatalf("store failure %d %s", rec.Code, rec.Body)
	}
	w.fail["get"] = true
	if rec := w.do("DELETE", "/artifactory/api/repositories/v", "admin", ""); rec.Code != 500 {
		t.Fatalf("get failure %d", rec.Code)
	}
}

func TestAccBatchDelete(t *testing.T) {
	w := newRepoWorld(t)
	w.create(repo.Config{Key: "a", Class: repo.Local}, repo.Config{Key: "b", Class: repo.Local})
	var report struct {
		Reports       []map[string]any
		StatusMessage string
	}
	rec := w.do("DELETE", "/artifactory/api/v2/repositories/batch", "admin", `["a","missing"]`)
	jsonBody(t, rec, &report)
	if rec.Code != 200 || report.StatusMessage != msgAllRemoved || len(report.Reports) != 2 ||
		report.Reports[1]["statusMsg"] != "Cannot delete repository: 'missing', repository config does not exist" {
		t.Fatalf("batch %d %s", rec.Code, rec.Body)
	}
	var failFast struct{ StatusMessage string }
	rec = w.do("DELETE", "/artifactory/api/v2/repositories/batch", "reader", `["b"]`)
	jsonBody(t, rec, &failFast)
	if rec.Code != 403 || !strings.Contains(failFast.StatusMessage, "('reader')") {
		t.Fatalf("forbidden %d %s", rec.Code, rec.Body)
	}
	// A refused key fails the batch before anything is deleted, with a
	// statusMessage and no reports; the first refused key sets the status.
	for _, c := range []struct {
		body string
		code int
		msg  string
	}{
		{`[]`, 400, "No repository keys were provided for deletion"},
		{`["b","artifactory-build-info"]`, 403, buildInfoBlocked},
		{`["b","auto-trashcan"]`, 400, msgProtected},
		{`["b",""]`, 400, msgProtected},
		{`["jfrog-support-bundle","artifactory-build-info"]`, 400, msgProtected},
		{`["artifactory-build-info","auto-trashcan"]`, 403, buildInfoBlocked},
	} {
		rec = w.do("DELETE", "/artifactory/api/v2/repositories/batch", "admin", c.body)
		var fields map[string]any
		jsonBody(t, rec, &fields)
		if rec.Code != c.code || len(fields) != 1 || fields["statusMessage"] != c.msg {
			t.Fatalf("%s: %d %s", c.body, rec.Code, rec.Body)
		}
		if w.stored("b").Key != "b" {
			t.Fatalf("%s deleted b", c.body)
		}
	}
	// Every delete failing answers 500; some failing answers 207.
	w.fail["delete"] = true
	rec = w.do("DELETE", "/artifactory/api/v2/repositories/batch", "admin", `["b"]`)
	jsonBody(t, rec, &report)
	if rec.Code != 500 || report.StatusMessage != "Repositories batch removal failed" ||
		len(report.Reports) != 1 {
		t.Fatalf("all failed %d %s", rec.Code, rec.Body)
	}
	rec = w.do("DELETE", "/artifactory/api/v2/repositories/batch", "admin", `["b","missing"]`)
	if rec.Code != 207 {
		t.Fatalf("mixed %d %s", rec.Code, rec.Body)
	}
	if rec := w.do(
		"DELETE",
		"/artifactory/api/v2/repositories/batch",
		"admin",
		"",
	); rec.Code != 400 {
		t.Fatalf("no body %d", rec.Code)
	}
}

func TestAccRepositoryStoreFailures(t *testing.T) {
	w := newRepoWorld(t)
	w.create(repo.Config{Key: "lib", Class: repo.Local},
		repo.Config{Key: "v", Class: repo.Virtual, Repositories: []string{"lib"}})
	w.fail["permissions"] = true
	if rec := w.do("GET", "/artifactory/api/repositories", "reader", ""); rec.Code != 500 {
		t.Fatalf("permissions failure %d", rec.Code)
	}
	delete(w.fail, "permissions")
	w.fail["including"] = true
	if rec := w.do("DELETE", "/artifactory/api/repositories/lib", "admin", ""); rec.Code != 500 {
		t.Fatalf("including failure %d", rec.Code)
	}
	delete(w.fail, "including")
	w.fail["list"] = true
	if rec := w.do(
		"POST",
		"/artifactory/api/repositories/v",
		"admin",
		`{"notes":"x"}`,
	); rec.Code != 500 {
		t.Fatalf("member check failure %d", rec.Code)
	}
}

func TestAccNuGetEmptyContextsSurviveDirectAndSharedConfiguration(t *testing.T) {
	w := newRepoWorld(t)
	p := "/artifactory/api/repositories/nuget-up"
	rec := w.do(
		"PUT",
		p,
		"admin",
		`{"rclass":"remote","packageType":"nuget","url":"https://up.example/api/nuget/feed","feedContextPath":"","downloadContextPath":"","shareConfiguration":true}`,
	)
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var doc map[string]any
	jsonBody(t, w.do("GET", p, "admin", ""), &doc)
	if doc["feedContextPath"] != "" || doc["downloadContextPath"] != "" {
		t.Fatal("empty context lost", doc)
	}
	// The shared configuration is the remote descriptor, which holds the
	// context paths in its nuget object (#1493); a reader gets the same.
	for _, as := range []string{"admin", "reader"} {
		var shared struct {
			NuGet map[string]any `json:"nuget"`
		}
		jsonBody(t, w.do("GET", p+"/configuration", as, ""), &shared)
		if shared.NuGet["feedContextPath"] != "" || shared.NuGet["downloadContextPath"] != "" {
			t.Fatal("empty context lost in the shared configuration", as, shared)
		}
	}
	for _, body := range []string{`{"description":"keep empty"}`, `{"feedContextPath":"custom","downloadContextPath":"download"}`, `{"feedContextPath":"","downloadContextPath":""}`} {
		rec = w.do("POST", p, "admin", body)
		if rec.Code != 200 {
			t.Fatalf("update: %d %s", rec.Code, rec.Body)
		}
	}
	c := w.stored("nuget-up")
	if c.FeedContextPath == nil || *c.FeedContextPath != "" || c.DownloadContextPath == nil ||
		*c.DownloadContextPath != "" {
		t.Fatal("stored empty lost", c)
	}
	rec = w.do("POST", p, "admin", `{"feedContextPath":null,"downloadContextPath":null}`)
	if rec.Code != 200 {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	c = w.stored("nuget-up")
	if *c.FeedContextPath != repo.DefaultFeedContextPath ||
		*c.DownloadContextPath != repo.DefaultDownloadContextPath {
		t.Fatal("null failed to reset defaults", c)
	}
}

func TestAccRepositoriesWithoutStore(t *testing.T) {
	// A router built without a store answers like the stubs it replaces.
	h := testHandler()
	for _, path := range []string{
		"/artifactory/api/repositories", "/artifactory/api/repositories/x",
		"/artifactory/api/repositories/x/configuration", "/artifactory/api/v2/repositories/x",
		"/artifactory/api/v2/repositories/batch?names=x",
	} {
		if rec := do(t, h, "GET", path, nil, ""); rec.Code != http.StatusNotImplemented {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	ctx := kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "admin", Admin: true})
	svc := newArtifactoryAPI(Config{})
	if _, err := svc.Content(); err == nil {
		t.Fatal("content without a store")
	}
	if _, err := svc.GetAllRepositoryConfigurations(ctx, artgenAllConfigs()); err == nil {
		t.Fatal("configurations without a store")
	}
}

// A holder of the Manage Resources role reads the whole configuration of a
// repository it may not see; a role that cannot be read fails the request
// rather than answer as if it were not held.
func TestAccRepositoryReadAsksForTheRole(t *testing.T) {
	db := inmem.New()
	c := *repo.Defaults(&repo.Config{Key: "lib", Class: repo.Local, Notes: "private"})
	if err := db.Repos().Create(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		held bool
		err  error
		ok   bool
	}{
		"held": {held: true, ok: true}, "not held": {}, "unreadable": {held: true, err: errBoom},
	} {
		svc := newArtifactoryAPI(Config{Store: db, Access: api.API{Authorizer: &accessapitest.Authorizer{
			ManagesResourcesFunc: func(context.Context, api.Decider) (bool, error) { return tc.held, tc.err },
		}}})
		ctx := api.WithCaller(context.Background(), kernel.Principal{Name: "rita"}, &accessapitest.Decider{})
		res, err := svc.GetRepositoryConfiguration(ctx, artgen.GetRepositoryConfigurationRequestObject{RepoKey: "lib"})
		if (err == nil) != tc.ok {
			t.Fatalf("%s: %v", name, err)
		}
		if tc.err != nil && errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("%s: refused as if the role were not held", name)
		}
		if got, ok := res.(artgen.GetRepositoryConfiguration200JSONResponse); tc.ok && (!ok || got.Notes != "private") {
			t.Errorf("%s: %#v", name, res)
		}
	}
}

func artgenAllConfigs() artgen.GetAllRepositoryConfigurationsRequestObject {
	return artgen.GetAllRepositoryConfigurationsRequestObject{}
}

// legacyTypeFlags are the legacy enable<Type>Support flags 7.x's v1 read
// carries on every repository.
var legacyTypeFlags = []string{
	"enableBowerSupport", "enableChefSupport", "enableCocoaPodsSupport", "enableComposerSupport",
	"enableConanSupport", "enableDebianSupport", "enableDistRepoSupport", "enableDockerSupport",
	"enableGemsSupport", "enableGitLfsSupport", "enableNpmSupport", "enableNuGetSupport",
	"enablePuppetSupport", "enablePypiSupport", "enableVagrantSupport",
}

// The v1 read of a local, remote, virtual and federated repository carries
// every legacy flag, true for its own type and false for the rest whatever
// the create sent, the three force flags false and both Debian fields
// false, as 7.x's dumps of Docker, npm and Maven local repositories show
// (RTFACT-29415, RTFACT-30672, RTFACT-31100) and 7.161.26's
// RepositoryConfigurationBase holds for every class. An administrator's
// batch read carries the same fields. The v2 read and the configurations
// list carry no legacy flag and no Debian field, and the shared remote
// configuration, which 7.x answers with its remote repository descriptor,
// no legacy flag. Every read an administrator gets carries signedUrlTtl
// 90 (#1479).
func TestAccLegacyTypeFlagsInTheV1Read(t *testing.T) {
	w := newRepoWorld(t)
	shared := map[repo.Class]string{
		repo.Local: "", repo.Remote: `,"url":"https://up.example","shareConfiguration":true`,
		repo.Virtual: "", repo.Federated: "",
	}
	for _, tc := range []struct {
		pt  string
		own string
	}{{"npm", "enableNpmSupport"}, {"docker", "enableDockerSupport"}, {"conan", "enableConanSupport"}} {
		for class, extra := range shared {
			key := tc.pt + "-" + string(class)
			body := `{"rclass":"` + string(class) + `","packageType":"` + tc.pt +
				`","enableChefSupport":true,"enableNpmSupport":false` + extra + `}`
			if rec := w.do(
				"PUT",
				"/artifactory/api/repositories/"+key,
				"admin",
				body,
			); rec.Code != 200 {
				t.Fatalf("create %s: %d %s", key, rec.Code, rec.Body)
			}
			var v1, v2 map[string]any
			jsonBody(t, w.do("GET", "/artifactory/api/repositories/"+key, "admin", ""), &v1)
			jsonBody(t, w.do("GET", "/artifactory/api/v2/repositories/"+key, "admin", ""), &v2)
			var batch map[string]map[string]any
			jsonBody(
				t,
				w.do("GET", "/artifactory/api/v2/repositories/batch?names="+key, "admin", ""),
				&batch,
			)
			for _, f := range legacyTypeFlags {
				if v1[f] != (f == tc.own) || batch[key][f] != (f == tc.own) {
					t.Errorf(
						"%s %s: v1 %v, batch %v, want %v",
						key,
						f,
						v1[f],
						batch[key][f],
						f == tc.own,
					)
				}
				if v, ok := v2[f]; ok {
					t.Errorf("%s v2 %s %v, want none", key, f, v)
				}
			}
			for _, f := range []string{
				"forceNugetAuthentication", "forceP2Authentication", "forceConanAuthentication",
				"ddebSupported", "debianTrivialLayout",
			} {
				if v1[f] != false {
					t.Errorf("%s v1 %s %v, want false", key, f, v1[f])
				}
			}
			for _, f := range []string{"ddebSupported", "debianTrivialLayout"} {
				if v, ok := v2[f]; ok {
					t.Errorf("%s v2 %s %v, want none", key, f, v)
				}
			}
			if v1["signedUrlTtl"] != float64(90) || v2["signedUrlTtl"] != float64(90) {
				t.Errorf(
					"%s signedUrlTtl v1 %v v2 %v, want 90",
					key,
					v1["signedUrlTtl"],
					v2["signedUrlTtl"],
				)
			}
			if class == repo.Remote {
				var cfg map[string]any
				jsonBody(
					t,
					w.do("GET", "/artifactory/api/repositories/"+key+"/configuration", "admin", ""),
					&cfg,
				)
				for _, f := range legacyTypeFlags {
					if v, ok := cfg[f]; ok {
						t.Errorf("%s shared configuration %s %v, want none", key, f, v)
					}
				}
			}
		}
	}
	var groups map[string][]map[string]any
	jsonBody(t, w.do("GET", "/artifactory/api/repositories/configurations", "admin", ""), &groups)
	for class, list := range groups {
		for _, c := range list {
			for _, f := range slices.Concat(legacyTypeFlags, []string{"ddebSupported", "debianTrivialLayout"}) {
				if v, ok := c[f]; ok {
					t.Errorf("configurations %s %v: %s %v, want none", class, c["key"], f, v)
				}
			}
			if c["signedUrlTtl"] != float64(90) {
				t.Errorf(
					"configurations %s %v: signedUrlTtl %v, want 90",
					class,
					c["key"],
					c["signedUrlTtl"],
				)
			}
		}
	}
}

// A Conan and a P2 virtual repository are created with forceConanAuthentication
// and forceP2Authentication false, as local and remote repositories are, so
// both reads carry them; 7.161.26 marks each @IncludeTypeSpecific for its
// type and no class (#1479).
func TestAccVirtualForceFlags(t *testing.T) {
	w := newRepoWorld(t)
	for pt, flag := range map[string]string{
		"conan": "forceConanAuthentication", "p2": "forceP2Authentication",
	} {
		key := pt + "-virtual"
		if rec := w.do("PUT", "/artifactory/api/repositories/"+key, "admin",
			`{"rclass":"virtual","packageType":"`+pt+`"}`); rec.Code != 200 {
			t.Fatalf("create %s: %d %s", key, rec.Code, rec.Body)
		}
		stored := w.stored(key)
		if stored.ForceConanAuthentication == nil || stored.ForceP2Authentication == nil {
			t.Errorf("%s stored without a force flag: %+v", key, stored)
		}
		var v2 map[string]any
		jsonBody(t, w.do("GET", "/artifactory/api/v2/repositories/"+key, "admin", ""), &v2)
		if v, ok := v2[flag]; !ok || v != false {
			t.Errorf("%s v2 %s %v (present %v), want false", key, flag, v, ok)
		}
	}
}

// A create without packageType takes the type of the first legacy flag sent
// true, in 7.161.26's getPackageType order, and enableConanSupport gives
// Conan, the intended type, where 7.161.26 gives Conda. enableDistRepoSupport
// gives the distribution type, which no class accepts. No flag, or none
// true, gives generic (#1479).
func TestAccCreateWithoutPackageTypeUsesTheLegacyFlags(t *testing.T) {
	w := newRepoWorld(t)
	for key, tc := range map[string]struct {
		body string
		want repo.PackageType
	}{
		"by-nuget":  {`{"rclass":"local","enableNuGetSupport":true}`, repo.NuGet},
		"by-gems":   {`{"rclass":"local","enableGemsSupport":true}`, repo.Gems},
		"by-npm":    {`{"rclass":"local","enableNpmSupport":true}`, repo.NPM},
		"by-docker": {`{"rclass":"local","enableDockerSupport":true}`, repo.Docker},
		"by-conan":  {`{"rclass":"local","enableConanSupport":true}`, repo.Conan},
		"by-chef":   {`{"rclass":"local","enableChefSupport":true}`, repo.Chef},
		"by-pypi-remote": {
			`{"rclass":"remote","url":"https://up.example","enablePypiSupport":true}`, repo.PyPI,
		},
		"first-wins": {
			`{"rclass":"local","enableChefSupport":true,"enableConanSupport":true,"enableGemsSupport":true}`,
			repo.Gems,
		},
		"conan-before-chef": {`{"rclass":"local","enableChefSupport":true,"enableConanSupport":true}`, repo.Conan},
		"none-true":         {`{"rclass":"local","enableNpmSupport":false}`, repo.Generic},
		"type-wins":         {`{"rclass":"local","packageType":"maven","enableNpmSupport":true}`, repo.Maven},
	} {
		if rec := w.do(
			"PUT",
			"/artifactory/api/repositories/"+key,
			"admin",
			tc.body,
		); rec.Code != 200 {
			t.Errorf("create %s: %d %s", key, rec.Code, rec.Body)
			continue
		}
		var v1 map[string]any
		jsonBody(t, w.do("GET", "/artifactory/api/repositories/"+key, "admin", ""), &v1)
		if v1["packageType"] != string(tc.want) {
			t.Errorf("%s: packageType %v, want %s", key, v1["packageType"], tc.want)
		}
	}
	rec := w.do("PUT", "/artifactory/api/repositories/by-dist", "admin",
		`{"rclass":"local","enableDistRepoSupport":true}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `\"distribution\" is not allowed`) {
		t.Errorf("distribution create %d %s", rec.Code, rec.Body)
	}
}

// readModelFields are the fields 7.161.26's RepositoryConfigurationBase
// gives every repository's v1 read; a Docker, OCI or Helm OCI repository
// has dockerProjectId only when it set one.
var readModelFields = slices.Concat(legacyTypeFlags, []string{
	"key", "rclass", "packageType", "description", "notes", "includesPattern",
	"excludesPattern", "repoLayoutRef", "signedUrlTtl", "environments", "ddebSupported",
	"debianTrivialLayout", "dockerApiVersion", "blockPushingSchema1", "dockerProjectId",
	"enableNormalizedVersion", "forceNugetAuthentication", "forceP2Authentication",
	"forceConanAuthentication", "forceNonDuplicateChart", "forceMetadataNameVersion",
	"mlRepoLayout", "priorityResolution",
})

// localModelFields are what LocalRepositoryConfigurationImpl adds: the
// fields of RTFACT-31100's v1 read of a Maven local repository.
var localModelFields = []string{
	"checksumPolicyType", "handleReleases", "handleSnapshots", "maxUniqueSnapshots",
	"maxUniqueTags", "snapshotVersionBehavior", "suppressPomConsistencyChecks", "blackedOut",
	"propertySets", "archiveBrowsingEnabled", "calculateYumMetadata", "enableFileListsIndexing",
	"yumRootDepth", "dockerTagRetention", "enableComposerV1Indexing", "terraformType",
	"encryptStates", "downloadRedirect", "cdnRedirect", "cargoInternalIndex",
	"cargoAnonymousAccess", "xrayIndex", "xrayDataTtl",
}

// An administrator's v1 read of a generic local, an RPM remote, a Maven
// virtual and a Docker federated repository created through the API with
// every default has its class's 7.161.26 read model whole, with the
// model's values for the fields main left out (#1493); a federated
// repository's members list the instance itself (#1930).
func TestAccV1ReadIsTheClassReadModel(t *testing.T) {
	w := newRepoWorld(t)
	remote := []string{
		"url", "username", "password", "localAddress", "disableProxy",
		"remoteRepoChecksumPolicyType", "hardFail", "offline", "storeArtifactsLocally",
		"socketTimeoutMillis", "retrievalCachePeriodSecs", "assumedOfflinePeriodSecs",
		"missedRetrievalCachePeriodSecs", "metadataRetrievalTimeoutSecs",
		"unusedArtifactsCleanupPeriodHours", "fetchJarsEagerly", "fetchSourcesEagerly",
		"shareConfiguration", "synchronizeProperties", "listRemoteFolderItems",
		"rejectInvalidJars", "allowAnyHostAuth", "enableCookieManagement",
		"enableTokenAuthentication", "propagateQueryParams", "blockMismatchingMimeTypes",
		"bypassHeadRequests", "disableUrlNormalization", "contentSynchronisation",
		"externalDependenciesEnabled", "sendContext", "passThrough", "curated",
		"retrieveSha256FromServer", "customHttpHeaders", "handleReleases", "handleSnapshots",
		"suppressPomConsistencyChecks", "blackedOut", "maxUniqueSnapshots", "maxUniqueTags",
		"propertySets", "archiveBrowsingEnabled", "xrayIndex", "xrayDataTtl",
		"downloadRedirect", "cdnRedirect", "cargoAnonymousAccess", "cargoInternalIndex",
	}
	virtual := []string{
		"repositories", "hideUnauthorizedResources",
		"artifactoryRequestsCanRetrieveRemoteArtifacts", "resolveDockerTagsByTimestamp",
		"keyPair", "pomRepositoryReferencesCleanupPolicy", "cachingLocalForeignLayersEnabled",
		"externalDependenciesEnabled", "virtualRetrievalCachePeriodSecs",
		"forceMavenAuthentication", "useNamespaces", "cargoInternalIndex", "cargoAnonymousAccess",
	}
	withoutProject := slices.DeleteFunc(
		slices.Clone(readModelFields), func(f string) bool { return f == "dockerProjectId" },
	)
	for _, tc := range []struct {
		key, body string
		fields    []string
		values    map[string]any
	}{
		{
			"generic-local", `{"rclass":"local"}`,
			slices.Concat(readModelFields, localModelFields),
			map[string]any{
				"blockPushingSchema1": true, "dockerProjectId": "", "xrayDataTtl": float64(90),
				"calculateYumMetadata": false, "yumRootDepth": float64(0),
				"enableComposerV1Indexing": false, "terraformType": "MODULE",
				"encryptStates": true, "cargoInternalIndex": true, "cargoAnonymousAccess": false,
				"enableNormalizedVersion": false, "mlRepoLayout": false,
			},
		},
		{
			"rpm-remote", `{"rclass":"remote","packageType":"rpm","url":"https://up.example"}`,
			slices.Concat(readModelFields, remote),
			map[string]any{
				"username": "", "password": "", "localAddress": "", "maxUniqueTags": float64(0),
				"archiveBrowsingEnabled": false, "propagateQueryParams": false,
				"retrieveSha256FromServer": false, "passThrough": false, "curated": false,
				"sendContext": false, "customHttpHeaders": []any{}, "xrayDataTtl": float64(90),
				"blockPushingSchema1": true, "dockerApiVersion": "V2",
			},
		},
		{
			"maven-virtual", `{"rclass":"virtual","packageType":"maven"}`,
			slices.Concat(readModelFields, virtual),
			map[string]any{
				"keyPair": "", "blockPushingSchema1": true, "cargoInternalIndex": true,
				"cachingLocalForeignLayersEnabled": false,
			},
		},
		{
			"docker-federated", `{"rclass":"federated","packageType":"docker"}`,
			slices.Concat(withoutProject, localModelFields, []string{"disableProxy", "members"}),
			map[string]any{
				"blockPushingSchema1": true, "encryptStates": true, "disableProxy": false,
				"enableDockerSupport": true,
				// 7.x lists the instance itself as a member, at its base URL
				// (#1930).
				"members": []any{map[string]any{"url": "https://reg.example/artifactory/docker-federated", "enabled": true}},
			},
		},
	} {
		if rec := w.do(
			"PUT",
			"/artifactory/api/repositories/"+tc.key,
			"admin",
			tc.body,
		); rec.Code != 200 {
			t.Fatalf("create %s: %d %s", tc.key, rec.Code, rec.Body)
		}
		rec := w.do("GET", "/artifactory/api/repositories/"+tc.key, "admin", "")
		var v1 map[string]any
		jsonBody(t, rec, &v1)
		if rec.Code != 200 {
			t.Fatalf("%s v1 %d", tc.key, rec.Code)
		}
		want := slices.Compact(slices.Sorted(slices.Values(tc.fields)))
		got := slices.Sorted(maps.Keys(v1))
		if !slices.Equal(want, got) {
			t.Errorf("%s v1 fields\n got %v\nwant %v", tc.key, got, want)
		}
		for f, v := range tc.values {
			if !reflect.DeepEqual(v1[f], v) {
				t.Errorf("%s v1 %s %#v, want %#v", tc.key, f, v1[f], v)
			}
		}
	}
}

// A Docker repository created without blockPushingSchema1 reads true in
// the v1 and v2 reads, the default of 7.161.26's descriptor and model and
// what the Terraform provider expects (block_pushing_schema1 defaults to
// true there); one that sets false keeps it (#1493).
func TestAccDockerRepositoryBlocksSchema1ByDefault(t *testing.T) {
	w := newRepoWorld(t)
	for key, body := range map[string]string{
		"docker-local":  `{"rclass":"local","packageType":"docker"}`,
		"docker-remote": `{"rclass":"remote","packageType":"docker","url":"https://up.example"}`,
		"docker-off":    `{"rclass":"local","packageType":"docker","blockPushingSchema1":false}`,
	} {
		if rec := w.do(
			"PUT",
			"/artifactory/api/repositories/"+key,
			"admin",
			body,
		); rec.Code != 200 {
			t.Fatalf("create %s: %d %s", key, rec.Code, rec.Body)
		}
		for _, path := range []string{"/artifactory/api/repositories/", "/artifactory/api/v2/repositories/"} {
			var got map[string]any
			jsonBody(t, w.do("GET", path+key, "admin", ""), &got)
			if want := key != "docker-off"; got["blockPushingSchema1"] != want {
				t.Errorf(
					"%s%s blockPushingSchema1 %v, want %v",
					path,
					key,
					got["blockPushingSchema1"],
					want,
				)
			}
		}
	}
}

// The v2 read and the configurations list keep a field for the package
// types and classes 7.161.26's annotation names and leave it out for the
// others (#1494), and a generic local repository's entry has the fields of
// JFrog's configurations sample but the project key.
func TestAccV2ReadFollowsTheAnnotations(t *testing.T) {
	w := newRepoWorld(t)
	for key, body := range map[string]string{
		"npm-local": `{"rclass":"local","packageType":"npm","checksumPolicyType":"server-generated-checksums"}`,
		"npm-remote": `{"rclass":"remote","packageType":"npm","url":"https://up.example",` +
			`"propagateQueryParams":true}`,
		"maven-remote":   `{"rclass":"remote","packageType":"maven","url":"https://up.example"}`,
		"docker-remote":  `{"rclass":"remote","packageType":"docker","url":"https://up.example"}`,
		"gradle-virtual": `{"rclass":"virtual","packageType":"gradle"}`,
		"npm-virtual":    `{"rclass":"virtual","packageType":"npm"}`,
		"helm-federated": `{"rclass":"federated","packageType":"helm"}`,
		"generic-local":  `{"rclass":"local"}`,
	} {
		if rec := w.do(
			"PUT",
			"/artifactory/api/repositories/"+key,
			"admin",
			body,
		); rec.Code != 200 {
			t.Fatalf("create %s: %d %s", key, rec.Code, rec.Body)
		}
	}
	var groups map[string][]map[string]any
	jsonBody(t, w.do("GET", "/artifactory/api/repositories/configurations", "admin", ""), &groups)
	listed := map[string]map[string]any{}
	for _, list := range groups {
		for _, c := range list {
			listed[c["key"].(string)] = c
		}
	}
	for _, tc := range []struct {
		key, field string
		kept       bool
	}{
		{"npm-local", "checksumPolicyType", false},
		{"npm-local", "handleReleases", false},
		{"npm-remote", "propagateQueryParams", true},
		{"npm-remote", "retrieveSha256FromServer", true},
		{"npm-remote", "enableTokenAuthentication", false},
		{"npm-remote", "maxUniqueSnapshots", false},
		{"maven-remote", "maxUniqueSnapshots", true},
		{"maven-remote", "cdnRedirect", false},
		{"maven-remote", "username", true},
		{"docker-remote", "enableTokenAuthentication", true},
		{"docker-remote", "externalDependenciesEnabled", true},
		{"docker-remote", "maxUniqueTags", false},
		{"gradle-virtual", "forceMavenAuthentication", false},
		{"gradle-virtual", "keyPair", true},
		{"gradle-virtual", "virtualRetrievalCachePeriodSecs", false},
		{"gradle-virtual", "priorityResolution", false},
		{"gradle-virtual", "blackedOut", false},
		{"npm-virtual", "virtualRetrievalCachePeriodSecs", true},
		{"npm-virtual", "externalDependenciesEnabled", true},
		{"npm-virtual", "useNamespaces", false},
		{"helm-federated", "forceNonDuplicateChart", false},
		{"helm-federated", "cdnRedirect", true},
		{"generic-local", "xrayDataTtl", true},
	} {
		var v2 map[string]any
		jsonBody(t, w.do("GET", "/artifactory/api/v2/repositories/"+tc.key, "admin", ""), &v2)
		for name, read := range map[string]map[string]any{"v2": v2, "configurations": listed[tc.key]} {
			if _, ok := read[tc.field]; ok != tc.kept {
				t.Errorf("%s %s %s present %v, want %v", name, tc.key, tc.field, ok, tc.kept)
			}
		}
	}
	sample := []string{
		"key", "packageType", "description", "notes", "includesPattern", "excludesPattern",
		"repoLayoutRef", "signedUrlTtl", "priorityResolution", "environments", "blackedOut",
		"propertySets", "archiveBrowsingEnabled", "xrayDataTtl", "downloadRedirect",
		"cdnRedirect", "xrayIndex", "rclass",
	}
	slices.Sort(sample)
	if got := slices.Sorted(maps.Keys(listed["generic-local"])); !slices.Equal(sample, got) {
		t.Errorf("configurations generic-local\n got %v\nwant %v", got, sample)
	}
}

// An AI Editor Extensions remote created without the external dependency
// fields reads them on, with the vsassets.io pattern, in the v1 and v2
// reads, the configurations list and the shared configuration, as 7.161.26's
// RemoteDefaultPackageConfigSetter gives them; its bypassHeadRequests reads
// true, as PackageRepoConfigChangeInterceptor sets it. An update that leaves
// the fields out keeps them, null resets them, and turning bypassHeadRequests
// off is refused in 7.x's words. A Swift remote keeps external dependencies
// off: the setter has no case for it (#1511).
func TestAccAIEditorExtensionsRemoteExternalDependencyDefaults(t *testing.T) {
	w := newRepoWorld(t)
	const p = "/artifactory/api/repositories/"
	for key, body := range map[string]string{
		"vscode": `{"rclass":"remote","packageType":"aieditorextensions",` +
			`"url":"https://marketplace.visualstudio.com/_apis/public/gallery","shareConfiguration":true}`,
		"vscode-off": `{"rclass":"remote","packageType":"aieditorextensions",` +
			`"url":"https://marketplace.visualstudio.com/_apis/public/gallery",` +
			`"externalDependenciesEnabled":false,"bypassHeadRequests":false}`,
		"swift": `{"rclass":"remote","packageType":"swift","url":"https://github.com",` +
			`"shareConfiguration":true}`,
	} {
		if rec := w.do("PUT", p+key, "admin", body); rec.Code != http.StatusOK {
			t.Fatalf("create %s: %d %s", key, rec.Code, rec.Body)
		}
	}
	var groups map[string][]map[string]any
	jsonBody(t, w.do("GET", p+"configurations", "admin", "", "Accept", mediaConfigs), &groups)
	listed := map[string]map[string]any{}
	for _, e := range groups["REMOTE"] {
		listed[e["key"].(string)] = e
	}
	vsassets := []any{"**/**vsassets.io/**"}
	check := func(key string, enabled bool, patterns []any, bypass bool) {
		t.Helper()
		for _, read := range []string{p, "/artifactory/api/v2/repositories/", "configurations"} {
			var doc map[string]any
			if read == "configurations" {
				doc = listed[key]
			} else {
				jsonBody(t, w.do("GET", read+key, "admin", ""), &doc)
			}
			got, _ := doc["externalDependenciesPatterns"].([]any)
			if doc["externalDependenciesEnabled"] != enabled || !slices.Equal(got, patterns) ||
				doc["bypassHeadRequests"] != bypass {
				t.Errorf(
					"%s %s: externalDependenciesEnabled %v, patterns %v, bypassHeadRequests %v",
					read,
					key,
					doc["externalDependenciesEnabled"],
					doc["externalDependenciesPatterns"],
					doc["bypassHeadRequests"],
				)
			}
		}
	}
	check("vscode", true, vsassets, true)
	check("vscode-off", false, vsassets, true)
	check("swift", false, nil, false)
	for key, want := range map[string]string{
		"vscode": `{"enabled":true,"pattern":["**/**vsassets.io/**"]}`,
		"swift":  `{"enabled":false}`,
	} {
		var shared map[string]json.RawMessage
		jsonBody(t, w.do("GET", p+key+"/configuration", "reader", ""), &shared)
		if string(shared["externalDependencies"]) != want ||
			string(shared["bypassHeadRequests"]) != strconv.FormatBool(key == "vscode") {
			t.Errorf("shared %s: externalDependencies %s, bypassHeadRequests %s", key,
				shared["externalDependencies"], shared["bypassHeadRequests"])
		}
	}

	for _, body := range []string{
		`{"description":"left out"}`,
		`{"externalDependenciesEnabled":false,"externalDependenciesPatterns":["**/cdn.example/**"]}`,
		`{"externalDependenciesEnabled":null,"externalDependenciesPatterns":null,"bypassHeadRequests":null}`,
		`{"bypassHeadRequests":true}`,
	} {
		if rec := w.do("POST", p+"vscode", "admin", body); rec.Code != http.StatusOK {
			t.Fatalf("update %s: %d %s", body, rec.Code, rec.Body)
		}
		jsonBody(t, w.do("GET", p+"configurations", "admin", "", "Accept", mediaConfigs), &groups)
		for _, e := range groups["REMOTE"] {
			listed[e["key"].(string)] = e
		}
		if strings.Contains(body, "cdn.example") {
			check("vscode", false, []any{"**/cdn.example/**"}, true)
		} else {
			check("vscode", true, vsassets, true)
		}
	}
	rec := w.do("POST", p+"vscode", "admin", `{"bypassHeadRequests":false}`)
	if rec.Code != http.StatusBadRequest ||
		strings.TrimSpace(rec.Body.String()) != `{"errors":[{"message":`+
			`"Changing 'bypass Head Requests' is not allowed for VS Code remote repository: vscode","status":400}]}` {
		t.Fatalf("bypassHeadRequests off: %d %s", rec.Code, rec.Body)
	}
	check("vscode", true, vsassets, true)
}

// A Terraform remote on the public Terraform, OpenTofu or Wiz registry, the
// default one included, reads bypassHeadRequests true in the v1 and v2
// reads and the configurations list after every create and update, whatever
// was sent, as 7.161.26's PackageRepoConfigChangeInterceptor sets it; one on
// another registry keeps what was sent. An npm remote created on
// https://npm.pkg.github.com reads true, as NpmGithubRegistrySettings-
// ProviderPackage sets it on create, and an update that turns it off keeps
// false. The batch routes follow the same rules (#1583).
func TestAccRemoteBypassHeadDefaults(t *testing.T) {
	w := newRepoWorld(t)
	const p = "/artifactory/api/repositories/"
	const batch = "/artifactory/api/v2/repositories/batch"
	tf := `"rclass":"remote","packageType":"terraform","url":"https://tf-up.example"`
	npm := `"rclass":"remote","packageType":"npm"`
	for _, step := range []struct{ method, path, body string }{
		{"PUT", p + "tf-bare", `{` + tf + `}`},
		{"PUT", p + "tf-off", `{` + tf + `,"bypassHeadRequests":false}`},
		{"PUT", p + "tf-tofu", `{` + tf + `,"terraformRegistryUrl":"https://registry.opentofu.org"}`},
		{"PUT", p + "tf-wiz", `{` + tf + `,"terraformRegistryUrl":"https://tf.app.wiz.io"}`},
		{"PUT", p + "tf-other", `{` + tf + `,"terraformRegistryUrl":"https://tf.example"}`},
		{"PUT", p + "tf-other-on", `{` + tf + `,"terraformRegistryUrl":"https://tf.example","bypassHeadRequests":true}`},
		{"POST", p + "tf-bare", `{"bypassHeadRequests":false}`},
		{"PUT", batch, `[{"key":"tf-batch",` + tf + `,"bypassHeadRequests":false}]`},
		{"POST", batch, `[{"key":"tf-batch","bypassHeadRequests":false}]`},
		{"PUT", p + "npm-gh", `{` + npm + `,"url":"https://npm.pkg.github.com","bypassHeadRequests":false}`},
		{"PUT", p + "npm-gh-off", `{` + npm + `,"url":"https://npm.pkg.github.com/org"}`},
		{"POST", p + "npm-gh-off", `{"bypassHeadRequests":false}`},
		{"PUT", p + "npm-public", `{` + npm + `,"url":"https://registry.npmjs.org"}`},
		{"POST", p + "npm-public", `{"url":"https://npm.pkg.github.com"}`},
		{"PUT", batch, `[{"key":"npm-batch",` + npm + `,"url":"https://npm.pkg.github.com"}]`},
	} {
		if rec := w.do(step.method, step.path, "admin", step.body); rec.Code/100 != 2 {
			t.Fatalf("%s %s %s: %d %s", step.method, step.path, step.body, rec.Code, rec.Body)
		}
	}
	var groups map[string][]map[string]any
	jsonBody(t, w.do("GET", p+"configurations", "admin", "", "Accept", mediaConfigs), &groups)
	listed := map[string]map[string]any{}
	for _, e := range groups["REMOTE"] {
		listed[e["key"].(string)] = e
	}
	for key, want := range map[string]bool{
		"tf-bare": true, "tf-off": true, "tf-tofu": true, "tf-wiz": true, "tf-batch": true,
		"tf-other": false, "tf-other-on": true,
		"npm-gh": true, "npm-batch": true, "npm-gh-off": false, "npm-public": false,
	} {
		for _, read := range []string{p, "/artifactory/api/v2/repositories/", "configurations"} {
			doc := listed[key]
			if read != "configurations" {
				jsonBody(t, w.do("GET", read+key, "admin", ""), &doc)
			}
			if doc["bypassHeadRequests"] != want {
				t.Errorf(
					"%s %s: bypassHeadRequests %v, want %v",
					read,
					key,
					doc["bypassHeadRequests"],
					want,
				)
			}
		}
	}
}

// A remote created or updated without a URL is refused with 400 and 7.x's
// message on the v1 and v2 repository routes, whatever its package type:
// none has a default URL over REST, NIM's included. Other faults keep their
// own messages (#1584).
func TestAccRemoteWithoutURLAnswersSevenXMessage(t *testing.T) {
	w := newRepoWorld(t)
	const p = "/artifactory/api/repositories/"
	const batch = "/artifactory/api/v2/repositories/batch"
	if rec := w.do(
		"PUT",
		p+"up",
		"admin",
		`{"rclass":"remote","packageType":"generic","url":"https://up.example"}`,
	); rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	const refused = `{"errors":[{"message":"No URL defined for remote repository","status":400}]}`
	for _, step := range []struct{ method, path, body string }{
		{"PUT", p + "no-url", `{"rclass":"remote","packageType":"generic"}`},
		{"PUT", p + "no-url", `{"rclass":"remote","packageType":"nimmodel"}`},
		{"PUT", p + "no-url", `{"rclass":"remote","packageType":"aieditorextensions"}`},
		{"PUT", p + "no-url", `{"rclass":"remote","packageType":"jetbrainsplugins","url":""}`},
		{"POST", p + "up", `{"url":""}`},
		{"POST", p + "up", `{"url":null}`},
		{"PUT", batch, `[{"key":"no-url","rclass":"remote","packageType":"terraform"}]`},
		{"POST", batch, `[{"key":"up","url":null}]`},
	} {
		rec := w.do(step.method, step.path, "admin", step.body)
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != refused {
			t.Errorf("%s %s %s: %d %s", step.method, step.path, step.body, rec.Code, rec.Body)
		}
	}
	rec := w.do(
		"PUT",
		p+"short",
		"admin",
		`{"rclass":"remote","packageType":"generic","url":"https://up.example","retrievalCachePeriodSecs":1}`,
	)
	if rec.Code != http.StatusBadRequest ||
		strings.TrimSpace(rec.Body.String()) != `{"errors":[{"message":`+
			`"invalid repository configuration: retrievalCachePeriodSecs: must be at least 30 seconds","status":400}]}` {
		t.Errorf("another fault: %d %s", rec.Code, rec.Body)
	}
	if _, err := w.db.Repos().Get(t.Context(), "no-url"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("refused remote stored: %v", err)
	}
	if c, err := w.db.Repos().Get(t.Context(), "up"); err != nil || c.URL != "https://up.example" {
		t.Errorf("refused update stored: %q %v", c.URL, err)
	}
}
