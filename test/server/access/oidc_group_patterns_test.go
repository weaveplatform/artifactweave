package access_test

import (
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/idtoken/idtokentest"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const oidcMappings = "/access/api/v1/oidc/ci/identity_mappings"

func TestAccOIDCGroupPatternsSQL(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			rt := harness.App(t, func(cfg *config.Config) {
				cfg.Bootstrap.AdminPassword = "pw"
				if backend == "postgres" {
					cfg.Database = config.Database{Driver: backend, DSN: sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))}
				}
			})
			issuer, err := idtokentest.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(issuer.Close)
			w := oidcWorld{
				h: harness.Router(harness.Config{
					Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Keys: rt.Keys, Blobs: rt.Blobs,
					Logger: slog.New(slog.DiscardHandler),
				}),
				issuer: issuer,
			}
			w.call(t, http.MethodPost, "/access/api/v1/oidc", adminJSON(),
				`{"name":"ci","issuer_url":"`+issuer.URL()+`","audience":"jfrog"}`, http.StatusOK)
			t.Run("mapping", func(t *testing.T) { checkGroupPatternMapping(t, w) })
			t.Run("exchange", func(t *testing.T) { checkGroupPatternExchange(t, w, rt) })
		})
	}
}

func checkGroupPatternMapping(t *testing.T, w oidcWorld) {
	t.Helper()
	const (
		item     = oidcMappings + "/dynamic"
		list     = `{"groups_patterns":[" {{teams}} "],"expires_in":90}`
		single   = `{"groups_pattern":"{{legacy}}"}`
		multiple = `{"groups_patterns":["{{teams}}","{{roles}}"]}`
		named    = `{"username":"ci-bot"}`
	)
	write := func(method, path, spec string) string {
		t.Helper()
		return w.call(t, method, path, adminJSON(), `{"name":"dynamic","token_spec":`+spec+`}`, http.StatusOK)
	}
	check := func(body, want string) {
		t.Helper()
		var mapping struct {
			Name string         `json:"name"`
			Spec map[string]any `json:"token_spec"`
		}
		if err := json.Unmarshal([]byte(body), &mapping); err != nil {
			t.Fatal(err)
		}
		// Each unused pattern field may be absent or null.
		for _, field := range []string{"groups_patterns", "groups_pattern"} {
			if mapping.Spec[field] == nil {
				delete(mapping.Spec, field)
			}
		}
		if mapping.Name != "dynamic" || !reflect.DeepEqual(mapping.Spec, decodeJSON[map[string]any](t, want)) {
			t.Fatalf("mapping = %s, want dynamic with token_spec %s", body, want)
		}
	}

	check(write(http.MethodPost, oidcMappings, list), list)
	original := w.call(t, http.MethodGet, item, adminJSON(), "", http.StatusOK)
	check(original, list)
	all := decodeJSON[[]json.RawMessage](t, w.call(t, http.MethodGet, oidcMappings, adminJSON(), "", http.StatusOK))
	if len(all) != 1 {
		t.Fatalf("listed %d mappings, want 1", len(all))
	}
	check(string(all[0]), list)

	checkGroupPatternRefusals(t, w, original)
	check(write(http.MethodPut, item, `{"groups_patterns":[],"groups_pattern":"{{legacy}}"}`), single)
	check(w.call(t, http.MethodGet, item, adminJSON(), "", http.StatusOK), single)
	check(write(http.MethodPut, item, multiple), multiple)
	check(w.call(t, http.MethodGet, item, adminJSON(), "", http.StatusOK), multiple)
	check(write(http.MethodPut, item, `{"groups_patterns":[],"username":"ci-bot"}`), named)
	check(w.call(t, http.MethodGet, item, adminJSON(), "", http.StatusOK), named)
}

func checkGroupPatternRefusals(t *testing.T, w oidcWorld, original string) {
	t.Helper()
	const item = oidcMappings + "/dynamic"
	var patterns []string
	for i := range 11 {
		patterns = append(patterns, `"{{group`+strconv.Itoa(i)+`}}"`)
	}
	for _, tc := range []struct {
		name       string
		spec       string
		hints      []string
		updateOnly bool
	}{
		{"null element", `{"groups_patterns":["{{a}}",null]}`, []string{"groups_patterns[1]"}, false},
		{"non-string element", `{"groups_patterns":["{{a}}",7]}`, []string{"groups_patterns[1]"}, false},
		{"blank element", `{"groups_patterns":["{{a}}"," "]}`, []string{"groups_patterns[1]"}, false},
		{"duplicate after trim", `{"groups_patterns":["{{a}}"," {{a}} "]}`, []string{"groups_patterns[1]"}, false},
		{"long element", `{"groups_patterns":["{{a}}","{{` + strings.Repeat("a", 2045) + `}}"]}`, []string{"groups_patterns[1]"}, false},
		{"too many", `{"groups_patterns":[` + strings.Join(patterns, ",") + `]}`, []string{"10", "11"}, false},
		{"both forms", `{"groups_patterns":["{{a}}"],"groups_pattern":"{{a}}"}`, nil, false},
		{"static groups", `{"groups_patterns":["{{a}}"],"scope":"applied-permissions/groups:team"}`, nil, false},
		{"omitted", `{"username":"old-client"}`, nil, true},
		{"null", `{"username":"old-client","groups_patterns":null}`, nil, true},
		{"singular without clear", `{"groups_pattern":"{{legacy}}"}`, nil, true},
		{"project change", `{"groups_patterns":["{{a}}"],"scope":"applied-permissions/roles:p1:Developer"}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.updateOnly {
				out := w.call(t, http.MethodPost, oidcMappings, adminJSON(), `{"name":"invalid","token_spec":`+tc.spec+`}`, http.StatusBadRequest)
				checkErrorHints(t, out, tc.hints)
				w.call(t, http.MethodGet, oidcMappings+"/invalid", adminJSON(), "", http.StatusNotFound)
			}
			out := w.call(t, http.MethodPut, item, adminJSON(), `{"description":"changed","token_spec":`+tc.spec+`}`, http.StatusBadRequest)
			checkErrorHints(t, out, tc.hints)
			if after := w.call(t, http.MethodGet, item, adminJSON(), "", http.StatusOK); after != original {
				t.Fatalf("rejected update changed the mapping from %s to %s", original, after)
			}
		})
	}
}

func checkErrorHints(t *testing.T, body string, hints []string) {
	t.Helper()
	for _, hint := range hints {
		if !strings.Contains(body, hint) {
			t.Errorf("error %s should mention %q", body, hint)
		}
	}
}

func checkGroupPatternExchange(t *testing.T, w oidcWorld, rt *harness.Runtime) {
	t.Helper()
	w.call(t, http.MethodPost, oidcMappings, adminJSON(),
		`{"name":"groups","claims":{"sub":"pipeline"},"token_spec":{"groups_patterns":["{{teams}}","{{role}} | $0-ci"]}}`, http.StatusOK)
	body := func(claims map[string]any) string {
		t.Helper()
		claims["sub"] = "pipeline"
		return exchangeBody(w.mint(t, "jfrog", time.Minute, claims), `,"identity_mapping_name":"groups"`)
	}
	got := w.exchange(t, body(map[string]any{"teams": []string{"dev", "ops"}, "role": "release"}), http.StatusOK)
	const want = "applied-permissions/groups:dev,ops,release-ci"
	record, err := rt.Tokens.Verify(t.Context(), got.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if got.Scope != want || record.Scope.String() != want || record.Identity != kernel.IdentitySynthetic {
		t.Fatalf("exchange scope %q, verified scope %q, identity %q", got.Scope, record.Scope.String(), record.Identity)
	}
	parts := strings.Split(got.AccessToken, ".")
	if len(parts) != 3 {
		t.Fatal("exchange did not issue a signed JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Scope string `json:"scp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Scope != want {
		t.Fatalf("signed token scope %q, want %q: %v", claims.Scope, want, err)
	}

	for _, tc := range []struct {
		name   string
		claims map[string]any
	}{
		{"missing claim", map[string]any{"teams": "dev"}},
		{"empty claim list", map[string]any{"teams": "dev", "role": []string{}}},
		{"invalid group", map[string]any{"teams": "dev", "role": `invalid"name`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(t, w.h, http.MethodPost, "/access/api/v1/oidc/token", map[string]string{"Content-Type": "application/json"}, body(tc.claims))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "groups_patterns[1]") || strings.Contains(rec.Body.String(), `"access_token"`) {
				t.Fatalf("exchange returned status %d, want 400 with an indexed error and no token", rec.Code)
			}
			stored, _, err := rt.Store.Tokens().List(t.Context(), accesstest.TokenFilter{Subject: record.Subject}, kernel.Page{Limit: 2})
			if err != nil {
				t.Fatal(err)
			}
			if len(stored) != 1 || stored[0].ID != record.ID {
				t.Fatal("failed exchange changed the set of issued tokens")
			}
		})
	}
}
