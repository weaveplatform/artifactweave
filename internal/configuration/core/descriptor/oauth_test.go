package descriptor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

const oauthPrivate = "oauth-private-fixture"

func oauthDeps(t *testing.T, st applyStore) Deps {
	t.Helper()
	d := depsOf(t, st)
	d.OAuth = accesstest.Over(t, st).API().OAuth
	return d
}

// oauthBody is what yaml.v3 writes for the artifactory_oauth_settings
// resource's structs, field for field: the untagged Name, AvailableTypes and
// Providers fields appear under their lower-cased names.
const oauthBody = `security:
  oauthSettings:
    enableIntegration: true
    persistUsers: true
    allowUserToAccessProfile: false
    oauthProvidersSettings:
      corp:
        name: corp
        enabled: true
        providerType: openId
        id: corp-id
        secret: ${OAUTH_SECRET}
        apiUrl: https://idp.example.com/api
        authUrl: https://idp.example.com/auth
        tokenUrl: https://idp.example.com/token
      gone: null
      workspace:
        providerType: google
        id: g
        secret: s
        apiUrl: http://localhost/api
        authUrl: https://a.example.com
        tokenUrl: https://t.example.com
        domain: example.com
        enabled: false
    availabletypes: []
    providers: []
`

func TestUnitOAuthParseMapsEveryField(t *testing.T) {
	p, err := Parse([]byte(oauthBody), env(map[string]string{"OAUTH_SECRET": oauthPrivate}))
	if err != nil {
		t.Fatal(err)
	}
	c := p.OAuth
	if c == nil || *c.EnableIntegration != true || *c.PersistUsers != true || *c.AllowUserToAccessProfile != false || c.Providers == nil {
		t.Fatalf("parsed %+v", c)
	}
	ps := *c.Providers
	if len(ps) != 3 || ps["gone"] != nil {
		t.Fatalf("providers %+v", ps)
	}
	corp, ws := ps["corp"], ps["workspace"]
	got := []string{
		*corp.Type, *corp.ClientID, *corp.Secret, *corp.APIURL, *corp.AuthURL, *corp.TokenURL,
		*ws.Type, *ws.ClientID, *ws.Secret, *ws.APIURL, *ws.AuthURL, *ws.TokenURL, *ws.Domain,
	}
	want := "openId,corp-id," + oauthPrivate + ",https://idp.example.com/api,https://idp.example.com/auth,https://idp.example.com/token," +
		"google,g,s,http://localhost/api,https://a.example.com,https://t.example.com,example.com"
	if strings.Join(got, ",") != want || !*corp.Enabled || *ws.Enabled {
		t.Fatalf("mapped %s (corp enabled %v, workspace enabled %v)", strings.Join(got, ","), *corp.Enabled, *ws.Enabled)
	}
	// An empty section is a change that sets nothing.
	if p, err := Parse([]byte("security:\n  oauthSettings: {}\n"), noEnv); err != nil || p.OAuth == nil || p.OAuth.Providers != nil {
		t.Fatalf("empty section: %+v %v", p, err)
	}
}

// TestUnitOAuthParseRefusals covers the parse-level rules: the ones only the
// parser can apply, because it alone sees the mapping keys and the shapes.
func TestUnitOAuthParseRefusals(t *testing.T) {
	const head = "security:\n  oauthSettings:\n"
	const prov = head + "    oauthProvidersSettings:\n      corp:\n"
	for doc, want := range map[string]string{
		"security:\n  oauthSettings: {bogus: 1}\n":            "security.oauthSettings: unknown field bogus",
		"security:\n  oauthSettings: null\n":                  "security.oauthSettings cannot be null",
		"security:\n  oauthSettings: [1]\n":                   "security.oauthSettings must be a mapping",
		head + "    pkceEnabled: true\n":                      "unknown field pkceEnabled",
		head + "    dockerLogin: true\n":                      "unknown field dockerLogin",
		head + "    enableIntegration: null\n":                "security.oauthSettings.enableIntegration cannot be null",
		head + "    persistUsers: 'yes'\n":                    "security.oauthSettings.persistUsers must be a boolean",
		head + "    availabletypes: [github]\n":               "security.oauthSettings.availabletypes is not applied",
		head + "    providers: {a: 1}\n":                      "security.oauthSettings.providers is not applied",
		head + "    oauthProvidersSettings: null\n":           "security.oauthSettings.oauthProvidersSettings cannot be null",
		head + "    oauthProvidersSettings: [a]\n":            "oauthProvidersSettings must be a mapping of names",
		head + "    oauthProvidersSettings: {corp: 3}\n":      "oauthProvidersSettings.corp must be a mapping or null",
		prov + "        name: other\n":                        "oauthProvidersSettings.corp.name other does not match the provider's key corp",
		prov + "        name: ''\n":                           "oauthProvidersSettings.corp.name  does not match",
		prov + "        basicUrl: https://github.com/login\n": "oauthProvidersSettings.corp.basicUrl is not applied: token acquisition through GitHub basic authentication is not planned",
		prov + "        organization: acme\n":                 "oauthProvidersSettings.corp: unknown field organization",
		prov + "        enabled: null\n":                      "corp.enabled cannot be null",
		prov + "        id: 12\n":                             "corp.id must be a string",
		prov + "        secret: 4\n":                          "corp.secret must be a string",
	} {
		_, err := Parse([]byte(doc), noEnv)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", doc, err, want)
		}
	}
	// A null name is read as absent.
	if _, err := Parse([]byte(prov+"        name: null\n"), noEnv); err != nil {
		t.Fatal(err)
	}
}

func TestUnitOAuthApplyThroughAccess(t *testing.T) {
	db := inmem.New()
	ctx := context.Background()
	d := oauthDeps(t, db)
	p, err := Parse([]byte(oauthBody), env(map[string]string{"OAUTH_SECRET": oauthPrivate}))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := Apply(ctx, d, p, now, true); err != nil || strings.Join(res.Updated, ",") != "security.oauthSettings" {
		t.Fatal("dry run", res, err)
	}
	if all, _ := db.Configs().List(ctx, configdoc.ConfigOAuth); len(all) != 0 {
		t.Fatal("the dry run wrote")
	}
	if res, err := Apply(ctx, d, p, now, false); err != nil || strings.Join(res.Updated, ",") != "security.oauthSettings" {
		t.Fatal(res, err)
	}
	g, ps, err := d.OAuth.Settings(ctx)
	if err != nil || !g.EnableIntegration || len(ps) != 2 || ps[0].Name != "corp" || ps[1].Domain != "example.com" {
		t.Fatal("stored", g, ps, err)
	}
	d2, _ := db.Configs().Get(ctx, configdoc.ConfigOAuth, "corp")
	if d2.Secrets["secret"] != oauthPrivate || strings.Contains(string(d2.Document), oauthPrivate) {
		t.Fatalf("secret %v in %s", d2.Secrets, d2.Document)
	}
	// Applying it again is unchanged. A present set that names one provider
	// drops the other, and its omitted secret is kept.
	if res, err := Apply(ctx, d, p, now, false); err != nil || strings.Join(res.Unchanged, ",") != "security.oauthSettings" {
		t.Fatal("second apply", res, err)
	}
	only, _ := Parse([]byte("security:\n  oauthSettings:\n    oauthProvidersSettings:\n      corp:\n        id: renamed\n"), noEnv)
	if res, err := Apply(ctx, d, only, now, false); err != nil || len(res.Updated) != 1 {
		t.Fatal("update", res, err)
	}
	if _, ps, _ := d.OAuth.Settings(ctx); len(ps) != 1 || ps[0].ClientID != "renamed" {
		t.Fatal("set not whole", ps)
	}
	if d2, _ = db.Configs().Get(ctx, configdoc.ConfigOAuth, "corp"); d2.Secrets["secret"] != oauthPrivate {
		t.Fatal("the omitted secret was not kept")
	}
}

// TestUnitOAuthApplyFailuresWriteNothing pairs a refused OAuth block with a
// valid mailServer: neither is written, and the refusal names the field in
// the descriptor's spelling.
func TestUnitOAuthApplyFailuresWriteNothing(t *testing.T) {
	ctx := context.Background()
	db := inmem.New()
	d := oauthDeps(t, db)
	doc := `mailServer:
  enabled: true
  host: smtp.example.com
  port: 25
  from: ci@example.com
security:
  oauthSettings:
    enableIntegration: true
    oauthProvidersSettings:
      corp:
        providerType: openId
        id: corp
        secret: s
        apiUrl: https://a.example.com
        authUrl: http://insecure.example.com/auth
        tokenUrl: https://t.example.com
`
	p, err := Parse([]byte(doc), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Apply(ctx, d, p, now, false)
	if !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "security.oauthSettings.oauthProvidersSettings.corp.authUrl must be an https URL") {
		t.Fatal("the refusal", err)
	}
	for _, kind := range []configdoc.ConfigKind{configdoc.ConfigOAuth, configdoc.ConfigOAuthGeneral, configdoc.ConfigMailServer} {
		if all, _ := db.Configs().List(ctx, kind); len(all) != 0 {
			t.Fatalf("a refused descriptor wrote %s", kind)
		}
	}
	// A section-level refusal has no provider in its path.
	p, _ = Parse([]byte("security:\n  oauthSettings:\n    oauthProvidersSettings:\n      'a/b': {}\n"), noEnv)
	if _, err := Apply(
		ctx,
		d,
		p,
		now,
		false,
	); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "security.oauthSettings.oauthProvidersSettings.a/b.name must not contain /") {
		t.Fatal("provider path", err)
	}

	// A descriptor with the section and no binding, and a store that fails
	// while planning or writing, are server faults, not refusals.
	p, _ = Parse([]byte(oauthBody), env(map[string]string{"OAUTH_SECRET": oauthPrivate}))
	if _, err := Apply(ctx, depsOf(t, db), p, now, false); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("no OAuth binding", err)
	}
	failing := faulty{Store: db, fail: "config get"}
	if _, err := Apply(ctx, oauthDeps(t, failing), p, now, false); !errors.Is(err, errBoom) || errors.Is(err, ErrInvalid) {
		t.Fatal("a store failure while planning", err)
	}
	d.OAuth = failingOAuth{}
	if _, err := Apply(ctx, d, p, now, false); !errors.Is(err, errOAuthApply) {
		t.Fatal("a failed write", err)
	}
}

var errOAuthApply = errors.New("oauth apply failure")

// failingOAuth plans every change and fails its write.
type failingOAuth struct{ accessapi.OAuthSettings }

func (failingOAuth) Plan(context.Context, accessapi.OAuthChange) (accessapi.OAuthResult, error) {
	return accessapi.OAuthResult{}, nil
}

func (failingOAuth) Apply(context.Context, accessapi.OAuthChange) (accessapi.OAuthResult, error) {
	return accessapi.OAuthResult{}, errOAuthApply
}

// TestUnitOAuthLeftOutOfExport pins 7.161.26's SecurityType, whose propOrder
// has no oauthSettings: the settings the descriptor wrote live in access and
// the XML export carries no element for them.
func TestUnitOAuthLeftOutOfExport(t *testing.T) {
	db := inmem.New()
	d := oauthDeps(t, db)
	p, err := Parse([]byte(oauthBody), env(map[string]string{"OAUTH_SECRET": oauthPrivate}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), d, p, now, false); err != nil {
		t.Fatal(err)
	}
	if _, ps, err := d.OAuth.Settings(context.Background()); err != nil || len(ps) != 2 {
		t.Fatal("the descriptor did not write the providers to access", ps, err)
	}
	_, body := exportXML(t, d)
	for _, absent := range []string{"oauth", "OAuth", "corp-id", "idp.example.com", oauthPrivate} {
		if strings.Contains(body, absent) {
			t.Error("OAuth settings reached the XML", absent)
		}
	}
}
