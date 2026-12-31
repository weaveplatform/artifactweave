package api

// API is the access module's published surface: one implementation of each
// contract, which the module builds and app hands to the other modules, and
// the access settings they read. A contract field is nil, never a typed nil,
// when the module has no such service, as Authenticator is without an
// authenticator and Tokens without a token service; a caller tests the field
// and answers as it does when that service is absent.
type API struct {
	Authenticator Authenticator
	Authorizer    Authorizer
	Tokens        Tokens
	TokenKeys     TokenKeys
	NativeLogin   NativeLogin
	Keys          Keys
	// KeypairEnsurer creates a key pair when its name is free: the default
	// signing pair of release bundles v2, on first use.
	KeypairEnsurer         KeypairEnsurer
	TrustedKeys            TrustedKeys
	BundleSigningKeys      BundleSigningKeys
	Identity               Identity
	Restrictions           Restrictions
	Projects               Projects
	Stages                 Stages
	Grants                 Grants
	DestinationPermissions DestinationPermissions
	AnonymousAccess        AnonymousAccess
	LDAP                   LDAPSettings
	LDAPGroups             LDAPGroupSettings
	Crowd                  CrowdSettings
	SAML                   SAMLSettings
	OAuth                  OAuthSettings
	HTTPSSO                HTTPSSOSettings
	Security               SecurityPolicies
	IdentityApplier        IdentityApplier
	// External publishes identities that SAML, OAuth, Crowd and HTTP SSO
	// assert (P21); nil when the composition root registered none.
	External ExternalIdentities
	// MFA reads and resets users' MFA status (P21 ID-04); nil without an
	// authenticator.
	MFA MFA
	// MFAPage is the enrolment page; nil while native login is not
	// enabled, since the page is served beside the approval page.
	MFAPage MFAPage
	// SCIM is SCIM 2.0 provisioning (P22): its authorization and discovery
	// documents; nil without an authenticator, since every call is authorized.
	SCIM     SCIM
	Settings Settings
}
