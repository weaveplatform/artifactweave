package app

import (
	"context"
	"fmt"

	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/httpsso"
	"github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// externalSources registers, on reg, the provider source of each external
// identity provider kind whose sign-in has landed (SAML-02, OAUTH-02,
// CRWD-02, HSSO-02 each add one reg.AddSource call here, reading that
// kind's current settings from st). Both the runtime and the configuration
// binding (configurationOver) build their registries here, so the
// providers that keep the internal password switch off are the same at
// login and at an LDAP write. Until a kind's sign-in ticket lands, it is
// not registered, so its stored settings change nothing for any user
// (shared rule 6). httpSSOTrusted counts http_sso.trusted_proxies.
func externalSources(reg *federated.Registry, st *appsql.Store, httpSSOTrusted func() int) error {
	if err := reg.AddSource(accessapi.ExternalHTTPSSO, httpsso.Source(httpSSOService(st, httpSSOTrusted))); err != nil {
		return fmt.Errorf("register the HTTP SSO provider: %w", err)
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
func externalLogins(st *appsql.Store, httpSSOTrusted func() int) (*federated.Logins, error) {
	reg := federated.NewRegistry()
	if err := externalSources(reg, st, httpSSOTrusted); err != nil {
		return nil, err
	}
	return &federated.Logins{Registry: reg, Store: st}, nil
}

// configurationExternal is what the configuration binding's LDAP writes
// count as external providers. A registry that cannot be built counts as a
// failed read, which never writes the internal password switch back on:
// an error here must not let a descriptor apply turn internal passwords on
// under an enabled provider.
func configurationExternal(st *appsql.Store, httpSSOTrusted func() int) accessapi.ExternalIdentities {
	logins, err := externalLogins(st, httpSSOTrusted)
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

// signInProviders lists the approval page's browser sign-in providers over
// st, read per request (ruling R15); SAML-02, OAUTH-02 and CRWD-02 each add
// theirs here, read from that kind's current settings. The access module's
// SSOProviders and the router's approval page read the same list. None is
// listed yet, so the page offers only the password form.
func signInProviders(st *appsql.Store) nativeloginhttp.Source {
	_ = st
	return func(context.Context) []nativeloginhttp.Provider { return nil }
}

// signInAdapters are the provider kinds' callback adapters, fixed at
// start-up; serve refuses to start when CheckAdapters refuses them.
func signInAdapters() []nativeloginhttp.Adapter { return nil }
