package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	oauthReadPath   = "/artifactory/api/oauth"
	oauthTestSecret = "oauth-client-private-fixture"
)

// The structs below are copies of artifactory_oauth_settings' (jfrog/artifactory
// 12.11.14, pkg/artifactory/resource/configuration/resource_artifactory_oauth_settings.go)
// with its yaml and json tags, so yaml.v3 writes the provider's exact bodies and
// the read decodes into the provider's own shape. OauthType is a string here:
// the provider's list of it is always nil on a write and ignored on a read.
type (
	OauthType             string
	OauthProviderSettings struct {
		Name         string `json:"name"`
		Enabled      bool   `json:"enabled"      yaml:"enabled"`
		Type         string `json:"providerType" yaml:"providerType"`
		ClientID     string `json:"id"           yaml:"id"`
		ClientSecret string `json:"secret"       yaml:"secret"`
		APIURL       string `json:"apiUrl"       yaml:"apiUrl"`
		AuthURL      string `json:"authUrl"      yaml:"authUrl"`
		TokenURL     string `json:"tokenUrl"     yaml:"tokenUrl"`
	}
	OauthSettings struct {
		EnableIntegration        bool                             `yaml:"enableIntegration"        json:"enabled"`
		PersistUsers             bool                             `yaml:"persistUsers"             json:"persistUsers"`
		AllowUserToAccessProfile bool                             `yaml:"allowUserToAccessProfile" json:"allowUserToAccessProfile"`
		OauthProvidersSettings   map[string]OauthProviderSettings `yaml:"oauthProvidersSettings"`
		AvailableTypes           []OauthType                      `                                json:"availableTypes"`
		Providers                []OauthProviderSettings          `                                json:"providers"`
	}
	OauthSettingsWrapper struct {
		Settings OauthSettings `yaml:"oauthSettings"`
	}
	OauthSecurity struct {
		Oauth OauthSettingsWrapper `yaml:"security"`
	}
)

func oauthProvider(name string) OauthProviderSettings {
	return OauthProviderSettings{
		Name: name, Enabled: true, Type: "openId", ClientID: name + "-id", ClientSecret: oauthTestSecret,
		APIURL:  "https://idp.example.com/" + name + "/api",
		AuthURL: "https://idp.example.com/" + name + "/auth", TokenURL: "https://idp.example.com/" + name + "/token",
	}
}

// oauthPlan is a plan with the named providers, as the resource builds it.
func oauthPlan(names ...string) OauthSettings {
	plan := OauthSettings{EnableIntegration: true, PersistUsers: true, OauthProvidersSettings: map[string]OauthProviderSettings{}}
	for _, n := range names {
		plan.OauthProvidersSettings[n] = oauthProvider(n)
	}
	return plan
}

func (s OauthSettings) body(t *testing.T) string {
	t.Helper()
	out, err := yaml.Marshal(OauthSecurity{Oauth: OauthSettingsWrapper{Settings: s}})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// oauthWorld is a runtime on one backend behind the router. log, when the
// test asks for it, holds every line the runtime and the router log.
type oauthWorld struct {
	baselineWorld
	rt  *harness.Runtime
	log *syncBuffer
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newOAuthWorld(t *testing.T, backend string) oauthWorld {
	t.Helper()
	w, rt := newBaselineWorld(t, backend, nil)
	return oauthWorld{baselineWorld: w, rt: rt}
}

// newLoggedOAuthWorld opens the runtime with a debug-level logger over a
// buffer, as app.OpenRuntime takes one, and routes through the same logger.
func newLoggedOAuthWorld(t *testing.T, backend string) oauthWorld {
	t.Helper()
	log := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rt, err := app.OpenRuntime(t.Context(), ldapWorldConfig(t, backend), logger, harness.AppOptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	h := harness.Router(harness.Config{
		Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, Keys: rt.Keys, LDAP: rt.LDAP,
		AllowBasicAuthTokens: true, Logger: logger,
	})
	return oauthWorld{baselineWorld: baselineWorld{t: t, h: h, admin: basic("admin", "pw")}, rt: rt, log: log}
}

func (w oauthWorld) read() (OauthSettings, string) {
	w.t.Helper()
	raw := w.get(oauthReadPath)
	var got OauthSettings
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		w.t.Fatalf("read %s: %v", raw, err)
	}
	return got, raw
}

// matches is the check the resource's refresh makes: what the read returns
// equals the plan, ignoring ClientSecret, which the resource takes from state.
func (w oauthWorld) matches(plan OauthSettings) {
	w.t.Helper()
	got, raw := w.read()
	if got.EnableIntegration != plan.EnableIntegration || got.PersistUsers != plan.PersistUsers ||
		got.AllowUserToAccessProfile != plan.AllowUserToAccessProfile || len(got.Providers) != len(plan.OauthProvidersSettings) {
		w.t.Fatalf("read %s does not match the plan %+v", raw, plan)
	}
	for _, p := range got.Providers {
		want := plan.OauthProvidersSettings[p.Name]
		want.ClientSecret = ""
		if p != want {
			w.t.Fatalf("provider %s: read %+v, plan %+v", p.Name, p, want)
		}
	}
	var fields struct {
		Providers []map[string]any `json:"providers"`
	}
	_ = json.Unmarshal([]byte(raw), &fields)
	for _, p := range fields.Providers {
		if _, has := p["secret"]; has {
			w.t.Fatalf("the read returned a secret: %s", raw)
		}
	}
	if strings.Contains(raw, oauthTestSecret) {
		w.t.Fatalf("the read returned the secret: %s", raw)
	}
}

// TestAccOAuthSettingsProviderShape replays artifactory_oauth_settings'
// create, update, import and delete against the provider's exact yaml.v3
// bodies, on both backends: every read equals the plan, so a refreshed plan
// is empty, and no read carries a secret.
func TestAccOAuthSettingsProviderShape(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { oauthProviderShape(t, newOAuthWorld(t, backend)) })
	}
}

func oauthProviderShape(t *testing.T, w oauthWorld) {
	// Nothing stored: [] and not null, the switches off.
	if got, raw := w.read(); got.EnableIntegration || !strings.Contains(raw, `"providers":[]`) {
		t.Fatalf("an empty store reads %s", raw)
	}

	// Create, with two openId providers.
	plan := oauthPlan("corp", "partner")
	body := plan.body(t)
	for _, fromTags := range []string{"name: corp", "availabletypes: []", "providers: []", "enableIntegration: true", "providerType: openId"} {
		if !strings.Contains(body, fromTags) {
			t.Fatalf("the provider's body has no %q: %s", fromTags, body)
		}
	}
	w.patch(body, http.StatusOK)
	w.matches(plan)

	// Applying the same plan again is a no-op.
	before, _ := w.read()
	w.patch(body, http.StatusOK)
	if after, _ := w.read(); !reflect.DeepEqual(before, after) {
		t.Fatalf("a repeat changed the read: %+v then %+v", before, after)
	}

	// An update that drops one provider leaves exactly one, and changing a
	// field changes only it.
	plan = oauthPlan("corp")
	plan.PersistUsers = false
	p := plan.OauthProvidersSettings["corp"]
	p.Enabled, p.ClientID = false, "corp-id-2"
	plan.OauthProvidersSettings["corp"] = p
	w.patch(plan.body(t), http.StatusOK)
	w.matches(plan)

	// An import reads what the update left, by the same call.
	w.matches(plan)

	// An update that omits the secret keeps the stored one.
	w.patch(strings.ReplaceAll(plan.body(t), "secret: "+oauthTestSecret, "secret: null"), http.StatusBadRequest)
	secretless := plan
	secretless.OauthProvidersSettings = map[string]OauthProviderSettings{}
	for k, v := range plan.OauthProvidersSettings {
		v.ClientSecret = ""
		secretless.OauthProvidersSettings[k] = v
	}
	w.patch(regexp.MustCompile(`(?m)^ +secret: ""\n`).ReplaceAllString(secretless.body(t), ""), http.StatusOK)
	w.matches(plan)
	if d, err := w.rt.Store.Configs().Get(t.Context(), configdoc.ConfigOAuth, "corp"); err != nil || d.Secrets["secret"] != oauthTestSecret {
		t.Fatalf("the omitted secret was not kept: %v %v", d.Secrets, err)
	}

	// The delete body: false switches and an empty provider mapping.
	del := OauthSettings{OauthProvidersSettings: map[string]OauthProviderSettings{}}
	w.patch(del.body(t), http.StatusOK)
	got, raw := w.read()
	if got.EnableIntegration || got.PersistUsers || len(got.Providers) != 0 || !strings.Contains(raw, `"providers":[]`) {
		t.Fatalf("after the delete body: %s", raw)
	}
}

// TestAccOAuthSettingsRefusals sends one bad block per rule to the running
// server's descriptor PATCH on both backends: each answers 400 and names the
// field in the descriptor's spelling, and the read is the one it was.
func TestAccOAuthSettingsRefusals(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { oauthRefusals(t, newOAuthWorld(t, backend)) })
	}
}

func oauthRefusals(t *testing.T, w oauthWorld) {
	good := oauthPlan("corp")
	w.patch(good.body(t), http.StatusOK)
	_, stored := w.read()

	block := func(f func(*OauthProviderSettings)) string {
		p := oauthProvider("bad")
		f(&p)
		s := oauthPlan()
		s.OauthProvidersSettings["bad"] = p
		return s.body(t)
	}
	const head = "security:\n  oauthSettings:\n"
	const prov = head + "    oauthProvidersSettings:\n      bad:\n"
	for name, tc := range map[string]struct{ doc, want string }{
		"unknown section field": {head + "    pkceEnabled: true\n", "security.oauthSettings: unknown field pkceEnabled"},
		"unknown provider key":  {prov + "        organization: acme\n", "bad: unknown field organization"},
		"section null":          {"security:\n  oauthSettings: null\n", "security.oauthSettings cannot be null"},
		"providers null":        {head + "    oauthProvidersSettings: null\n", "oauthProvidersSettings cannot be null"},
		"availabletypes set":    {head + "    availabletypes: [github]\n", "availabletypes is not applied"},
		"name differs":          {prov + "        name: other\n", "bad.name other does not match"},
		"basicUrl":              {prov + "        basicUrl: https://github.com\n", "basicUrl is not applied: token acquisition through GitHub basic authentication is not planned"},
		"type":                  {block(func(p *OauthProviderSettings) { p.Type = "Generic OpenID Connect" }), "bad.providerType must be one of github, openId, google, cloudfoundry"},
		"id":                    {block(func(p *OauthProviderSettings) { p.ClientID = "" }), "bad.id is required"},
		"secret":                {block(func(p *OauthProviderSettings) { p.ClientSecret = "" }), "bad.secret must not be empty"},
		"authUrl http":          {block(func(p *OauthProviderSettings) { p.AuthURL = "http://idp.example.com/auth" }), "bad.authUrl must be an https URL"},
		"tokenUrl relative":     {block(func(p *OauthProviderSettings) { p.TokenURL = "/token" }), "bad.tokenUrl must be an absolute https URL"},
		"apiUrl credentials":    {block(func(p *OauthProviderSettings) { p.APIURL = "https://u:p@idp.example.com" }), "bad.apiUrl must not carry credentials"},
		"google without domain": {block(func(p *OauthProviderSettings) { p.Type = "google" }), "bad.domain is required for a google provider"},
		"domain on openId": {
			regexp.MustCompile(`(?m)^( +)providerType: openId\n`).ReplaceAllString(
				block(func(*OauthProviderSettings) {}), "${1}providerType: openId\n${1}domain: example.com\n"),
			"bad.domain is only for a google provider",
		},
	} {
		t.Run(name, func(t *testing.T) {
			body := w.patch(tc.doc, http.StatusBadRequest)
			if !strings.Contains(body, tc.want) || strings.Contains(body, oauthTestSecret) {
				t.Fatalf("answer %s, want %q", body, tc.want)
			}
			if _, now := w.read(); now != stored {
				t.Fatalf("a refused block changed the read: %s then %s", stored, now)
			}
		})
	}

	// A refused section writes nothing, companion sections included.
	doc := "mailServer:\n  enabled: true\n  host: smtp.example.com\n  port: 25\n  from: ci@example.com\n" +
		block(func(p *OauthProviderSettings) { p.AuthURL = "http://x" })
	w.patch(doc, http.StatusBadRequest)
	if all, _ := w.rt.Store.Configs().List(t.Context(), configdoc.ConfigMailServer); len(all) != 0 {
		t.Fatal("the mail server was written beside a refused OAuth block")
	}
}

// TestAccOAuthSecretsSealed writes a fixture secret and finds it nowhere but
// the sealed secret: not the document, the read, a refusal, the XML export or
// the server's log. An update that omits the secret keeps it.
func TestAccOAuthSecretsSealed(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { oauthSecretsSealed(t, newLoggedOAuthWorld(t, backend)) })
	}
}

func oauthSecretsSealed(t *testing.T, w oauthWorld) {
	plan := oauthPlan("corp")
	body := w.patch(plan.body(t), http.StatusOK)
	d, err := w.rt.Store.Configs().Get(t.Context(), configdoc.ConfigOAuth, "corp")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(d.Document), oauthTestSecret) || d.Secrets["secret"] != oauthTestSecret {
		t.Fatalf("document %s, secrets %v", d.Document, d.Secrets)
	}
	refusal := w.patch(strings.Replace(plan.body(t), "https://idp.example.com/corp/auth", "http://idp.example.com/corp/auth", 1), http.StatusBadRequest)
	_, read := w.read()
	for what, text := range map[string]string{
		"the PATCH answer": body, "the read": read, "a refusal": refusal, "the XML export": w.get(descriptorPath),
	} {
		if strings.Contains(text, oauthTestSecret) {
			t.Errorf("%s carries the secret: %s", what, text)
		}
	}
	// Reading the settings logs nothing secret either, and the stored value
	// survives an update that leaves it out.
	w.patch("security:\n  oauthSettings:\n    oauthProvidersSettings:\n      corp:\n        id: renamed\n", http.StatusOK)
	if d, _ = w.rt.Store.Configs().Get(t.Context(), configdoc.ConfigOAuth, "corp"); d.Secrets["secret"] != oauthTestSecret {
		t.Fatal("an update without the secret lost it")
	}
	if log := w.log.String(); log == "" || strings.Contains(log, oauthTestSecret) {
		t.Fatalf("the server log (%d bytes) is empty or carries the secret", len(log))
	}
}
