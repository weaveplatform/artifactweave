package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

const (
	viewRoute    = "/artifactory/api/release/bundles"
	viewList     = "GET " + viewRoute
	viewByName   = "GET " + viewRoute + "/{bundleName}"
	viewVersion  = "GET " + viewRoute + "/{bundleName}/{bundleVersion}"
	viewDelete   = "DELETE " + viewRoute + "/source/{bundleName}/{bundleVersion}"
	viewStoreKey = "rb-store"
)

// releaseBundleViewStatusRows: the view is an administrator's, and holds
// no OPEN version, so the one the rows create through Distribution is not
// found on any of its reads or its delete.
func releaseBundleViewStatusRows() []statusCase {
	return []statusCase{
		{bundleCreate, bundlesRoute, "admin", bundleBody("sv", "1", "get.txt", ""), 201},
		{viewList, viewRoute, "admin", "", 200},
		{viewList, viewRoute + "?type=source", "admin", "", 200},
		{viewList, viewRoute + "?type=target", "admin", "", 200},
		{viewList, viewRoute + "?type=both", "admin", "", 400},
		{viewList, viewRoute + "?type=both", "user", "", 403},
		{viewList, viewRoute, "", "", 401},
		{viewList, viewRoute, "anonymous", "", 401},
		{viewByName, viewRoute + "/sv", "admin", "", 404},
		{viewByName, viewRoute + "/sv", "user", "", 403},
		{viewByName, viewRoute + "/sv", "", "", 401},
		{viewVersion, viewRoute + "/sv/1", "admin", "", 404},
		{viewVersion, viewRoute + "/sv/1?format=jws", "admin", "", 404},
		{viewVersion, viewRoute + "/sv/1?format=jose", "admin", "", 400},
		{viewVersion, viewRoute + "/sv/1", "user", "", 403},
		{viewVersion, viewRoute + "/sv/1", "", "", 401},
		{viewDelete, viewRoute + "/source/sv/1", "user", "", 403},
		{viewDelete, viewRoute + "/source/sv/1", "", "", 401},
		{viewDelete, viewRoute + "/source/sv/1", "anonymous", "", 401},
		{viewDelete, viewRoute + "/source/sv/1", "admin", "", 404},
		{bundleDel, bundlesRoute + "/sv/1", "admin", "", 204},
	}
}

// seededSigned seeds the SIGNED source version v-{p}/1 with no artifacts.
func seededSigned(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	b := model.ReleaseBundle{Name: "v-" + p, Version: "1", State: model.BundleSigned, Origin: model.BundleSource}
	if err := f.db.Bundles().Create(t.Context(), b, nil); err != nil {
		t.Fatal(err)
	}
}

// releaseBundleViewMatrixRows: every view operation is an administrator's.
// The delete's storing repository does not exist in the matrix fixture,
// which holds nothing to remove and does not stop the record's delete.
func releaseBundleViewMatrixRows() []matrixRow {
	return []matrixRow{
		at(viewList, "", administrators, http.StatusOK),
		row(viewByName, viewRoute+"/v-{p}", "", administrators, http.StatusOK).seeding(seededSigned),
		row(viewVersion, viewRoute+"/v-{p}/1", "", administrators, http.StatusOK).seeding(seededSigned),
		row(viewDelete, viewRoute+"/source/v-{p}/1", "", administrators, http.StatusOK).seeding(seededSigned),
	}
}

// TestUnitReleaseBundleView: through the router, a stored source version
// reads COMPLETE, a signed one whose store job was parked FAILED, an OPEN
// one is absent and a received one is listed as a target; the version
// reads as its decoded manifest and as its stored JWS; the delete removes
// the version's folder from its storing repository and its record, and
// leaves the pinned artifact and another version's folder.
func TestUnitReleaseBundleView(t *testing.T) {
	db := inmem.New()
	h := releaseBundleRouter(t, db)
	ctx := t.Context()
	c := repo.Config{Key: viewStoreKey, Class: repo.Local, PackageType: repo.ReleaseBundles}
	if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	putItem(t, db, "libs-local", "app/a.jar", nil)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i, b := range []model.ReleaseBundle{
		{
			Name: "app", Version: "1", State: model.BundleStored, Origin: model.BundleSource,
			StoringRepository: viewStoreKey, ManifestJWS: "eyJhbGciOiJFUzI1NiJ9.e30.c2ln",
		},
		{Name: "app", Version: "2", State: model.BundleSigned, Origin: model.BundleSource, StoringRepository: viewStoreKey},
		{Name: "app", Version: "3", State: model.BundleOpen, Origin: model.BundleSource},
		{Name: "edge", Version: "1", State: model.BundleStored, Origin: model.BundleReceived},
	} {
		b.Created = at.Add(time.Duration(i) * time.Minute)
		arts := []model.BundleArtifact{{
			SourcePath: "libs-local/app/a.jar", TargetPath: "prod/app/a.jar",
			Checksums: kernel.Checksums{SHA256: rbSHA}, Props: []model.PropertyValues{{Key: "k", Values: []string{"v"}}},
		}}
		if err := db.Bundles().Create(ctx, b, arts); err != nil {
			t.Fatal(err)
		}
	}
	// What signing (RB-05) stores for app/1 and app/2.
	for _, p := range []string{"app/1/release-bundle.json.jws", "app/1/prod/app/a.jar", "app/2/prod/app/a.jar"} {
		putItem(t, db, viewStoreKey, p, nil)
	}
	if err := db.WorkQueue().Enqueue(ctx, bundlev1.StoreKind, bundlev1.StoreKey("app", "2"), nil, at); err != nil {
		t.Fatal(err)
	}
	leased, err := db.WorkQueue().Lease(ctx, work.WorkLease{
		Kinds: []string{bundlev1.StoreKind}, Holder: "t", Limit: 1,
		Now: at.Add(time.Hour), Until: at.Add(2 * time.Hour),
	})
	if err != nil || len(leased) != 1 {
		t.Fatalf("lease = %v, %v", leased, err)
	}
	if err := db.WorkQueue().Fail(ctx, bundlev1.StoreKind, leased[0].Key, leased[0].Generation, work.WorkFailure{
		Error: "missing blob", Park: true, Now: at.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	admin := basic("admin", "pw")
	rec := do(t, h, http.MethodGet, viewRoute+"?type=source", admin, "")
	wantStatus(t, rec, http.StatusOK)
	want := `{"bundles":{"app":[{"created":"2026-12-01T00:01:00Z","status":"FAILED","version":"2"},` +
		`{"created":"2026-12-01T00:00:00Z","status":"COMPLETE","version":"1"}]}}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("source = %s\nwant     %s", got, want)
	}
	rec = do(t, h, http.MethodGet, viewRoute, admin, "")
	wantStatus(t, rec, http.StatusOK)
	if got := jsonField(t, rec.Body.String(), "bundles"); got != `{"edge":[{"created":"2026-12-01T00:03:00Z","status":"COMPLETE","version":"1"}]}` {
		t.Fatalf("target = %s", got)
	}
	rec = do(t, h, http.MethodGet, viewRoute+"/app/1", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if got := jsonField(t, rec.Body.String(), "artifacts"); got !=
		`[{"checksum":"`+rbSHA+`","props":[{"key":"k","values":["v"]}],"repo_path":"prod/app/a.jar"}]` {
		t.Fatalf("manifest artifacts = %s", got)
	}
	rec = do(t, h, http.MethodGet, viewRoute+"/app/1?format=jws", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if rec.Header().Get("Content-Type") != "application/jose" || rec.Body.String() != "eyJhbGciOiJFUzI1NiJ9.e30.c2ln" {
		t.Fatalf("jws = %q %s", rec.Header().Get("Content-Type"), rec.Body)
	}
	// A signed version that holds no JWS yet has none to give.
	rec = do(t, h, http.MethodGet, viewRoute+"/app/2?format=jws", admin, "")
	wantStatus(t, rec, http.StatusNotFound)
	wantArtifactoryEnvelope(t, rec, http.StatusNotFound)

	rec = do(t, h, http.MethodDelete, viewRoute+"/source/app/1", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if rec.Body.String() != "{}\n" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("delete = %q %s", rec.Header().Get("Content-Type"), rec.Body)
	}
	if _, err := db.Bundles().Get(ctx, "app", "1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the record stayed: %v", err)
	}
	if _, err := db.Items().Get(ctx, viewStoreKey, false, "app/1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the version's folder stayed: %v", err)
	}
	for key, p := range map[string]string{"libs-local": "app/a.jar", viewStoreKey: "app/2/prod/app/a.jar"} {
		if _, err := db.Items().Get(ctx, key, false, p); err != nil {
			t.Fatalf("the delete removed %s/%s: %v", key, p, err)
		}
	}
	for _, path := range []string{"/source/app/1", "/source/app/3", "/source/edge/1"} {
		rec = do(t, h, http.MethodDelete, viewRoute+path, admin, "")
		wantStatus(t, rec, http.StatusNotFound)
	}
	rec = do(t, h, http.MethodGet, viewRoute+"/app", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if got := jsonField(t, rec.Body.String(), "versions"); got != `[{"created":"2026-12-01T00:01:00Z","status":"FAILED","version":"2"}]` {
		t.Fatalf("app's versions = %s", got)
	}
	// The three 7.146.7 paths stay unrouted (decision 0023): the target-side
	// delete meets only the version read's route, and status and artifacts
	// no route at all.
	rec = do(t, h, http.MethodDelete, viewRoute+"/app/2", admin, "")
	wantStatus(t, rec, http.StatusMethodNotAllowed)
	for _, sub := range []string{"/status", "/artifacts"} {
		rec = do(t, h, http.MethodGet, viewRoute+"/app/2"+sub, admin, "")
		wantStatus(t, rec, http.StatusNotFound)
	}
	if _, err := db.Bundles().Get(ctx, "app", "2"); err != nil {
		t.Fatalf("an unrouted delete removed app/2: %v", err)
	}
}

// TestUnitReleaseBundleViewRefusesBeforeReading: a refused caller gets the
// Artifactory envelope and changes nothing.
func TestUnitReleaseBundleViewRefusesBeforeReading(t *testing.T) {
	db := inmem.New()
	h := releaseBundleRouter(t, db)
	if err := db.Bundles().Create(t.Context(), model.ReleaseBundle{
		Name: "app", Version: "1", State: model.BundleStored, Origin: model.BundleSource,
	}, nil); err != nil {
		t.Fatal(err)
	}
	for who, status := range map[string]int{"user": http.StatusForbidden, "": http.StatusUnauthorized} {
		var headers map[string]string
		if who != "" {
			headers = basic(who, "pw")
		}
		rec := do(t, h, http.MethodDelete, viewRoute+"/source/app/1", headers, "")
		wantArtifactoryEnvelope(t, rec, status)
		rec = do(t, h, http.MethodGet, viewRoute+"?type=source", headers, "")
		wantArtifactoryEnvelope(t, rec, status)
	}
	if _, err := db.Bundles().Get(t.Context(), "app", "1"); err != nil {
		t.Fatalf("a refused delete removed the version: %v", err)
	}
}

// wantArtifactoryEnvelope checks rec answers status with the Artifactory
// error envelope, errors[{status, message}], and not Distribution's.
func wantArtifactoryEnvelope(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	wantStatus(t, rec, status)
	var body struct {
		StatusCode *int `json:"status_code"`
		Errors     []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v", rec.Body, err)
	}
	if body.StatusCode != nil || len(body.Errors) != 1 || body.Errors[0].Status != status || body.Errors[0].Message == "" {
		t.Errorf("body %s is not the Artifactory envelope for %d", rec.Body, status)
	}
}

// TestUnitReleaseBundleViewDeleteKept: while retention is enabled, the
// source delete of a version marked keep answers 400 with 7.x's text
// (RET-01's guard in the version service) and the folder removal it made first rolls back with
// the refused record delete; with retention disabled the same delete goes
// through, as keep marks are then not enforced.
func TestUnitReleaseBundleViewDeleteKept(t *testing.T) {
	db := inmem.New()
	h := releaseBundleRouter(t, db)
	ctx := t.Context()
	c := repo.Config{Key: viewStoreKey, Class: repo.Local, PackageType: repo.ReleaseBundles}
	if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	if err := db.Bundles().Create(ctx, model.ReleaseBundle{
		Name: "kept", Version: "1", State: model.BundleStored, Origin: model.BundleSource, StoringRepository: viewStoreKey,
	}, nil); err != nil {
		t.Fatal(err)
	}
	putItem(t, db, viewStoreKey, "kept/1/release-bundle.json.jws", nil)
	if err := db.Bundles().SetKeep(ctx, "kept", "1", true); err != nil {
		t.Fatal(err)
	}
	if err := db.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	admin := basic("admin", "pw")
	rec := do(t, h, http.MethodDelete, viewRoute+"/source/kept/1", admin, "")
	wantArtifactoryEnvelope(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), `"Release Bundle kept/1 cannot be deleted because it was marked as 'Keep'. `+
		`To delete the Release Bundle, clear the 'Keep' selection."`) {
		t.Fatalf("kept delete = %s", rec.Body)
	}
	if _, err := db.Bundles().Get(ctx, "kept", "1"); err != nil {
		t.Fatalf("a refused delete removed the record: %v", err)
	}
	if _, err := db.Items().Get(ctx, viewStoreKey, false, "kept/1/release-bundle.json.jws"); err != nil {
		t.Fatalf("a refused delete removed the stored manifest: %v", err)
	}
	if err := db.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{}); err != nil {
		t.Fatal(err)
	}
	rec = do(t, h, http.MethodDelete, viewRoute+"/source/kept/1", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if _, err := db.Items().Get(ctx, viewStoreKey, false, "kept/1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the version's folder stayed: %v", err)
	}
}
