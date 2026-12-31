// Package api is the access module's published surface: the permission
// vocabulary, signing key pairs and certificates, the subject and repository
// that a permission question names, the helpers that recognise a token by its
// shape, the contracts through which other modules ask access to verify
// credentials, evaluate and decide permissions, issue and revoke tokens, and
// read keys, users, API restrictions, projects, permission grants and the
// anonymous access setting, and the context accessors that carry a request's
// principal together with its permission decider.
//
// # Role
//
// access module, api layer. Other modules reach access only through this
// package, and it imports only kernel and the standard library (decision
// 0044, dependency rules 5 and 6), so it declares its own types. Artifacts
// code uses the vocabulary, Keypair, Certificate, Repo and Subject heavily,
// and an api package cannot import access core, so they are declared here
// rather than in the core packages that evaluate them. The contracts are
// today's calls from other modules into access, which is wider than the
// target layout's api: Restrictions, Projects, Grants and AnonymousAccess are
// added to it, Authenticator rechecks credentials as well as verifying them,
// and Authorizer evaluates a principal once for a request and a subject that
// no request authenticated, besides the target layout's For. The decider
// travels in the request's context, bound to the principal's entry, rather
// than in the principal (decision 0044, "Composition and HTTP"), so
// kernel.Principal stays a plain value.
//
// # Inputs
//
// None: the package holds values, pure functions, interfaces and the context
// accessors, which read and write only the context they are given. The
// access module implements the interfaces: the evaluator's *Decider in
// access/core/authz satisfies Decider, and its AsAPI and FromAPI convert
// between the two, AsAPI never returning a typed nil; the module root,
// package access, binds every contract into the API that its New returns,
// and accessapitest below this package fakes each contract for other
// modules' tests.
//
// # Outputs
//
//   - The permission vocabulary: ResourceType and its constants, the
//     special targets (TargetAny, TargetAnyLocal, TargetAnyRemote and
//     TargetAnyDistribution) with BuildInfoRepository and
//     ReleaseBundlesRepository, and Actions with its constants. AccessNames,
//     LegacyNames and Letters spell a set of actions in the three wire
//     forms; ParseAccessActions, ParseLegacyActions and ParseLetters read
//     them back and refuse an unknown name with ErrUnknownAction.
//   - Keypair, of a KeypairType, and Certificate: the signing key pairs and
//     the client certificates of remote repositories.
//   - Subject, who a request acts as, and Repo, the repository a permission
//     target names.
//   - Token shapes: IsReferenceToken and LooksLikeToken tell a token from a
//     password; ErrNotRevocable refuses to revoke a short-lived token.
//   - The user name rule: FoldUsername is the lower-case spelling a user
//     name is stored and matched in, and SameUsername compares two names
//     by it, so a module that checks a name a client sent against the
//     request's principal matches it as the authenticator did.
//   - Authenticator: verifying a password or a token, the anonymous access
//     switch, and rechecking a verified credential against current state
//     (Current, CurrentRegistry and RestoreDownload).
//   - ExternalIdentities: publishing an identity a SAML, OAuth, Crowd or
//     HTTP SSO adapter verified (ExternalAssertion, ExternalProvider of one
//     of ExternalKinds) as a principal, and whether any provider is enabled;
//     ExternalEnabledFunc adapts the latter for optional hooks (P21,
//     research 44).
//   - SCIM: SCIM 2.0 provisioning (P22, research 45): Authorize admits a
//     caller by the system:identities scopes, and ServiceProviderConfig,
//     ResourceTypes, Schemas and Schema are the discovery documents, as
//     SCIMServiceProviderConfig, SCIMResourceType and SCIMSchema values.
//     SCIMUsers, which it embeds, is the six user operations over SCIMUser,
//     SCIMUserList, SCIMListRequest and SCIMPatchOp. SCIMGroups, which it
//     embeds as well, is the six group operations over SCIMGroup,
//     SCIMGroupList and SCIMMember.
//   - Decider: the permission questions about one request's subject.
//     RepoVisibility, an intersection of RepoSets, is its VisibleRepos
//     answer: the repositories IsRepoVisible admits, described for a
//     store's filter.
//   - Basic and Bearer credentials as 7.x reads them: BasicCredentials
//     decodes an Authorization value, IgnoredAuthorization reports the
//     Basic values that carry no credential at all, BearerToken reads the
//     token of a Bearer value as the props filter and RequestUtils read
//     it, and Blank is Java's isBlank, which 7.x applies to those values.
//   - API keys as 7.x reads them: APIKey is the key a request sends,
//     X-JFrog-Art-Api unless it is blank and otherwise X-Api-Key whenever
//     it is sent, which authenticates the request whatever its
//     Authorization header says; APIKeySent reports a key header that is
//     not blank, for which a refusal answers 403.
//   - Authorizer: evaluating a principal's permissions once for a request
//     (Authorize), for a principal the request did not authorise (For), and
//     for a subject no request authenticated (Decide). SubjectOf is the
//     subject an evaluation starts from for a principal.
//   - The request's caller: WithCaller stores a principal and its decider in
//     a context, WithDecider binds a decider to the principal a context
//     already carries, and DeciderFrom reads it back.
//   - Tokens, with TokenRequest, RegistryTokenRequest and IssuedToken:
//     issuing, revoking and clearing access tokens, and a user's encrypted
//     password. DefaultRefreshGrace and RegistryTokenExpiry are the token
//     lifetimes other modules apply: how long a token record outlives its
//     expiry, and a registry token's lifetime.
//   - Keys: reading key pairs and certificates. KeypairEnsurer: storing a
//     key pair unless its name is held, for the default pair a release
//     bundle v2 is signed with.
//   - TrustedKeys, with TrustedKey: adding, ensuring, listing and removing
//     the public keys an administrator trusts, verifying a detached release
//     bundle signature against the OpenPGP ones, and finding a key by its
//     alias with the public key it holds, for the evidence module, so no
//     other module parses keys.
//   - BundleSigningKeys, with BundleSigningKey and its HasPassphrase: the
//     OpenPGP keys that sign release bundle manifests, kept apart from the
//     token signing keys. Add checks the key material and derives the
//     fingerprint, the first key becomes the default, and the keys come
//     back unsealed for signing, never serialised.
//   - DestinationPermissions, with DestinationPermission and Destination:
//     Distribution's permissions, the destination sections of the stored
//     permissions, and Covers, whether a principal may distribute to or
//     delete from an edge.
//   - Identity, with UserInfo and its Enabled rule: reading user accounts
//     and the groups new users join.
//   - Restrictions: checking a user's temporary API restriction.
//   - Projects: reading project environments, membership, existence and the
//     opaque lifetime identity used to fence durable background work.
//     EnvironmentDev, EnvironmentProd and BuiltinEnvironments are the
//     built-in environments, which are not stored.
//   - Stages, with Stage and StageCategory: finding a lifecycle stage, which
//     is an environment with a category, and with Lifecycle the lifecycle of a
//     project.
//   - Grants, with PathPair and ErrScanLimit: who holds what on an item,
//     and whether moving content changes who may reach it.
//   - AnonymousAccess: reading and switching the anonymous access setting.
//   - LDAPSettings, with LDAPConnection, LDAPChange, LDAPResult and its
//     LDAPOutcome, and the refusal LDAPInvalid: the LDAP connections the
//     configuration descriptor plans, applies and exports, never their
//     manager passwords.
//   - SAMLSettings, with SAMLSetting, SAMLChange, SAMLResult, SAMLGeneral and
//     the refusal SAMLInvalid (saml.go): the SAML identity-provider settings
//     the configuration descriptor plans and applies, and which SAML-02's
//     adapter (internal/access/adapters/saml) signs users in through.
//   - OAuthSettings, with OAuthGeneral, OAuthProvider, OAuthChange,
//     OAuthProviderChange, OAuthResult and its OAuthOutcome, and the refusal
//     OAuthInvalid: the OAuth SSO settings the descriptor plans and applies
//     and GET /artifactory/api/oauth reads, never a client secret. Sign-in
//     through them is access/adapters/oidcidp's.
//   - HTTPSSOSettings, with HTTPSSOConfig, HTTPSSOChange, HTTPSSOOutcome and the
//     refusal HTTPSSOInvalid: the HTTP SSO settings the descriptor plans and
//     applies, and HTTP SSO login reads.
//   - SecurityPolicies, with SecurityPolicy, PasswordEncryption and the
//     refusal SecurityPolicyInvalid: the lock, expiration and password
//     encryption policies the configuration descriptor applies and exports.
//   - Settings: the access options other modules read.
//   - API: one implementation of each contract, as the module publishes
//     them, with the Settings.
//
// # Invariants
//
//   - Error texts are observable in API responses and logs, so they stay
//     byte-identical: "unknown permission action" and "token: token is not
//     revocable".
//   - Actions marshals to the list of its Access names, such as
//     ["READ","WRITE"], which stored permission documents hold; the JSON
//     stays byte-identical.
//   - Keypair, Certificate and BundleSigningKey never serialise a private
//     key or passphrase (json:"-"); the stores seal them at rest (decision
//     0017).
//   - A Decider answers exactly as the access module's evaluator does, and a
//     token scope only removes actions (decision 0006). VisibleRepos().Has
//     agrees with IsRepoVisible on every stored repository, so a listing
//     that filters in its store shows what one that asked about each
//     repository would.
//   - A decider answers only for the WithPrincipal call it was bound to
//     (kernel.PrincipalBinding), never for a principal that another call
//     stored, even one of equal value: a context derived with a later
//     kernel.WithPrincipal sees no decider, and one derived in any other
//     way sees the same one. Comparing bindings is safe because
//     PrincipalBinding returns the pointer that WithPrincipal stored.
//   - WithDecider never stores a typed nil: a nil decider, or one holding a
//     nil pointer, is stored as none, so DeciderFrom never returns a decider
//     that is nil inside. access/core/authn's WithAuthorized and
//     DeciderFrom use these same accessors, so a decider stored through
//     either package is visible through both.
//   - TokenRequest and RegistryTokenRequest carry every field of the token
//     service's requests, in the same order and of the same types, so the
//     module converts them and issuance keeps the rules of decision 0005.
//   - Every contract call that reads or writes a store uses the caller's
//     context, so a call inside a store transaction takes part in it, and
//     the store's sentinels, such as kernel.ErrNotFound, reach the caller
//     for errors.Is.
//
// # References
//
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Public types and published api surface", "Composition and HTTP" (the
//     per-request decider bound through kernel.PrincipalBinding) and "Names
//     the migration introduces".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree", and "Access and identity" ("Authorizer.For ... once
//     per operation" in "Access and identity").
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md
//     (reference tokens, tokens sent as a Basic password, revocable tokens,
//     registry tokens, and the 401 and 403 split).
//   - Decision 0006:
//     docs/research/decisions/0006-authorization-native-permission-model.md
//     (the permission model, its three wire forms and token scopes; "Once
//     per request", line 169: the middleware's single evaluation).
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md
//     (Current refreshes the credential a replay rechecks, and a restricted
//     user's rechecks answer 403).
//   - Decision 0013: docs/research/decisions/0013-projects-and-environments.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Research 05: docs/research/05-platform-identity-and-security-apis.md,
//     "Permissions v2", "Access tokens v1" and "Reference tokens", and its
//     note on user name case (#1432).
//   - Plan: docs/implementation/plan.md#p9d-modular-monolith-migration, epic
//     ACC (https://github.com/weaveplatform/artifactweave/issues/940), and
//     #p4-identity-and-authorization.
//   - https://github.com/weaveplatform/artifactweave/issues/963
//
// # Status
//
// Implemented P4 to P9c and moved here in P9d: the vocabulary, Keypair,
// Certificate, Subject, Repo, the token shapes and SubjectOf. Added in P9d:
// the contracts Authenticator, Authorizer, Decider, Tokens, Keys, Identity,
// Restrictions, Projects, Grants and AnonymousAccess, the Settings value, the
// API aggregate, and the context accessors WithCaller, WithDecider and
// DeciderFrom. Added by #1432: FoldUsername and SameUsername, the user name
// rule that access/core/model applies. Added by #1408: RepoSet,
// RepoVisibility and Decider.VisibleRepos. P11 events.go publishes the typed
// user.locked transition with public identity and sanitized actor facts.
// P24 STG-01 (#2836) adds stages.go and STG-02 (#2837) its Lifecycle.
// P17 HOOK-08 (#2263) adds token_gate.go, the target layout's token gate:
// TokenGate with its requests, decisions and TokenRefusal, and
// WithoutTokenGate for the tokens the platform makes for itself. P12 LDAP-01 adds
// LDAPSettings and its values; CFG-04 SecurityPolicies and its values.
// P14 AFED-01 (#2003) adds identity_federation.go: IdentityFeed,
// IdentityApplier, IdentityChange and the Federated* payload types the
// federation module streams between instances, with the API's
// IdentityApplier field.
// P22 LIFE-01a (#2689) adds Settings.SCIMSignInProvider (the
// scim.sign_in_provider key) and FederatedUser.SignInPending, the
// first-sign-in mark a provisioned user carries between instances (research
// 45, "First sign-in of a provisioned user").
// P22 LIFE-02 (#2691) adds NativeLogin.EndUserSessions, which ends one
// user's browser sessions and approvals after a deactivation or a deletion
// commits; a session of a disabled or deleted user never signs an approval
// in, whether or not EndUserSessions ran (research 45, "Deactivation,
// deletion and membership change").
// P15 KEY-01 (#2080) adds trusted_keys.go: TrustedKeys and TrustedKey, with
// the API's TrustedKeys field, which KEY-04 (#2096) writes propagated keys
// through and DIST-03 (#2095) verifies received manifests through.
// P23 SIG-02 (#2765) adds TrustedKey.Type and TrustedKeys.ByAlias.
// P24 RB-01 (#2839) adds KeypairEnsurer and the API's KeypairEnsurer field.
// P15 RB-09 (#2091) adds destinations.go: DestinationPermissions (with
// Covers), DestinationPermission, Destination and its Matches, NarrowedToken
// (the token-mint narrowing rule, for a module that may not read a
// principal's token project), and the API's
// DestinationPermissions field; and to Tokens, Refresh, List, RevokeID and
// RevokeRefresh with RefreshRequest, TokenInfo, ErrInvalidRefresh,
// ErrRefreshOtherUser and IssuedToken.Scope.
// P15 KEY-02 (#2085) adds bundle_signing_keys.go: BundleSigningKeys and
// BundleSigningKey, with the API's BundleSigningKeys field, which KEY-03
// (#2087) signs bundles and serves keys/pgp through. The module root's
// TestUnitBundleSigningKeysBinding, TestUnitBundleSigningKeysRefuse and
// TestUnitBundleSigningKeyJSON test the binding.
// P22 LIFE-03a (#2692) adds to events.go the topics UserDeactivated,
// UserReactivated and UserDeleted and their payload UserLifecycleEvent,
// staged by access/core/lifecycle and delivered by no webhook.
// P22 LIFE-03b (#2693) adds the topic GroupChanged, its payload
// GroupChangedEvent and the GroupChange* values of its Change field.
//
// # Testing
//
//   - TestUnitActionsSpellings, TestUnitActionsJSON: the three spellings of
//     every action, case-insensitive Access names, ErrUnknownAction, and the
//     JSON form.
//   - TestUnitDestinationMatches: a destination matches an edge as a
//     distribution rule does, with "*" matching any city or country;
//     TestUnitNarrowedToken: which tokens are narrower than their user.
//   - TestUnitIsReferenceToken, TestUnitLooksLikeToken: the reference-token
//     form and how a Basic password is told apart from a token.
//   - TestUnitUserInfoEnabled: which account statuses may act.
//   - TestUnitFoldUsername: user names fold to lower case and match in any
//     case, as 7.x matches them.
//   - TestUnitSubjectOf: the subject of a password, a token, a token with
//     an empty scope, a groups-scoped token and the anonymous principal, as
//     the evaluator has always started from it.
//   - TestUnitRepoVisibilityHas: a set holds every repository, its classes'
//     and its keys', and a visibility the intersection of its sets.
//   - TestUnitDeciderContext: a decider answers for the WithPrincipal call
//     it was bound to, through derived contexts and never after a later
//     WithPrincipal; a nil or typed-nil decider hides an outer one.
//     access/core/authn's TestUnitDeciderSharedWithAccessAPI checks that its
//     accessors share the context key.
//   - TestUnitBasicCredentials, TestUnitBearerToken, TestUnitBlank: which
//     Authorization values 7.x reads as Basic or Bearer credentials, which
//     it reads no credential from, blank as Java's isBlank tells it, and
//     the user, secret or token it reads.
//   - TestUnitAPIKey: which key header is read, the first line of it, a
//     blank X-JFrog-Art-Api giving way to X-Api-Key, an X-Api-Key sent
//     empty read as a key, and which requests sent a key that is not blank.
package api
