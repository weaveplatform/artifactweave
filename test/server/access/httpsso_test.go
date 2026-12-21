package access_test

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

const httpSSOPath = "/access/api/v1/httpsso"

// providerHTTPSSO is the body platform_http_sso_settings (jfrog/platform
// 2.2.11) sends and reads: its five fields, all always set once the plan is
// resolved (http_sso_proxied is required, the rest default).
type providerHTTPSSO struct {
	Proxied                   bool   `json:"http_sso_proxied"`
	AutoCreateUser            bool   `json:"auto_create_user"`
	AllowUserToAccessProfile  bool   `json:"allow_user_to_access_profile"`
	RemoteUserRequestVariable string `json:"remote_user_request_variable"`
	SyncLDAPGroups            bool   `json:"sync_ldap_groups"`
}

func (p providerHTTPSSO) body(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func httpSSOWorld(t *testing.T) identityWorld {
	t.Helper()
	w := newIdentityWorld(t)
	if err := w.db.Users().Create(t.Context(), accesstest.User{
		Name: "reader", PasswordHash: cheapHash, Groups: []string{authn.ReadersGroup},
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

func httpSSOStored(t *testing.T, w identityWorld) int {
	t.Helper()
	all, err := w.db.Configs().List(t.Context(), configdoc.ConfigHTTPSSO)
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

// TestAccHTTPSSOSettingsDefaultsAndReadBack: a read before any write answers
// 200 with the recorded defaults and writes nothing, a PUT replaces the
// whole document (what it leaves out takes its default), and a GET reads
// back exactly the five fields.
func TestAccHTTPSSOSettingsDefaultsAndReadBack(t *testing.T) {
	w := httpSSOWorld(t)
	defaults := providerHTTPSSO{AutoCreateUser: true, RemoteUserRequestVariable: "REMOTE_USER"}
	var got providerHTTPSSO
	w.call(t, http.MethodGet, httpSSOPath, admin, "", http.StatusOK, &got)
	if got != defaults || httpSSOStored(t, w) != 0 {
		t.Fatalf("before any write: %+v (stored %d), want %+v and nothing stored", got, httpSSOStored(t, w), defaults)
	}
	w.call(t, http.MethodPut, httpSSOPath, admin,
		`{"allow_user_to_access_profile":true,"remote_user_request_variable":"X-Remote-User"}`, http.StatusOK, &got)
	want := providerHTTPSSO{AutoCreateUser: true, AllowUserToAccessProfile: true, RemoteUserRequestVariable: "X-Remote-User"}
	if got != want {
		t.Fatalf("put %+v, want %+v", got, want)
	}
	var read providerHTTPSSO
	w.call(t, http.MethodGet, httpSSOPath, admin, "", http.StatusOK, &read)
	if read != want {
		t.Fatalf("read %+v, want %+v", read, want)
	}
	w.call(t, http.MethodPut, httpSSOPath, admin, `{}`, http.StatusOK, &read)
	if read != defaults {
		t.Fatalf("a PUT of {} must replace the document with the defaults: %+v", read)
	}
	var raw map[string]any
	w.call(t, http.MethodGet, httpSSOPath, admin, "", http.StatusOK, &raw)
	if len(raw) != 5 {
		t.Fatalf("a read must carry exactly the five fields: %v", raw)
	}
}

// TestAccHTTPSSOSettingsProviderShape replays platform_http_sso_settings:
// PUT (create), GET (read), PUT (update), GET, then the import-read GET (the
// provider imports by remote_user_request_variable and reads the singleton),
// asserting each read against the plan.
func TestAccHTTPSSOSettingsProviderShape(t *testing.T) {
	w := httpSSOWorld(t)
	plan := providerHTTPSSO{
		Proxied: false, AutoCreateUser: false, AllowUserToAccessProfile: false,
		RemoteUserRequestVariable: "REMOTE_USER", SyncLDAPGroups: false,
	}
	var got providerHTTPSSO
	w.call(t, http.MethodPut, httpSSOPath, admin, plan.body(t), http.StatusOK, &got)
	if got != plan {
		t.Fatalf("create answered %+v, plan %+v", got, plan)
	}
	w.call(t, http.MethodGet, httpSSOPath, admin, "", http.StatusOK, &got)
	if got != plan {
		t.Fatalf("read after create %+v, plan %+v", got, plan)
	}
	plan = providerHTTPSSO{
		Proxied: false, AutoCreateUser: true, AllowUserToAccessProfile: true,
		RemoteUserRequestVariable: "X-Auth-User", SyncLDAPGroups: true,
	}
	w.call(t, http.MethodPut, httpSSOPath, admin, plan.body(t), http.StatusOK, &got)
	if got != plan {
		t.Fatalf("update answered %+v, plan %+v", got, plan)
	}
	w.call(t, http.MethodGet, httpSSOPath, admin, "", http.StatusOK, &got)
	if got != plan {
		t.Fatalf("read after update %+v, plan %+v", got, plan)
	}
	// Import: the provider is given the variable as the ID and reads the singleton.
	w.call(t, http.MethodGet, httpSSOPath, admin, "", http.StatusOK, &got)
	if got != plan || got.RemoteUserRequestVariable != "X-Auth-User" {
		t.Fatalf("import read %+v, plan %+v", got, plan)
	}
}

// TestAccHTTPSSOSettingsRefusals: a name that is not a header token, or names
// a credential, routing or hop-by-hop header, answers 400 naming the field
// and writes nothing; the longest accepted name is 128 characters.
func TestAccHTTPSSOSettingsRefusals(t *testing.T) {
	w := httpSSOWorld(t)
	var before providerHTTPSSO
	w.call(t, http.MethodPut, httpSSOPath, admin, `{"remote_user_request_variable":"X-Before"}`, http.StatusOK, &before)
	for name, variable := range map[string]string{
		"credential":     "Authorization",
		"forwarded":      "x_forwarded_for",
		"space":          "Remote User",
		"empty":          "",
		"too long":       strings.Repeat("a", 129),
		"hop by hop":     "Transfer-Encoding",
		"control":        "Remote\\u0000User",
		"not a token ()": "a(b)",
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"remote_user_request_variable":"` + variable + `"}`
			rec := do(t, w.h, http.MethodPut, httpSSOPath, jsonAs(admin), body)
			mustStatus(t, rec, http.StatusBadRequest, name)
			if !strings.Contains(rec.Body.String(), "remote_user_request_variable") {
				t.Fatalf("%s: the answer does not name the field: %s", name, rec.Body)
			}
			var read providerHTTPSSO
			w.call(t, http.MethodGet, httpSSOPath, admin, "", http.StatusOK, &read)
			if read != before {
				t.Fatalf("%s: a refused write changed the settings: %+v", name, read)
			}
		})
	}
	rec := do(t, w.h, http.MethodPut, httpSSOPath, jsonAs(admin), "")
	mustStatus(t, rec, http.StatusBadRequest, "no body")
	var read providerHTTPSSO
	long := strings.Repeat("a", 128)
	w.call(t, http.MethodPut, httpSSOPath, admin, `{"remote_user_request_variable":"`+long+`"}`, http.StatusOK, &read)
	if read.RemoteUserRequestVariable != long {
		t.Fatal("a 128-character token was not accepted")
	}
}

// TestAccHTTPSSOSettingsAuthority refuses both operations to callers who are
// not administrators, before the store is read or written.
func TestAccHTTPSSOSettingsAuthority(t *testing.T) {
	w := httpSSOWorld(t)
	reader := basic("reader", "pw")
	scoped := w.bearer(t, "reader", "applied-permissions/user")
	for _, op := range []struct{ method, body string }{
		{http.MethodGet, ""},
		{http.MethodPut, `{"remote_user_request_variable":"X-Reader"}`},
	} {
		for who, creds := range map[string]map[string]string{
			"anonymous": nil, "reader": reader, "reader's token": scoped,
		} {
			want := http.StatusForbidden
			if who == "anonymous" {
				want = http.StatusUnauthorized
			}
			rec := do(t, w.h, op.method, httpSSOPath, jsonAs(creds), op.body)
			mustStatus(t, rec, want, who+" "+op.method)
			if strings.Contains(rec.Body.String(), "REMOTE_USER") {
				t.Fatalf("%s saw the settings: %s", who, rec.Body)
			}
		}
	}
	if httpSSOStored(t, w) != 0 {
		t.Fatal("a refused caller wrote the settings")
	}
	tok := w.bearer(t, "admin", "")
	w.call(t, http.MethodPut, httpSSOPath, tok, `{"http_sso_proxied":false}`, http.StatusOK, nil)
}

// TestAccHTTPSSOSettingsLeaveInternalPasswords: while HTTP SSO is inert
// (ruling R10), storing http_sso_proxied true neither turns the internal
// password switch off nor makes a REMOTE_USER header a login. Every call
// authenticates with an access token, never Basic: an internal Basic login
// rewrites the switch at the base (authn.forceInternalPasswords), so a Basic
// read could change the value it reads.
func TestAccHTTPSSOSettingsLeaveInternalPasswords(t *testing.T) {
	const sw = "/access/api/v1/config/security/authentication/basic_authentication_enabled"
	for _, written := range []bool{false, true} {
		name := "unwritten"
		if written {
			name = "written_off"
		}
		t.Run(name, func(t *testing.T) {
			w := httpSSOWorld(t)
			tok := w.bearer(t, "admin", "")
			want := true
			if written {
				want = false
				w.call(t, http.MethodPut, sw, tok, `{"enabled":false}`, http.StatusOK, nil)
			}
			w.call(t, http.MethodPut, httpSSOPath, tok, `{"http_sso_proxied":true}`, http.StatusOK, nil)
			var st struct{ Enabled *bool }
			w.call(t, http.MethodGet, sw, tok, "", http.StatusOK, &st)
			if st.Enabled == nil || *st.Enabled != want {
				t.Fatalf("the internal password switch is %v, want %v", st.Enabled, want)
			}
			// The anonymous answer: no principal came from the header.
			rec := do(t, w.h, http.MethodGet, httpSSOPath, map[string]string{"REMOTE_USER": "alice"}, "")
			mustStatus(t, rec, http.StatusUnauthorized, "REMOTE_USER from the test client's peer")
		})
	}
	// A client that dials from another loopback address is another TCP peer.
	t.Run("second_peer", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("only Linux routes all of 127.0.0.0/8 to loopback without setup")
		}
		w := httpSSOWorld(t)
		w.call(t, http.MethodPut, httpSSOPath, w.bearer(t, "admin", ""), `{"http_sso_proxied":true}`, http.StatusOK, nil)
		srv := httptest.NewServer(w.h)
		t.Cleanup(srv.Close)
		client := &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}}).DialContext,
			},
		}
		t.Cleanup(client.CloseIdleConnections)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+httpSSOPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("REMOTE_USER", "alice")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("REMOTE_USER from a second loopback peer: status %d, want 401", resp.StatusCode)
		}
	})
}
