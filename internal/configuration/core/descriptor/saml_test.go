package descriptor

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// samlCertificate is a self-signed certificate for idp.example; nothing
// verifies a signature with it.
const samlCertificate = `-----BEGIN CERTIFICATE-----
MIIBGjCBwaADAgECAgEBMAoGCCqGSM49BAMCMBYxFDASBgNVBAMTC2lkcC5leGFt
cGxlMCAXDTI2MDEwMTAwMDAwMFoYDzIxMjYwMTAxMDAwMDAwWjAWMRQwEgYDVQQD
EwtpZHAuZXhhbXBsZTBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABFz8+wbCMKgZ
GGEz/AOulXQKQANZQnzbWxpJ2d1dzbINpiZe9F8Mtu00atRNPcnobjsT50cmAWhK
TLqUkoLm19IwCgYIKoZIzj0EAwIDSAAwRQIhAKvtuib0Ph99ryzx2cnzqvwmSbwD
J0TXOPhiZ/XLR2MfAiA2/CnWt5bKHxX0TOnLR3JlpOkswoGcpL5lY1wo5bQW3g==
-----END CERTIFICATE-----
`

// samlBlock is a samlSettings block holding the five fields a new setting
// requires, with the given lines replacing or adding fields, and a line that
// names a field already there replacing it. Every override is one "name: value"
// line, without indentation.
func samlBlock(overrides ...string) string {
	fields := map[string]string{
		"loginUrl": "https://idp.example/sso", "logoutUrl": "https://idp.example/slo",
		"serviceProviderName": "https://sp.example/entity",
	}
	for _, o := range overrides {
		name, value, _ := strings.Cut(o, ": ")
		fields[name] = value
	}
	doc := "security:\n  samlSettings:\n"
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		doc += "    " + name + ": " + fields[name] + "\n"
	}
	if _, set := fields["certificate"]; !set {
		doc += "    certificate: |\n      " + strings.ReplaceAll(strings.TrimSpace(samlCertificate), "\n", "\n      ") + "\n"
	}
	return doc
}

func samlDeps(t *testing.T, st applyStore) Deps {
	t.Helper()
	d := depsOf(t, st)
	api := accesstest.Over(t, st).API()
	d.SAML = api.SAML
	d.LDAPGroups = api.LDAPGroups
	return d
}

func TestUnitSAMLParseMapsEveryField(t *testing.T) {
	p, err := Parse([]byte(`security:
  samlSettings:
    enableIntegration: false
    loginUrl: https://idp.example/sso
    logoutUrl: https://idp.example/slo
    certificate: cert
    serviceProviderName: sp
    noAutoUserCreation: true
    allowUserToAccessProfile: false
    useEncryptedAssertion: true
    autoRedirect: true
    syncGroups: true
    groupAttribute: groups
    emailAttribute: null
    nameIdAttribute: uid
    verifyAudienceRestriction: true
`), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.SAML) != 1 || p.SAML[0].Name != "Default" {
		t.Fatalf("parsed %+v", p.SAML)
	}
	c := p.SAML[0]
	var got []string
	for _, s := range []*string{
		c.LoginURL, c.LogoutURL, c.Certificate, c.ServiceProviderName, c.GroupAttribute, c.EmailAttribute, c.NameIDAttribute,
	} {
		got = append(got, *s)
	}
	for _, f := range []*bool{
		c.EnableIntegration, c.AutoUserCreation, c.AllowUserToAccessProfile, c.UseEncryptedAssertion,
		c.AutoRedirect, c.SyncGroups, c.VerifyAudienceRestriction,
	} {
		if *f {
			got = append(got, "true")
		} else {
			got = append(got, "false")
		}
	}
	// noAutoUserCreation: true is auto_user_creation false, and the null
	// emailAttribute clears the string.
	want := "https://idp.example/sso,https://idp.example/slo,cert,sp,groups,,uid,false,false,false,true,true,true,true"
	if strings.Join(got, ",") != want {
		t.Fatalf("mapped %s", strings.Join(got, ","))
	}
	for doc, message := range map[string]string{
		"security:\n  samlSettings: null\n":                           "security.samlSettings cannot be null",
		"security:\n  samlSettings: 3\n":                              "security.samlSettings must be a mapping",
		"security:\n  samlSettings: {bogus: 1}\n":                     "unknown field bogus",
		"security:\n  samlSettings: {ldapGroupSettings: [a]}\n":       "unknown field ldapGroupSettings",
		"security:\n  samlSettings: {enableIntegration: null}\n":      "security.samlSettings.enableIntegration cannot be null",
		"security:\n  samlSettings: {enableIntegration: 'yes'}\n":     "security.samlSettings.enableIntegration must be a boolean",
		"security:\n  samlSettings: {noAutoUserCreation: null}\n":     "security.samlSettings.noAutoUserCreation cannot be null",
		"security:\n  samlSettings: {loginUrl: 3}\n":                  "security.samlSettings.loginUrl must be a string",
		"security:\n  samlSettings: {verifyAudienceRestriction: 1}\n": "security.samlSettings.verifyAudienceRestriction must be a boolean",
	} {
		if _, err := Parse([]byte(doc), noEnv); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), message) {
			t.Errorf("%q: %v, want %q", doc, err, message)
		}
	}
}

func TestUnitSAMLApplyThroughAccess(t *testing.T) {
	db := inmem.New()
	ctx := context.Background()
	d := samlDeps(t, db)
	p, err := Parse([]byte(samlBlock()), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := Apply(ctx, d, p, now, true); err != nil || strings.Join(res.Created, ",") != "security.samlSettings" {
		t.Fatal("dry run", res, err)
	}
	if all, _ := db.Configs().List(ctx, configdoc.ConfigSAML); len(all) != 0 {
		t.Fatal("the dry run wrote")
	}
	if res, err := Apply(ctx, d, p, now, false); err != nil || strings.Join(res.Created, ",") != "security.samlSettings" {
		t.Fatal(res, err)
	}
	all, err := d.SAML.Settings(ctx)
	if err != nil || len(all) != 1 || all[0].Name != "Default" || all[0].Certificate != strings.TrimSpace(samlCertificate)+"\n" ||
		!all[0].AutoUserCreation || !all[0].EnableIntegration || !all[0].VerifyAudienceRestriction {
		t.Fatalf("the descriptor did not write the setting to access: %+v %v", all, err)
	}
	for _, step := range []struct{ extra, outcome string }{
		{"nameIdAttribute: uid", "updated"},
		{"nameIdAttribute: uid", "unchanged"},
	} {
		p, err := Parse([]byte(samlBlock(step.extra)), noEnv)
		if err != nil {
			t.Fatal(err)
		}
		res, err := Apply(ctx, d, p, now, false)
		lists := map[string][]string{"updated": res.Updated, "unchanged": res.Unchanged}
		if err != nil || strings.Join(lists[step.outcome], ",") != "security.samlSettings" {
			t.Fatal(step, res, err)
		}
	}
	// nameIdAttribute is applied, not accepted and ignored.
	if all, _ = d.SAML.Settings(ctx); all[0].NameIDAttribute != "uid" {
		t.Fatalf("nameIdAttribute was not applied: %+v", all[0])
	}
	// A later block keeps what it omits.
	p, err = Parse([]byte("security:\n  samlSettings:\n    autoRedirect: true\n"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(ctx, d, p, now, false); err != nil {
		t.Fatal(err)
	}
	if all, _ = d.SAML.Settings(ctx); !all[0].AutoRedirect || all[0].LoginURL != "https://idp.example/sso" {
		t.Fatalf("a partial block lost fields: %+v", all[0])
	}
	// One patch creates the LDAP group setting a SAML setting names, and the
	// plan sees it before it is stored.
	connection := "security:\n  ldapSettings:\n    corp:\n      ldapUrl: ldap://h\n      userDnPattern: uid={0}\n"
	d.LDAP = accesstest.Over(t, db).API().LDAP
	p, err = Parse([]byte(connection+"  ldapGroupSettings:\n    teams:\n      enabledLdap: corp\n      groupBaseDn: ou=g\n"+
		"      groupMemberAttribute: member\n      strategy: STATIC\n"+
		"  samlSettings:\n    syncGroups: true\n"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	// The YAML block cannot name group settings (it has no such field), so
	// the change that does is set on the parsed patch: it still plans and
	// applies, because the plan sees the group setting the same patch creates
	// and the apply runs after it.
	p.SAML[0].LDAPGroupSettings = &[]string{"teams"}
	if _, err := Apply(ctx, d, p, now, false); err != nil {
		t.Fatal(err)
	}
	if all, _ = d.SAML.Settings(ctx); len(all[0].LDAPGroupSettings) != 1 || all[0].LDAPGroupSettings[0] != "teams" {
		t.Fatalf("the setting does not name the group setting: %+v", all[0])
	}
}

// failingSAML plans every change and fails its write.
type failingSAML struct{ accessapi.SAMLSettings }

var errSAMLApply = errors.New("saml apply failure")

func (failingSAML) Plan(_ context.Context, changes []accessapi.SAMLChange, _ []string) ([]accessapi.SAMLResult, error) {
	return []accessapi.SAMLResult{{Name: changes[0].Name, Outcome: accessapi.SAMLCreated}}, nil
}

func (failingSAML) Apply(context.Context, []accessapi.SAMLChange) ([]accessapi.SAMLResult, error) {
	return nil, errSAMLApply
}

func TestUnitSAMLApplyFailuresWriteNothing(t *testing.T) {
	ctx := context.Background()
	db := inmem.New()
	d := samlDeps(t, db)
	valid, err := Parse([]byte(samlBlock()), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	// No SAML binding is an internal error, never a silent skip.
	if _, err := Apply(ctx, depsOf(t, db), valid, now, false); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("a descriptor with a SAML block and no binding", err)
	}
	noBinding := d
	noBinding.SAML = nil
	if err := applySAML(ctx, noBinding, valid); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("an apply with no binding", err)
	}
	// An invalid block fails the whole descriptor: the companion section is
	// not written either, and the message uses the descriptor's spelling.
	for block, message := range map[string]string{
		"certificate: not-a-cert":          "security.samlSettings: certificate must be one X.509 certificate",
		"loginUrl: ftp://idp.example":      "security.samlSettings: loginUrl must be an http",
		"verifyAudienceRestriction: false": "security.samlSettings: verifyAudienceRestriction cannot be disabled",
		"nameIdAttribute: ' '":             "security.samlSettings: nameIdAttribute must not be blank",
		"serviceProviderName: ''":          "security.samlSettings: serviceProviderName is required",
		"logoutUrl: ''":                    "security.samlSettings: logoutUrl is required",
		"emailAttribute: ' '":              "security.samlSettings: emailAttribute must not be blank",
		"groupAttribute: ' '":              "security.samlSettings: groupAttribute must not be blank",
		"autoRedirect: 'x'":                "autoRedirect must be a boolean",
	} {
		doc := "security:\n  anonAccessEnabled: true\n" + strings.TrimPrefix(samlBlock(block), "security:\n")
		p, err := Parse([]byte(doc), noEnv)
		if err == nil {
			_, err = Apply(ctx, d, p, now, false)
		}
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), message) {
			t.Errorf("%q: %v, want %q", block, err, message)
		}
	}
	if all, _ := db.Configs().List(ctx, configdoc.ConfigSAML); len(all) != 0 {
		t.Fatal("a refused descriptor stored a setting")
	}
	if on, err := d.AnonymousAccess.Enabled(ctx); err == nil && on {
		t.Fatal("a refused descriptor wrote its companion section")
	}
	// A bare block does not create a setting: the five fields are required.
	bare, err := Parse([]byte("security:\n  samlSettings: {}\n"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(ctx, d, bare, now, false); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "loginUrl is required") {
		t.Fatal("a bare block", err)
	}
	// A setting naming an LDAP group setting that exists nowhere is refused.
	missing, err := Parse([]byte(samlBlock()), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	missing.SAML[0].LDAPGroupSettings = &[]string{"nowhere"}
	if _, err := Apply(ctx, d, missing, now, false); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "ldap_group_settings names no LDAP group setting") {
		t.Fatal("an unknown LDAP group setting", err)
	}
	// A cleared group section removes names the SAML plan could rely on.
	cleared, err := Parse([]byte(samlBlock()+"  ldapGroupSettings: ~\n"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	cleared.SAML[0].LDAPGroupSettings = &[]string{"teams"}
	if _, err := Apply(ctx, d, cleared, now, false); !errors.Is(err, ErrInvalid) {
		t.Fatal("a group setting the patch clears", err)
	}
	// Store and write failures are not refusals.
	failing := faulty{Store: db, fail: "config get"}
	if _, err := Apply(ctx, samlDeps(t, failing), valid, now, false); !errors.Is(err, errBoom) || errors.Is(err, ErrInvalid) {
		t.Fatal("a store failure while planning", err)
	}
	if _, err := Apply(ctx, Deps{
		Tx: db, Repositories: depsOf(t, db).Repositories, Configs: db.Configs(), SAML: failingSAML{},
	}, valid, now, false); !errors.Is(err, errSAMLApply) {
		t.Fatal("a failed write", err)
	}
}

// TestUnitSAMLLeftOutOfExport pins 7.161.26's descriptor, whose SecurityType
// has no samlSettings: a setting the descriptor wrote lives in access and the
// XML export carries no element for it.
func TestUnitSAMLLeftOutOfExport(t *testing.T) {
	db := inmem.New()
	d := samlDeps(t, db)
	p, err := Parse([]byte(samlBlock()), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), d, p, now, false); err != nil {
		t.Fatal(err)
	}
	all, err := d.SAML.Settings(context.Background())
	if err != nil || len(all) != 1 {
		t.Fatal("the descriptor did not write the setting to access", all, err)
	}
	_, body := exportXML(t, d)
	for _, absent := range []string{"samlSetting", "idp.example", "BEGIN CERTIFICATE"} {
		if strings.Contains(body, absent) {
			t.Error("a SAML setting reached the XML", absent)
		}
	}
}
