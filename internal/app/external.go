package app

import (
	"context"
	"crypto/x509"
	"fmt"
	"log/slog"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access"
	accesscrowd "github.com/weaveplatform/artifactweave/internal/access/adapters/crowd"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/oidcidp"
	samlsignin "github.com/weaveplatform/artifactweave/internal/access/adapters/saml"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/httpsso"
	"github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// externalSources registers, on reg, the provider source of each external
// identity provider kind whose sign-in has landed (SAML-02, OAUTH-02,
// CRWD-02, HSSO-02 each add one reg.AddSource call here, reading that
// kind's current settings from st). Both the runtime and the configuration
// binding (configurationOver) build their registries here, so the
// providers that keep the internal password switch off are the same at
// login and at an LDAP write. native is the access settings' native_login
// part, without which no browser sign-in provider is enabled (owner
// decision 16). httpSSOTrusted counts http_sso.trusted_proxies.
func externalSources(reg *federated.Registry, st *appsql.Store, native accessapi.Settings, httpSSOTrusted func() int) error {
	if err := reg.AddSource(accessapi.ExternalHTTPSSO, httpsso.Source(httpSSOService(st, httpSSOTrusted))); err != nil {
		return fmt.Errorf("register the HTTP SSO provider: %w", err)
	}
	// SAML-02: one provider per SAML setting, read per call.
	if err := reg.AddSource(accessapi.ExternalSAML, samlsignin.FederatedSource(
		access.SAMLServiceOf(st), native.NativeLoginEnabled, native.NativeLoginOrigin,
	)); err != nil {
		return fmt.Errorf("register the SAML provider: %w", err)
	}
	// Crowd (CRWD-02): the one provider while a document is stored, read
	// per call.
	if err := reg.AddSource(accessapi.ExternalCrowd, crowd.Source(crowd.Service{Configs: st.Configs()})); err != nil {
		return fmt.Errorf("register the Crowd provider: %w", err)
	}
	// OAUTH-02: one provider per OAuth setting; without native login none
	// signs anyone in, so none counts (owner decision 16).
	if err := reg.AddSource(accessapi.ExternalOAuth, oidcidp.FederatedSource(access.OAuthSourceOf(st), native.SignInAvailable())); err != nil {
		return fmt.Errorf("register the OAuth providers: %w", err)
	}
	return nil
}

// httpSSOService is the HTTP SSO settings service over st whose Snapshot
// opens its own guarded transaction, as login reads it.
func httpSSOService(st *appsql.Store, trusted func() int) httpsso.Service {
	return httpsso.Service{Configs: st.Configs(), Tx: st, Guard: st.Projects().Guard, TrustedProxies: trusted}
}

// httpSSOTrusted counts cfg's http_sso.trusted_proxies, which no API
// changes, so it is counted once.
func httpSSOTrusted(cfg config.Config) func() int {
	n := len(cfg.HTTPSSO.ParsedTrustedProxies())
	return func() int { return n }
}

// httpSSOGroups reads a proxied user's groups for sync_ldap_groups: the
// enabled LDAP connections, in login order, through d, as a sync finds a
// user without a password (ldap.LookupMemberships).
func httpSSOGroups(st *appsql.Store, d ldap.Directory) func(context.Context, string) ([]string, bool, error) {
	svc := ldap.Service{Configs: st.Configs(), Tx: st, Guard: st.Projects().Guard}
	return func(ctx context.Context, name string) ([]string, bool, error) {
		snap, err := svc.Snapshot(ctx)
		if err != nil {
			return nil, false, err //nolint:wrapcheck // the LDAP service names its errors
		}
		return ldap.LookupMemberships(ctx, d, snap, name) //nolint:wrapcheck // as above
	}
}

// externalLogins is the federated core over st with every registered
// source: the authenticator's Options.External and, through a Publisher,
// the access module's API().External.
func externalLogins(st *appsql.Store, native accessapi.Settings, httpSSOTrusted func() int) (*federated.Logins, error) {
	reg := federated.NewRegistry()
	if err := externalSources(reg, st, native, httpSSOTrusted); err != nil {
		return nil, err
	}
	return &federated.Logins{Registry: reg, Store: st, Designated: designatedProvider(native.SCIMSignInProvider)}, nil
}

// designatedProvider is scim.sign_in_provider as the external provider it
// names. Empty and ldap name none, which the zero value says: it equals no
// provider's Ref. The kind ends at the first colon, since a provider's name
// may hold one; the configuration has already refused any other shape.
func designatedProvider(setting string) accessapi.ExternalProvider {
	kind, name, ok := strings.Cut(setting, ":")
	if !ok {
		return accessapi.ExternalProvider{}
	}
	return accessapi.ExternalProvider{Kind: kind, Name: name}
}

// configurationExternal is what the configuration binding's LDAP writes
// count as external providers. A registry that cannot be built counts as a
// failed read, which never writes the internal password switch back on:
// an error here must not let a descriptor apply turn internal passwords on
// under an enabled provider.
func configurationExternal(st *appsql.Store, native accessapi.Settings, httpSSOTrusted func() int) accessapi.ExternalIdentities {
	logins, err := externalLogins(st, native, httpSSOTrusted)
	if err != nil {
		return unreadableExternal{err: err}
	}
	return federated.Publisher{Logins: logins}
}

// unreadableExternal answers every call with the error that kept its
// registry from being built.
type unreadableExternal struct{ err error }

func (u unreadableExternal) Publish(context.Context, accessapi.ExternalAssertion) (kernel.Principal, error) {
	return kernel.Principal{}, u.err
}

func (u unreadableExternal) Enabled(context.Context) (bool, error) { return false, u.err }

// signIn is the process's browser sign-in adapters: each kind's provider
// source and callback adapter, built once at start-up, since an adapter
// keeps per-process state (SAML's request records and replay record).
type signIn struct {
	saml *samlsignin.Service
	// crowd is Crowd's cookie sign-in (CRWD-02); its client is the one
	// Crowd password logins use.
	crowd *accesscrowd.SignIn
	// oauth is OAuth's sign-in (OAUTH-02): its providers and callbacks
	// share flow records and the back-channel jti set.
	oauth *oidcidp.SignIn
}

// newSignIn builds the adapters over st; SAML-02, OAUTH-02 and CRWD-02 each
// add theirs here. directory serves SAML's ldap_group_settings lookup.
func newSignIn(
	st *appsql.Store, native accessapi.Settings, directory ldap.Directory, c *accesscrowd.SignIn, o *oidcidp.SignIn, log *slog.Logger,
) signIn {
	return signIn{saml: samlsignin.New(samlsignin.Deps{
		Settings: access.SAMLServiceOf(st), Origin: native.NativeLoginOrigin,
		NativeLogin: native.NativeLoginEnabled, Log: log, LDAP: samlLDAPGroups(st, directory),
	}), crowd: c, oauth: o}
}

// oauthSignIn is OAuth's sign-in over st. Its client is the runtime's
// revocation-checked one; roots are RuntimeOptions.OAuthRootCAs.
func oauthSignIn(st *appsql.Store, settings accessapi.Settings, set *revocation.Set, roots *x509.CertPool, log *slog.Logger) *oidcidp.SignIn {
	return oidcidp.New(oidcidp.Config{
		Settings: access.OAuthSourceOf(st), SignIn: settings.SignInAvailable(), Origin: settings.NativeLoginOrigin,
		Client: oidcidp.NewClient(oidcidp.Options{Revocation: set, RootCAs: roots}), Log: log,
	})
}

// samlLDAPGroups is ldap_group_settings' lookup over st and d. Each read of
// the LDAP settings is its own guarded transaction, as HTTP SSO's
// httpSSOGroups reads them: a sign-in has no administrator whose authority
// a transaction could recheck.
func samlLDAPGroups(st *appsql.Store, d ldap.Directory) samlsignin.LDAPGroups {
	svc := ldap.Service{Configs: st.Configs(), Tx: st, Guard: st.Projects().Guard}
	sync := ldap.Sync{
		Settings: svc, Directory: d, Users: st.Users(), Groups: st.Groups(),
		Tx: func(ctx context.Context, fn func(context.Context) error) error {
			return st.ReadTx(ctx, func(ctx context.Context) error {
				if err := st.Projects().Guard(ctx); err != nil {
					return err //nolint:wrapcheck // the guard names its refusal
				}
				return fn(ctx)
			})
		},
	}
	return samlsignin.LDAPGroups{Snapshot: svc.Snapshot, Search: sync.Search}
}

// providers lists the approval page's browser sign-in providers, read per
// request (ruling R15), every kind's after the other. The access module's
// SSOProviders and the router's approval page read the same list.
func (s signIn) providers() nativeloginhttp.Source {
	return func(ctx context.Context) []nativeloginhttp.Provider {
		var out []nativeloginhttp.Provider
		if s.saml != nil {
			out = append(out, s.saml.Providers(ctx)...)
		}
		// Crowd's cookie sign-in, only while it is available (CRWD-02).
		if s.crowd != nil {
			if p := s.crowd.Provider(); p.Available(ctx) {
				out = append(out, p)
			}
		}
		if s.oauth != nil {
			out = append(out, s.oauth.Providers(ctx)...)
		}
		return out
	}
}

// adapters are the provider kinds' callback adapters, fixed at start-up;
// serve refuses to start when CheckAdapters refuses them.
func (s signIn) adapters() []nativeloginhttp.Adapter {
	var out []nativeloginhttp.Adapter
	if s.saml != nil {
		out = append(out, s.saml)
	}
	if s.crowd != nil {
		out = append(out, s.crowd.Adapter())
	}
	if s.oauth != nil {
		out = append(out, s.oauth)
	}
	return out
}
