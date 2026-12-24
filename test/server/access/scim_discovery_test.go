package access_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const scimBase = "/access/api/v1/scim/v2"

// scimDiscoveryRoutes are the four discovery reads, each with the golden
// document it answers and its media type (research 45 SR-03: the two
// Schemas reads answer application/json, as 7.x's reference declares them).
var scimDiscoveryRoutes = []struct {
	path, golden, contentType string
}{
	{scimBase + "/ServiceProviderConfig", "service_provider_config.json", "application/scim+json"},
	{scimBase + "/ResourceTypes", "resource_types.json", "application/scim+json"},
	{scimBase + "/Schemas", "schemas.json", "application/json"},
	{scimBase + "/Schemas/urn:ietf:params:scim:schemas:core:2.0:User", "schema_user.json", "application/json"},
	{scimBase + "/Schemas/urn:ietf:params:scim:schemas:core:2.0:Group", "schema_group.json", "application/json"},
}

// scimWorld is a runtime over one backend with the callers the SCIM tests
// act as: the administrator, the user dev, a token of dev's for each single
// action on the identities area, and one bound to the project alpha whose
// scope names all three.
type scimWorldT struct {
	rt     *harness.Runtime
	h      http.Handler
	admin  map[string]string
	tokens map[string]string
}

func scimWorld(t *testing.T, backend string) scimWorldT {
	t.Helper()
	rt := harness.OpenApp(t, ldapWorldConfig(t, backend), harness.AppOptions())
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	w := scimWorldT{rt: rt, h: ldapRouter(rt), admin: basic("admin", "pw"), tokens: map[string]string{}}
	ldapCall(t, w.h, http.MethodPost, "/access/api/v2/users", w.admin,
		`{"username":"dev","email":"dev@example.com","password":"Scim-dev-pass-1"}`, http.StatusCreated)
	ldapCall(t, w.h, http.MethodPost, "/access/api/v1/projects", w.admin,
		`{"project_key":"alpha","display_name":"Alpha"}`, http.StatusCreated)
	for name, body := range map[string]string{
		"r":       `{"username":"dev","scope":"system:identities:r","expires_in":3600}`,
		"w":       `{"username":"dev","scope":"system:identities:w","expires_in":3600}`,
		"d":       `{"username":"dev","scope":"system:identities:d","expires_in":3600}`,
		"project": `{"username":"dev","scope":"system:identities:r,w,d","expires_in":3600,"project_key":"alpha"}`,
	} {
		minted := decodeObject(t, ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", w.admin, body, http.StatusOK))
		w.tokens[name], _ = minted["access_token"].(string)
		if w.tokens[name] == "" {
			t.Fatalf("no access token for %s: %v", name, minted)
		}
	}
	return w
}

func scimBackends(t *testing.T, run func(t *testing.T, w scimWorldT)) {
	t.Helper()
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { run(t, scimWorld(t, backend)) })
	}
}

func scimJSON(t *testing.T, what string, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s is not JSON: %v: %s", what, err, raw)
	}
	return v
}

// TestAccSCIMDiscovery: an administrator and a token scoped
// system:identities:r read the four discovery documents, each equal to the
// golden document written from research 45 SR-16, in the media type of
// SR-03; 7.x documents the scope on all four (P22 ruling R16). A HEAD
// answers as the GET does, without a body.
func TestAccSCIMDiscovery(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		for caller, creds := range map[string]map[string]string{
			"administrator": w.admin, "read token": bearerAuth(w.tokens["r"]),
		} {
			for _, r := range scimDiscoveryRoutes {
				rec := do(t, w.h, http.MethodGet, r.path, creds, "")
				if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != r.contentType {
					t.Fatalf("%s GET %s: %d %q, want 200 %q: %s",
						caller, r.path, rec.Code, rec.Header().Get("Content-Type"), r.contentType, rec.Body)
				}
				golden, err := os.ReadFile(filepath.Join("testdata", "scim", r.golden))
				if err != nil {
					t.Fatal(err)
				}
				if got, want := scimJSON(t, r.path, rec.Body.Bytes()), scimJSON(t, r.golden, golden); !reflect.DeepEqual(got, want) {
					t.Errorf("%s GET %s:\n got %s\nwant %s", caller, r.path, rec.Body, golden)
				}
				head := do(t, w.h, http.MethodHead, r.path, creds, "")
				if head.Code != http.StatusOK || head.Header().Get("Content-Type") != r.contentType || head.Body.Len() != 0 {
					t.Errorf("%s HEAD %s: %d %q with %d body bytes, want 200 %q and none",
						caller, r.path, head.Code, head.Header().Get("Content-Type"), head.Body.Len(), r.contentType)
				}
			}
		}
	})
}

// scimError asserts the SCIM error body of research 45 SR-04 (P22 ruling
// R17): exactly schemas, status as a string and detail, as
// application/scim+json, with no scimType on these statuses.
func scimError(t *testing.T, what string, rec interface {
	Result() *http.Response
}, status int, statusText, detail string,
) {
	t.Helper()
	res := rec.Result()
	defer res.Body.Close()
	var got map[string]any
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
		t.Fatalf("%s: status %d, body is not JSON: %v", what, res.StatusCode, err)
	}
	want := map[string]any{
		"schemas": []any{"urn:ietf:params:scim:api:messages:2.0:Error"},
		"status":  statusText,
		"detail":  detail,
	}
	if res.StatusCode != status || res.Header.Get("Content-Type") != "application/scim+json" || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: %d %q %v, want %d application/scim+json %v",
			what, res.StatusCode, res.Header.Get("Content-Type"), got, status, want)
	}
}

// TestAccSCIMDiscoveryRefusals: each action on the identities area is its
// own, so a token scoped only :w or only :d reads nothing; neither does a
// user without the scope, nor a token bound to a project, whatever its
// scope names. No credentials answer 401, and an unknown schema id 404.
func TestAccSCIMDiscoveryRefusals(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		callers := []struct {
			name   string
			creds  map[string]string
			status int
			text   string
			detail string
		}{
			{"w-only", bearerAuth(w.tokens["w"]), http.StatusForbidden, "403", "Forbidden"},
			{"d-only", bearerAuth(w.tokens["d"]), http.StatusForbidden, "403", "Forbidden"},
			{"no-scope", basic("dev", "Scim-dev-pass-1"), http.StatusForbidden, "403", "Forbidden"},
			{"project-token", bearerAuth(w.tokens["project"]), http.StatusForbidden, "403", "Forbidden"},
			{"anonymous", nil, http.StatusUnauthorized, "401", "Authentication is required"},
		}
		for _, r := range scimDiscoveryRoutes {
			for _, c := range callers {
				scimError(t, c.name+" GET "+r.path, do(t, w.h, http.MethodGet, r.path, c.creds, ""), c.status, c.text, c.detail)
			}
		}
		unknown := scimBase + "/Schemas/urn:example:none"
		scimError(t, "unknown schema", do(t, w.h, http.MethodGet, unknown, w.admin, ""),
			http.StatusNotFound, "404", "no such schema")
		// The refusal comes before the lookup: a caller who may not read
		// learns nothing about which ids exist.
		scimError(t, "unknown schema, w-only", do(t, w.h, http.MethodGet, unknown, bearerAuth(w.tokens["w"]), ""),
			http.StatusForbidden, "403", "Forbidden")
	})
}

// TestAccSCIMScopeTokenMinting: a system:identities scope is an
// administrator's to give. A user's request for one is refused with the
// status the token API gives every scope that does not narrow the caller,
// and mints nothing; the administrator's same request succeeds.
func TestAccSCIMScopeTokenMinting(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const tokens = "/access/api/v1/tokens"
		dev := basic("dev", "Scim-dev-pass-1")
		count := func() int {
			t.Helper()
			listed := decodeObject(t, ldapCall(t, w.h, http.MethodGet, tokens, w.admin, "", http.StatusOK))
			all, ok := listed["tokens"].([]any)
			if !ok {
				t.Fatalf("token list: %v", listed)
			}
			return len(all)
		}
		// A day's lifetime: the token API stores, and so lists, only a token
		// long-lived enough to be revocable, and an unlisted one would make
		// the unchanged count prove nothing.
		before := count()
		for _, scope := range []string{"system:identities:w", "system:identities:r", "system:identities:d", "system:identities:r,w,d"} {
			rec := do(t, w.h, http.MethodPost, tokens, jsonAs(dev), `{"scope":"`+scope+`","expires_in":86400}`)
			if rec.Code != http.StatusForbidden {
				t.Errorf("a user minting %s: %d, want 403: %s", scope, rec.Code, rec.Body)
			}
			// A read token cannot widen itself either.
			rec = do(t, w.h, http.MethodPost, tokens, jsonAs(bearerAuth(w.tokens["r"])), `{"scope":"`+scope+`","expires_in":86400}`)
			if rec.Code != http.StatusForbidden {
				t.Errorf("a read token minting %s: %d, want 403: %s", scope, rec.Code, rec.Body)
			}
		}
		if after := count(); after != before {
			t.Errorf("%d tokens after the refusals, want the %d before", after, before)
		}
		ldapCall(t, w.h, http.MethodPost, tokens, w.admin, `{"scope":"system:identities:w","expires_in":86400}`, http.StatusOK)
		if after := count(); after != before+1 {
			t.Errorf("%d tokens after the administrator's, want %d", after, before+1)
		}
	})
}

// TestAccSCIMErrorBody: every error under the SCIM base path has the SCIM
// error body, on discovery and on a resource route: the profile is chosen
// by path, not by handler.
func TestAccSCIMErrorBody(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		served, resource := scimBase+"/ServiceProviderConfig", scimBase+"/Groups"
		rec := do(t, w.h, http.MethodGet, served, nil, "")
		scimError(t, "served, no credentials", rec, http.StatusUnauthorized, "401", "Authentication is required")
		if rec.Header().Get("WWW-Authenticate") == "" {
			t.Error("the 401 carries no challenge")
		}
		scimError(t, "served, write token", do(t, w.h, http.MethodGet, served, bearerAuth(w.tokens["w"]), ""),
			http.StatusForbidden, "403", "Forbidden")
		scimError(t, "served, unknown schema", do(t, w.h, http.MethodGet, scimBase+"/Schemas/urn:example:none", w.admin, ""),
			http.StatusNotFound, "404", "no such schema")
		scimError(t, "resource, no credentials", do(t, w.h, http.MethodGet, resource, nil, ""),
			http.StatusUnauthorized, "401", "Authentication is required")
		scimError(t, "resource, unknown group", do(t, w.h, http.MethodGet, resource+"/nobody", w.admin, ""),
			http.StatusNotFound, "404", `no group is named "nobody"`)
		scimError(t, "resource, method not allowed", do(t, w.h, http.MethodPost, resource+"/nobody", w.admin, ""),
			http.StatusMethodNotAllowed, "405", "method not allowed: POST "+resource+"/nobody")
	})
}
