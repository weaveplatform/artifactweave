package app

import (
	"context"

	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// externalSources registers, on reg, the provider source of each external
// identity provider kind whose sign-in has landed (SAML-02, OAUTH-02,
// CRWD-02, HSSO-02 each add one reg.AddSource call here, reading that
// kind's current settings from st). Both the runtime and the configuration
// binding (configurationOver) build their registries here, so the
// providers that keep the internal password switch off are the same at
// login and at an LDAP write. None is registered yet: until a sign-in
// ticket lands, no provider is enabled and nothing changes for any user
// (shared rule 6).
func externalSources(reg *federated.Registry, st *appsql.Store) error {
	_, _ = reg, st
	return nil
}

// externalLogins is the federated core over st with every registered
// source: the authenticator's Options.External and, through a Publisher,
// the access module's API().External.
func externalLogins(st *appsql.Store) (*federated.Logins, error) {
	reg := federated.NewRegistry()
	if err := externalSources(reg, st); err != nil {
		return nil, err
	}
	return &federated.Logins{Registry: reg, Store: st}, nil
}

// configurationExternal is what the configuration binding's LDAP writes
// count as external providers. A registry that cannot be built counts as a
// failed read, which never writes the internal password switch back on:
// an error here must not let a descriptor apply turn internal passwords on
// under an enabled provider.
func configurationExternal(st *appsql.Store) accessapi.ExternalIdentities {
	logins, err := externalLogins(st)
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
