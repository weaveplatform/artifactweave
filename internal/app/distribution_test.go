package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	accessmodule "github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	blobfs "github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	relport "github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// releasesFor builds the releases module over db with db's instance
// identity, through buildModules as the runtime does over db and tokens,
// so its bundle queries resolve through the artifacts module over the
// same store and its security operations through the access module. Its
// work queue is never run: signing enqueues the storing of a version,
// which releasesWorking's tests run. Its blob store and its export and
// import directories are its own, under a temporary data directory.
func releasesFor(t *testing.T, db *inmem.Store, tokens *token.Service) *releases.Module {
	t.Helper()
	queue, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := blobfs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return releasesWith(t, db, tokens, blobs, queue)
}

// releasesWith is releasesFor over blobs and queue.
func releasesWith(t *testing.T, db *inmem.Store, tokens *token.Service, blobs blob.Store, queue *work.Queue) *releases.Module {
	t.Helper()
	id, err := db.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// An unbound transport, as the runtime's is until federation opens its
	// streams: distribution is served, and a real distribution fails at its
	// first stream, which no edge in these stores reaches.
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	if err := releaseBundleDirs(cfg); err != nil {
		t.Fatal(err)
	}
	// The writes of release bundles v2 ask the caller again, as they are now,
	// inside their transaction; without an authenticator they answer 501.
	opts := authn.Options{Hash: testHash}
	if tokens != nil {
		// A nil service in the interface would not read as absent.
		opts.Tokens = tokens
	}
	auth, err := authn.NewAuthenticator(db.Users(), db.Settings(), opts)
	if err != nil {
		t.Fatal(err)
	}
	mods, err := buildModules(t.Context(), cfg, moduleDeps{
		store: db, instanceID: id, tokens: tokens, auth: auth, blobs: blobs, work: queue, transport: &boundTransport{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return mods.releases
}

// distributionRouter is a router over a seeded store with the releases
// module and a token service: admin, and user, who holds no permission;
// both have the password "pw".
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
	tokens, err := token.New(t.Context(), db, token.Options{KeyBits: 1024})
	if err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	return NewRouter(RouterConfig{
		Store: db, Auth: a, Tokens: tokens, Releases: releasesFor(t, db, tokens), OnClose: t.Cleanup,
	})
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
		{"GET " + distributionMetricsPath, distributionMetricsPath, "", "", 401},
		{"GET " + distributionMetricsPath, distributionMetricsPath, "anonymous", "", 401},
		{"GET " + distributionMetricsPath, distributionMetricsPath, "user", "", 403},
		{"GET " + distributionMetricsPath, distributionMetricsPath, "tok-storage", "", 403},
		{"GET " + distributionMetricsPath, distributionMetricsPath, "tok-metrics", "", 200},
		{"GET " + distributionMetricsPath, distributionMetricsPath, "admin", "", 200},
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

// The Distribution security routes (RB-09).
const (
	distPerms      = "/distribution/api/v1/security/permissions"
	distPermsList  = "GET " + distPerms
	distPermGet    = "GET " + distPerms + "/{permission_name}"
	distPermPut    = "PUT " + distPerms + "/{permission_name}"
	distPermDelete = "DELETE " + distPerms + "/{permission_name}"
	distToken      = "/distribution/api/v1/security/token"
	distTokenList  = "GET " + distToken
	distTokenPost  = "POST " + distToken
	distRevoke     = "POST " + distToken + "/revoke"
	distPermBody   = `{"distribution_destinations":[{"siteName":"eu-*"}]}`
)

// distributionSecurityStatusRows: the permission operations and the token
// list and revocation are an administrator's; anyone signed in issues a
// token for itself, and a refresh needs only its refresh token.
func distributionSecurityStatusRows() []statusCase {
	const absent = distPerms + "/st-dist-absent"
	return []statusCase{
		{distPermsList, distPerms, "admin", "", 200},
		{distPermsList, distPerms, "admin-token", "", 200},
		{distPermsList, distPerms, "user", "", 403},
		{distPermsList, distPerms, "", "", 401},
		{distPermsList, distPerms, "anonymous", "", 401},
		{distPermGet, absent, "admin", "", 404},
		{distPermGet, absent, "user", "", 403},
		{distPermGet, absent, "", "", 401},
		{distPermPut, distPerms + "/st-dist-put", "admin", `{"distribution_destinations":[{"siteName":"eu-*"}],` +
			`"principals":{"users":{"user":["distribute","delete"]}}}`, 200},
		{distPermPut, distPerms + "/st-dist-bad", "admin", `{"distribution_destinations":[]}`, 400},
		{distPermPut, distPerms + "/st-dist-bad", "admin", `{"distribution_destinations":[{}],` +
			`"principals":{"users":{"user":["read"]}}}`, 400},
		{distPermPut, distPerms + "/st-dist-bad", "admin", `{"distribution_destinations":[{}],` +
			`"principals":{"users":{"nobody":["distribute"]}}}`, 400},
		{distPermPut, distPerms + "/st-dist-bad", "admin", `{"name":"other","distribution_destinations":[{}]}`, 409},
		{distPermPut, distPerms + "/st-dist-bad", "user", distPermBody, 403},
		{distPermPut, distPerms + "/st-dist-bad", "", distPermBody, 401},
		{distPermDelete, absent, "admin", "", 404},
		{distPermDelete, absent, "user", "", 403},
		{distPermDelete, absent, "", "", 401},
		{distTokenList, distToken, "admin", "", 200},
		{distTokenList, distToken, "user", "", 403},
		{distTokenList, distToken, "", "", 401},
		{distTokenPost, distToken, "admin", "form:username=user&scope=groups:readers", 200},
		{distTokenPost, distToken, "admin-token", "form:refreshable=true", 200},
		{distTokenPost, distToken, "user", "form:grant_type=client_credentials", 200},
		{distTokenPost, distToken, "user-token", "form:expires_in=60", 200},
		{distTokenPost, distToken, "user", "form:username=admin", 403},
		{distTokenPost, distToken, "user", "form:scope=admin", 403},
		{distTokenPost, distToken, "user", "form:expires_in=0", 403},
		{distTokenPost, distToken, "admin", "form:scope=everything", 400},
		{distTokenPost, distToken, "admin", "form:grant_type=password", 400},
		{distTokenPost, distToken, "", "form:username=admin", 401},
		{distTokenPost, distToken, "anonymous", "form:", 401},
		// A refresh token is its own credential, and an unknown one is 400.
		{distTokenPost, distToken, "", "form:grant_type=refresh_token&refresh_token=unknown", 400},
		{distTokenPost, distToken, "user", "form:grant_type=refresh_token", 400},
		{distRevoke, distToken + "/revoke", "admin", "form:token_id=st-dist-absent", 404},
		// RFC 7009: a token the server does not know is answered as revoked.
		{distRevoke, distToken + "/revoke", "admin", "form:token=eyJ.unknown.token", 200},
		{distRevoke, distToken + "/revoke", "admin", "form:", 400},
		{distRevoke, distToken + "/revoke", "user", "form:token_id=x", 403},
		{distRevoke, distToken + "/revoke", "", "form:token_id=x", 401},
	}
}

// distributionMatrixRows: info needs a user other than anonymous, ping
// answers anonymous while anonymous access is on, and the settings are an
// administrator's.
func distributionMatrixRows() []matrixRow {
	return []matrixRow{
		at("GET "+distributionMetricsPath, "", systemReaders("metrics"), http.StatusOK),
		at("GET /distribution/api/v1/system/info", "", signedIn, http.StatusOK),
		at("GET /distribution/api/v1/system/ping", "", anyone, http.StatusOK),
		at("GET /distribution/api/v1/system/settings", "", administrators, http.StatusOK),
		at("POST /distribution/api/v1/system/settings", `{"call_home_enabled":true}`, administrators, http.StatusOK),
	}
}

// distributionSecurityMatrixRows: the permissions, the token list and
// revocation are an administrator's alone, Manage Resources holders
// included; a token for oneself needs the whole identity, as the legacy
// token route does. dp-{p} is a destination permission per principal and
// t-{p} the principal's token record.
func distributionSecurityMatrixRows() []matrixRow {
	seed := func(t *testing.T, f *matrixFixture, p string) {
		t.Helper()
		acc, err := accessmodule.New(accessmodule.Deps{Store: f.db})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := acc.API().DestinationPermissions.Put(t.Context(), accessapi.DestinationPermission{
			Name: "dp-" + p, Destinations: []accessapi.Destination{{SiteName: "eu-*"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return []matrixRow{
		at(distPermsList, "", administrators, http.StatusOK),
		row(distPermGet, distPerms+"/dp-{p}", "", administrators, http.StatusOK).seeding(seed),
		row(distPermPut, distPerms+"/dpn-{p}", distPermBody, administrators, http.StatusOK),
		row(distPermDelete, distPerms+"/dp-{p}", "", administrators, http.StatusNoContent).seeding(seed),
		at(distTokenList, "", administrators, http.StatusOK),
		at(distTokenPost, "form:username={u}", wholeIdentity, http.StatusOK),
		at(distRevoke, "form:token_id=t-{p}", administrators, http.StatusOK),
	}
}

// TestUnitDistributionSecurity: a permission put through Distribution is
// the Access permission's destination section, an Access change to it shows
// here, and deleting it keeps the permission's other sections. A token from
// the Distribution token operation authenticates system/info, is listed,
// refreshes, and stops after its revocation by value or by id.
func TestUnitDistributionSecurity(t *testing.T) {
	h := distributionRouter(t)
	admin := basic("admin", "pw")
	jsonAdmin := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/json"}
	formAdmin := map[string]string{
		"Authorization": admin["Authorization"], "Content-Type": "application/x-www-form-urlencoded",
	}

	rec := do(t, h, http.MethodPut, distPerms+"/edges", jsonAdmin,
		`{"distribution_destinations":[{"siteName":"eu-*","countryCodes":["FR"]}],"principals":{"users":{"user":["distribute"]}}}`)
	wantStatus(t, rec, http.StatusOK)
	rec = do(t, h, http.MethodGet, "/access/api/v2/permissions/edges", admin, "")
	wantStatus(t, rec, http.StatusOK)
	var access struct {
		Resources map[string]struct {
			Actions struct {
				Users map[string][]string `json:"users"`
			} `json:"actions"`
			Targets map[string]struct {
				Include []string `json:"include_patterns"`
			} `json:"targets"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &access); err != nil {
		t.Fatal(err)
	}
	dest := access.Resources["destination"]
	if strings.Join(dest.Actions.Users["user"], ",") != "EXECUTE" ||
		strings.Join(dest.Targets["site/eu-*;country/FR"].Include, ",") != "site/eu-*,country/FR" {
		t.Fatalf("Access form = %s", rec.Body)
	}
	// Access replaces the destination section and adds an artifact one.
	rec = do(t, h, http.MethodPut, "/access/api/v2/permissions/edges/destination", jsonAdmin,
		`{"actions":{"users":{"user":["EXECUTE","DELETE"]}},"targets":{"site/us-*":{"include_patterns":["site/us-*"]}}}`)
	wantStatus(t, rec, http.StatusOK)
	rec = do(t, h, http.MethodPut, "/access/api/v2/permissions/edges/artifact", jsonAdmin,
		`{"actions":{"users":{"user":["READ"]}},"targets":{"ANY":{"include_patterns":["**"]}}}`)
	wantStatus(t, rec, http.StatusOK)
	rec = do(t, h, http.MethodGet, distPerms+"/edges", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"distribution_destinations":[{"siteName":"us-*"}],`+
		`"name":"edges","principals":{"groups":{},"users":{"user":["distribute","delete"]}},"resourceType":"DESTINATION"}` {
		t.Fatalf("Distribution form after an Access change = %s", got)
	}
	rec = do(t, h, http.MethodDelete, distPerms+"/edges", admin, "")
	wantStatus(t, rec, http.StatusNoContent)
	rec = do(t, h, http.MethodGet, "/access/api/v2/permissions/edges", admin, "")
	wantStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "destination") || !strings.Contains(rec.Body.String(), "artifact") {
		t.Fatalf("after the Distribution delete = %s", rec.Body)
	}
	rec = do(t, h, http.MethodGet, distPerms+"/edges", admin, "")
	wantStatus(t, rec, http.StatusNotFound)
	wantDistributionEnvelope(t, rec, http.StatusNotFound)

	rec = do(t, h, http.MethodPost, distToken, formAdmin, "username=user&refreshable=true&expires_in=3600")
	wantStatus(t, rec, http.StatusOK)
	issued := decodeObject(t, rec.Body.String())
	bearer, _ := issued["access_token"].(string)
	refresh, _ := issued["refresh_token"].(string)
	if bearer == "" || refresh == "" || issued["token_type"] != "Bearer" ||
		issued["scope"] != "applied-permissions/user" || issued["expires_in"] != 3600.0 {
		t.Fatalf("issued %v", issued)
	}
	rec = do(t, h, http.MethodGet, "/distribution/api/v1/system/info", bearerAuth(bearer), "")
	wantStatus(t, rec, http.StatusOK)
	rec = do(t, h, http.MethodGet, distToken, admin, "")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `/users/user"`) || strings.Count(rec.Body.String(), "token_id") != 1 {
		t.Fatalf("list = %s", rec.Body)
	}
	// Refreshing replaces the token: the old one stops, the new one works.
	rec = do(t, h, http.MethodPost, distToken,
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		"grant_type=refresh_token&refresh_token="+refresh)
	wantStatus(t, rec, http.StatusOK)
	renewed, _ := decodeObject(t, rec.Body.String())["access_token"].(string)
	rec = do(t, h, http.MethodGet, "/distribution/api/v1/system/info", bearerAuth(bearer), "")
	wantStatus(t, rec, http.StatusUnauthorized)
	rec = do(t, h, http.MethodGet, "/distribution/api/v1/system/info", bearerAuth(renewed), "")
	wantStatus(t, rec, http.StatusOK)
	rec = do(t, h, http.MethodPost, distToken+"/revoke", formAdmin, "token="+renewed)
	wantStatus(t, rec, http.StatusOK)
	rec = do(t, h, http.MethodGet, "/distribution/api/v1/system/info", bearerAuth(renewed), "")
	wantStatus(t, rec, http.StatusUnauthorized)

	// By id: a token's own id revokes it, and then it is unknown.
	rec = do(t, h, http.MethodPost, distToken, formAdmin, "")
	wantStatus(t, rec, http.StatusOK)
	byID, _ := decodeObject(t, rec.Body.String())["access_token"].(string)
	rec = do(t, h, http.MethodGet, distToken, admin, "")
	var list struct {
		Tokens []struct {
			ID string `json:"token_id"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Tokens) != 1 {
		t.Fatalf("list = %s, %v", rec.Body, err)
	}
	rec = do(t, h, http.MethodPost, distToken+"/revoke", formAdmin, "token_id="+list.Tokens[0].ID)
	wantStatus(t, rec, http.StatusOK)
	rec = do(t, h, http.MethodGet, "/distribution/api/v1/system/info", bearerAuth(byID), "")
	wantStatus(t, rec, http.StatusUnauthorized)
	rec = do(t, h, http.MethodPost, distToken+"/revoke", formAdmin, "token_id="+list.Tokens[0].ID)
	wantStatus(t, rec, http.StatusNotFound)
	wantDistributionEnvelope(t, rec, http.StatusNotFound)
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
	{"POST /distribution/api/v1/system/support/bundle", "P38"},
	{"GET /distribution/api/v1/system/support/bundles", "P38"},
	{"GET /distribution/api/v1/system/support/bundle/{bundle_id}", "P38"},
	{"PUT /distribution/api/v1/system/support/bundle/{bundle_id}", "P38"},
	{"DELETE /distribution/api/v1/system/support/bundle/{bundle_id}", "P38"},
	{"GET /distribution/api/v1/system/support/bundle/{bundle_id}/archive", "P38"},
	{"POST /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/trigger_xray_scan", "P26"},
}

// TestUnitDistributionRetainedOperations: the fifteen retained operations
// answer an administrator 501 in the Distribution envelope, with the
// releases module mounted, and their spec descriptions name the phase that
// receives them (decision 0023, retained operations).
// The support-bundle ones name P38 (owner decision of 2026-12-09).
func TestUnitDistributionRetainedOperations(t *testing.T) {
	if len(distributionRetained) != 15 {
		t.Fatalf("%d retained operations, want 15", len(distributionRetained))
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
		if !strings.Contains(op.Description, c.phase) {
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

// The distribution and status routes (DIST-05) and remote delete (DIST-06).
const (
	distOps         = "/distribution/api/v1/distribution"
	distDistribute  = "POST " + distOps + "/{release_bundle_name}/{release_bundle_version}"
	distDelete      = "POST " + distOps + "/{release_bundle_name}/{release_bundle_version}/delete"
	distAbort       = "PUT " + distOps + "/{release_bundle_name}/{release_bundle_version}/abort"
	distEdgeNodes   = "GET " + distOps + "/edge_nodes"
	distStatus      = "/distribution/api/v1/release_bundle"
	distStatusAll   = "GET " + distStatus + "/distribution"
	distStatusName  = "GET " + distStatus + "/{release_bundle_name}/distribution"
	distStatusVer   = "GET " + distStatus + "/{release_bundle_name}/{release_bundle_version}/distribution"
	distStatusTrack = "GET " + distStatus + "/{release_bundle_name}/{release_bundle_version}/distribution/{distribution_tracker}"
	distRulesBody   = `{"distribution_rules":[{"site_name":"*"}]}`
)

// The dynamic distribution and maintenance routes (DIST-07).
const (
	distDynamic     = "POST /distribution/api/v1/dynamic/distribute"
	maintOps        = "/distribution/api/v1/maintenance"
	maintLastDays   = "POST " + maintOps + "/distributeByLastDays"
	maintExecute    = "POST " + maintOps + "/execute/{actionType}"
	maintToken      = "GET " + maintOps + "/generate_token/{actionType}"
	maintStuck      = "GET " + maintOps + "/stuck_distributions"
	distDynamicBody = `{"distribution_rules":[{"site_name":"*"}],"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs\"})"}]}}`
	lastDaysBody    = `{"date":"2026-12-02","lastNumberOfDays":7,"edgeName":"edge-pt"}`
)

// maintenanceStatusRows: every maintenance operation, and dynamic
// distribution, which creates a version, is an administrator's. With no
// edge paired, a dynamic distribution and a redistribution answer 400, as
// do an unknown action and a missing or unknown token.
func maintenanceStatusRows() []statusCase {
	return []statusCase{
		{distDynamic, "/distribution/api/v1/dynamic/distribute", "admin", distDynamicBody, 400},
		{distDynamic, "/distribution/api/v1/dynamic/distribute", "admin", `{"distribution_rules":[]}`, 400},
		{distDynamic, "/distribution/api/v1/dynamic/distribute", "user", distDynamicBody, 403},
		{distDynamic, "/distribution/api/v1/dynamic/distribute", "", distDynamicBody, 401},
		{maintLastDays, maintOps + "/distributeByLastDays", "admin", lastDaysBody, 400},
		{maintLastDays, maintOps + "/distributeByLastDays", "admin", `{"date":"2/12/2026","lastNumberOfDays":1,"edgeName":"e"}`, 400},
		{maintLastDays, maintOps + "/distributeByLastDays", "user", lastDaysBody, 403},
		{maintLastDays, maintOps + "/distributeByLastDays", "", lastDaysBody, 401},
		{maintToken, maintOps + "/generate_token/STOP_ALL", "admin", "", 200},
		{maintToken, maintOps + "/generate_token/RESTART", "admin", "", 400},
		{maintToken, maintOps + "/generate_token/STOP_ALL", "user", "", 403},
		{maintToken, maintOps + "/generate_token/STOP_ALL", "", "", 401},
		{maintExecute, maintOps + "/execute/UNLOCK_STUCK", "admin", "", 400},
		{maintExecute, maintOps + "/execute/UNLOCK_STUCK?dryRun=false", "admin", "unknown", 400},
		{maintExecute, maintOps + "/execute/RESTART", "admin", "unknown", 400},
		{maintExecute, maintOps + "/execute/STOP_ALL", "user", "unknown", 403},
		{maintExecute, maintOps + "/execute/STOP_ALL", "", "unknown", 401},
		{maintStuck, maintOps + "/stuck_distributions", "admin", "", 200},
		{maintStuck, maintOps + "/stuck_distributions", "user", "", 403},
		{maintStuck, maintOps + "/stuck_distributions", "", "", 401},
		{maintStuck, maintOps + "/stuck_distributions", "anonymous", "", 401},
	}
}

// maintenanceMatrixRows: only administrators reach the maintenance
// operations and dynamic distribution; with no edge paired the two that
// distribute answer them 400, as execute does without a token.
func maintenanceMatrixRows() []matrixRow {
	return []matrixRow{
		at(distDynamic, distDynamicBody, administrators, http.StatusBadRequest),
		at(maintLastDays, lastDaysBody, administrators, http.StatusBadRequest),
		row(maintToken, maintOps+"/generate_token/UNLOCK_STUCK", "", administrators, http.StatusOK),
		row(maintExecute, maintOps+"/execute/UNLOCK_STUCK", "", administrators, http.StatusBadRequest),
		at(maintStuck, "", administrators, http.StatusOK),
	}
}

// distributeStatusRows: distribution and abort are refused before any read
// to a caller no destination permission lets distribute; the edge list and
// the tracker reads answer anyone signed in, and a caller without an
// administrator's view does not learn of a version it has no tracker of.
// No version d-absent exists.
func distributeStatusRows() []statusCase {
	const (
		version = distOps + "/d-absent/1"
		tracker = distStatus + "/d-absent/1/distribution/1"
	)
	return []statusCase{
		{distDistribute, version, "admin", distRulesBody, 404},
		{distDistribute, version, "admin", `{"distribution_rules":"all"}`, 400},
		{distDistribute, version, "user", distRulesBody, 403},
		{distDistribute, version, "", distRulesBody, 401},
		{distDistribute, version, "anonymous", distRulesBody, 401},
		{distDelete, version + "/delete", "admin", "{}", 404},
		{distDelete, version + "/delete", "admin", `{"on_success":"never"}`, 400},
		{distDelete, version + "/delete", "user", "{}", 403},
		{distDelete, version + "/delete", "", "{}", 401},
		{distAbort, version + "/abort", "admin", "", 404},
		{distAbort, version + "/abort", "user", "", 403},
		{distAbort, version + "/abort", "", "", 401},
		{distEdgeNodes, distOps + "/edge_nodes?include_source_artifactory=true", "admin", "", 200},
		{distEdgeNodes, distOps + "/edge_nodes", "user", "", 200},
		{distEdgeNodes, distOps + "/edge_nodes?limit=-1", "user", "", 400},
		{distEdgeNodes, distOps + "/edge_nodes", "", "", 401},
		{distEdgeNodes, distOps + "/edge_nodes", "anonymous", "", 401},
		{distStatusAll, distStatus + "/distribution", "admin", "", 200},
		{distStatusAll, distStatus + "/distribution", "user", "", 200},
		{distStatusAll, distStatus + "/distribution", "", "", 401},
		{distStatusName, distStatus + "/d-absent/distribution", "admin", "", 200},
		{distStatusName, distStatus + "/d-absent/distribution", "user", "", 200},
		{distStatusName, distStatus + "/d-absent/distribution", "anonymous", "", 401},
		{distStatusVer, distStatus + "/d-absent/1/distribution", "admin", "", 404},
		{distStatusVer, distStatus + "/d-absent/1/distribution", "user", "", 404},
		{distStatusVer, distStatus + "/d-absent/1/distribution", "", "", 401},
		{distStatusTrack, tracker, "admin", "", 404},
		{distStatusTrack, tracker, "user", "", 404},
		{distStatusTrack, distStatus + "/d-absent/1/distribution/x", "admin", "", 400},
		{distStatusTrack, tracker, "", "", 401},
	}
}

// distributeMatrixRows: distributing, deleting and aborting d-{p}/1, which does not
// exist, is refused before the read to all but an administrator, who
// learns it does not exist; the reads answer anyone signed in, and the
// version reads 404 when no tracker of the caller's names it.
func distributeMatrixRows() []matrixRow {
	return []matrixRow{
		row(distDistribute, distOps+"/d-{p}/1", distRulesBody, administrators, http.StatusNotFound),
		row(distDelete, distOps+"/d-{p}/1/delete", "{}", administrators, http.StatusNotFound),
		row(distAbort, distOps+"/d-{p}/1/abort", "", administrators, http.StatusNotFound),
		at(distEdgeNodes, "", signedIn, http.StatusOK),
		at(distStatusAll, "", signedIn, http.StatusOK),
		row(distStatusName, distStatus+"/d-{p}/distribution", "", signedIn, http.StatusOK),
		row(distStatusVer, distStatus+"/d-{p}/1/distribution", "", signedIn, http.StatusNotFound),
		row(distStatusTrack, distStatus+"/d-{p}/1/distribution/1", "", signedIn, http.StatusNotFound),
	}
}

// TestUnitDistributionOperationsServed: through the router the eight
// operations reach distribution rather than 501: a signed version with no
// edge to select answers 400 in the Distribution envelope, for a
// distribution and a remote delete, the edge list leads with this
// instance, and an unknown tracker answers 404.
func TestUnitDistributionOperationsServed(t *testing.T) {
	db := inmem.New()
	h := distributionRouterOver(t, db)
	if err := db.Bundles().Create(t.Context(), model.ReleaseBundle{
		Name: "app", Version: "1", State: model.BundleSigned, Origin: model.BundleSource,
	}, nil); err != nil {
		t.Fatal(err)
	}
	admin := map[string]string{"Authorization": basic("admin", "pw")["Authorization"], "Content-Type": "application/json"}
	for _, dry := range []string{"true", "false"} {
		rec := do(t, h, http.MethodPost, distOps+"/app/1", admin, `{"dry_run":`+dry+`,"distribution_rules":[{"site_name":"*"}]}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "The distribution rules select no edge") {
			t.Fatalf("dry_run %s: %d %s", dry, rec.Code, rec.Body)
		}
		wantDistributionEnvelope(t, rec, http.StatusBadRequest)
		rec = do(t, h, http.MethodPost, distOps+"/app/1/delete", admin, `{"dry_run":`+dry+`,"on_success":"delete"}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Release bundle app/1 was distributed to no edge") {
			t.Fatalf("remote delete, dry_run %s: %d %s", dry, rec.Code, rec.Body)
		}
		wantDistributionEnvelope(t, rec, http.StatusBadRequest)
	}
	rec := do(t, h, http.MethodGet, distOps+"/edge_nodes?include_source_artifactory=true", admin, "")
	var nodes struct {
		EdgeNodes []struct {
			Type string `json:"type"`
		} `json:"edge_nodes"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &nodes) != nil ||
		len(nodes.EdgeNodes) != 1 || nodes.EdgeNodes[0].Type != "artifactory" {
		t.Fatalf("edge nodes: %d %s", rec.Code, rec.Body)
	}
	for path, want := range map[string]int{
		distStatus + "/distribution":         http.StatusOK,
		distStatus + "/app/distribution":     http.StatusOK,
		distStatus + "/app/1/distribution":   http.StatusOK,
		distStatus + "/app/1/distribution/1": http.StatusNotFound,
		distStatus + "/app/2/distribution":   http.StatusNotFound,
	} {
		if rec := do(t, h, http.MethodGet, path, admin, ""); rec.Code != want {
			t.Errorf("GET %s: %d %s, want %d", path, rec.Code, rec.Body, want)
		}
	}
	if rec := do(t, h, http.MethodPut, distOps+"/app/1/abort", admin, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("abort with nothing active: %d %s", rec.Code, rec.Body)
	}
}

// TestUnitMaintenanceOperationsServed: through the router the token answer
// is JSON, execute takes it as a plain-text body once and answers 202 with
// the dry run's report, a reused token answers 400 in the Distribution
// envelope, and a dynamic distribution with no edge to select answers 400
// and creates no version.
func TestUnitMaintenanceOperationsServed(t *testing.T) {
	db := inmem.New()
	h := distributionRouterOver(t, db)
	admin := basic("admin", "pw")
	rec := do(t, h, http.MethodGet, maintOps+"/generate_token/STOP_ALL", admin, "")
	var issued struct {
		Token string `json:"token"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &issued) != nil || issued.Token == "" {
		t.Fatalf("token: %d %s", rec.Code, rec.Body)
	}
	text := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "text/plain"}
	rec = do(t, h, http.MethodPost, maintOps+"/execute/STOP_ALL", text, issued.Token)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"tasksQueueFlushed":false`) {
		t.Fatalf("execute: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodPost, maintOps+"/execute/STOP_ALL", text, issued.Token)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unknown or was already used") {
		t.Fatalf("a reused token: %d %s", rec.Code, rec.Body)
	}
	wantDistributionEnvelope(t, rec, http.StatusBadRequest)

	jsonBody := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/json"}
	rec = do(t, h, http.MethodPost, "/distribution/api/v1/dynamic/distribute", jsonBody, distDynamicBody)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "The distribution rules select no edge") {
		t.Fatalf("dynamic: %d %s", rec.Code, rec.Body)
	}
	wantDistributionEnvelope(t, rec, http.StatusBadRequest)
	if page, _, err := db.Bundles().List(t.Context(), relport.BundleFilter{}, relport.BundlePage{}); err != nil || len(page) != 0 {
		t.Fatalf("versions after a refused dynamic distribution: %+v, %v", page, err)
	}
}
