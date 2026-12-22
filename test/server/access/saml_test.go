package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const samlPath = "/access/api/v1/saml"

// samlCertificate is a self-signed certificate for idp.example, with the
// trailing newline a PEM file carries: platform_saml_settings compares what
// it reads with what it sent without normalising either. Nothing signs in with it: the sign-in
// tests (saml_login_test.go) use QUA-01's IdP and its certificate.
const samlCertificate = `-----BEGIN CERTIFICATE-----
MIIBGjCBwaADAgECAgEBMAoGCCqGSM49BAMCMBYxFDASBgNVBAMTC2lkcC5leGFt
cGxlMCAXDTI2MDEwMTAwMDAwMFoYDzIxMjYwMTAxMDAwMDAwWjAWMRQwEgYDVQQD
EwtpZHAuZXhhbXBsZTBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABFz8+wbCMKgZ
GGEz/AOulXQKQANZQnzbWxpJ2d1dzbINpiZe9F8Mtu00atRNPcnobjsT50cmAWhK
TLqUkoLm19IwCgYIKoZIzj0EAwIDSAAwRQIhAKvtuib0Ph99ryzx2cnzqvwmSbwD
J0TXOPhiZ/XLR2MfAiA2/CnWt5bKHxX0TOnLR3JlpOkswoGcpL5lY1wo5bQW3g==
-----END CERTIFICATE-----
`

// providerSAML is the body platform_saml_settings (jfrog/platform 2.2.11)
// sends on create and update, its SAMLSettingsAPIModel: every field, none
// with omitempty.
type providerSAML struct {
	Name                      string   `json:"name"`
	EnableIntegration         bool     `json:"enable_integration"`
	LoginURL                  string   `json:"login_url"`
	LogoutURL                 string   `json:"logout_url"`
	Certificate               string   `json:"certificate"`
	ServiceProviderName       string   `json:"service_provider_name"`
	AutoUserCreation          bool     `json:"auto_user_creation"`
	AllowUserToAccessProfile  bool     `json:"allow_user_to_access_profile"`
	AutoRedirect              bool     `json:"auto_redirect"`
	SyncGroups                bool     `json:"sync_groups"`
	GroupAttribute            string   `json:"group_attribute"`
	EmailAttribute            string   `json:"email_attribute"`
	NameIDAttribute           string   `json:"name_id_attribute"`
	UseEncryptedAssertion     bool     `json:"use_encrypted_assertion"`
	VerifyAudienceRestriction bool     `json:"verify_audience_restriction"`
	LDAPGroupSettings         []string `json:"ldap_group_settings"`
}

func (p providerSAML) body(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// samlPlan is the plan of a resource that sets the five required attributes
// and takes the schema's defaults for the rest.
func samlPlan(name string) providerSAML {
	return providerSAML{
		Name: name, EnableIntegration: true, LoginURL: "https://idp.example/sso", LogoutURL: "https://idp.example/slo",
		Certificate: samlCertificate, ServiceProviderName: "https://sp.example/entity",
		AutoUserCreation: true, AllowUserToAccessProfile: true, VerifyAudienceRestriction: true,
	}
}

// eachBackend runs fn on SQLite and on PostgreSQL, the real stores.
func eachBackend(t *testing.T, fn func(t *testing.T, backend string)) {
	t.Helper()
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { fn(t, backend) })
	}
}

// samlRuntime opens a runtime on one backend behind the router. The returned
// function closes it and opens another on the same database, as a restart.
func samlRuntime(t *testing.T, backend string) (*harness.Runtime, http.Handler, func() (*harness.Runtime, http.Handler)) {
	t.Helper()
	cfg := ldapWorldConfig(t, backend)
	opts := harness.AppOptions()
	rt := harness.OpenApp(t, cfg, opts)
	open := true
	t.Cleanup(func() {
		if open {
			_ = rt.Close(context.Background())
		}
	})
	restart := func() (*harness.Runtime, http.Handler) {
		if err := rt.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		open = false
		rt = harness.OpenApp(t, cfg, opts)
		open = true
		return rt, ldapRouter(rt)
	}
	return rt, ldapRouter(rt), restart
}

// TestAccSAMLSettingsProviderShape replays platform_saml_settings v2.2.11's
// create, read, update, import by name and delete on both stores: every read
// returns what the plan holds, the certificate byte for byte and no
// ldap_group_settings when unset, so a refreshed plan is empty. A read after
// the delete answers 404, which the provider reads as removed.
func TestAccSAMLSettingsProviderShape(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		_, h, _ := samlRuntime(t, backend)
		adminAuth := basic("admin", "pw")
		plan := samlPlan("Default")
		var created, read providerSAML
		decode := func(body string, into *providerSAML) {
			t.Helper()
			*into = providerSAML{}
			if err := json.Unmarshal([]byte(body), into); err != nil {
				t.Fatal(err)
			}
		}
		decode(ldapCall(t, h, http.MethodPost, samlPath, adminAuth, plan.body(t), http.StatusCreated), &created)
		if !reflect.DeepEqual(created, plan) {
			t.Fatalf("created %+v, want %+v", created, plan)
		}
		raw := ldapCall(t, h, http.MethodGet, samlPath+"/Default", adminAuth, "", http.StatusOK)
		decode(raw, &read)
		if !reflect.DeepEqual(read, plan) || read.Certificate != samlCertificate {
			t.Fatalf("read %+v, want %+v", read, plan)
		}
		if strings.Contains(raw, "ldap_group_settings") {
			t.Fatalf("an unset ldap_group_settings was returned: %s", raw)
		}
		// An update the provider sends: every field again, some changed.
		plan.EnableIntegration, plan.AutoRedirect, plan.SyncGroups = false, true, true
		plan.GroupAttribute, plan.EmailAttribute, plan.NameIDAttribute = "groups", "mail", "uid"
		plan.UseEncryptedAssertion = true
		decode(ldapCall(t, h, http.MethodPut, samlPath+"/Default", adminAuth, plan.body(t), http.StatusOK), &read)
		if !reflect.DeepEqual(read, plan) {
			t.Fatalf("updated %+v, want %+v", read, plan)
		}
		// Import by name is a read.
		decode(ldapCall(t, h, http.MethodGet, samlPath+"/Default", adminAuth, "", http.StatusOK), &read)
		if !reflect.DeepEqual(read, plan) {
			t.Fatalf("imported %+v, want %+v", read, plan)
		}
		var all []providerSAML
		if err := json.Unmarshal([]byte(ldapCall(t, h, http.MethodGet, samlPath, adminAuth, "", http.StatusOK)), &all); err != nil ||
			len(all) != 1 || !reflect.DeepEqual(all[0], plan) {
			t.Fatalf("listed %+v %v", all, err)
		}
		ldapCall(t, h, http.MethodDelete, samlPath+"/Default", adminAuth, "", http.StatusNoContent)
		ldapCall(t, h, http.MethodGet, samlPath+"/Default", adminAuth, "", http.StatusNotFound)
		ldapCall(t, h, http.MethodDelete, samlPath+"/Default", adminAuth, "", http.StatusNotFound)
		ldapCall(t, h, http.MethodPut, samlPath+"/Default", adminAuth, plan.body(t), http.StatusNotFound)
		if body := ldapCall(t, h, http.MethodGet, samlPath, adminAuth, "", http.StatusOK); strings.TrimSpace(body) != "[]" {
			t.Fatalf("an empty list is %s, not []", body)
		}
	})
}

// TestAccSAMLSettingsDefaults pins the create defaults to the provider's
// schema defaults: a body with the five required fields reads back enabled,
// creating users, with profile access and audience verification on, and the
// rest off.
func TestAccSAMLSettingsDefaults(t *testing.T) {
	w := ldapWorld(t)
	body := `{"name":"min","login_url":"https://idp.example/sso","logout_url":"{baseUrl}/ui/logout",` +
		`"certificate":` + jsonString(samlCertificate) + `,"service_provider_name":"sp"}`
	var created map[string]any
	w.call(t, http.MethodPost, samlPath, admin, body, http.StatusCreated, &created)
	for field, want := range map[string]any{
		"enable_integration": true, "auto_user_creation": true, "allow_user_to_access_profile": true,
		"verify_audience_restriction": true, "auto_redirect": false, "sync_groups": false,
		"use_encrypted_assertion": false, "group_attribute": "", "email_attribute": "", "name_id_attribute": "",
		"logout_url": "{baseUrl}/ui/logout",
	} {
		if created[field] != want {
			t.Errorf("%s = %v, want %v", field, created[field], want)
		}
	}
	// A PUT that leaves fields out keeps what is stored.
	var replaced map[string]any
	w.call(t, http.MethodPut, samlPath+"/min", admin, `{"auto_redirect":true}`, http.StatusOK, &replaced)
	if replaced["auto_redirect"] != true || replaced["login_url"] != "https://idp.example/sso" ||
		replaced["certificate"] != samlCertificate || replaced["name"] != "min" {
		t.Fatalf("replaced %v", replaced)
	}
}

// samlRaw is the body of an administrator's request with no payload.
func samlRaw(t *testing.T, w identityWorld, method, path string) string {
	t.Helper()
	rec := do(t, w.h, method, path, admin, "")
	mustStatus(t, rec, http.StatusOK, method+" "+path)
	return rec.Body.String()
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestAccSAMLSettingsRefusals sends each validation rule's bad value, and
// each missing create field, over HTTP: 400 naming the field, and the stored
// settings unchanged.
func TestAccSAMLSettingsRefusals(t *testing.T) {
	w := ldapWorld(t)
	valid := samlPlan("Default").body(t)
	w.call(t, http.MethodPost, samlPath, admin, valid, http.StatusCreated, nil)
	before := samlRaw(t, w, http.MethodGet, samlPath)
	with := func(field string, value any) string {
		var m map[string]any
		if err := json.Unmarshal([]byte(samlPlan("New").body(t)), &m); err != nil {
			t.Fatal(err)
		}
		if value == nil {
			delete(m, field)
		} else {
			m[field] = value
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	for name, tc := range map[string]struct{ method, path, body, message string }{
		"duplicate name":            {http.MethodPost, samlPath, valid, "a SAML setting with that name already exists"},
		"empty name":                {http.MethodPost, samlPath, with("name", ""), "name is required"},
		"slash in name":             {http.MethodPost, samlPath, with("name", "a/b"), "name must not contain /"},
		"control character in name": {http.MethodPost, samlPath, with("name", "a\u0001b"), "name must not contain control characters"},
		"missing login_url":         {http.MethodPost, samlPath, with("login_url", nil), "login_url is required"},
		"missing logout_url":        {http.MethodPost, samlPath, with("logout_url", nil), "logout_url is required"},
		"missing certificate":       {http.MethodPost, samlPath, with("certificate", nil), "certificate is required"},
		"missing service provider":  {http.MethodPost, samlPath, with("service_provider_name", nil), "service_provider_name is required"},
		"ftp login_url":             {http.MethodPost, samlPath, with("login_url", "ftp://idp.example"), "login_url must be an http:// or https:// URL"},
		"login_url credentials":     {http.MethodPost, samlPath, with("login_url", "https://u:p@idp.example"), "login_url must be an http:// or https:// URL"},
		"bad logout_url":            {http.MethodPost, samlPath, with("logout_url", "javascript:alert(1)"), "logout_url must be an http:// or https:// URL"},
		"not a certificate":         {http.MethodPost, samlPath, with("certificate", "not-a-cert"), "certificate must be one X.509 certificate"},
		"two certificates":          {http.MethodPost, samlPath, with("certificate", samlCertificate+samlCertificate), "certificate must be one X.509 certificate"},
		"blank email_attribute":     {http.MethodPost, samlPath, with("email_attribute", " "), "email_attribute must not be blank"},
		"blank group_attribute":     {http.MethodPost, samlPath, with("group_attribute", " "), "group_attribute must not be blank"},
		"blank name_id_attribute":   {http.MethodPost, samlPath, with("name_id_attribute", " "), "name_id_attribute must not be blank"},
		"audience restriction off":  {http.MethodPost, samlPath, with("verify_audience_restriction", false), "verify_audience_restriction cannot be disabled"},
		"unknown LDAP group":        {http.MethodPost, samlPath, with("ldap_group_settings", []string{"nowhere"}), "ldap_group_settings names no LDAP group setting: nowhere"},
		"no body":                   {http.MethodPost, samlPath, "", "body"},
		"replace, other name":       {http.MethodPut, samlPath + "/Default", with("name", "Other"), "name must match the name in the path"},
		"replace, invalid":          {http.MethodPut, samlPath + "/Default", `{"login_url":"nope"}`, "login_url must be an http:// or https:// URL"},
		"replace, audience off":     {http.MethodPut, samlPath + "/Default", `{"verify_audience_restriction":false}`, "verify_audience_restriction cannot be disabled"},
		"replace, no body":          {http.MethodPut, samlPath + "/Default", "", "body"},
		"general, no enable":        {http.MethodPut, samlPath + "/general_settings", `{}`, "enable is required"},
		"general, no body":          {http.MethodPut, samlPath + "/general_settings", "", "body"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := do(t, w.h, tc.method, tc.path, jsonAs(admin), tc.body)
			mustStatus(t, rec, http.StatusBadRequest, name)
			if !strings.Contains(rec.Body.String(), tc.message) {
				t.Fatalf("%s: %s, want %q", name, rec.Body, tc.message)
			}
		})
	}
	if after := samlRaw(t, w, http.MethodGet, samlPath); after != before {
		t.Fatalf("a refusal changed the settings:\n%s\n%s", before, after)
	}
	var general map[string]any
	w.call(t, http.MethodGet, samlPath+"/general_settings", admin, "", http.StatusOK, &general)
	if general["enable"] != true {
		t.Fatal("a refused general switch changed it")
	}
	w.call(t, http.MethodPost, samlPath, admin, with("name", "Second"), http.StatusCreated, nil)
	w.call(t, http.MethodGet, samlPath+"/missing", admin, "", http.StatusNotFound, nil)
}

// TestAccSAMLSettingsLDAPGroups accepts a setting that names an existing LDAP
// group setting and returns the names back.
func TestAccSAMLSettingsLDAPGroups(t *testing.T) {
	w := ldapWorld(t)
	w.call(t, http.MethodPost, ldapSettingsPath, admin,
		`{"key":"corp","ldap_url":"ldap://ldap.example.com","user_dn_pattern":"uid={0}"}`, http.StatusCreated, nil)
	w.call(t, http.MethodPost, "/access/api/v1/ldap/groups", admin,
		`{"name":"teams","enabled_ldap":"corp"}`, http.StatusCreated, nil)
	plan := samlPlan("Default")
	plan.LDAPGroupSettings = []string{"teams"}
	var read providerSAML
	w.call(t, http.MethodPost, samlPath, admin, plan.body(t), http.StatusCreated, &read)
	if !reflect.DeepEqual(read, plan) {
		t.Fatalf("created %+v, want %+v", read, plan)
	}
	plan.LDAPGroupSettings = []string{}
	read = providerSAML{}
	w.call(t, http.MethodPut, samlPath+"/Default", admin, plan.body(t), http.StatusOK, &read)
	if read.LDAPGroupSettings != nil {
		t.Fatalf("cleared group settings read back %v", read.LDAPGroupSettings)
	}
}

// TestAccSAMLSettingsAuthority refuses every operation to callers who are not
// administrators, before the store is read or written.
func TestAccSAMLSettingsAuthority(t *testing.T) {
	w := ldapWorld(t)
	valid := samlPlan("Default").body(t)
	w.call(t, http.MethodPost, samlPath, admin, valid, http.StatusCreated, nil)
	// The create stores the general document too, holding the SP key
	// (SAML-02); the refused calls below must leave it byte for byte.
	general, err := w.db.Configs().Get(t.Context(), configdoc.ConfigSAMLGeneral, "general")
	if err != nil {
		t.Fatal(err)
	}
	other := samlPlan("Other").body(t)
	reader := basic("reader", "pw")
	scoped := w.bearer(t, "reader", "applied-permissions/user")
	for _, op := range []struct{ method, path, body string }{
		{http.MethodGet, samlPath, ""},
		{http.MethodPost, samlPath, other},
		{http.MethodGet, samlPath + "/general_settings", ""},
		{http.MethodPut, samlPath + "/general_settings", `{"enable":false}`},
		{http.MethodGet, samlPath + "/Default", ""},
		{http.MethodPut, samlPath + "/Default", valid},
		{http.MethodDelete, samlPath + "/Default", ""},
	} {
		for who, creds := range map[string]map[string]string{
			"anonymous": nil, "reader": reader, "reader's token": scoped,
		} {
			want := http.StatusForbidden
			if who == "anonymous" {
				want = http.StatusUnauthorized
			}
			rec := do(t, w.h, op.method, op.path, jsonAs(creds), op.body)
			mustStatus(t, rec, want, who+" "+op.method+" "+op.path)
			if strings.Contains(rec.Body.String(), "BEGIN CERTIFICATE") || strings.Contains(rec.Body.String(), "idp.example") {
				t.Fatalf("%s saw a setting: %s", who, rec.Body)
			}
		}
	}
	all, err := w.db.Configs().List(t.Context(), configdoc.ConfigSAML)
	if err != nil || len(all) != 1 || all[0].Key != "Default" {
		t.Fatal("a refused caller changed the settings", err)
	}
	after, err := w.db.Configs().Get(t.Context(), configdoc.ConfigSAMLGeneral, "general")
	if err != nil || !bytes.Equal(after.Document, general.Document) || !maps.Equal(after.Secrets, general.Secrets) {
		t.Fatal("a refused caller wrote the general switch", err)
	}
}

// TestAccSAMLGeneralSettings reads the default, writes the switch and reads
// it back, and keeps it across a restart, on both stores.
func TestAccSAMLGeneralSettings(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		_, h, restart := samlRuntime(t, backend)
		adminAuth := basic("admin", "pw")
		read := func(h http.Handler) string {
			return strings.TrimSpace(ldapCall(t, h, http.MethodGet, samlPath+"/general_settings", adminAuth, "", http.StatusOK))
		}
		if got := read(h); got != `{"certificateIsPresent":false,"enable":true}` {
			t.Fatalf("default %s", got)
		}
		ldapCall(t, h, http.MethodPut, samlPath+"/general_settings", adminAuth, `{"enable":false}`, http.StatusNoContent)
		if got := read(h); got != `{"certificateIsPresent":false,"enable":false}` {
			t.Fatalf("after PUT %s", got)
		}
		_, h = restart()
		if got := read(h); got != `{"certificateIsPresent":false,"enable":false}` {
			t.Fatalf("after a restart %s", got)
		}
		ldapCall(t, h, http.MethodPut, samlPath+"/general_settings", adminAuth, `{"enable":true}`, http.StatusNoContent)
		if got := read(h); got != `{"certificateIsPresent":false,"enable":true}` {
			t.Fatalf("after turning it on %s", got)
		}
	})
}

// TestAccSAMLDescriptorPatch sends security.samlSettings to the running
// server's descriptor PATCH, which proves the configuration module's wiring,
// and reads the setting back through Access on both stores.
func TestAccSAMLDescriptorPatch(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		_, h, _ := samlRuntime(t, backend)
		adminAuth := basic("admin", "pw")
		yaml := map[string]string{"Content-Type": "application/yaml"}
		for k, v := range adminAuth {
			yaml[k] = v
		}
		block := func(extra string) string {
			return "security:\n  samlSettings:\n    loginUrl: https://idp.example/sso\n" +
				"    logoutUrl: https://idp.example/slo\n    serviceProviderName: https://sp.example/entity\n" +
				"    certificate: |\n      " + strings.ReplaceAll(strings.TrimSpace(samlCertificate), "\n", "\n      ") + "\n" + extra
		}
		ldapCall(t, h, http.MethodPatch, descriptorPath, yaml, block("    noAutoUserCreation: true\n    nameIdAttribute: uid\n"), http.StatusOK)
		var got providerSAML
		if err := json.Unmarshal([]byte(ldapCall(t, h, http.MethodGet, samlPath+"/Default", adminAuth, "", http.StatusOK)), &got); err != nil {
			t.Fatal(err)
		}
		want := samlPlan("Default")
		want.Certificate = strings.TrimSpace(samlCertificate) + "\n"
		want.AutoUserCreation, want.NameIDAttribute = false, "uid"
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("read back %+v, want %+v", got, want)
		}
		// A later block keeps what it omits, and a write through Access reads
		// back through the descriptor's next patch.
		ldapCall(t, h, http.MethodPatch, descriptorPath, yaml, "security:\n  samlSettings:\n    autoRedirect: true\n", http.StatusOK)
		want.AutoRedirect = true
		if err := json.Unmarshal([]byte(ldapCall(t, h, http.MethodGet, samlPath+"/Default", adminAuth, "", http.StatusOK)), &got); err != nil ||
			!reflect.DeepEqual(got, want) {
			t.Fatalf("after a partial block %+v %v", got, err)
		}
		// An invalid block fails the whole descriptor: the companion section
		// is not written and the setting is unchanged.
		ldapCall(t, h, http.MethodPatch, descriptorPath, yaml,
			"security:\n  anonAccessEnabled: true\n"+strings.TrimPrefix(block("    verifyAudienceRestriction: false\n"), "security:\n"),
			http.StatusBadRequest)
		if body := ldapCall(t, h, http.MethodGet, descriptorPath, adminAuth, "", http.StatusOK); strings.Contains(
			body, "<anonAccessEnabled>true<") {
			t.Fatalf("a refused descriptor wrote its companion section: %s", body)
		}
		if err := json.Unmarshal([]byte(ldapCall(t, h, http.MethodGet, samlPath+"/Default", adminAuth, "", http.StatusOK)), &got); err != nil ||
			!reflect.DeepEqual(got, want) {
			t.Fatalf("a refused descriptor changed the setting %+v %v", got, err)
		}
		// One patch creates an LDAP connection and group setting and rewrites
		// the SAML block; a setting named through Access keeps its group name.
		ldapCall(t, h, http.MethodPatch, descriptorPath, yaml,
			// Disabled: an enabled connection turns internal password login off.
			"security:\n  ldapSettings:\n    corp:\n      enabled: false\n      ldapUrl: ldap://ldap.example.com\n      userDnPattern: uid={0}\n"+
				"  ldapGroupSettings:\n    teams:\n      enabledLdap: corp\n      groupBaseDn: ou=groups\n"+
				"      groupMemberAttribute: member\n      strategy: STATIC\n"+
				"  samlSettings:\n    syncGroups: true\n", http.StatusOK)
		other := samlPlan("Other")
		other.LDAPGroupSettings = []string{"teams"}
		ldapCall(t, h, http.MethodPost, samlPath, adminAuth, other.body(t), http.StatusCreated)
		ldapCall(t, h, http.MethodPatch, descriptorPath, yaml,
			"security:\n  ldapGroupSettings:\n    teams:\n      enabledLdap: corp\n      groupBaseDn: ou=people\n"+
				"      groupMemberAttribute: member\n      strategy: STATIC\n  samlSettings:\n    syncGroups: false\n", http.StatusOK)
		if body := ldapCall(t, h, http.MethodGet, samlPath+"/Other", adminAuth, "", http.StatusOK); !strings.Contains(body, `"teams"`) {
			t.Fatalf("the setting lost its group setting: %s", body)
		}
		// The XML export carries no samlSettings.
		if body := ldapCall(t, h, http.MethodGet, descriptorPath, adminAuth, "", http.StatusOK); strings.Contains(body, "samlSettings") ||
			strings.Contains(body, "idp.example") {
			t.Fatalf("export: %s", body)
		}
	})
}
