package saml

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

func ptr[T any](v T) *T { return &v }

// certificate returns a self-signed certificate as DER, valid from a year
// ago until a year ago plus a day when expired is set.
func certificate(t *testing.T, expired bool) []byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Now().Add(-365 * 24 * time.Hour)
	to := from.Add(48 * time.Hour)
	if !expired {
		to = time.Now().Add(365 * 24 * time.Hour)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "idp.example"}, NotBefore: from, NotAfter: to,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func pemOf(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func newService(t *testing.T, groups ...string) (Service, configdoc.ConfigStore) {
	t.Helper()
	db := memtx.New()
	configs := platformmem.New(db).Configs()
	return Service{
		Configs: configs, Tx: db, Guard: func(context.Context) error { return nil },
		Now: func() time.Time { return time.Unix(1, 0) },
		LDAPGroups: func(_ context.Context, name string) (bool, error) {
			for _, g := range groups {
				if g == name {
					return true, nil
				}
			}
			return false, nil
		},
	}, configs
}

// create is a change that holds the five fields a create requires.
func create(t *testing.T, name string) accessapi.SAMLChange {
	t.Helper()
	return accessapi.SAMLChange{
		Name: name, LoginURL: ptr("https://idp.example/sso"), LogoutURL: ptr("https://idp.example/slo"),
		Certificate: ptr(pemOf(certificate(t, false))), ServiceProviderName: ptr("https://sp.example/entity"),
	}
}

func TestUnitSAMLDefaults(t *testing.T) {
	svc, configs := newService(t)
	ch := create(t, "Default")
	got, err := svc.Create(t.Context(), ch)
	if err != nil {
		t.Fatal(err)
	}
	want := accessapi.SAMLSetting{
		Name: "Default", EnableIntegration: true, LoginURL: *ch.LoginURL, LogoutURL: *ch.LogoutURL,
		Certificate: *ch.Certificate, ServiceProviderName: *ch.ServiceProviderName,
		AutoUserCreation: true, AllowUserToAccessProfile: true, VerifyAudienceRestriction: true,
	}
	if got.Name != want.Name || got.EnableIntegration != want.EnableIntegration ||
		got.AutoUserCreation != want.AutoUserCreation || got.AllowUserToAccessProfile != want.AllowUserToAccessProfile ||
		got.VerifyAudienceRestriction != want.VerifyAudienceRestriction ||
		got.AutoRedirect || got.SyncGroups || got.UseEncryptedAssertion ||
		got.GroupAttribute != "" || got.EmailAttribute != "" || got.NameIDAttribute != "" ||
		got.LDAPGroupSettings != nil || got.Certificate != want.Certificate {
		t.Fatalf("created %+v, want %+v", got, want)
	}
	read, err := svc.Get(t.Context(), "Default")
	if err != nil || read.Certificate != *ch.Certificate {
		t.Fatalf("read %+v %v", read, err)
	}
	d, err := configs.Get(t.Context(), configdoc.ConfigSAML, "Default")
	if err != nil || !d.Enabled || len(d.Secrets) != 0 {
		t.Fatalf("stored %+v %v", d, err)
	}
}

func TestUnitSAMLValidate(t *testing.T) {
	der := certificate(t, false)
	good := pemOf(der)
	tests := []struct {
		name   string
		mutate func(*accessapi.SAMLChange)
		field  string
	}{
		{"PEM accepted", func(c *accessapi.SAMLChange) { c.Certificate = ptr(good) }, ""},
		{"PEM with whitespace accepted", func(c *accessapi.SAMLChange) { c.Certificate = ptr("\n" + good + "\n") }, ""},
		{"bare DER accepted", func(c *accessapi.SAMLChange) { c.Certificate = ptr(base64.StdEncoding.EncodeToString(der)) }, ""},
		{"wrapped DER accepted", func(c *accessapi.SAMLChange) {
			b := base64.StdEncoding.EncodeToString(der)
			c.Certificate = ptr(b[:40] + "\n" + b[40:])
		}, ""},
		{"expired accepted", func(c *accessapi.SAMLChange) { c.Certificate = ptr(pemOf(certificate(t, true))) }, ""},
		{"logout base URL accepted", func(c *accessapi.SAMLChange) { c.LogoutURL = ptr("{baseUrl}/ui/logout") }, ""},
		{"empty attribute accepted", func(c *accessapi.SAMLChange) { c.EmailAttribute = ptr("") }, ""},
		{"garbage certificate", func(c *accessapi.SAMLChange) { c.Certificate = ptr("not-a-cert") }, FieldCertificate},
		{"two certificates", func(c *accessapi.SAMLChange) { c.Certificate = ptr(good + good) }, FieldCertificate},
		{"wrong PEM type", func(c *accessapi.SAMLChange) {
			c.Certificate = ptr(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
		}, FieldCertificate},
		{"PEM of garbage", func(c *accessapi.SAMLChange) {
			c.Certificate = ptr(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")})))
		}, FieldCertificate},
		{"missing certificate", func(c *accessapi.SAMLChange) { c.Certificate = ptr("") }, FieldCertificate},
		{"missing login_url", func(c *accessapi.SAMLChange) { c.LoginURL = ptr("") }, FieldLoginURL},
		{"ftp login_url", func(c *accessapi.SAMLChange) { c.LoginURL = ptr("ftp://idp.example/sso") }, FieldLoginURL},
		{"login_url credentials", func(c *accessapi.SAMLChange) { c.LoginURL = ptr("https://u:p@idp.example/sso") }, FieldLoginURL},
		{"login_url without host", func(c *accessapi.SAMLChange) { c.LoginURL = ptr("https:///sso") }, FieldLoginURL},
		{"relative login_url", func(c *accessapi.SAMLChange) { c.LoginURL = ptr("/sso") }, FieldLoginURL},
		{"missing logout_url", func(c *accessapi.SAMLChange) { c.LogoutURL = ptr("") }, FieldLogoutURL},
		{"bad logout_url", func(c *accessapi.SAMLChange) { c.LogoutURL = ptr("javascript:alert(1)") }, FieldLogoutURL},
		{"missing service_provider_name", func(c *accessapi.SAMLChange) { c.ServiceProviderName = ptr("") }, FieldServiceProviderName},
		{"empty name", func(c *accessapi.SAMLChange) { c.Name = "" }, FieldName},
		{"slash in name", func(c *accessapi.SAMLChange) { c.Name = "a/b" }, FieldName},
		{"control character in name", func(c *accessapi.SAMLChange) { c.Name = "a\x00b" }, FieldName},
		{"blank email_attribute", func(c *accessapi.SAMLChange) { c.EmailAttribute = ptr(" ") }, FieldEmailAttribute},
		{"blank group_attribute", func(c *accessapi.SAMLChange) { c.GroupAttribute = ptr("\t") }, FieldGroupAttribute},
		{"blank name_id_attribute", func(c *accessapi.SAMLChange) { c.NameIDAttribute = ptr(" ") }, FieldNameIDAttribute},
		{"audience restriction off", func(c *accessapi.SAMLChange) { c.VerifyAudienceRestriction = ptr(false) }, FieldVerifyAudienceRestriction},
		{"missing LDAP group setting", func(c *accessapi.SAMLChange) { c.LDAPGroupSettings = &[]string{"nope"} }, FieldLDAPGroupSettings},
		{"existing LDAP group setting", func(c *accessapi.SAMLChange) { c.LDAPGroupSettings = &[]string{"teams"} }, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc, configs := newService(t, "teams")
			ch := create(t, "Default")
			tc.mutate(&ch)
			_, err := svc.Create(t.Context(), ch)
			docs, listErr := configs.List(t.Context(), configdoc.ConfigSAML)
			if listErr != nil {
				t.Fatal(listErr)
			}
			if tc.field == "" {
				if err != nil || len(docs) != 1 {
					t.Fatalf("refused: %v (%d stored)", err, len(docs))
				}
				return
			}
			var refused *accessapi.SAMLInvalid
			if !errors.As(err, &refused) || refused.Field != tc.field || !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("error %v, want a refusal of %s", err, tc.field)
			}
			if len(docs) != 0 {
				t.Fatal("a refused setting was stored")
			}
		})
	}
}

func TestUnitSAMLValidateWithoutLDAPLookup(t *testing.T) {
	svc, _ := newService(t)
	svc.LDAPGroups = nil
	ch := create(t, "Default")
	ch.LDAPGroupSettings = &[]string{"teams"}
	if _, err := svc.Create(t.Context(), ch); err == nil {
		t.Fatal("a group setting was accepted with nothing to look it up")
	}
	svc.LDAPGroups = func(context.Context, string) (bool, error) { return false, kernel.ErrStore }
	if _, err := svc.Create(t.Context(), ch); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a lookup failure was %v", err)
	}
}

func TestUnitSAMLLifecycle(t *testing.T) {
	svc, configs := newService(t, "teams")
	ctx := t.Context()
	first, err := svc.Create(ctx, create(t, "Default"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, create(t, "Default")); !errors.Is(err, ErrExists) || !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("duplicate create: %v", err)
	}
	if _, err := svc.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing: %v", err)
	}
	if _, err := svc.Replace(ctx, create(t, "missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replace missing: %v", err)
	}
	if err := svc.Delete(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
	if _, err := svc.Create(ctx, create(t, "Other")); err != nil {
		t.Fatal(err)
	}
	// A replace keeps every field it leaves out and sets LDAP group names.
	got, err := svc.Replace(ctx, accessapi.SAMLChange{
		Name: "Default", AutoRedirect: ptr(true), LDAPGroupSettings: &[]string{"teams"},
	})
	if err != nil || !got.AutoRedirect || got.Certificate != first.Certificate || len(got.LDAPGroupSettings) != 1 {
		t.Fatalf("replace %+v %v", got, err)
	}
	cleared, err := svc.Replace(ctx, accessapi.SAMLChange{Name: "Default", LDAPGroupSettings: &[]string{}})
	if err != nil || cleared.LDAPGroupSettings != nil {
		t.Fatalf("clearing the group settings gave %+v %v", cleared.LDAPGroupSettings, err)
	}
	if _, err := svc.Replace(ctx, accessapi.SAMLChange{Name: "Default", LoginURL: ptr("nope")}); err == nil {
		t.Fatal("an invalid replace was accepted")
	}
	list, err := svc.List(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "Default" || list[1].Name != "Other" || list[0].AutoRedirect != true {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := svc.Delete(ctx, "Default"); err != nil {
		t.Fatal(err)
	}
	if docs, _ := configs.List(ctx, configdoc.ConfigSAML); len(docs) != 1 {
		t.Fatal("delete left the document")
	}
	// This service has no Settings store, so the internal-password default
	// is not written; TestUnitSAMLInternalPasswordDefault covers it.
}

func TestUnitSAMLGeneral(t *testing.T) {
	svc, configs := newService(t)
	ctx := t.Context()
	g, err := svc.General(ctx)
	if err != nil || !g.Enable || g.CertificatePresent {
		t.Fatalf("default %+v %v", g, err)
	}
	if err := svc.SetGeneral(ctx, false); err != nil {
		t.Fatal(err)
	}
	if g, _ = svc.General(ctx); g.Enable {
		t.Fatal("the switch did not turn off")
	}
	d, err := configs.Get(ctx, configdoc.ConfigSAMLGeneral, generalKey)
	if err != nil || d.Enabled {
		t.Fatalf("stored %+v %v", d, err)
	}
	if err := configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigSAMLGeneral, Key: generalKey, Document: []byte("{"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.General(ctx); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a corrupt general document was %v", err)
	}
}

func TestUnitSAMLPlanAndApply(t *testing.T) {
	svc, configs := newService(t, "teams")
	ctx := t.Context()
	ch := create(t, "Default")
	ch.LDAPGroupSettings = &[]string{"pending"}
	// A group setting the same descriptor creates is not stored yet.
	if _, err := svc.Plan(ctx, []accessapi.SAMLChange{ch}, nil); err == nil {
		t.Fatal("an unknown group setting was planned")
	}
	results, err := svc.Plan(ctx, []accessapi.SAMLChange{ch}, []string{"pending"})
	if err != nil || len(results) != 1 || results[0].Outcome != accessapi.SAMLCreated {
		t.Fatalf("plan %+v %v", results, err)
	}
	if docs, _ := configs.List(ctx, configdoc.ConfigSAML); len(docs) != 0 {
		t.Fatal("a plan wrote")
	}
	var refused *accessapi.SAMLInvalid
	if _, err := svc.Plan(ctx, []accessapi.SAMLChange{{Name: "Default"}}, nil); !errors.As(err, &refused) ||
		refused.Name != "Default" || refused.Field != FieldLoginURL {
		t.Fatalf("a bare new setting: %v", err)
	}
	ch.LDAPGroupSettings = &[]string{"teams"}
	if results, err = svc.Apply(ctx, []accessapi.SAMLChange{ch}); err != nil || results[0].Outcome != accessapi.SAMLCreated {
		t.Fatalf("apply %+v %v", results, err)
	}
	d, _ := configs.Get(ctx, configdoc.ConfigSAML, "Default")
	// Applying it again, even a change that sets what is already stored,
	// writes nothing and keeps the revision.
	again := accessapi.SAMLChange{Name: "Default", AutoUserCreation: ptr(true), LDAPGroupSettings: &[]string{"teams"}}
	if results, err = svc.Apply(ctx, []accessapi.SAMLChange{ch, again}); err != nil ||
		results[0].Outcome != accessapi.SAMLUnchanged || results[1].Outcome != accessapi.SAMLUnchanged {
		t.Fatalf("second apply %+v %v", results, err)
	}
	if after, _ := configs.Get(ctx, configdoc.ConfigSAML, "Default"); string(after.Document) != string(d.Document) {
		t.Fatal("an unchanged apply rewrote the document")
	}
	if results, err = svc.Apply(ctx, []accessapi.SAMLChange{{Name: "Default", SyncGroups: ptr(true)}}); err != nil ||
		results[0].Outcome != accessapi.SAMLUpdated {
		t.Fatalf("update %+v %v", results, err)
	}
	if after, _ := configs.Get(ctx, configdoc.ConfigSAML, "Default"); string(after.Document) == string(d.Document) {
		t.Fatal("an update kept the revision")
	}
	// A refusal anywhere writes nothing of the batch.
	before, _ := configs.Get(ctx, configdoc.ConfigSAML, "Default")
	if _, err = svc.Apply(ctx, []accessapi.SAMLChange{
		{Name: "Default", AutoRedirect: ptr(true)}, {Name: "Second"},
	}); err == nil {
		t.Fatal("an invalid batch applied")
	}
	if after, _ := configs.Get(ctx, configdoc.ConfigSAML, "Default"); string(after.Document) != string(before.Document) {
		t.Fatal("a refused batch wrote its first change")
	}
}

func TestUnitSAMLSnapshot(t *testing.T) {
	svc, _ := newService(t)
	ctx := t.Context()
	empty, err := svc.Snapshot(ctx)
	if err != nil || !empty.General.Enable || len(empty.Settings) != 0 {
		t.Fatalf("empty %+v %v", empty, err)
	}
	if _, err := svc.Create(ctx, create(t, "Default")); err != nil {
		t.Fatal(err)
	}
	one, err := svc.Snapshot(ctx)
	if err != nil || one.Revision == empty.Revision || len(one.Settings) != 1 || one.Settings[0].Revision == "" {
		t.Fatalf("one %+v %v", one, err)
	}
	if got, ok := one.Setting("Default"); !ok || got.Name != "Default" {
		t.Fatal("Setting did not find the setting")
	}
	if _, ok := one.Setting("missing"); ok {
		t.Fatal("Setting found a missing setting")
	}
	if err := svc.SetGeneral(ctx, false); err != nil {
		t.Fatal(err)
	}
	off, err := svc.Snapshot(ctx)
	if err != nil || off.General.Enable || off.Revision == one.Revision {
		t.Fatalf("the general switch did not change the revision: %+v %v", off, err)
	}
	if _, err := svc.Replace(ctx, accessapi.SAMLChange{Name: "Default", AutoRedirect: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if changed, _ := svc.Snapshot(ctx); changed.Revision == off.Revision {
		t.Fatal("a write kept the snapshot revision")
	}
	guardErr := errors.New("guard")
	svc.Guard = func(context.Context) error { return guardErr }
	if _, err := svc.Snapshot(ctx); !errors.Is(err, guardErr) {
		t.Fatalf("a refused guard gave %v", err)
	}
	svc.Tx = nil
	if _, err := svc.Snapshot(ctx); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a snapshot with no transaction gave %v", err)
	}
}

type failingStore struct {
	configdoc.ConfigStore
	get, put, list, del error
}

func (f failingStore) Get(ctx context.Context, k configdoc.ConfigKind, key string) (configdoc.ConfigDocument, error) {
	if f.get != nil {
		return configdoc.ConfigDocument{}, f.get
	}
	return f.ConfigStore.Get(ctx, k, key)
}

func (f failingStore) Put(ctx context.Context, d configdoc.ConfigDocument) error {
	if f.put != nil {
		return f.put
	}
	return f.ConfigStore.Put(ctx, d)
}

func (f failingStore) List(ctx context.Context, k configdoc.ConfigKind) ([]configdoc.ConfigDocument, error) {
	if f.list != nil {
		return nil, f.list
	}
	return f.ConfigStore.List(ctx, k)
}

func (f failingStore) Delete(ctx context.Context, k configdoc.ConfigKind, key string) error {
	if f.del != nil {
		return f.del
	}
	return f.ConfigStore.Delete(ctx, k, key)
}

func TestUnitSAMLStoreFailures(t *testing.T) {
	svc, configs := newService(t)
	ctx := t.Context()
	boom := errors.New("boom")
	for name, store := range map[string]failingStore{
		"get": {ConfigStore: configs, get: boom}, "put": {ConfigStore: configs, put: boom},
		"list": {ConfigStore: configs, list: boom}, "delete": {ConfigStore: configs, del: boom},
	} {
		t.Run(name, func(t *testing.T) {
			s := svc
			s.Configs = store
			errs := []error{}
			_, err := s.Create(ctx, create(t, "Default"))
			errs = append(errs, err)
			_, err = s.List(ctx)
			errs = append(errs, err)
			_, err = s.Get(ctx, "Default")
			errs = append(errs, err)
			errs = append(errs, s.Delete(ctx, "Default"), s.SetGeneral(ctx, true))
			_, err = s.General(ctx)
			errs = append(errs, err)
			_, err = s.Plan(ctx, []accessapi.SAMLChange{create(t, "Default")}, nil)
			errs = append(errs, err)
			if !slicesAnyIs(errs, boom) {
				t.Fatalf("the store failure %q was swallowed: %v", name, errs)
			}
		})
	}
}

func slicesAnyIs(errs []error, target error) bool {
	for _, err := range errs {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func TestUnitSAMLCorruptDocuments(t *testing.T) {
	svc, configs := newService(t)
	ctx := t.Context()
	for name, doc := range map[string]string{"bad json": "{", "wrong name": `{"name":"other"}`} {
		if err := configs.Put(ctx, configdoc.ConfigDocument{
			Kind: configdoc.ConfigSAML, Key: "Default", Document: []byte(doc),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Get(ctx, "Default"); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("%s: get gave %v", name, err)
		}
		if _, err := svc.List(ctx); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("%s: list gave %v", name, err)
		}
	}
}

func TestUnitSAMLRevisionFailure(t *testing.T) {
	svc, _ := newService(t)
	svc.Random = strings.NewReader("short")
	if _, err := svc.Create(t.Context(), create(t, "Default")); err == nil {
		t.Fatal("a failed random source stored a setting")
	}
	if err := svc.SetGeneral(t.Context(), true); err == nil {
		t.Fatal("a failed random source stored the general settings")
	}
}
