package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/releases"
)

// releasesFor builds the releases module over db with db's instance
// identity, through buildModules as the runtime does, so its bundle queries
// resolve through the artifacts module over the same store.
func releasesFor(t *testing.T, db *inmem.Store) *releases.Module {
	t.Helper()
	id, err := db.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mods, err := buildModules(config.Default(), moduleDeps{store: db, instanceID: id})
	if err != nil {
		t.Fatal(err)
	}
	return mods.releases
}

// distributionRouter is a router over a seeded store with the releases
// module: admin, and user, who holds no permission; both have the password
// "pw".
func distributionRouter(t *testing.T) http.Handler {
	t.Helper()
	return distributionRouterOver(t, inmem.New())
}

// distributionRouterOver is distributionRouter over db.
func distributionRouterOver(t *testing.T, db *inmem.Store) http.Handler {
	t.Helper()
	cheapSeed(t, db)
	seedFixtureIdentity(t, db)
	if err := db.Users().Create(t.Context(), accesstest.User{Name: "user", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	return NewRouter(RouterConfig{Store: db, Auth: a, Releases: releasesFor(t, db), OnClose: t.Cleanup})
}

func distributionStatusRows() []statusCase {
	const (
		info     = "GET /distribution/api/v1/system/info"
		ping     = "GET /distribution/api/v1/system/ping"
		get      = "GET /distribution/api/v1/system/settings"
		post     = "POST /distribution/api/v1/system/settings"
		settings = "/distribution/api/v1/system/settings"
	)
	return []statusCase{
		{info, "/distribution/api/v1/system/info", "admin", "", 200},
		{info, "/distribution/api/v1/system/info", "user", "", 200},
		{info, "/distribution/api/v1/system/info", "", "", 401},
		{info, "/distribution/api/v1/system/info", "anonymous", "", 401},
		{ping, "/distribution/api/v1/system/ping", "admin", "", 200},
		{ping, "/distribution/api/v1/system/ping", "user", "", 200},
		{ping, "/distribution/api/v1/system/ping", "", "", 401},
		// Distribution's ping answers anonymous while anonymous access is on.
		{ping, "/distribution/api/v1/system/ping", "anonymous", "", 200},
		{get, settings, "admin", "", 200},
		{get, settings, "user", "", 403},
		{get, settings, "", "", 401},
		{get, settings, "anonymous", "", 401},
		{post, settings, "admin", `{"call_home_enabled":true}`, 200},
		{post, settings, "admin", `{"call_home_enabled":true,"other":1}`, 400},
		{post, settings, "admin", `{"call_home_enabled":"yes"}`, 400},
		{post, settings, "user", `{"call_home_enabled":true}`, 403},
		{post, settings, "", `{"call_home_enabled":true}`, 401},
		{post, settings, "anonymous", `{"call_home_enabled":true}`, 401},
	}
}

// distributionMatrixRows: info needs a user other than anonymous, ping
// answers anonymous while anonymous access is on, and the settings are an
// administrator's.
func distributionMatrixRows() []matrixRow {
	return []matrixRow{
		at("GET /distribution/api/v1/system/info", "", signedIn, http.StatusOK),
		at("GET /distribution/api/v1/system/ping", "", anyone, http.StatusOK),
		at("GET /distribution/api/v1/system/settings", "", administrators, http.StatusOK),
		at("POST /distribution/api/v1/system/settings", `{"call_home_enabled":true}`, administrators, http.StatusOK),
	}
}

// TestUnitDistributionSystemOperations: the four system operations answer
// through the router with the module mounted, and a refusal comes in the
// Distribution envelope.
func TestUnitDistributionSystemOperations(t *testing.T) {
	h := distributionRouter(t)
	admin := basic("admin", "pw")

	rec := do(t, h, http.MethodGet, "/distribution/api/v1/system/info", admin, "")
	wantStatus(t, rec, http.StatusOK)
	info := decodeObject(t, rec.Body.String())
	if info["serviceId"] != "jfds@01234567-89ab-4cde-8f01-23456789abcd" || info["status"] != "STABLE" ||
		info["version"] == "" || info["message"] != nil {
		t.Fatalf("info = %v", info)
	}

	rec = do(t, h, http.MethodGet, "/distribution/api/v1/system/ping", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"message":"OK","status_code":200}` {
		t.Fatalf("ping = %s", got)
	}

	const settings = "/distribution/api/v1/system/settings"
	rec = do(t, h, http.MethodGet, settings, admin, "")
	wantStatus(t, rec, http.StatusOK)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"call_home_enabled":false}` {
		t.Fatalf("default settings = %s", got)
	}
	jsonAdmin := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/json"}
	rec = do(t, h, http.MethodPost, settings, jsonAdmin, `{"call_home_enabled":true}`)
	wantStatus(t, rec, http.StatusOK)
	if rec.Body.Len() != 0 {
		t.Fatalf("update body = %q, want none", rec.Body)
	}
	rec = do(t, h, http.MethodGet, settings, admin, "")
	if got := strings.TrimSpace(rec.Body.String()); got != `{"call_home_enabled":true}` {
		t.Fatalf("stored settings = %s", got)
	}

	rec = do(t, h, http.MethodGet, settings, basic("user", "pw"), "")
	wantStatus(t, rec, http.StatusForbidden)
	wantDistributionEnvelope(t, rec, http.StatusForbidden)
	rec = do(t, h, http.MethodPost, settings, jsonAdmin, `{"call_home_enabled":true,"other":1}`)
	wantStatus(t, rec, http.StatusBadRequest)
	wantDistributionEnvelope(t, rec, http.StatusBadRequest)
}

// distributionRetained are the operations decision 0023 keeps at 501 after
// P15, each with the phase that receives it; their spec descriptions must
// name it.
var distributionRetained = []struct{ route, phase string }{
	{"POST /distribution/api/v2/distribution/distribute/{release_bundle_name}/{release_bundle_version}", "P24"},
	{"PUT /distribution/api/v2/distribution/abort/{release_bundle_name}/{release_bundle_version}", "P24"},
	{"POST /distribution/api/v2/distribution/remote_delete/{release_bundle_name}/{release_bundle_version}", "P24"},
	{"GET /distribution/api/v2/distribution/trackers/{release_bundle_name}/{release_bundle_version}", "P24"},
	{
		"GET /distribution/api/v2/distribution/trackers/{release_bundle_name}/{release_bundle_version}/{distribution_tracker}",
		"P24",
	},
	{
		"PUT /distribution/api/v2/distribution/trackers/{release_bundle_name}/{release_bundle_version}/{distribution_tracker}/priority",
		"P24",
	},
	{"GET /distribution/api/v2/distribution/key/{key_name}", "P24"},
	{"POST /distribution/api/v2/distribution/key/propagate/{key_name}", "P24"},
	{"POST /distribution/api/v1/system/support/bundle", "P18"},
	{"GET /distribution/api/v1/system/support/bundles", "P18"},
	{"GET /distribution/api/v1/system/support/bundle/{bundle_id}", "P18"},
	{"PUT /distribution/api/v1/system/support/bundle/{bundle_id}", "P18"},
	{"DELETE /distribution/api/v1/system/support/bundle/{bundle_id}", "P18"},
	{"GET /distribution/api/v1/system/support/bundle/{bundle_id}/archive", "P18"},
	{"GET /distribution/api/v1/metrics", "P18"},
	{"POST /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/trigger_xray_scan", "P26"},
}

// TestUnitDistributionRetainedOperations: the sixteen retained operations
// answer an administrator 501 in the Distribution envelope, with the
// releases module mounted, and their spec descriptions name the phase that
// receives them (decision 0023, retained operations). The P18 ones name
// P38 too, which receives their advanced administration.
func TestUnitDistributionRetainedOperations(t *testing.T) {
	if len(distributionRetained) != 16 {
		t.Fatalf("%d retained operations, want 16", len(distributionRetained))
	}
	h := distributionRouter(t)
	doc := loadSpec(t, "distribution.openapi.yaml")
	prefix := doc.Servers[0].URL
	for _, c := range distributionRetained {
		method, route, _ := strings.Cut(c.route, " ")
		item := doc.Paths.Value(strings.TrimPrefix(route, prefix))
		if item == nil || item.GetOperation(method) == nil {
			t.Errorf("%s is not in the Distribution spec", c.route)
			continue
		}
		op := item.GetOperation(method)
		if !strings.Contains(op.Description, c.phase) ||
			c.phase == "P18" && !strings.Contains(op.Description, "P38") {
			t.Errorf("%s: description %q names no receiving phase %s", c.route, op.Description, c.phase)
		}
		body, contentType := plausibleBody(op.RequestBody)
		req := httptest.NewRequest(method, fillParams(route), body)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("Authorization", basic("admin", "pw")["Authorization"])
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s: status %d, want 501: %s", c.route, rec.Code, rec.Body)
			continue
		}
		wantDistributionEnvelope(t, rec, http.StatusNotImplemented)
	}
}

// wantDistributionEnvelope checks rec's body is the Distribution error
// envelope for status.
func wantDistributionEnvelope(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	var body struct {
		StatusCode int    `json:"status_code"`
		Message    string `json:"message"`
		Errors     []struct {
			Status int `json:"status"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v", rec.Body, err)
	}
	if body.StatusCode != status || body.Message == "" || len(body.Errors) != 1 || body.Errors[0].Status != status {
		t.Errorf("body %s is not the Distribution envelope for %d", rec.Body, status)
	}
}
