package crowd

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

const private = "crowd-private-fixture"

func ptr[T any](v T) *T { return &v }

func newService(t *testing.T) (Service, configdoc.ConfigStore) {
	t.Helper()
	configs := platformmem.New(memtx.New()).Configs()
	return Service{Configs: configs, Now: func() time.Time { return time.Unix(1, 0) }}, configs
}

func valid() accessapi.CrowdChange {
	return accessapi.CrowdChange{
		ServerURL: ptr("https://crowd.example.com/crowd"), ApplicationName: ptr("aw"), Password: ptr(private),
	}
}

func TestUnitCrowdDefaultsBeforeAnyWrite(t *testing.T) {
	svc, _ := newService(t)
	got, err := svc.Get(t.Context())
	if err != nil || got != Defaults() || !got.AutoUserCreation || got.EnableIntegration || got.AllowUserToAccessProfile {
		t.Fatalf("defaults %+v %v", got, err)
	}
	snap, err := svc.Snapshot(t.Context())
	if err != nil || snap.Revision != "" || snap.Password != "" {
		t.Fatalf("snapshot before a write %+v %v", snap, err)
	}
}

func TestUnitCrowdPutKeepsPasswordAndDrawsRevisions(t *testing.T) {
	svc, configs := newService(t)
	ctx := t.Context()
	if _, err := svc.Put(ctx, valid()); err != nil {
		t.Fatal(err)
	}
	first, _ := svc.Snapshot(ctx)
	// Put replaces from the defaults; the omitted password is kept.
	cfg, err := svc.Put(ctx, accessapi.CrowdChange{ServerURL: ptr("http://c.example.com"), EnableIntegration: ptr(true)})
	if err != nil || cfg.ApplicationName != "" || !cfg.EnableIntegration {
		t.Fatalf("put %+v %v", cfg, err)
	}
	second, _ := svc.Snapshot(ctx)
	if second.Password != private || second.Revision == first.Revision || second.Revision == "" {
		t.Fatalf("snapshot %+v after %+v", second, first)
	}
	d, err := configs.Get(ctx, configdoc.ConfigCrowd, key)
	if err != nil || !d.Enabled || bytes.Contains(d.Document, []byte(private)) || d.Secrets[secretPassword] != private {
		t.Fatalf("stored %+v %v", d, err)
	}
}

func TestUnitCrowdRefusals(t *testing.T) {
	svc, _ := newService(t)
	for name, tc := range map[string]struct {
		ch    accessapi.CrowdChange
		field string
	}{
		"empty password": {accessapi.CrowdChange{Password: ptr("")}, FieldPassword},
		"ftp":            {accessapi.CrowdChange{ServerURL: ptr("ftp://h")}, FieldServerURL},
		"no host":        {accessapi.CrowdChange{ServerURL: ptr("https://")}, FieldServerURL},
		"unparsable":     {accessapi.CrowdChange{ServerURL: ptr("http://[::1")}, FieldServerURL},
		"userinfo":       {accessapi.CrowdChange{ServerURL: ptr("https://u:p@h")}, FieldServerURL},
		"query":          {accessapi.CrowdChange{ServerURL: ptr("https://h/?q=1")}, FieldServerURL},
		"empty query":    {accessapi.CrowdChange{ServerURL: ptr("https://h/?")}, FieldServerURL},
		"fragment":       {accessapi.CrowdChange{ServerURL: ptr("https://h/#f")}, FieldServerURL},
		"interval":       {accessapi.CrowdChange{SessionValidationInterval: ptr(int64(-1))}, FieldSessionValidationInterval},
		"cookie key":     {accessapi.CrowdChange{CustomCookieTokenKey: ptr("a b")}, FieldCustomCookieTokenKey},
		"cookie unicode": {accessapi.CrowdChange{CustomCookieTokenKey: ptr("é")}, FieldCustomCookieTokenKey},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.Put(t.Context(), tc.ch)
			var refused *accessapi.CrowdInvalid
			if !errors.As(err, &refused) || refused.Field != tc.field || !errors.Is(err, kernel.ErrInvalid) ||
				strings.Contains(err.Error(), private) {
				t.Fatalf("%v", err)
			}
			if out, err := svc.Plan(t.Context(), tc.ch); err == nil || out != accessapi.CrowdUnchanged {
				t.Fatalf("plan accepted %v", out)
			}
		})
	}
	if err := (&accessapi.CrowdInvalid{Reason: "is bad"}).Error(); err != "the Crowd settings is bad" {
		t.Fatal(err)
	}
	if _, err := svc.Get(t.Context()); err != nil {
		t.Fatal("a refused write stored something", err)
	}
}

func TestUnitCrowdPlanAndApplyOutcomes(t *testing.T) {
	svc, _ := newService(t)
	ctx := t.Context()
	out, err := svc.Plan(ctx, valid())
	if err != nil || out != accessapi.CrowdCreated {
		t.Fatal(out, err)
	}
	if _, err := svc.Get(ctx); err != nil || func() bool { s, _ := svc.Snapshot(ctx); return s.Revision != "" }() {
		t.Fatal("a plan wrote")
	}
	for _, step := range []struct {
		ch   accessapi.CrowdChange
		want accessapi.CrowdOutcome
	}{
		{valid(), accessapi.CrowdCreated},
		{valid(), accessapi.CrowdUnchanged},
		{accessapi.CrowdChange{}, accessapi.CrowdUnchanged},
		{accessapi.CrowdChange{ApplicationName: ptr("other")}, accessapi.CrowdUpdated},
		{accessapi.CrowdChange{Password: ptr("new")}, accessapi.CrowdUpdated},
		{accessapi.CrowdChange{AutoUserCreation: ptr(false)}, accessapi.CrowdUpdated},
	} {
		before, _ := svc.Snapshot(ctx)
		out, err := svc.Apply(ctx, step.ch)
		after, _ := svc.Snapshot(ctx)
		if err != nil || out != step.want {
			t.Fatalf("%+v: %v %v", step.ch, out, err)
		}
		if (out == accessapi.CrowdUnchanged) != (before.Revision == after.Revision) {
			t.Fatalf("%+v: revision %q -> %q", step.ch, before.Revision, after.Revision)
		}
	}
	got, _ := svc.Get(ctx)
	if got.ApplicationName != "other" || got.AutoUserCreation {
		t.Fatalf("applied %+v", got)
	}
}

func TestUnitCrowdStoreFailures(t *testing.T) {
	svc, configs := newService(t)
	ctx := t.Context()
	// A row under another key, or with a broken document, is a store fault.
	for _, d := range []configdoc.ConfigDocument{
		{Kind: configdoc.ConfigCrowd, Key: "other", Document: []byte(`{}`)},
	} {
		if err := configs.Put(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Get(ctx); err != nil {
		t.Fatal("only the default key is read", err)
	}
	if err := configs.Put(ctx, configdoc.ConfigDocument{Kind: configdoc.ConfigCrowd, Key: key, Document: []byte(`{`)}); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"get":   func() error { _, err := svc.Get(ctx); return err },
		"put":   func() error { _, err := svc.Put(ctx, valid()); return err },
		"plan":  func() error { _, err := svc.Plan(ctx, valid()); return err },
		"apply": func() error { _, err := svc.Apply(ctx, valid()); return err },
	} {
		if err := call(); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("%s over a broken document: %v", name, err)
		}
	}
	if _, err := decode(configdoc.ConfigDocument{Key: "x", Document: []byte(`{}`)}); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("a document under another key", err)
	}
	failing := Service{Configs: failingConfigs{configs}}
	if _, err := failing.Get(ctx); !errors.Is(err, errBoom) {
		t.Fatal("a read failure", err)
	}
	if err := (Service{Configs: failingConfigs{platformmem.New(memtx.New()).Configs()}}).write(ctx, Defaults(), ""); !errors.Is(err, errBoom) {
		t.Fatal("a write failure", err)
	}
	if _, err := (Service{Configs: platformmem.New(memtx.New()).Configs(), Random: iotest.ErrReader(errBoom)}).Put(ctx, valid()); !errors.Is(err, errBoom) {
		t.Fatal("a failing source of revisions", err)
	}
}

var errBoom = errors.New("boom")

type failingConfigs struct{ configdoc.ConfigStore }

func (failingConfigs) Get(context.Context, configdoc.ConfigKind, string) (configdoc.ConfigDocument, error) {
	return configdoc.ConfigDocument{}, errBoom
}

func (failingConfigs) Put(context.Context, configdoc.ConfigDocument) error { return errBoom }

func TestUnitCrowdMergeSetsEveryField(t *testing.T) {
	yes, n := ptr(true), ptr(int64(9))
	got := Merge(accessapi.CrowdConfig{}, accessapi.CrowdChange{
		EnableIntegration: yes, ServerURL: ptr("https://h"), ApplicationName: ptr("a"), SessionValidationInterval: n,
		UseDefaultProxy: yes, AutoUserCreation: yes, AllowUserToAccessProfile: yes, CustomCookieTokenKey: ptr("k"),
		DirectAuthentication: yes, OverrideAllGroupsUponLogin: yes,
	})
	want := accessapi.CrowdConfig{
		EnableIntegration: true, ServerURL: "https://h", ApplicationName: "a", SessionValidationInterval: 9,
		UseDefaultProxy: true, AutoUserCreation: true, AllowUserToAccessProfile: true, CustomCookieTokenKey: "k",
		DirectAuthentication: true, OverrideAllGroupsUponLogin: true,
	}
	if got != want {
		t.Fatalf("merged %+v", got)
	}
	svc, _ := newService(t)
	if cfg, err := svc.Put(t.Context(), accessapi.CrowdChange{CustomCookieTokenKey: ptr("crowd.token_key-1!#$%&'*+^_`|~")}); err != nil ||
		cfg.CustomCookieTokenKey == "" {
		t.Fatal("every token character is a cookie name character", err)
	}
}

// TestUnitCrowdRefSpelling pins the value scim.sign_in_provider takes for
// Crowd: research 45 SR-30 and the configuration reference print it, and an
// operator's configuration file holds it, so renaming the settings key would
// silently leave every provisioned user unable to sign in.
func TestUnitCrowdRefSpelling(t *testing.T) {
	if got := Ref.String(); got != "crowd:default" {
		t.Fatalf("crowd.Ref = %q, want crowd:default", got)
	}
}
