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

// httpSSODeps binds the HTTP SSO settings with one trusted proxy, as a
// server configured with http_sso.trusted_proxies is.
func httpSSODeps(t *testing.T, st applyStore) Deps {
	t.Helper()
	d := depsOf(t, st)
	d.HTTPSSO = accesstest.Over(t, st, accesstest.WithHTTPSSO(1, nil)).API().HTTPSSO
	return d
}

func TestUnitDescriptorHTTPSSOSettings(t *testing.T) {
	ctx := context.Background()

	t.Run("parse maps every field, inverting noAutoUserCreation", func(t *testing.T) {
		p, err := Parse([]byte(`security:
  httpSsoSettings:
    httpSsoProxied: true
    remoteUserRequestVariable: X-Remote-User
    allowUserToAccessProfile: true
    noAutoUserCreation: true
    syncLdapGroups: true
`), noEnv)
		if err != nil {
			t.Fatal(err)
		}
		c := p.HTTPSSO
		if c == nil || p.Changes != 5 || !*c.Proxied || *c.RemoteUserRequestVariable != "X-Remote-User" ||
			!*c.AllowUserToAccessProfile || *c.AutoCreateUser || !*c.SyncLDAPGroups {
			t.Fatalf("parsed %+v", p)
		}
		p, err = Parse([]byte("security:\n  httpSsoSettings:\n    noAutoUserCreation: false\n"), noEnv)
		if err != nil || !*p.HTTPSSO.AutoCreateUser || p.HTTPSSO.Proxied != nil || p.HTTPSSO.RemoteUserRequestVariable != nil {
			t.Fatalf("noAutoUserCreation false must set auto-create and keep the rest: %+v, %v", p.HTTPSSO, err)
		}
		p, err = Parse([]byte("security:\n  httpSsoSettings: {}\n"), noEnv)
		if err != nil || p.HTTPSSO != nil {
			t.Fatalf("an empty mapping changes nothing: %+v, %v", p.HTTPSSO, err)
		}
	})

	t.Run("parse refusals", func(t *testing.T) {
		for doc, want := range map[string]string{
			"security:\n  httpSsoSettings: null\n":                                 "must be a mapping",
			"security:\n  httpSsoSettings: yes please\n":                           "must be a mapping",
			"security:\n  httpSsoSettings:\n    httpSsoProxied: null\n":            "security.httpSsoSettings.httpSsoProxied",
			"security:\n  httpSsoSettings:\n    noAutoUserCreation: null\n":        "security.httpSsoSettings.noAutoUserCreation",
			"security:\n  httpSsoSettings:\n    remoteUserRequestVariable: null\n": "security.httpSsoSettings.remoteUserRequestVariable",
			"security:\n  httpSsoSettings:\n    remoteUserRequestVariable: 7\n":    "must be a string",
			"security:\n  httpSsoSettings:\n    syncLdapGroups: 1\n":               "must be a boolean",
			"security:\n  httpSsoSettings:\n    trustedProxies: [10.0.0.1]\n":      "unknown field trustedProxies",
			"security:\n  httpSsoSettings:\n    auto_create_user: true\n":          "unknown field auto_create_user",
		} {
			_, err := Parse([]byte(doc), noEnv)
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %v, want ErrInvalid containing %q", doc, err, want)
			}
		}
	})

	t.Run("apply writes what Access reads, and a second apply changes nothing", func(t *testing.T) {
		db := inmem.New()
		d := httpSSODeps(t, db)
		doc := "security:\n  httpSsoSettings:\n    httpSsoProxied: true\n    noAutoUserCreation: true\n    remoteUserRequestVariable: X-User\n"
		p, err := Parse([]byte(doc), noEnv)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := Apply(ctx, d, p, now, true); err != nil || strings.Join(res.Created, ",") != "security.httpSsoSettings" {
			t.Fatal("dry run", res, err)
		}
		if all, _ := db.Configs().List(ctx, configdoc.ConfigHTTPSSO); len(all) != 0 {
			t.Fatal("the dry run wrote")
		}
		if res, err := Apply(ctx, d, p, now, false); err != nil || strings.Join(res.Created, ",") != "security.httpSsoSettings" {
			t.Fatal(res, err)
		}
		want := accessapi.HTTPSSOConfig{Proxied: true, AutoCreateUser: false, RemoteUserRequestVariable: "X-User"}
		if got, err := d.HTTPSSO.Settings(ctx); err != nil || got != want {
			t.Fatalf("access reads %+v, %v; want %+v", got, err, want)
		}
		if res, err := Apply(ctx, d, p, now, false); err != nil || strings.Join(res.Unchanged, ",") != "security.httpSsoSettings" {
			t.Fatal("second apply", res, err)
		}
		// A partial change keeps what it omits.
		p, err = Parse([]byte("security:\n  httpSsoSettings:\n    syncLdapGroups: true\n"), noEnv)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := Apply(ctx, d, p, now, false); err != nil || strings.Join(res.Updated, ",") != "security.httpSsoSettings" {
			t.Fatal("partial apply", res, err)
		}
		want.SyncLDAPGroups = true
		if got, _ := d.HTTPSSO.Settings(ctx); got != want {
			t.Fatalf("after a partial change: %+v, want %+v", got, want)
		}
	})

	t.Run("a refused name names the descriptor's field and writes nothing", func(t *testing.T) {
		db := inmem.New()
		d := httpSSODeps(t, db)
		p, err := Parse([]byte("security:\n  httpSsoSettings:\n    remoteUserRequestVariable: Authorization\n"), noEnv)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Apply(ctx, d, p, now, false)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "security.httpSsoSettings: remoteUserRequestVariable:") {
			t.Fatal(err)
		}
		if all, _ := db.Configs().List(ctx, configdoc.ConfigHTTPSSO); len(all) != 0 {
			t.Fatal("a refused name was stored")
		}
	})

	t.Run("enabling without a trust list names the descriptor's field and writes nothing", func(t *testing.T) {
		db := inmem.New()
		d := depsOf(t, db)
		d.HTTPSSO = accesstest.Over(t, db).API().HTTPSSO
		p, err := Parse([]byte("security:\n  httpSsoSettings:\n    httpSsoProxied: true\n"), noEnv)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Apply(ctx, d, p, now, false)
		if !errors.Is(err, ErrInvalid) ||
			!strings.Contains(err.Error(), "security.httpSsoSettings: httpSsoProxied: HTTP SSO needs http_sso.trusted_proxies") {
			t.Fatal(err)
		}
		if all, _ := db.Configs().List(ctx, configdoc.ConfigHTTPSSO); len(all) != 0 {
			t.Fatal("a refused enable was stored")
		}
	})

	t.Run("a committed apply forgets once, a dry run and a refusal never", func(t *testing.T) {
		db := inmem.New()
		d := depsOf(t, db)
		forgot := 0
		d.HTTPSSO = accesstest.Over(t, db, accesstest.WithHTTPSSO(1, func() { forgot++ })).API().HTTPSSO
		api := NewAPI(d).Descriptor
		for _, c := range []struct {
			doc    string
			dryRun bool
			want   int
		}{
			{"security:\n  httpSsoSettings:\n    httpSsoProxied: true\n", true, 0},
			{"security:\n  httpSsoSettings:\n    remoteUserRequestVariable: Cookie\n", false, 0},
			{"security:\n  httpSsoSettings:\n    httpSsoProxied: true\n", false, 1},
			{"security:\n  anonAccessEnabled: true\n", false, 1},
		} {
			plan, err := api.Parse([]byte(c.doc), noEnv)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = api.Apply(ctx, plan, now, c.dryRun)
			if forgot != c.want {
				t.Fatalf("%q (dry run %v): forgotten %d times, want %d", c.doc, c.dryRun, forgot, c.want)
			}
		}
	})

	t.Run("failures", func(t *testing.T) {
		db := inmem.New()
		p, err := Parse([]byte("security:\n  httpSsoSettings:\n    httpSsoProxied: false\n"), noEnv)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Apply(ctx, depsOf(t, db), p, now, false); !errors.Is(err, kernel.ErrStore) {
			t.Fatal("a descriptor with HTTP SSO settings and no binding", err)
		}
		if _, err := Apply(ctx, httpSSODeps(t, faulty{Store: db, fail: "config get"}), p, now, false); !errors.Is(err, errBoom) ||
			errors.Is(err, ErrInvalid) {
			t.Fatal("a store failure while planning", err)
		}
		if _, err := Apply(ctx, Deps{
			Tx: db, Repositories: depsOf(t, db).Repositories, Configs: db.Configs(), HTTPSSO: failingHTTPSSO{},
		}, p, now, false); !errors.Is(err, errHTTPSSOApply) {
			t.Fatal("a failed write", err)
		}
	})

	t.Run("left out of the export", func(t *testing.T) {
		db := inmem.New()
		d := httpSSODeps(t, db)
		p, err := Parse([]byte("security:\n  httpSsoSettings:\n    httpSsoProxied: true\n    remoteUserRequestVariable: X-Marker-User\n"), noEnv)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Apply(ctx, d, p, now, false); err != nil {
			t.Fatal(err)
		}
		_, body := exportXML(t, d)
		for _, absent := range []string{"httpSso", "X-Marker-User"} {
			if strings.Contains(body, absent) {
				t.Error("HTTP SSO settings reached the XML", absent)
			}
		}
	})
}

var errHTTPSSOApply = errors.New("http sso apply failure")

// failingHTTPSSO plans every change and fails its write.
type failingHTTPSSO struct{ accessapi.HTTPSSOSettings }

func (failingHTTPSSO) Plan(context.Context, accessapi.HTTPSSOChange) (accessapi.HTTPSSOOutcome, error) {
	return accessapi.HTTPSSOCreated, nil
}

func (failingHTTPSSO) Apply(context.Context, accessapi.HTTPSSOChange) (accessapi.HTTPSSOOutcome, error) {
	return 0, errHTTPSSOApply
}

func (failingHTTPSSO) Forget() {}
