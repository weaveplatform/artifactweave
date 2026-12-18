package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

const (
	bundlesRoute = "/distribution/api/v1/release_bundle"
	bundleList   = "GET " + bundlesRoute
	bundleCreate = "POST " + bundlesRoute
	bundleByName = "GET " + bundlesRoute + "/{release_bundle_name}"
	bundleDelAll = "DELETE " + bundlesRoute + "/{release_bundle_name}"
	bundleLatest = "GET " + bundlesRoute + "/{release_bundle_name}/LATEST"
	bundleGet    = "GET " + bundlesRoute + "/{release_bundle_name}/{release_bundle_version}"
	bundleHead   = "HEAD " + bundlesRoute + "/{release_bundle_name}/{release_bundle_version}"
	bundlePut    = "PUT " + bundlesRoute + "/{release_bundle_name}/{release_bundle_version}"
	bundleDel    = "DELETE " + bundlesRoute + "/{release_bundle_name}/{release_bundle_version}"
)

// bundleBody is a create body for name/version whose one query selects
// libs-local's files named file; extra is spliced into the body's top level.
func bundleBody(name, version, file, extra string) string {
	return `{"name":"` + name + `","version":"` + version + `",` + extra +
		`"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs-local\",\"name\":\"` + file + `\"})"}]}}`
}

// updateBody is an update body whose one query selects libs-local's files
// named file.
func updateBody(file, extra string) string {
	return `{` + extra + `"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs-local\",\"name\":\"` + file + `\"})"}]}}`
}

// releaseBundleStatusRows walk one version through create, the reads,
// update and delete, as an administrator, and refuse everyone else: every
// version operation is an administrator's (decision 0023). fixture/get.txt
// is in libs-local from the fixture.
func releaseBundleStatusRows() []statusCase {
	const (
		version = bundlesRoute + "/st/1"
		second  = bundlesRoute + "/st-all/1"
	)
	create := bundleBody("st", "1", "get.txt", "")
	update := updateBody("get.txt", `"description":"changed",`)
	return []statusCase{
		{bundleCreate, bundlesRoute, "user", create, 403},
		{bundleCreate, bundlesRoute, "", create, 401},
		{bundleCreate, bundlesRoute, "anonymous", create, 401},
		{bundleCreate, bundlesRoute, "admin", bundleBody("st", "1", "get.txt", `"dry_run":true,`), 200},
		{bundleCreate, bundlesRoute, "admin", create, 201},
		{bundleCreate, bundlesRoute, "admin", create, 409},
		{bundleCreate, bundlesRoute, "admin", bundleBody("st", "2", "absent.txt", ""), 400},
		{bundleCreate, bundlesRoute, "admin", `{"name":"st","version":"3","spec":{"queries":[]}}`, 400},
		{bundleCreate, bundlesRoute, "admin", bundleBody("st", "4", "get.txt", `"sign_immediately":true,`), 400},

		{bundleList, bundlesRoute, "admin", "", 200},
		{bundleList, bundlesRoute + "?start_pos=1", "admin", "", 200},
		{bundleList, bundlesRoute + "?start_pos=-1", "admin", "", 400},
		{bundleList, bundlesRoute, "user", "", 403},
		{bundleList, bundlesRoute, "", "", 401},
		{bundleList, bundlesRoute, "anonymous", "", 401},
		{bundleByName, bundlesRoute + "/st", "admin", "", 200},
		{bundleByName, bundlesRoute + "/st?start_pos=9", "admin", "", 200},
		{bundleByName, bundlesRoute + "/none", "admin", "", 404},
		{bundleByName, bundlesRoute + "/st", "user", "", 403},
		{bundleByName, bundlesRoute + "/st", "", "", 401},
		{bundleLatest, bundlesRoute + "/st/LATEST", "admin", "", 200},
		{bundleLatest, bundlesRoute + "/none/LATEST", "admin", "", 404},
		{bundleLatest, bundlesRoute + "/st/LATEST", "user", "", 403},
		{bundleLatest, bundlesRoute + "/st/LATEST", "", "", 401},
		{bundleGet, version, "admin", "", 200},
		{bundleGet, version + "?format=json", "admin", "", 200},
		{bundleGet, version + "?format=jws", "admin", "", 404},
		{bundleGet, version + "?format=jose", "admin", "", 404},
		{bundleGet, version + "?format=xml", "admin", "", 400},
		{bundleGet, bundlesRoute + "/st/9", "admin", "", 404},
		{bundleGet, version, "user", "", 403},
		{bundleGet, version, "", "", 401},
		{bundleHead, version, "admin", "", 404},
		{bundleHead, version, "user", "", 403},
		{bundleHead, version, "", "", 401},

		{bundlePut, version, "admin", update, 200},
		{bundlePut, version, "admin", updateBody("get.txt", `"dry_run":true,`), 200},
		{bundlePut, version, "admin", `{"spec":{"queries":[]}}`, 400},
		{bundlePut, version, "admin", updateBody("get.txt", `"sign_immediately":true,`), 400},
		{bundlePut, bundlesRoute + "/st/9", "admin", update, 404},
		{bundlePut, version, "user", update, 403},
		{bundlePut, version, "", update, 401},
		{bundlePut, version, "anonymous", update, 401},

		{bundleDel, version, "user", "", 403},
		{bundleDel, version, "", "", 401},
		{bundleDel, version + "?archive=true", "user", "", 403},
		{bundleDel, version + "?archive=true", "admin", "", 204},
		{bundleGet, version, "admin", "", 200},
		{bundleDel, version + "?archive=false", "admin", "", 204},
		{bundleDel, version, "admin", "", 404},
		{bundleCreate, bundlesRoute, "admin", bundleBody("st-all", "1", "get.txt", ""), 201},
		{bundleDelAll, bundlesRoute + "/st-all", "user", "", 403},
		{bundleDelAll, bundlesRoute + "/st-all", "", "", 401},
		{bundleDelAll, bundlesRoute + "/st-all?archive=true", "admin", "", 204},
		{bundleGet, bundlesRoute + "/st-all/1", "admin", "", 200},
		{bundleDelAll, bundlesRoute + "/st-all", "admin", "", 204},
		{bundleDelAll, bundlesRoute + "/st-all", "admin", "", 404},
		{bundleGet, second, "admin", "", 404},
	}
}

// seededBundle seeds the OPEN version m-{p}/1 with no artifacts.
func seededBundle(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	b := model.ReleaseBundle{Name: "m-" + p, Version: "1", State: model.BundleOpen, Origin: model.BundleSource}
	if err := f.db.Bundles().Create(t.Context(), b, nil); err != nil {
		t.Fatal(err)
	}
}

// releaseBundleMatrixRows: every version operation is an administrator's.
func releaseBundleMatrixRows() []matrixRow {
	version := bundlesRoute + "/m-{p}/1"
	both := func(t *testing.T, f *matrixFixture, p string) {
		t.Helper()
		seededBundle(t, f, p)
		deployed("rb/{p}.txt")(t, f, p)
	}
	return []matrixRow{
		at(bundleList, "", administrators, http.StatusOK),
		at(bundleCreate, bundleBody("m-{p}", "1", "{p}.txt", ""), administrators, http.StatusCreated).
			seeding(deployed("rb/{p}.txt")),
		row(bundleByName, bundlesRoute+"/m-{p}", "", administrators, http.StatusOK).seeding(seededBundle),
		row(bundleLatest, bundlesRoute+"/m-{p}/LATEST", "", administrators, http.StatusOK).seeding(seededBundle),
		row(bundleGet, version, "", administrators, http.StatusOK).seeding(seededBundle),
		// An OPEN version has no signed manifest to give the digest of.
		row(bundleHead, version, "", administrators, http.StatusNotFound).seeding(seededBundle),
		row(bundlePut, version, updateBody("{p}.txt", ""), administrators, http.StatusOK).seeding(both),
		row(bundleDel, version, "", administrators, http.StatusNoContent).seeding(seededBundle),
		row(bundleDelAll, bundlesRoute+"/m-{p}", "", administrators, http.StatusNoContent).seeding(seededBundle),
	}
}

// TestUnitReleaseBundleVersions: through the router, jf ds rbc's create
// answers 201 with state and status both OPEN and the artifact list the
// query, mapping, added and excluded properties give; a dry run answers 200
// and stores nothing; reads answer the same body; a signed version refuses
// an update with 400; deleting it leaves the files in their repository.
func TestUnitReleaseBundleVersions(t *testing.T) {
	db := inmem.New()
	h := releaseBundleRouter(t, db)
	admin := map[string]string{"Authorization": basic("admin", "pw")["Authorization"], "Content-Type": "application/json"}
	for _, p := range []string{"app/a.jar", "app/b.jar"} {
		putItem(t, db, "libs-local", p, map[string][]string{"build.name": {"ci"}, "keep": {"yes"}})
	}
	create := `{"name":"app","version":"1.0","description":"first","release_notes":{"content":"notes"},
	  "storing_repository":"release-bundles",
	  "spec":{"exclude_props_patterns":["build.*"],"queries":[{"query_name":"jars",
	    "aql":"items.find({\"repo\":\"libs-local\",\"name\":{\"$match\":\"*.jar\"}})",
	    "mappings":[{"input":"libs-local/app/(.*)","output":"prod/$1"}],
	    "added_props":[{"key":"release","values":["1.0"]}]}]}}`

	rec := do(t, h, http.MethodPost, bundlesRoute, admin, strings.Replace(create, `"description"`, `"dry_run":true,"description"`, 1))
	wantStatus(t, rec, http.StatusOK)
	if rec := do(t, h, http.MethodGet, bundlesRoute+"/app/1.0", admin, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("a dry run stored the version: %d %s", rec.Code, rec.Body)
	}

	rec = do(t, h, http.MethodPost, bundlesRoute, admin, create)
	wantStatus(t, rec, http.StatusCreated)
	body := decodeObject(t, rec.Body.String())
	if body["state"] != "OPEN" || body["status"] != "OPEN" || body["created_by"] != "admin" ||
		body["archived"] != false || body["storing_repository"] != "release-bundles" ||
		body["description"] != "first" || body["created"] == nil {
		t.Fatalf("created = %s", rec.Body)
	}
	if notes, _ := body["release_notes"].(map[string]any); notes["syntax"] != "plain_text" || notes["content"] != "notes" {
		t.Fatalf("release notes = %v", body["release_notes"])
	}
	wantArtifacts := `[{"checksum":"` + rbSHA + `","props":[{"key":"keep","values":["yes"]},` +
		`{"key":"release","values":["1.0"]}],"repo_path":"libs-local/app/a.jar",` +
		`"source_repo_path":"libs-local/app/a.jar","target_repo_path":"prod/a.jar"},` +
		`{"checksum":"` + rbSHA + `","props":[{"key":"keep","values":["yes"]},` +
		`{"key":"release","values":["1.0"]}],"repo_path":"libs-local/app/b.jar",` +
		`"source_repo_path":"libs-local/app/b.jar","target_repo_path":"prod/b.jar"}]`
	var expected []map[string]any
	if err := json.Unmarshal([]byte(wantArtifacts), &expected); err != nil {
		t.Fatal(err)
	}
	id, err := db.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range expected {
		a["sourceRepoPath"], a["targetRepoPath"] = a["source_repo_path"], a["target_repo_path"]
		a["source_artifactory_id"] = id
	}
	if got, want := jsonField(t, rec.Body.String(), "artifacts"), mustJSON(t, expected); got != want {
		t.Fatalf("artifacts = %s\nwant      %s", got, want)
	}
	for _, path := range []string{bundlesRoute + "/app/1.0", bundlesRoute + "/app/LATEST"} {
		read := do(t, h, http.MethodGet, path, admin, "")
		wantStatus(t, read, http.StatusOK)
		if got := jsonField(t, read.Body.String(), "artifacts"); got != wantArtifacts {
			t.Fatalf("%s artifacts = %s", path, got)
		}
	}
	rec = do(t, h, http.MethodGet, bundlesRoute+"/app", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"state":"OPEN","status":"OPEN","version":"1.0"`) {
		t.Fatalf("versions = %s", rec.Body)
	}

	// The PUT body is the create body without name and version.
	rec = do(t, h, http.MethodPut, bundlesRoute+"/app/1.0", admin,
		`{"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs-local\",\"name\":\"a.jar\"})"}]}}`)
	wantStatus(t, rec, http.StatusOK)
	if got := jsonField(t, rec.Body.String(), "artifacts"); !strings.Contains(got, `"target_repo_path":"libs-local/app/a.jar"`) ||
		strings.Contains(got, "b.jar") {
		t.Fatalf("updated artifacts = %s", got)
	}

	b, err := db.Bundles().Get(t.Context(), "app", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	b.State = model.BundleSigned
	if err := db.Bundles().Update(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	rec = do(t, h, http.MethodPut, bundlesRoute+"/app/1.0", admin,
		`{"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs-local\"})"}]}}`)
	wantStatus(t, rec, http.StatusBadRequest)
	wantDistributionEnvelope(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), `"message":"the version is already signed"`) {
		t.Fatalf("signed update = %s", rec.Body)
	}

	// archive=true answers 204 and keeps the version, its record now showing
	// archived (#2146; before, 400 naming DV-213).
	for _, path := range []string{bundlesRoute + "/app/1.0?archive=true", bundlesRoute + "/app?archive=true"} {
		wantStatus(t, do(t, h, http.MethodDelete, path, admin, ""), http.StatusNoContent)
	}
	rec = do(t, h, http.MethodGet, bundlesRoute+"/app/1.0", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"archived":true`) {
		t.Fatalf("archived version = %s", rec.Body)
	}
	wantStatus(t, do(t, h, http.MethodDelete, bundlesRoute+"/missing?archive=true", admin, ""), http.StatusNotFound)

	rec = do(t, h, http.MethodDelete, bundlesRoute+"/app/1.0", admin, "")
	wantStatus(t, rec, http.StatusNoContent)
	for _, p := range []string{"app/a.jar", "app/b.jar"} {
		if _, err := db.Items().Get(t.Context(), "libs-local", false, p); err != nil {
			t.Fatalf("deleting the version removed %s: %v", p, err)
		}
	}

	// A version selected nothing, and sign_immediately without a signing
	// key creates nothing.
	rec = do(t, h, http.MethodPost, bundlesRoute, admin, bundleBody("app", "2", "none.jar", ""))
	wantStatus(t, rec, http.StatusBadRequest)
	wantDistributionEnvelope(t, rec, http.StatusBadRequest)
	rec = do(t, h, http.MethodPost, bundlesRoute, admin, bundleBody("app", "3", "a.jar", `"sign_immediately":true,`))
	wantStatus(t, rec, http.StatusBadRequest)
	wantDistributionEnvelope(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), `"message":"no signing key is configured"`) {
		t.Fatalf("sign_immediately without a key = %s", rec.Body)
	}
	if _, err := db.Bundles().Get(t.Context(), "app", "3"); err == nil {
		t.Fatal("sign_immediately stored a version")
	}
}

// TestUnitReleaseBundleListsPage: the lists are newest first and page by
// start_pos, with a Link to the next page while more follow.
func TestUnitReleaseBundleListsPage(t *testing.T) {
	db := inmem.New()
	h := releaseBundleRouter(t, db)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range bundlev1.ListPage + 1 {
		b := model.ReleaseBundle{
			Name: "p", Version: strings.Repeat("v", i+1), State: model.BundleOpen,
			Created: at.Add(time.Duration(i) * time.Minute),
		}
		if err := db.Bundles().Create(t.Context(), b, nil); err != nil {
			t.Fatal(err)
		}
	}
	admin := basic("admin", "pw")
	for _, path := range []string{bundlesRoute, bundlesRoute + "/p"} {
		rec := do(t, h, http.MethodGet, path+"?x=1", admin, "")
		wantStatus(t, rec, http.StatusOK)
		want := `<` + path + `?x=1&start_pos=100>; rel="next"`
		if got := rec.Header().Get("Link"); got != want {
			t.Errorf("%s Link = %q, want %q", path, got, want)
		}
		if got := jsonField(t, rec.Body.String(), "0.version"); got != strings.Repeat("v", bundlev1.ListPage+1) {
			t.Errorf("%s: the newest is %s", path, got)
		}
		rec = do(t, h, http.MethodGet, path+"?x=1&start_pos=100", admin, "")
		wantStatus(t, rec, http.StatusOK)
		if rec.Header().Get("Link") != "" || jsonField(t, rec.Body.String(), "0.version") != "v" ||
			strings.Count(rec.Body.String(), `"version"`) != 1 {
			t.Errorf("%s's last page = %s, Link %q", path, rec.Body, rec.Header().Get("Link"))
		}
	}
}

// TestUnitReleaseBundleResolvesAsCaller: the version service, called
// directly as a user who may read only one of two repositories, freezes a
// list without the other's files (decision 0023: a bundle holds only what
// its author can read).
func TestUnitReleaseBundleResolvesAsCaller(t *testing.T) {
	db := inmem.New()
	cheapSeed(t, db)
	ctx := t.Context()
	for _, key := range []string{"rb-open", "rb-closed"} {
		c := repo.Config{Key: key, Class: repo.Local, PackageType: "generic"}
		if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
		putItem(t, db, key, "f.txt", nil)
	}
	if err := db.Users().Create(ctx, accesstest.User{Name: "user", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	if err := db.Permissions().Create(ctx, accesstest.Permission{
		Name: "rb-open-read",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionRead}},
			Targets: map[string]accesstest.Target{"rb-open": {Include: []string{"**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	mods, err := buildModules(t.Context(), config.Default(), moduleDeps{store: db})
	if err != nil {
		t.Fatal(err)
	}
	svc := bundlev1.Service{Store: db, Queries: mods.artifacts.API().BundleQueries}
	content := bundlev1.Content{Spec: model.BundleSpec{Queries: []model.BundleQuery{{
		AQL: `items.find({"repo":{"$match":"rb-*"},"path":".","name":"f.txt"})`,
	}}}}
	v, err := svc.Create(kernel.WithPrincipal(ctx, kernel.Principal{Name: "user"}), "rb", "1", "", content)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Artifacts) != 1 || v.Artifacts[0].SourcePath != "rb-open/f.txt" {
		t.Fatalf("user's version holds %+v", v.Artifacts)
	}
	v, err = svc.Create(kernel.WithPrincipal(ctx, kernel.Principal{Name: "admin", Admin: true}), "rb", "2", "", content)
	if err != nil || len(v.Artifacts) != 2 {
		t.Fatalf("admin's version holds %+v, %v", v.Artifacts, err)
	}
}

// jsonField returns the compact JSON of the value at path, dot-separated
// keys and array indexes, in body; strings come back without quotes.
func jsonField(t *testing.T, body, path string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	for _, k := range strings.Split(path, ".") {
		switch node := v.(type) {
		case map[string]any:
			v = node[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i >= len(node) {
				t.Fatalf("%s has no %s", body, path)
			}
			v = node[i]
		default:
			t.Fatalf("%s has no %s", body, path)
		}
	}
	if s, ok := v.(string); ok {
		return s
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// rbSHA is the SHA-256 putItem gives every file.
var rbSHA = strings.Repeat("a", 64)

// putItem stores a file at path in key with props, as a deploy leaves it.
func putItem(t *testing.T, db *inmem.Store, key, path string, props map[string][]string) {
	t.Helper()
	ctx := context.Background()
	it, err := db.Items().Put(ctx, artmodel.Item{
		RepoKey: key, Name: path, Size: 1,
		Actual: kernel.Checksums{SHA256: rbSHA, SHA1: strings.Repeat("b", 40), MD5: strings.Repeat("c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if props != nil {
		if err := db.Items().SetProperties(ctx, it.ID, props, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// releaseBundleRouter is distributionRouter over db with libs-local, a
// generic local repository.
func releaseBundleRouter(t *testing.T, db *inmem.Store) http.Handler {
	t.Helper()
	c := repo.Config{Key: "libs-local", Class: repo.Local, PackageType: "generic"}
	if err := db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	return distributionRouterOver(t, db)
}
