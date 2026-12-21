package configuration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	httpSSOPath   = "/access/api/v1/httpsso"
	internalPath  = "/access/api/v1/config/security/authentication/basic_authentication_enabled"
	httpSSOMarker = "X-Marker-User"
	httpSSOYAML   = `security:
  httpSsoSettings:
    httpSsoProxied: true
    remoteUserRequestVariable: ` + httpSSOMarker + `
    allowUserToAccessProfile: true
    noAutoUserCreation: true
    syncLdapGroups: true
`
)

// httpSSORuntime runs fn once on SQLite and once on PostgreSQL (Docker), each
// with the production router over the store, one trusted proxy prefix (so
// http_sso_proxied may be enabled), and an administrator's access token,
// which every call here uses: a Basic login would let the internal password
// switch change under the read that checks it.
func httpSSORuntime(t *testing.T, fn func(t *testing.T, db *appsql.Store, h http.Handler, tok map[string]string)) {
	t.Helper()
	keys := storekit.Get[*crypt.Keyring](t)(crypt.New(bytes.Repeat([]byte{9}, 32)))
	sqltest.RunModule(t, appsql.Modules(), func(base *dialect.Store) *appsql.Store {
		return appsql.New(base.DB(), base.Dialect(), keys)
	}, func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
		db := newStore(t)
		ctx := t.Context()
		support.Seed(t, db)
		storekit.Must(t, db.Instance().Init(ctx, instance.InstanceIdentity{
			InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd", ProtocolVersion: 1,
		}))
		tokens, err := token.New(ctx, db, token.Options{KeyBits: 1024})
		storekit.Must(t, err)
		a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: support.TestHash, Tokens: tokens})
		storekit.Must(t, err)
		h := harness.Router(Config{
			BaseURL: "https://reg.example", CompatVersion: "7.155.0", Store: db, Auth: a, Tokens: tokens,
			PasswordHash: support.TestHash, HTTPSSOTrustedProxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
		})
		issued, err := tokens.Issue(ctx, token.Request{Username: "admin", ByAdmin: true})
		storekit.Must(t, err)
		fn(t, db, h, map[string]string{"Authorization": "Bearer " + issued.AccessToken})
	}, sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}

func httpSSOCall(
	t *testing.T, h http.Handler, tok map[string]string, method, path, body, contentType string, want int,
) string {
	t.Helper()
	headers := map[string]string{"Authorization": tok["Authorization"]}
	if contentType != "" {
		headers["Content-Type"] = contentType
	}
	rec := do(t, h, method, path, headers, body)
	if rec.Code != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	return rec.Body.String()
}

func httpSSORead(t *testing.T, h http.Handler, tok map[string]string) map[string]any {
	t.Helper()
	var out map[string]any
	storekit.Must(t, json.Unmarshal([]byte(httpSSOCall(t, h, tok, http.MethodGet, httpSSOPath, "", "", http.StatusOK)), &out))
	return out
}

// TestAccHTTPSSODescriptorSharesAccessSettings writes the settings through
// the descriptor and the Access API in turn: each reads back what the other
// wrote, noAutoUserCreation is inverted both ways, a field-by-field change
// keeps what it omits, a refused descriptor changes no other section, the
// XML export carries no httpSsoSettings, and enabling turns the internal
// password switch, never written before, off (ruling R16).
func TestAccHTTPSSODescriptorSharesAccessSettings(t *testing.T) {
	httpSSORuntime(t, func(t *testing.T, db *appsql.Store, h http.Handler, tok map[string]string) {
		internal := func() bool {
			t.Helper()
			var st struct{ Enabled *bool }
			storekit.Must(t, json.Unmarshal([]byte(httpSSOCall(t, h, tok, http.MethodGet, internalPath, "", "", http.StatusOK)), &st))
			if st.Enabled == nil {
				t.Fatal("no switch in the answer")
			}
			return *st.Enabled
		}
		before := internal()
		if body := httpSSOCall(t, h, tok, http.MethodPatch, configPath, httpSSOYAML, "application/yaml", http.StatusOK); body != "5 changes to config merged successfully" {
			t.Fatal(body)
		}
		want := map[string]any{
			"http_sso_proxied": true, "auto_create_user": false, "allow_user_to_access_profile": true,
			"remote_user_request_variable": httpSSOMarker, "sync_ldap_groups": true,
		}
		if got := httpSSORead(t, h, tok); !sameJSON(t, got, want) {
			t.Fatalf("Access reads %v, want %v", got, want)
		}
		stored := func() []byte {
			d, err := db.Configs().Get(t.Context(), configdoc.ConfigHTTPSSO, "default")
			storekit.Must(t, err)
			if !d.Enabled {
				t.Fatal("Enabled does not mirror http_sso_proxied")
			}
			return d.Document
		}
		revision := stored()
		// The same descriptor again changes nothing, not even the revision.
		httpSSOCall(t, h, tok, http.MethodPatch, configPath, httpSSOYAML, "application/yaml", http.StatusOK)
		if !bytes.Equal(revision, stored()) {
			t.Fatal("a second apply rewrote the settings")
		}
		// Access replaces the whole document.
		httpSSOCall(t, h, tok, http.MethodPut, httpSSOPath, `{"http_sso_proxied":false,"auto_create_user":true}`, "application/json", http.StatusOK)
		// The descriptor changes one field and keeps the rest, inverting
		// noAutoUserCreation the other way.
		httpSSOCall(t, h, tok, http.MethodPatch, configPath,
			"security:\n  httpSsoSettings:\n    syncLdapGroups: true\n    noAutoUserCreation: false\n", "application/yaml", http.StatusOK)
		want = map[string]any{
			"http_sso_proxied": false, "auto_create_user": true, "allow_user_to_access_profile": false,
			"remote_user_request_variable": "REMOTE_USER", "sync_ldap_groups": true,
		}
		if got := httpSSORead(t, h, tok); !sameJSON(t, got, want) {
			t.Fatalf("after a field-by-field change: %v, want %v", got, want)
		}
		// An invalid HTTP SSO part refuses the descriptor and changes no
		// other section, nor the settings.
		mixed := "proxies:\n  corp-proxy:\n    host: proxy.example\n    port: 8080\n" +
			"security:\n  httpSsoSettings:\n    remoteUserRequestVariable: Authorization\n"
		body := httpSSOCall(t, h, tok, http.MethodPatch, configPath, mixed, "application/yaml", http.StatusBadRequest)
		if !strings.Contains(body, "security.httpSsoSettings: remoteUserRequestVariable:") {
			t.Fatal(body)
		}
		if _, err := db.Configs().Get(t.Context(), configdoc.ConfigProxy, "corp-proxy"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatal("a refused descriptor wrote another section", err)
		}
		if got := httpSSORead(t, h, tok); !sameJSON(t, got, want) {
			t.Fatalf("a refused descriptor changed the settings: %v", got)
		}
		xml := httpSSOCall(t, h, tok, http.MethodGet, configPath, "", "", http.StatusOK)
		if strings.Contains(xml, "httpSso") || strings.Contains(xml, httpSSOMarker) {
			t.Fatalf("the export carries HTTP SSO settings: %s", xml)
		}
		if !before {
			t.Fatal("the internal password switch read off before HTTP SSO was enabled")
		}
		if internal() {
			t.Fatal("enabling HTTP SSO left the internal password switch on")
		}
		var written bool
		if err := db.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &written); err != nil || written {
			t.Fatal("HTTP SSO did not write the internal password switch off", written, err)
		}
	})
}

// failingHTTPSSOWrites fails the write of the HTTP SSO document, the last
// write a descriptor makes, after its repositories and proxies.
type failingHTTPSSOWrites struct {
	harness.Store
}

var errHTTPSSOWrite = errors.New("http sso write failure")

func (s failingHTTPSSOWrites) Configs() configdoc.ConfigStore {
	return failingHTTPSSOConfigs{s.Store.Configs()}
}

type failingHTTPSSOConfigs struct{ configdoc.ConfigStore }

func (c failingHTTPSSOConfigs) Put(ctx context.Context, d configdoc.ConfigDocument) error {
	if d.Kind == configdoc.ConfigHTTPSSO {
		return errHTTPSSOWrite
	}
	return c.ConfigStore.Put(ctx, d) //nolint:wrapcheck // test double
}

// TestAccHTTPSSODescriptorFailedWriteRollsBack fails the settings' write
// after the proxy and repository of the same descriptor were written:
// nothing of the descriptor remains.
func TestAccHTTPSSODescriptorFailedWriteRollsBack(t *testing.T) {
	httpSSORuntime(t, func(t *testing.T, db *appsql.Store, _ http.Handler, _ map[string]string) {
		api := configurationAPI(t, failingHTTPSSOWrites{db}, accesstest.WithHTTPSSO(1, nil))
		plan, err := api.Descriptor.Parse([]byte("proxies:\n  corp-proxy:\n    host: proxy.example\n    port: 8080\n"+
			"localRepositories:\n  sso-local:\n    type: generic\n"+httpSSOYAML), nil)
		storekit.Must(t, err)
		if _, err := api.Descriptor.Apply(t.Context(), plan, time.Now(), false); !errors.Is(err, errHTTPSSOWrite) {
			t.Fatal("the failed write was not reported", err)
		}
		if _, err := db.Configs().Get(t.Context(), configdoc.ConfigProxy, "corp-proxy"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatal("the proxy outlived the failed descriptor", err)
		}
		if _, err := db.Repos().Get(t.Context(), "sso-local"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatal("the repository outlived the failed descriptor", err)
		}
		// A dry run plans the settings and writes nothing.
		result, err := api.Descriptor.Apply(t.Context(), plan, time.Now(), true)
		if err != nil || !strings.Contains(strings.Join(result.Created, ","), "security.httpSsoSettings") {
			t.Fatal(result, err)
		}
	})
}
