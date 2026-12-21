package federated

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitRegistryRunTimeProviders: providers resolve at run time (ruling
// R17). One added after the registry, Logins and the authenticator were
// built counts at once, at the authenticator's force-on site and as the
// ldap.Service.ExternalEnabled function, and can publish; one removed
// stops counting and ends its principals.
func TestUnitRegistryRunTimeProviders(t *testing.T) {
	t.Run("added_after_construction", func(t *testing.T) {
		w := newWorld(t)
		ctx := t.Context()
		w.addUser(t, model.User{Name: "admin", Admin: true}, "pw")
		if on, err := w.logins.Enabled(ctx); err != nil || on {
			t.Fatalf("Enabled with no provider = %v, %v", on, err)
		}
		if _, err := w.pub.Publish(ctx, assertion("alice")); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("Publish with no provider = %v", err)
		}
		w.src.put(provider())
		if on, err := w.pub.Enabled(ctx); err != nil || !on {
			t.Fatalf("Enabled after the add = %v, %v", on, err)
		}
		var externalEnabled func(context.Context) (bool, error) = w.logins.Enabled
		if on, err := externalEnabled(ctx); err != nil || !on {
			t.Fatalf("ExternalEnabled after the add = %v, %v", on, err)
		}
		w.switchOff(t)
		if _, err := w.auth.Basic(ctx, "admin", "pw"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("an internal password under an enabled provider: %v", err)
		}
		if w.switchOn(t) {
			t.Fatal("the authenticator wrote the switch on under an enabled provider")
		}
		p, err := w.pub.Publish(ctx, assertion("alice"))
		if err != nil || p.Name != "alice" || p.Realm != model.RealmSAML {
			t.Fatalf("Publish = %+v, %v", p, err)
		}
		if u, ok := w.user(t, "alice"); !ok || u.Realm != model.RealmSAML {
			t.Fatalf("stored %+v", u)
		}
	})
	t.Run("removed_after_construction", func(t *testing.T) {
		w := newWorld(t)
		ctx := t.Context()
		w.addUser(t, model.User{Name: "admin", Admin: true}, "pw")
		w.src.put(provider())
		p, err := w.pub.Publish(ctx, assertion("alice"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.auth.Current(ctx, p, w.db.Tokens()); err != nil {
			t.Fatalf("Current while the provider exists: %v", err)
		}
		w.src.put()
		if on, err := w.logins.Enabled(ctx); err != nil || on {
			t.Fatalf("Enabled after the removal = %v, %v", on, err)
		}
		w.switchOff(t)
		if got, err := w.auth.Basic(ctx, "admin", "pw"); err != nil || got.Name != "admin" {
			t.Fatalf("Basic after the removal = %+v, %v", got, err)
		}
		if !w.switchOn(t) {
			t.Fatal("the switch stayed off with no provider")
		}
		if _, err := w.auth.Current(ctx, p, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("Current after the removal: %v", err)
		}
		if _, err := w.pub.Publish(ctx, assertion("alice")); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("Publish after the removal: %v", err)
		}
	})
	for _, c := range []struct {
		name  string
		spoil func(w world)
	}{
		{"duplicate_ref", func(w world) { w.src.put(provider(), provider()) }},
		{"source_error", func(w world) { w.src.put(provider()); w.src.fail(errRead) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			ctx := t.Context()
			w.addUser(t, model.User{Name: "admin", Admin: true}, "pw")
			c.spoil(w)
			if on, err := w.logins.Enabled(ctx); err == nil || on {
				t.Fatalf("Enabled = %v, %v; want a failed read", on, err)
			}
			w.switchOff(t)
			if _, err := w.auth.Basic(ctx, "admin", "pw"); !errors.Is(err, authn.ErrBasicAuthDisabled) {
				t.Fatalf("Basic = %v", err)
			}
			if w.switchOn(t) {
				t.Fatal("a failed read wrote the switch")
			}
			_, err := w.pub.Publish(ctx, assertion("alice"))
			if c.name == "duplicate_ref" && !errors.Is(err, kernel.ErrBadCredentials) {
				t.Fatalf("Publish under two same-named providers = %v", err)
			}
			if c.name == "source_error" && (err == nil || errors.Is(err, kernel.ErrBadCredentials)) {
				t.Fatalf("Publish under a failing source = %v", err)
			}
			if _, ok := w.user(t, "alice"); ok {
				t.Fatal("a user was stored")
			}
		})
	}
	t.Run("add_source_refusals", func(t *testing.T) {
		reg := NewRegistry()
		src := (&mutableSource{}).source
		if err := reg.AddSource("ldap", src); !errors.Is(err, ErrUnknownKind) {
			t.Errorf("an unknown kind: %v", err)
		}
		if err := reg.AddSource(accessapi.ExternalCrowd, nil); err == nil {
			t.Error("a nil source was added")
		}
		for _, kind := range accessapi.ExternalKinds() {
			if err := reg.AddSource(kind, src); err != nil {
				t.Errorf("%s: %v", kind, err)
			}
		}
		if err := reg.AddSource(accessapi.ExternalOAuth, src); !errors.Is(err, ErrKindTaken) {
			t.Errorf("a kind added twice: %v", err)
		}
		// A source that answers another kind's provider is refused.
		reg = NewRegistry()
		if err := reg.AddSource(accessapi.ExternalOAuth, func(context.Context) ([]Provider, error) {
			return []Provider{provider()}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Providers(t.Context()); !errors.Is(err, ErrUnknownKind) {
			t.Errorf("a provider of another kind: %v", err)
		}
	})
}

// TestUnitRegistryOrderAndRealms: providers come in kind order, and each
// kind defaults to its own realm (XR-01).
func TestUnitRegistryOrderAndRealms(t *testing.T) {
	reg := NewRegistry()
	for _, kind := range []string{accessapi.ExternalHTTPSSO, accessapi.ExternalCrowd, accessapi.ExternalOAuth, accessapi.ExternalSAML} {
		p := &fakeProvider{ref: accessapi.ExternalProvider{Kind: kind, Name: "one"}}
		if err := reg.AddSource(kind, func(context.Context) ([]Provider, error) { return []Provider{p}, nil }); err != nil {
			t.Fatal(err)
		}
	}
	ps, err := reg.Providers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		accessapi.ExternalSAML: model.RealmSAML, accessapi.ExternalOAuth: model.RealmOAuth,
		accessapi.ExternalCrowd: model.RealmCrowd, accessapi.ExternalHTTPSSO: model.RealmHTTPSSO,
	}
	for i, kind := range accessapi.ExternalKinds() {
		if ps[i].Ref().Kind != kind || realmOf(kind, Settings{}) != want[kind] {
			t.Errorf("%d: %v realm %s", i, ps[i].Ref(), realmOf(kind, Settings{}))
		}
	}
	if realmOf(accessapi.ExternalSAML, Settings{Realm: "custom"}) != "custom" {
		t.Error("an explicit realm was ignored")
	}
	if _, ok, err := reg.Provider(t.Context(), accessapi.ExternalProvider{Kind: "saml", Name: "two"}); ok || err != nil {
		t.Errorf("Provider of an unknown name = %v, %v", ok, err)
	}
	if got := corp.String(); got != "saml:corp" {
		t.Errorf("String = %q", got)
	}
}
