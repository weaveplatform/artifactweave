// Package accesshttp is the access module's HTTP adapter: the authentication
// middleware, the access spec's server and the artifactory spec's security
// partial, with every access handler, the API restriction middleware and the
// access contributions to the router's request handling.
//
// # Role
//
// access module, HTTP adapter layer. The composition root mounts what this
// package exports; nothing else in the module serves HTTP. It reaches the
// artifacts module only through artifacts/api, and it imports no server or
// router package: the router hands it what it needs from other modules as
// options and functions.
//
// # Inputs
//
//   - Driving: the router, which installs Authenticate with AuthnOptions,
//     PlusAsSpace, APIRecoveryContext and Server.CheckAPIRestriction, mounts
//     Server.RegisterRoutes, and embeds Server.Access and Server.Security in
//     the generated strict servers beside the generated stubs.
//   - Deps, from the composition root: the access API, the Store (the
//     access ports, the settings and the configuration documents), the
//     authenticator, the token service, the OIDC verifier, the settings,
//     the password cost, the compatibility version, the logger and the
//     artifacts module's Repositories, through which the handlers read
//     every repository.
//   - From the router, as functions: the health predicate and limit error
//     writer of CheckAPIRestriction, and the skips, registry predicates and
//     credential keepers of AuthnOptions.
//
// # Outputs
//
//   - Authenticate and AuthnOptions: the request's principal and its
//     decider on the context (kernel.Principal, authn.WithAuthorized).
//   - Server, built by New over Deps: AccessService and SecurityAPI, the
//     partial strict servers, and RegisterRoutes for the legacy token
//     routes.
//   - The router's contributions: PublicRoutes, SlashCollections,
//     DetailRules with RequestDetails, PlusAsSpace, APIRecoveryRequest,
//     APIRecoveryContext and Server.CheckAPIRestriction.
//
// # Invariants
//
//   - Authenticate decides in the order its comment lists (decision 0005):
//     self-authenticated routes and skips, then credentials, which answer
//     401 at once when they do not verify, then anonymous access, and only
//     then the public routes. An API key (X-JFrog-Art-Api, or X-Api-Key
//     after a blank one) is read first and alone, whatever the
//     Authorization header says, as 7.x's props filter reads it. A refused
//     key that is not blank answers 403, as does a NuGet client's refused
//     password, a locked account, an expired password and a suspended
//     login, each with the Basic challenge, as 7.x's entry point answers
//     them; the entry point's answers to its UI's requests carry no
//     challenge. An Authorization value 7.x reads no credential from,
//     such as "Basic Og==", "Bearer" without a token or another scheme,
//     counts as no credential at all, as do a blank X-JFrog-Art-Api and
//     Basic credentials naming the anonymous user while anonymous access
//     is off. The Access API takes no Basic credentials (accessBasic): the
//     right password answers 401 there.
//   - Every principal it lets through is authorised once, and handlers ask
//     that decider (decision 0006). Project administration additionally
//     rechecks credentials and authority under the project guard before
//     publishing its response or mutation, and so do the LDAP connection
//     operations, which never return a manager password.
//   - A key pair delete clears the repositories' references to the pair and
//     deletes it in one store transaction: a failure at any step leaves
//     both as they were.
//   - The trusted key operations are administrator-only and check the caller
//     before the store is reached. A create answers 201 with the key text
//     byte for byte as sent, the only status and body
//     artifactory_distribution_public_key accepts, and no refusal echoes key
//     material.
//   - Statuses, envelopes and error and log text are what JFrog's clients
//     and the operators' logs read, so they stay byte-identical.
//   - accessState, which both partials embed, defines no method named after
//     an operation, so the composite's depth-2 stubs never collide with it.
//
// # References
//
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md
//     (credential forms, the expired token refresh, the compatibility
//     version).
//   - Decision 0006:
//     docs/research/decisions/0006-authorization-native-permission-model.md
//     (the once-per-request decider and the permission APIs).
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md (API
//     restrictions and the recovery requests, bounded as before).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Dependency rules": a module reaches another only through its api).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" and "Access and identity" (the access module's HTTP
//     adapter), and the mapping in "Full package tree".
//   - https://github.com/weaveplatform/artifactweave/issues/1072
//
// # Status
//
// Implemented in P18 (SEC-06). The default ID-token verifier receives outbound revocation policy.
//
// Implemented P4 as the server root's access handlers: the legacy security
// and Access APIs, permissions, tokens and the OIDC exchange; API
// restrictions came with retry safety and bounded API execution (pull
// request 905). P9d split them into partial strict servers (WEB-07) and
// moved them here (WEB-09) and narrowed Deps.Store to the adapter's own
// Store (ACC-14).
// P11 PRJ-01 adds project lifecycle, environments, roles, direct memberships
// and global-role project discovery with current transactional management
// authority. Effective content grants and role-token policy remain PRJ-02.
// P12 LDAP-01 serves the LDAP connections (/access/api/v1/ldap/settings, with
// the provider's trailing-slash collection) through access/core/ldap.
// LDAP-02 (#1833) serves the connection test: the change is checked and
// completed under the administrator recheck in one guarded transaction,
// then Deps.LDAP binds to the directory outside it, and a failure answers
// 400 naming the step that failed (connect, tls, manager bind, search).
// Without Deps.LDAP the test answers 501.
// LDAP-03 (#1834) serves the LDAP group settings (/access/api/v1/ldap/groups,
// with the v2 provider's trailing-slash collection), the strategy defaults,
// and the search, import and refresh through access/core/ldap's Sync, whose
// directory calls run between ldapTx transactions; without Deps.LDAP the
// search and refresh answer 501. Create a Group and Replace or Create a
// Group import one directory group by name (import_from_ldap_group_setting)
// the same way, through Sync's FindNamed and PublishNamed.
// P15 KEY-01 (#2080) serves the trusted keys
// (/artifactory/api/security/keys/trusted: list, create with the key in
// public_key or the provider's key, and delete by kid) through
// access/core/trusted. P23 SIG-02 (#2765) serves each key's type, and the
// create takes the EC and Ed25519 keys evidence is signed with.
// P17 HOOK-08 (#2263): token creation runs its transaction through
// token.Service.GateCreates, and a token worker's refusal of a creation,
// refresh, OIDC exchange or revocation answers 403 with its message.
//
// P37 CLONE-01 (#2395): listing one's own tokens and revoking one without
// administrator rights accept the subject under the original's issuer on a
// clone (token.Service.Subjects).
//
// P24 STG-01 (#2836) serves the lifecycle stages (/access/api/v2/stages, with
// the trailing-slash collection) through access/core/stages. rewriteStageBody
// refuses a body that is not a JSON object before the generated decoder does,
// in the captured text.
// P24 STG-02 (#2837) adds the lifecycle (/access/api/v2/lifecycle,
// lifecycle.go) under the same rules.
//
// # Testing
//
//   - test/server/access/clone_tokens_test.go: TestAccCloneOwnerKeepsTokens
//     (on a clone a user lists, reads and revokes a token issued before the
//     backup, and still cannot read another user's).
//
// The unit tests here call the middleware and the partials directly over
// in-memory stores, without the router; TestUnitDeleteKeyPairIsOneTransaction
// checks the key pair transaction, and TestUnitLDAPConnectionTestAnswers the
// connection test without a directory client and with a failure that names
// no LDAP step; TestUnitLDAPGroupAnswers each group handler's answers and
// refusals over a scripted directory, and TestUnitLDAPGroupImportAnswers
// the group create and replace import. TestUnitTrustedKeys,
// TestUnitTrustedKeyRefusals, TestUnitTrustedKeysAdminOnly and
// TestUnitTrustedKeysStoreFailure cover the trusted key answers, both body
// forms, every 400, the administrator gate and a store failure, and
// TestUnitTrustedKeyTypeServed the type of every accepted kind of key and
// the refusal of the others. The route
// suites under test/server/access
// and the router's guards in app (its status, principal and ledger tables)
// reach the handlers through the router.
package accesshttp
