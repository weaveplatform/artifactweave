package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The external identity provider kinds (P21). Each has one realm
// (docs/research/44-external-identity-sessions-mfa.md, XR-01); HTTP SSO's
// kind is spelt without the hyphen its realm, http-sso, has, since a kind
// is joined with a provider name by a colon in stored ownership rows.
const (
	ExternalSAML    = "saml"
	ExternalOAuth   = "oauth"
	ExternalCrowd   = "crowd"
	ExternalHTTPSSO = "httpsso"
)

// ExternalKinds lists the provider kinds in the order providers are
// resolved and reported.
func ExternalKinds() []string {
	return []string{ExternalSAML, ExternalOAuth, ExternalCrowd, ExternalHTTPSSO}
}

// ExternalProvider names one configured provider: its kind and the name its
// settings are stored under (a SAML setting's name, an OAuth provider's
// name). Crowd and HTTP SSO have one setting each, whose name the settings
// ticket chooses.
type ExternalProvider struct {
	Kind, Name string
}

// String is the provider as stored ownership rows name it: kind:name.
func (p ExternalProvider) String() string { return p.Kind + ":" + p.Name }

// ExternalAssertion is an identity a provider's adapter verified: the
// adapter has finished every check of the IdP's answer (signatures,
// issuer, audience, nonce, a Crowd or proxy answer) before it builds one,
// and does no further I/O for it.
type ExternalAssertion struct {
	Provider ExternalProvider
	// Username is the name the provider asserts, before folding
	// (research 44, XR-03).
	Username string
	// UnstableName marks a Username taken from an identifier that changes
	// at every sign-in, such as a SAML transient NameID with no mapped
	// attribute; publication refuses it (XR-03).
	UnstableName bool
	// Subject is the provider's stable identifier for the person (the SAML
	// persistent NameID or mapped attribute, OIDC iss and sub, GitHub's
	// numeric id), or "" for a provider that has none beyond the name
	// (Crowd, HTTP SSO). The first sign-in that stores or links a user
	// records it, and a later one that differs is refused, so a renamed
	// IdP account cannot take over another person's user (XR-03).
	Subject string
	// Email is the address the provider vouches for, or "". It is stored
	// data, never an identifier: nothing is linked or matched by it
	// (XR-04).
	Email string
	// Groups are the group names the provider asserts, compared exactly
	// with local group names.
	Groups []string
	// GroupsRead is false when the provider read no groups; publication
	// then leaves memberships as they are.
	GroupsRead bool
	// Revision is the provider settings revision the adapter verified
	// under: Publish refuses an assertion whose provider has changed since.
	Revision string
}

// ExternalIdentities publishes provider-asserted identities as principals
// (research 44, XR-01 to XR-10).
type ExternalIdentities interface {
	// Publish checks the assertion against the provider's current settings
	// and publishes it in one guarded transaction, which checks the
	// settings revision and the user again before it creates or links the
	// user and adds the provider's groups. It is called outside any caller
	// transaction and performs no I/O on the provider's behalf. Refusals
	// answer kernel.ErrBadCredentials, and a locked user
	// kernel.ErrAccountLocked; neither counts toward the lock policy.
	Publish(ctx context.Context, a ExternalAssertion) (kernel.Principal, error)
	// Enabled reports whether any registered provider is enabled now, which
	// keeps the internal password switch off (XR-08). It reads local state
	// only.
	Enabled(ctx context.Context) (bool, error)
}

// ExternalEnabledFunc is e's Enabled, or nil when e is nil, for the
// optional hooks (ldap.Service.ExternalEnabled) that treat nil as "no
// external provider".
func ExternalEnabledFunc(e ExternalIdentities) func(context.Context) (bool, error) {
	if e == nil {
		return nil
	}
	return e.Enabled
}
