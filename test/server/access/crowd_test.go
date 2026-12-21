package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

const (
	crowdPath   = "/access/api/v1/crowd"
	crowdSecret = "crowd-application-private-fixture"
	crowdSwitch = "/access/api/v1/config/security/authentication/basic_authentication_enabled"
)

// crowdWorld is an identity world with a reader and a logger whose output the
// tests inspect for the application password.
type crowdWorldT struct {
	identityWorld
	logs *bytes.Buffer
}

func crowdWorld(t *testing.T) crowdWorldT {
	t.Helper()
	ctx := context.Background()
	db := inmem.New()
	cheapSeed(t, db)
	if err := db.Instance().Init(ctx, instance.InstanceIdentity{
		InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd", ProtocolVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	tokens, err := token.New(ctx, db, token.Options{KeyBits: 1024})
	if err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	h := New(Config{
		CompatVersion: "7.155.0", Store: db, Auth: a, PasswordHash: testHash,
		Logger: slog.New(slog.NewJSONHandler(logs, nil)),
	})
	if err := db.Users().Create(ctx, accesstest.User{
		Name: "reader", PasswordHash: cheapHash, Groups: []string{authn.ReadersGroup},
	}); err != nil {
		t.Fatal(err)
	}
	return crowdWorldT{identityWorld: identityWorld{h: h, db: db, tokens: tokens}, logs: logs}
}

// crowdRow reads the stored document and fails if the password is in it.
func crowdRow(t *testing.T, w crowdWorldT) configdoc.ConfigDocument {
	t.Helper()
	d, err := w.db.Configs().Get(t.Context(), configdoc.ConfigCrowd, "default")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(d.Document), crowdSecret) {
		t.Fatal("the application password is in the public document")
	}
	return d
}

// providerCrowd is the body platform_crowd_settings (jfrog/platform) sends:
// the fields of resource_crowd_settings.go. It never sends
// custom_cookie_token_key, so reads decoded into it ignore that field.
type providerCrowd struct {
	EnableIntegration          bool   `json:"enable_integration"`
	ServerURL                  string `json:"server_url"`
	ApplicationName            string `json:"application_name"`
	Password                   string `json:"password,omitempty"`
	SessionValidationInterval  int64  `json:"session_validation_interval"`
	UseDefaultProxy            bool   `json:"use_default_proxy"`
	AutoUserCreation           bool   `json:"auto_user_creation"`
	AllowUserToAccessProfile   bool   `json:"allow_user_to_access_profile"`
	DirectAuthentication       bool   `json:"direct_authentication"`
	OverrideAllGroupsUponLogin bool   `json:"override_all_groups_upon_login"`
}

func (p providerCrowd) body(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func crowdPlan() providerCrowd {
	return providerCrowd{
		ServerURL: "https://crowd.example.com/crowd", ApplicationName: "artifactweave",
		Password: crowdSecret, SessionValidationInterval: 5, AutoUserCreation: true,
		AllowUserToAccessProfile: true,
	}
}

// TestAccCrowdSettingsDefaultsAndReadBack: a read before any write answers 200
// with the recorded defaults (the provider removes a resource only on 404),
// and a PUT reads back whole.
func TestAccCrowdSettingsDefaultsAndReadBack(t *testing.T) {
	w := crowdWorld(t)
	var got map[string]any
	w.call(t, http.MethodGet, crowdPath, admin, "", http.StatusOK, &got)
	want := `{"allow_user_to_access_profile":false,"application_name":"","auto_user_creation":true,` +
		`"custom_cookie_token_key":"","direct_authentication":false,"enable_integration":false,` +
		`"override_all_groups_upon_login":false,"server_url":"","session_validation_interval":0,"use_default_proxy":false}`
	if b, _ := json.Marshal(got); string(b) != want {
		t.Fatalf("defaults %s", b)
	}
	body := `{"enable_integration":false,"server_url":"https://crowd.example.com","application_name":"aw",` +
		`"session_validation_interval":7,"use_default_proxy":true,"auto_user_creation":false,` +
		`"allow_user_to_access_profile":true,"custom_cookie_token_key":"crowd.token_key",` +
		`"direct_authentication":true,"override_all_groups_upon_login":true}`
	var put, read map[string]any
	w.call(t, http.MethodPut, crowdPath, admin, body, http.StatusOK, &put)
	w.call(t, http.MethodGet, crowdPath, admin, "", http.StatusOK, &read)
	var sent map[string]any
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]map[string]any{"put": put, "get": read} {
		if a, _ := json.Marshal(v); !bytes.Equal(a, mustJSON(t, sent)) {
			t.Fatalf("%s answered %s, want %s", name, a, mustJSON(t, sent))
		}
	}
	// PUT replaces: omitted fields take their defaults.
	w.call(t, http.MethodPut, crowdPath, admin, `{"server_url":"https://c.example.com"}`, http.StatusOK, &put)
	if put["auto_user_creation"] != true || put["application_name"] != "" || put["custom_cookie_token_key"] != "" {
		t.Fatalf("an omitted field kept its value: %v", put)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAccCrowdSettingsPassword: the application password is sealed apart in
// Secrets["password"], never in the document, a response or a log; an omitted
// password keeps it and an empty one is refused.
func TestAccCrowdSettingsPassword(t *testing.T) {
	w := crowdWorld(t)
	rec := do(t, w.h, http.MethodPut, crowdPath, jsonAs(admin), crowdPlan().body(t))
	mustStatus(t, rec, http.StatusOK, "put with a password")
	bodies := []string{rec.Body.String()}
	bodies = append(bodies, do(t, w.h, http.MethodGet, crowdPath, admin, "").Body.String())
	if d := crowdRow(t, w); d.Secrets["password"] != crowdSecret {
		t.Fatal("the password was not stored in the sealed secrets")
	}
	plan := crowdPlan()
	plan.Password, plan.ApplicationName = "", "renamed"
	rec = do(t, w.h, http.MethodPut, crowdPath, jsonAs(admin), plan.body(t))
	mustStatus(t, rec, http.StatusOK, "put without a password")
	bodies = append(bodies, rec.Body.String())
	if d := crowdRow(t, w); d.Secrets["password"] != crowdSecret {
		t.Fatal("an omitted password was not kept")
	}
	before := crowdRow(t, w).Document
	rec = do(t, w.h, http.MethodPut, crowdPath, jsonAs(admin), `{"server_url":"https://c.example.com","password":""}`)
	mustStatus(t, rec, http.StatusBadRequest, "put with an empty password")
	bodies = append(bodies, rec.Body.String())
	if !strings.Contains(rec.Body.String(), "password") || !bytes.Equal(before, crowdRow(t, w).Document) {
		t.Fatalf("the empty password was not refused cleanly: %s", rec.Body)
	}
	for _, b := range bodies {
		if strings.Contains(b, crowdSecret) || strings.Contains(b, `"password"`) && !strings.Contains(b, "password must") {
			t.Fatalf("a response returned the password: %s", b)
		}
	}
	if strings.Contains(w.logs.String(), crowdSecret) {
		t.Fatal("the password reached the log")
	}
}

// TestAccCrowdSettingsProviderShape replays platform_crowd_settings: PUT, GET,
// PUT with the password dropped, GET, and the import-read GET. Every read
// equals the sent plan minus the password, so a refreshed plan is empty.
func TestAccCrowdSettingsProviderShape(t *testing.T) {
	w := crowdWorld(t)
	plan := crowdPlan()
	sent := plan
	sent.Password = ""
	var got providerCrowd
	w.call(t, http.MethodPut, crowdPath, admin, plan.body(t), http.StatusOK, &got)
	if got != sent {
		t.Fatalf("create answered %+v, want %+v", got, sent)
	}
	w.call(t, http.MethodGet, crowdPath, admin, "", http.StatusOK, &got)
	if got != sent {
		t.Fatalf("read %+v, want %+v", got, sent)
	}
	// The provider's state keeps the password, which Read never maps back,
	// and sends it again on update; a configuration that drops it sends none.
	plan.Password, plan.EnableIntegration, plan.SessionValidationInterval = "", false, 0
	sent = plan
	w.call(t, http.MethodPut, crowdPath, admin, plan.body(t), http.StatusOK, &got)
	if got != sent || crowdRow(t, w).Secrets["password"] != crowdSecret {
		t.Fatalf("update answered %+v, want %+v, or lost the password", got, sent)
	}
	// Import writes its ID to server_url and reads the singleton.
	w.call(t, http.MethodGet, crowdPath, admin, "", http.StatusOK, &got)
	if got != sent {
		t.Fatalf("import read %+v, want %+v", got, sent)
	}
	t.Run("a cookie key set through REST reads back", func(t *testing.T) {
		var read map[string]any
		w.call(t, http.MethodPut, crowdPath, admin,
			`{"server_url":"https://crowd.example.com/crowd","custom_cookie_token_key":"crowd.token_key"}`,
			http.StatusOK, nil)
		w.call(t, http.MethodGet, crowdPath, admin, "", http.StatusOK, &read)
		if read["custom_cookie_token_key"] != "crowd.token_key" {
			t.Fatalf("the cookie key did not read back: %v", read)
		}
	})
}

func TestAccCrowdSettingsRefusals(t *testing.T) {
	w := crowdWorld(t)
	w.call(t, http.MethodPut, crowdPath, admin, crowdPlan().body(t), http.StatusOK, nil)
	var before map[string]any
	w.call(t, http.MethodGet, crowdPath, admin, "", http.StatusOK, &before)
	for name, tc := range map[string]struct{ body, field string }{
		"ftp scheme":           {`{"server_url":"ftp://h"}`, "server_url"},
		"userinfo":             {`{"server_url":"https://u:p@h"}`, "server_url"},
		"query":                {`{"server_url":"https://h/?q=1"}`, "server_url"},
		"fragment":             {`{"server_url":"https://h/#f"}`, "server_url"},
		"negative interval":    {`{"session_validation_interval":-1}`, "session_validation_interval"},
		"non-token cookie key": {`{"custom_cookie_token_key":"a b"}`, "custom_cookie_token_key"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := do(t, w.h, http.MethodPut, crowdPath, jsonAs(admin), tc.body)
			mustStatus(t, rec, http.StatusBadRequest, name)
			if !strings.Contains(rec.Body.String(), tc.field) || strings.Contains(rec.Body.String(), crowdSecret) {
				t.Fatalf("%s: %s", name, rec.Body)
			}
			var after map[string]any
			w.call(t, http.MethodGet, crowdPath, admin, "", http.StatusOK, &after)
			if !bytes.Equal(mustJSON(t, before), mustJSON(t, after)) {
				t.Fatal("a refused write changed the settings")
			}
		})
	}
}

// TestAccCrowdSettingsEnabledStaysInert: enable_integration is stored and
// read back, yet no login path asks Crowd and the internal password switch is
// untouched (ruling R10). CRWD-02 deletes this test. The switch is read with
// an access token, never Basic, because an internal Basic login at the base
// writes the switch back on (authn.forceInternalPasswords).
func TestAccCrowdSettingsEnabledStaysInert(t *testing.T) {
	var requests atomic.Int32
	crowd := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(crowd.Close)
	w := crowdWorld(t)
	tok := w.bearer(t, "admin", "")
	enabled := func() bool {
		t.Helper()
		var st struct{ Enabled *bool }
		w.call(t, http.MethodGet, crowdSwitch, tok, "", http.StatusOK, &st)
		return st.Enabled != nil && *st.Enabled
	}
	if !enabled() {
		t.Fatal("the internal password switch is not on at the start")
	}
	plan := crowdPlan()
	plan.EnableIntegration, plan.ServerURL = true, crowd.URL
	var got providerCrowd
	w.call(t, http.MethodPut, crowdPath, tok, plan.body(t), http.StatusOK, &got)
	w.call(t, http.MethodGet, crowdPath, tok, "", http.StatusOK, &got)
	if !got.EnableIntegration || got.ServerURL != crowd.URL {
		t.Fatalf("the enabled settings did not read back: %+v", got)
	}
	rec := do(t, w.h, http.MethodGet, crowdSwitch, basic("nobody", "pw"), "")
	mustStatus(t, rec, http.StatusUnauthorized, "a Basic login for an unknown name")
	if n := requests.Load(); n != 0 {
		t.Fatalf("an enabled Crowd made %d requests to the server", n)
	}
	if !enabled() {
		t.Fatal("storing the settings changed the internal password switch")
	}
	var written bool
	if err := w.db.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &written); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal("the internal password switch was written", written, err)
	}
}

// TestAccCrowdSettingsAuthority refuses every operation to callers who are not
// administrators, before the store is read or written.
func TestAccCrowdSettingsAuthority(t *testing.T) {
	w := crowdWorld(t)
	w.call(t, http.MethodPut, crowdPath, admin, crowdPlan().body(t), http.StatusOK, nil)
	before := crowdRow(t, w)
	other := crowdPlan()
	other.ServerURL = "https://other.example.com"
	reader := basic("reader", "pw")
	scoped := w.bearer(t, "reader", "applied-permissions/user")
	for _, op := range []struct{ method, body string }{
		{http.MethodGet, ""},
		{http.MethodPut, other.body(t)},
	} {
		for who, creds := range map[string]map[string]string{
			"anonymous": nil, "reader": reader, "reader's token": scoped,
		} {
			want := http.StatusForbidden
			if who == "anonymous" {
				want = http.StatusUnauthorized
			}
			rec := do(t, w.h, op.method, crowdPath, jsonAs(creds), op.body)
			mustStatus(t, rec, want, who+" "+op.method)
			if strings.Contains(rec.Body.String(), crowdSecret) || strings.Contains(rec.Body.String(), "crowd.example.com") {
				t.Fatalf("%s saw the settings: %s", who, rec.Body)
			}
		}
	}
	after := crowdRow(t, w)
	if !bytes.Equal(before.Document, after.Document) || after.Secrets["password"] != crowdSecret {
		t.Fatal("a refused caller changed the settings")
	}
}
