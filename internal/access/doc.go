// Package access is the access module's constructor: New(Deps) binds every
// access/api contract over the store and the services app builds, and
// publishes them as one API for app to hand to the other modules.
//
// # Role
//
// access module, module root. Only app imports a module root; other modules
// reach access through access/api (decision 0044, dependency rules). The
// bindings wrap access core: the evaluator in access/core/authz, the
// authenticator in access/core/authn and the token service in
// access/core/token. A binding decides nothing: each rule it answers with
// lives in the core package its file names.
//
// # Inputs
//
// Deps, which app passes New:
//
//   - Store, required: the access ports (users, groups, permissions,
//     tokens, keys, projects and API restrictions, with their transactions),
//     the settings and the configuration documents that hold the LDAP
//     connections, which the bindings read and write. App passes its
//     composite store, which satisfies it.
//   - Authenticator and Tokens, the authenticator and token service app
//     built over the same store; either may be nil.
//   - Settings, the access options published with the API.
//   - Now and Log, the clock and logger of the services the module builds
//     itself; it builds none yet, so New reads neither.
//
// # Outputs
//
//   - Module, whose API returns one binding of each access/api contract:
//     Authenticator, Authorizer, Tokens, Keys, TrustedKeys,
//     BundleSigningKeys, Identity, Restrictions, Projects, Stages,
//     Grants, DestinationPermissions, AnonymousAccess, LDAP and Security, with
//     the Settings.
//   - KeysOf, TrustedKeysOf, BundleSigningKeysOf, ProjectsOf,
//     AnonymousAccessOf, LDAPSettingsOf,
//     SecurityPoliciesOf, RestrictionsOf and TokensOf:
//     the store-only bindings, for code that holds a store before any
//     module exists, such as bootstrap, and the multipart upload service
//     and the garbage collector, which app builds before the work queue.
//
// # Invariants
//
//   - New does no I/O; it refuses only Deps without a store.
//   - API().Authenticator is nil when Deps.Authenticator is, and API().Tokens
//     when Deps.Tokens is: nil interfaces, never typed nils, so a caller's
//     check for an absent service answers as its check of the legacy
//     pointer did. No binding returns a typed nil Decider either.
//   - Error texts are observable in API responses and logs, so the bindings
//     keep those of the code they replace byte for byte: Authorize's "auth:
//     permissions: %w", For's "anonymous access setting: %w" and "evaluate
//     permissions: %w", ItemGrants' "permissions with target %s: %w", and
//     the authenticator's, the token service's and the stores' own errors,
//     returned unwrapped so that errors.Is and each caller's wrap still
//     apply. Decide returns the evaluator's error unwrapped, for its caller
//     to wrap.
//   - Every binding uses its caller's context for the store, so a call inside
//     a store transaction takes part in it, and reads current state on every
//     call: nothing is cached.
//   - Grants keeps the scans' order: ItemGrants tries targets in the order
//     given and counts a permission once, for the first target whose
//     patterns admit the path; AccessChange reads permissions in name order,
//     in pages of its limit, counts each before comparing it, and refuses
//     with accessapi.ErrScanLimit past the limit.
//
// # References
//
//   - Context map, access row, as
//     https://github.com/weaveplatform/artifactweave/issues/958 records it:
//     owns users, groups, tokens, permissions, roles, projects, environments,
//     LDAP, SAML, OIDC, sessions and SCIM; phases P4, P11, P12, P21 and P22.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", "Access and identity", and "Composition root".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders", "Composition and HTTP" and "Names the migration
//     introduces".
//   - Decision 0005:
//     docs/research/decisions/0005-authentication-and-tokens.md: the token
//     binding keeps issuance and revocation rules by calling the service.
//   - Decision 0006:
//     docs/research/decisions/0006-authorization-native-permission-model.md,
//     "Once per request": Authorize is the middleware's single evaluation,
//     and For evaluates only a principal the middleware did not see.
//   - Decision 0013:
//     docs/research/decisions/0013-projects-and-environments.md: Projects
//     returns environments as stored.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md:
//     Current refreshes the credential that replays recheck, and the API
//     restriction is read on every check.
//   - Plan: docs/implementation/plan.md#p9d-modular-monolith-migration,
//     #p4-identity-and-authorization,
//     #p11-projects-webhooks-retention-replication,
//     #p12-descriptor-export-system-configuration-ldap,
//     #p21-browser-and-enterprise-authentication,
//     #p22-scim-and-identity-lifecycle.
//   - https://github.com/weaveplatform/artifactweave/issues/966
//
// # Status
//
// Implemented P9d: New, Module and the store-only bindings, binding every
// access/api contract over access core's authenticator, evaluator and token
// service and the store. The module's routes and background work (target
// layout, "Access and identity") stay in the server and app for now. P12
// (LDAP-01): the LDAP binding over access/core/ldap, through which the
// descriptor writes the connections the Access LDAP API serves. CFG-04: the
// security policy binding, through which the descriptor writes the lock,
// expiration and password encryption policies the REST APIs write, with their
// rules. P21 (HSSO-01, HSSO-02): the HTTP SSO settings binding over
// access/core/httpsso, which HTTP SSO login reads. P14 AFED-01 (#2003):
// IdentityApplierOf, the IdentityApplier binding over
// access/core/identitysync (bind_identity_federation.go); the IdentityFeed is
// bound on the composite store. P15 KEY-01 (#2080): TrustedKeysOf, the
// TrustedKeys binding over access/core/trusted (bind_trusted_keys.go), which
// builds the service on each call so that New still calls no store method.
// P24 RB-01 (#2839): the KeypairEnsurer binding on keys (bind_keys.go),
// which stores a pair and, when its name is held, returns the stored one
// (TestUnitEnsureKeypair).
// P15 KEY-02 (#2085): BundleSigningKeysOf, the BundleSigningKeys binding over
// port.BundleKeyStore (bind_bundle_keys.go), whose Add and Rename are
// access/core/trusted's, which checks the key material with
// platform/keymaterial, derives the fingerprint and makes the first key the
// default in one transaction. P15 RB-09 (#2091): the
// DestinationPermissions binding over access/core/permission
// (bind_destinations.go), which serves Distribution's permissions as the
// destination sections of the stored permissions and answers Covers; the
// Tokens binding's Refresh, List, RevokeID and RevokeRefresh, with Refresh's
// refusals as the contract's sentinels. P17 HOOK-08 (#2263):
// RegisterTokenGate, and the token expiry sweep's schedule (EnsureSchedules,
// ScheduleHandlers: access:token-expiry, hourly), which internal/app runs on
// the platform scheduler. DRIFT-03f moved the rules the root held into
// core: the identity refresh and snapshot to core/authz, bundle key
// admission to core/trusted, AccessChange to core/permission, the repository
// binding, removal and share to core/project, the security policy check and
// write to core/identity, the session lifetimes, approval realms, browser
// eligibility and MFA policy adapter to core/session, the anonymous access
// write to core/authn and the MFA status read to core/federated. What
// remains in the root constructs and binds; EnsureSchedules is start-up
// wiring on the platform scheduler's backend.
//
// # Testing
//
//   - TestUnitNew: a store is required and New calls none of its methods;
//     without the services their fields are nil interfaces and every other
//     contract is bound, and Settings is published.
//   - TestUnitTokenExpirySchedule (schedule_test.go): the sweep's schedule
//     created once, its handler announcing through the registered token
//     gate with the trigger's fence, and nothing without a token service.
//   - TestUnitAuthenticatorBinding, TestUnitAuthorizerBinding,
//     TestUnitTokensBinding: each method over the in-memory store and access
//     core's services, the rechecks reading the module's token records, and
//     a call inside a transaction taking part in it.
//   - TestUnitAuthorizerErrors: Authorize's, For's and Decide's error
//     texts, each with a nil Decider.
//   - TestUnitStoreBindings: Keys, Identity, Projects, AnonymousAccess and
//     Restrictions, through API and the store-only constructors, return the
//     store's answers and its errors as it gave them.
//   - TestUnitTrustedKeysBinding: API().TrustedKeys and TrustedKeysOf
//     add, ensure, list, find by alias, verify and delete over the store,
//     with the contract's sentinels and each key's type.
//   - TestUnitBundleSigningKeysBinding, TestUnitBundleSigningKeysRefuse,
//     TestUnitBundleSigningKeyJSON, TestUnitBundleSigningKeysAddRollsBack:
//     API().BundleSigningKeys and BundleSigningKeysOf add, default, rename
//     and delete over the store; key material that does not check is
//     kernel.ErrInvalid with a message free of it; no JSON encoding carries
//     the private key or passphrase; a failed Add keeps nothing.
//   - TestUnitLDAPBinding: API().LDAP and LDAPSettingsOf plan, apply and
//     list through access/core/ldap, inside the caller's transaction.
//   - TestUnitModuleExternalBinding, TestUnitLDAPBindingKeepsSwitchOffForExternalProviders:
//     API().External is nil without Deps.External and bound with it, and
//     the LDAP binding counts its providers when a change leaves no
//     connection enabled.
//   - TestUnitSecurityPolicyBinding, TestUnitSecurityPolicyForget: API().Security
//     and SecurityPoliciesOf read the defaults, refuse with the REST rules,
//     write inside the caller's transaction, unlock when locking is turned
//     off, and drop the authenticator's cached policies.
//   - TestUnitStagesBinding: API().Stages finds the global stages and the
//     project's own and no other project's, and API().Stages reads a
//     project's lifecycle and the global one.
//   - TestUnitItemGrants, TestUnitAccessChange: the scans' target order and
//     paging, their error texts, and AccessChange at exactly its limit and
//     one past it.
//   - TestUnitDestinationPermissionsBinding, TestUnitDestinationCovers:
//     the Distribution view's writes, reads and refusals as kernel
//     sentinels, and coverage for an administrator, anonymous, user and
//     group grants and narrowed tokens.
//   - TestUnitTokensRefreshListRevoke: Refresh's refusals, List by
//     description across store pages, and revocation by id and by refresh
//     token.
package access
