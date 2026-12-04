package app

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
)

// TestAccReleaseBundleAQL creates a version through the version service's
// handlers, signs it at once and lets the runtime store it, and then
// queries it through POST /api/search/aql with the reader OpenRuntime's
// module assembly gives the artifacts module: releases.find answers the
// stored version, not an OPEN one, and release_artifacts.find its stored
// copies with the items they are, and an items query the release artifacts
// at its items' paths (#2090).
func TestAccReleaseBundleAQL(t *testing.T) {
	const password = "rb-aql-password"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	rt, err := OpenRuntime(t.Context(), cfg, nil, RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	reader := rt.modules.artifacts.ReleaseBundles()
	if reader == nil {
		t.Fatal("the artifacts module holds no release reader")
	}
	h := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens,
		Access: rt.modules.access.API(), Releases: rt.modules.releases, ReleaseBundles: reader,
		OnClose: t.Cleanup,
	})
	ctx := t.Context()
	admin := map[string]string{"Authorization": basic("admin", password)["Authorization"], "Content-Type": "application/json"}
	call := func(method, path, body string, want int) string {
		t.Helper()
		rec := do(t, h, method, path, admin, body)
		wantStatus(t, rec, want)
		return rec.Body.String()
	}
	call(http.MethodPut, "/artifactory/api/repositories/libs-local", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	for _, p := range []string{"app/a.jar", "app/b.jar"} {
		call(http.MethodPut, "/artifactory/libs-local/"+p, "content of "+p, http.StatusCreated)
	}
	k := testKeys()
	if _, err := access.BundleSigningKeysOf(rt.Store).Add(ctx, accessapi.BundleSigningKey{
		Alias: "aql", PublicKey: k.gpgPublic, PrivateKey: k.gpgPrivate, IsDefault: true,
	}); err != nil {
		t.Fatal(err)
	}
	spec := `"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs-local\",\"name\":{\"$match\":\"*.jar\"}})",
	    "mappings":[{"input":"libs-local/app/(.*)","output":"prod/$1"}]}]}}`
	call(http.MethodPost, bundlesRoute, `{"name":"app","version":"1.0","sign_immediately":true,`+spec, http.StatusCreated)
	call(http.MethodPost, bundlesRoute, `{"name":"app","version":"2.0",`+spec, http.StatusCreated)
	if err := rt.Work.EnsureFresh(ctx, bundlev1.StoreKind, bundlev1.StoreKey("app", "1.0")); err != nil {
		t.Fatalf("storing = %v", err)
	}

	got := call(http.MethodPost, aqlURL+"?compact=true",
		`releases.find({"name":"app"}).include("name","version","status","type","storing_repo","keep")`, http.StatusOK)
	if want := `{"results":[{"release.keep":0,"release.name":"app","release.status":"COMPLETE",` +
		`"release.storing_repo":"release-bundles","release.type":"SOURCE","release.version":"1.0"}],` +
		`"range":{"start_pos":0,"end_pos":1,"total":1}}`; got != want {
		t.Fatalf("releases.find\n got %s\nwant %s", got, want)
	}
	got = call(http.MethodPost, aqlURL+"?compact=true", `releases.find({"name":"app"})`, http.StatusOK)
	if !strings.Contains(got, `"release.created":"`) || !strings.Contains(got, `"release.signature":"`) {
		t.Fatalf("default fields %s", got)
	}
	got = call(http.MethodPost, aqlURL+"?compact=true",
		`release_artifacts.find({"release.name":"app"}).include("path","item.repo","item.path","item.name")`, http.StatusOK)
	want := `{"results":[` +
		`{"release_artifact.repo_path":"release-bundles/app/1.0/prod/a.jar",` +
		`"items":[{"repo":"release-bundles","path":"app/1.0/prod","name":"a.jar"}]},` +
		`{"release_artifact.repo_path":"release-bundles/app/1.0/prod/b.jar",` +
		`"items":[{"repo":"release-bundles","path":"app/1.0/prod","name":"b.jar"}]}],` +
		`"range":{"start_pos":0,"end_pos":2,"total":2}}`
	if got != want {
		t.Fatalf("release_artifacts.find\n got %s\nwant %s", got, want)
	}
	// An items query reaches the release artifacts at an item's path: the
	// stored copies, not their sources, which no artifact names.
	got = call(http.MethodPost, aqlURL+"?compact=true",
		`items.find({"release_artifact.release.name":"app"}).include("repo","path","name","release_artifact.release.version")`,
		http.StatusOK)
	want = `{"results":[` +
		`{"repo":"release-bundles","path":"app/1.0/prod","name":"a.jar","releaseBundleFiles":[{"releaseBundles":[{"release.version":"1.0"}]}]},` +
		`{"repo":"release-bundles","path":"app/1.0/prod","name":"b.jar","releaseBundleFiles":[{"releaseBundles":[{"release.version":"1.0"}]}]}],` +
		`"range":{"start_pos":0,"end_pos":2,"total":2}}`
	if got != want {
		t.Fatalf("items.find\n got %s\nwant %s", got, want)
	}
	// A run that produced a.jar reaches the stored copy through the
	// SHA-1 they share, and the release artifact at its path (#2142).
	call(http.MethodPut, "/artifactory/api/build", `{"name":"ci","number":"7","started":"2026-12-01T00:00:00.000+0000",`+
		`"modules":[{"id":"m","artifacts":[{"name":"a.jar","sha1":"`+sha1Hex("content of app/a.jar")+`"}]}]}`,
		http.StatusNoContent)
	got = call(http.MethodPost, aqlURL+"?compact=true",
		`builds.find({"module.artifact.item.release_artifact.release.name":"app"}).include("name","number")`, http.StatusOK)
	if want = `{"results":[{"build.name":"ci","build.number":"7"}],"range":{"start_pos":0,"end_pos":1,"total":1}}`; got != want {
		t.Fatalf("builds.find\n got %s\nwant %s", got, want)
	}
	got = call(http.MethodPost, aqlURL+"?compact=true",
		`items.find({"repo":"libs-local","artifact.item.release_artifact.release.version":"1.0"}).include("name")`, http.StatusOK)
	if want = `{"results":[{"name":"a.jar"}],"range":{"start_pos":0,"end_pos":1,"total":1}}`; got != want {
		t.Fatalf("items.find through a build path\n got %s\nwant %s", got, want)
	}
}
