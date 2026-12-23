package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

const secret = "client-private-fixture"

func ptr[T any](v T) *T { return &v }

func newService(t *testing.T) (Service, configdoc.ConfigStore) {
	t.Helper()
	db := memtx.New()
	configs := platformmem.New(db).Configs()
	return Service{
		Configs: configs, Tx: db, Guard: func(context.Context) error { return nil },
		Now: func() time.Time { return time.Unix(1, 0) },
	}, configs
}

// openID is a complete openId provider change.
func openID(id string) *accessapi.OAuthProviderChange {
	return &accessapi.OAuthProviderChange{
		Type: ptr(TypeOpenID), ClientID: ptr(id), Secret: ptr(secret),
		APIURL: ptr("https://idp.example.com/api"), AuthURL: ptr("https://idp.example.com/auth"),
		TokenURL: ptr("https://idp.example.com/token"),
	}
}

func set(ps map[string]*accessapi.OAuthProviderChange) accessapi.OAuthChange {
	return accessapi.OAuthChange{Providers: &ps}
}

func apply(t *testing.T, s Service, ch accessapi.OAuthChange) accessapi.OAuthResult {
	t.Helper()
	res, err := s.Apply(t.Context(), ch)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestUnitOAuthApplyPlanAndWholeSet(t *testing.T) {
	s, configs := newService(t)
	ctx := t.Context()
	ch := set(map[string]*accessapi.OAuthProviderChange{"a": openID("ida"), "b": openID("idb")})
	ch.EnableIntegration = ptr(true)

	planRes, err := s.Plan(ctx, ch)
	if err != nil {
		t.Fatal(err)
	}
	if all, _ := configs.List(ctx, configdoc.ConfigOAuth); len(all) != 0 {
		t.Fatal("Plan wrote")
	}
	res := apply(t, s, ch)
	if fmt.Sprint(planRes) != fmt.Sprint(res) || res.General != accessapi.OAuthCreated ||
		res.Providers["a"] != accessapi.OAuthCreated || res.Providers["b"] != accessapi.OAuthCreated {
		t.Fatalf("plan %v, apply %v", planRes, res)
	}
	general, providers, err := s.Settings(ctx)
	if err != nil || !general.EnableIntegration || len(providers) != 2 || providers[0].Name != "a" ||
		!providers[0].Enabled || providers[1].ClientID != "idb" {
		t.Fatalf("settings %+v %+v %v", general, providers, err)
	}

	// The same descriptor again writes nothing and keeps every revision.
	before, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again := apply(t, s, ch)
	after, _ := s.Snapshot(ctx)
	if again.General != accessapi.OAuthUnchanged || again.Providers["a"] != accessapi.OAuthUnchanged || after.Revision != before.Revision {
		t.Fatalf("second apply %v, revisions %q %q", again, before.Revision, after.Revision)
	}

	// An update that omits the secret keeps it, and a present set drops the
	// provider it leaves out.
	drop := set(map[string]*accessapi.OAuthProviderChange{"a": {Enabled: ptr(false)}})
	res = apply(t, s, drop)
	if res.Providers["a"] != accessapi.OAuthUpdated || res.Providers["b"] != accessapi.OAuthDeleted {
		t.Fatalf("drop %v", res)
	}
	snap, _ := s.Snapshot(ctx)
	a, ok := snap.Provider("a")
	if !ok || len(snap.Providers) != 1 || a.Secret.Reveal() != secret || a.Enabled || a.Revision == "" {
		t.Fatalf("snapshot %+v", snap)
	}
	if snap.Revision == after.Revision {
		t.Fatal("the set's revision did not change")
	}

	// {} deletes every provider, a nil Providers touches none, and a null
	// entry that names nothing is not an outcome.
	if res := apply(t, s, accessapi.OAuthChange{PersistUsers: ptr(true)}); res.General != accessapi.OAuthUpdated || len(res.Providers) != 0 {
		t.Fatalf("switch only %v", res)
	}
	if _, p, _ := s.Settings(ctx); len(p) != 1 {
		t.Fatal("a change without providers touched them")
	}
	res = apply(t, s, set(map[string]*accessapi.OAuthProviderChange{"ghost": nil}))
	if res.Providers["a"] != accessapi.OAuthDeleted || len(res.Providers) != 1 {
		t.Fatalf("null entry %v", res)
	}
	if res = apply(t, s, set(map[string]*accessapi.OAuthProviderChange{})); len(res.Providers) != 0 {
		t.Fatalf("empty set on an empty store %v", res)
	}
	apply(t, s, set(map[string]*accessapi.OAuthProviderChange{"a": openID("ida")}))
	if res = apply(t, s, set(map[string]*accessapi.OAuthProviderChange{"a": nil})); res.Providers["a"] != accessapi.OAuthDeleted {
		t.Fatalf("null delete %v", res)
	}
	// The delete body artifactory_oauth_settings sends.
	res = apply(t, s, accessapi.OAuthChange{
		EnableIntegration: ptr(false), PersistUsers: ptr(false), AllowUserToAccessProfile: ptr(false),
		Providers: &map[string]*accessapi.OAuthProviderChange{},
	})
	if g, p, _ := s.Settings(ctx); g != (accessapi.OAuthGeneral{}) || len(p) != 0 || res.General != accessapi.OAuthUpdated {
		t.Fatalf("delete body left %+v %+v", g, p)
	}
}

func TestUnitOAuthSnapshot(t *testing.T) {
	s, _ := newService(t)
	ctx := t.Context()
	empty, err := s.Snapshot(ctx)
	if err != nil || len(empty.Providers) != 0 || empty.General.Revision != "" {
		t.Fatalf("empty snapshot %+v %v", empty, err)
	}
	apply(t, s, set(map[string]*accessapi.OAuthProviderChange{"a": openID("ida")}))
	one, _ := s.Snapshot(ctx)
	apply(t, s, set(map[string]*accessapi.OAuthProviderChange{"a": {ClientID: ptr("other")}}))
	two, _ := s.Snapshot(ctx)
	apply(t, s, accessapi.OAuthChange{EnableIntegration: ptr(true)})
	three, _ := s.Snapshot(ctx)
	revs := map[string]bool{empty.Revision: true, one.Revision: true, two.Revision: true, three.Revision: true}
	if len(revs) != 4 {
		t.Fatalf("a write left the snapshot revision as it was: %v", revs)
	}
	if one.Providers[0].Revision == two.Providers[0].Revision || one.General.Revision != two.General.Revision ||
		three.General.Revision == two.General.Revision || !three.General.EnableIntegration {
		t.Fatalf("revisions: %+v %+v %+v", one, two, three)
	}
	if two.Providers[0].Secret.Reveal() != secret || two.Providers[0].ClientID != "other" {
		t.Fatalf("snapshot %+v", two)
	}
	if _, ok := two.Provider("nope"); ok {
		t.Fatal("found a provider that is not stored")
	}

	// A snapshot reads inside a transaction and refuses a service without
	// one; a guard that refuses refuses the snapshot.
	if _, err := (Service{Configs: s.Configs}).Snapshot(ctx); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("snapshot without Tx and Guard", err)
	}
	refusing := s
	refusing.Guard = func(context.Context) error { return kernel.ErrForbidden }
	if _, err := refusing.Snapshot(ctx); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatal("guard refusal", err)
	}
}

func TestUnitOAuthSecretIsSealedAndRedacted(t *testing.T) {
	s, configs := newService(t)
	ctx := t.Context()
	apply(t, s, set(map[string]*accessapi.OAuthProviderChange{"a": openID("ida")}))
	d, err := configs.Get(ctx, configdoc.ConfigOAuth, "a")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(d.Document, []byte(secret)) || strings.Contains(string(d.Document), `"secret"`) || d.Secrets[secretName] != secret {
		t.Fatalf("document %s, secrets %v", d.Document, d.Secrets)
	}
	snap, _ := s.Snapshot(ctx)
	p := snap.Providers[0]
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("snapshot", "provider", p, "secret", p.Secret)
	js, _ := json.Marshal(p)
	text, _ := p.Secret.MarshalText()
	for name, out := range map[string]string{
		"%v": fmt.Sprintf("%v", p), "%+v": fmt.Sprintf("%+v", p), "%#v": fmt.Sprintf("%#v", p),
		"%s": fmt.Sprintf("%s", p.Secret), "slog": log.String(), "json": string(js), "text": string(text),
	} {
		if strings.Contains(out, secret) {
			t.Errorf("%s printed the secret: %s", name, out)
		}
	}
	if !strings.Contains(string(js), "[redacted]") || SecretOf("").IsZero() == false {
		t.Fatalf("json %s", js)
	}
	if p.Secret.IsZero() || SecretOf(secret).Reveal() != secret {
		t.Fatal("Reveal or IsZero")
	}
}

func TestUnitOAuthStoreFailures(t *testing.T) {
	s, configs := newService(t)
	ctx := t.Context()
	bad := func(kind configdoc.ConfigKind, key, doc string) {
		t.Helper()
		if err := configs.Put(ctx, configdoc.ConfigDocument{Kind: kind, Key: key, Document: []byte(doc)}); err != nil {
			t.Fatal(err)
		}
	}
	bad(configdoc.ConfigOAuthGeneral, generalKey, `{`)
	if _, _, err := s.Settings(ctx); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("corrupt switches", err)
	}
	bad(configdoc.ConfigOAuthGeneral, generalKey, `{}`)
	bad(configdoc.ConfigOAuth, "a", `{`)
	if _, _, err := s.Settings(ctx); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("corrupt provider", err)
	}
	bad(configdoc.ConfigOAuth, "a", `{"name":"b"}`)
	if _, err := s.Plan(ctx, set(map[string]*accessapi.OAuthProviderChange{})); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("a document that names another provider", err)
	}
	if _, err := s.Snapshot(ctx); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("snapshot over a corrupt provider", err)
	}
	failing := Service{Configs: failingConfigs{configs}, Random: strings.NewReader("")}
	if _, _, err := failing.Settings(ctx); err == nil {
		t.Fatal("a failing store")
	}
	if _, err := failing.Plan(ctx, accessapi.OAuthChange{}); err == nil {
		t.Fatal("a failing store in plan")
	}
	empty, _ := newService(t)
	empty.Random = strings.NewReader("")
	if _, err := empty.Apply(ctx, accessapi.OAuthChange{PersistUsers: ptr(true)}); err == nil {
		t.Fatal("revision draw")
	}
	if _, err := empty.Apply(ctx, set(map[string]*accessapi.OAuthProviderChange{"a": openID("x")})); err == nil {
		t.Fatal("provider revision draw")
	}
}

// failingConfigs fails every read.
type failingConfigs struct{ configdoc.ConfigStore }

func (failingConfigs) Get(context.Context, configdoc.ConfigKind, string) (configdoc.ConfigDocument, error) {
	return configdoc.ConfigDocument{}, errors.New("disk on fire")
}

func (failingConfigs) List(context.Context, configdoc.ConfigKind) ([]configdoc.ConfigDocument, error) {
	return nil, errors.New("disk on fire")
}

// TestUnitOAuthLoginInternalPasswordDefault holds the write that leaves a
// provider signing in to JFrog's "Enabling OAuth disables internal password
// authentication by default": a never-written switch goes off, an
// administrator's value stays, and with no native login (SignIn false) or
// nothing enabled nothing is written.
func TestUnitOAuthLoginInternalPasswordDefault(t *testing.T) {
	enabled := func() accessapi.OAuthChange {
		ch := set(map[string]*accessapi.OAuthProviderChange{"corp": openID("id")})
		ch.EnableIntegration = ptr(true)
		return ch
	}
	newSwitched := func(t *testing.T, signIn bool) (Service, settings.SettingsStore) {
		t.Helper()
		db := memtx.New()
		mem := platformmem.New(db)
		return Service{
			Configs: mem.Configs(), Tx: db, Guard: func(context.Context) error { return nil },
			InternalPasswords: mem.Settings(), SignIn: signIn,
		}, mem.Settings()
	}
	read := func(t *testing.T, st settings.SettingsStore) (bool, error) {
		t.Helper()
		var on bool
		err := st.Get(t.Context(), settings.SettingBasicAuthEnabled, &on)
		return on, err
	}
	t.Run("never-written-goes-off", func(t *testing.T) {
		s, st := newSwitched(t, true)
		apply(t, s, enabled())
		if on, err := read(t, st); err != nil || on {
			t.Fatalf("switch %v, %v", on, err)
		}
	})
	t.Run("administrator-value-kept", func(t *testing.T) {
		s, st := newSwitched(t, true)
		if err := st.Put(t.Context(), settings.SettingBasicAuthEnabled, true); err != nil {
			t.Fatal(err)
		}
		apply(t, s, enabled())
		if on, err := read(t, st); err != nil || !on {
			t.Fatalf("switch %v, %v", on, err)
		}
	})
	for name, c := range map[string]struct {
		signIn bool
		ch     func() accessapi.OAuthChange
	}{
		"no-native-login": {false, enabled},
		"integration-off": {true, func() accessapi.OAuthChange {
			return set(map[string]*accessapi.OAuthProviderChange{"corp": openID("id")})
		}},
		"provider-disabled":  {true, func() accessapi.OAuthChange { ch := enabled(); (*ch.Providers)["corp"].Enabled = ptr(false); return ch }},
		"switches-only-none": {true, func() accessapi.OAuthChange { return accessapi.OAuthChange{EnableIntegration: ptr(true)} }},
	} {
		t.Run(name, func(t *testing.T) {
			s, st := newSwitched(t, c.signIn)
			apply(t, s, c.ch())
			if on, err := read(t, st); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("switch written: %v %v", on, err)
			}
		})
	}
	t.Run("unchanged-writes-nothing", func(t *testing.T) {
		s, st := newSwitched(t, false)
		apply(t, s, enabled())
		s.SignIn = true
		// Nothing changes, so no write runs and nothing is defaulted.
		apply(t, s, enabled())
		if _, err := read(t, st); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("an unchanged apply wrote the switch: %v", err)
		}
	})
	if SignsIn(accessapi.OAuthGeneral{EnableIntegration: true}, accessapi.OAuthProvider{Enabled: true}, false) {
		t.Fatal("signs in without native login")
	}
}
