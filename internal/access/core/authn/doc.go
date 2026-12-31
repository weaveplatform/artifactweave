// Package authn authenticates requests and seeds the built-in principals
// (decision 0005): a user name and password, an access or reference token
// and a registry token each become a kernel.Principal, and a principal kept
// for work that outlives its request is rechecked against current state
// before that work acts for it. Passwords are Argon2id hashes in PHC string
// form, so the cost parameters travel with each hash and can be raised
// without breaking the hashes already stored.
//
// # Role
//
// access module, core layer: the authenticator. The request middleware in
// access/adapters/http and the access module's binding of the access/api
// Authenticator call it; other modules reach it only through access/api.
// It also evaluates a request's permissions once (Authorize), carries the
// principal and its decider in the context (WithAuthorized, DeciderFrom),
// and seeds the users, group, permissions and system repositories
// (build-info and release bundles) a fresh instance starts with. The package imports the standard library,
// golang.org/x/crypto/argon2, the kernel, platform/settings, platform/tx
// (the seed's transaction) and platform/httpkit/apierror, the module's api,
// core/authz, core/model and core/port, and artifacts/api for the
// Repositories through which the seed creates the system repositories.
//
// # Inputs
//
//   - NewAuthenticator: the user store, the settings store (the anonymous
//     access switch, internal password login, the lock, expiry and password
//     encryption policies and the Access lock settings that suspension
//     follows) and Options: the
//     verified-password cache, the hash cost and concurrency, the
//     TokenVerifier, the group store that a transient user's automatic
//     groups come from, the API restriction store, and the external
//     Directory with the transaction runner and guard its logins are
//     published under; External, the external identity providers' side of
//     publication (access/core/federated), and ExternalPasswords, the hook
//     for password-checking providers such as Crowd (ruling R11).
//   - PublishExternal: an ExternalLogin a provider adapter verified.
//   - Basic, Token and ExpiredToken: the credentials a request presents.
//   - Current, CurrentRegistry and RestoreDownload: a principal verified
//     earlier, or the reference a download envelope carries, with the token
//     store.
//   - Authorize: authz.Sources and the principal.
//   - Seed and SeedHashed: a SeedStore (the users, groups, permissions,
//     settings and transaction the seed writes in), the artifacts module's
//     Repositories over the same unit of work, the admin password or its
//     hash, and the time. Seeded needs only the settings.
//
// # Outputs
//
//   - A kernel.Principal, or one of the kernel's credential sentinels
//     (ErrBadCredentials, ErrAccountLocked, ErrPasswordExpired and
//     ErrAPIRestricted) or the package's own (ErrBasicAuthDisabled,
//     ErrLoginSuspended, ErrHashFormat and ErrInvalidToken).
//   - From Authorize, the principal as the evaluator decides it with its
//     *authz.Decider, which WithAuthorized stores in a context and
//     DeciderFrom reads back.
//   - Password hashes (HashPassword, HashPasswordWith) and their check
//     (CheckPassword), and the stored policies with their defaults.
//   - SetAnonymousAccess: the anonymous access switch AnonymousAllowed
//     reads, written under the project guard in one transaction.
//   - The built-in principals, the build-info and release-bundles
//     repositories and the seed marker, written in one transaction (Seed).
//
// # Invariants
//
// The application supplies Options.Failures from core/login so counters, a
// new locked status and user.locked commit together. Failed event persistence
// rolls back that account mutation without changing authentication refusals.
// Embedders without this recorder retain the documented counter-only path.
//
//   - A credential reference never authenticates a new request: Current,
//     CurrentRegistry and RestoreDownload only recheck a credential that
//     Basic or Token verified, against the user, token, policy and
//     anonymous access state now, and never keep, forward or verify a
//     password or token again.
//   - An unknown user costs the same hash as a known one, so the time a
//     wrong answer takes does not tell which user names exist.
//   - The seed writes everything or nothing, and an instance that loses
//     the race to seed a shared database reports false, not an error.
//   - The seed stages no lifecycle event: it writes under
//     port.QuietLifecycleChanges, because the group and users it creates
//     are an installation's starting state and not a change to it (research
//     45, SR-51; P22 ruling R25). Nothing else may use that marker.
//   - The internal password is checked before any directory, so the local
//     administrator logs in while every directory is unreachable [I]. No
//     directory I/O runs inside a transaction: Directory.Login answers
//     first, then one guarded transaction rechecks that the accepting
//     connection is still enabled and unchanged and the user still enabled,
//     and only then creates the user (auto_create_user, realm ldap, the
//     directory's email, the connection's profile_updatable, the auto-join
//     groups) or refreshes its email and last login. A login that fails any
//     recheck stores nothing and returns no principal. In the same
//     transaction Directory.PublishGroups makes a fresh login's directory
//     groups a stored user's LDAP memberships, and the principal is built
//     from the user as it then stands, so the request already acts through
//     them.
//   - An external sign-in (external.go) is published the same way:
//     PublishExternal's one guarded transaction rechecks the provider's
//     revision (External.Current), refuses a locked, disabled or invited
//     user and a user deleted since the sign-in was checked, links by
//     folded name alone, never by email, refuses a stored administrator of
//     another realm (research 44, XR-04), records the provider's stable
//     subject, refreshes the email by realm, and only then adds the
//     provider's groups (External.PublishGroups). Its principal is a
//     password principal whose revision is the provider's proof, so Current
//     rechecks it, the administrator rule included. No refusal counts
//     toward the lock policy or the suspension. The ExternalPasswords hook
//     is asked after the directories, and the two combine as connections
//     do: an acceptance, then a refusal, then a failure to answer.
//   - A user SCIM created is pending its first sign-in
//     (model.User.SignInPending; research 45, "First sign-in of a
//     provisioned user"). admitPending (pending.go) runs inside the same
//     guarded transaction that publishes a directory or an external
//     sign-in, after every other refusal: a pending user passes only
//     through the designated provider (ExternalLogin.Designated, or
//     Options.ProvisionedViaDirectory for a directory), which clears the
//     mark in that transaction. Any other provider is refused as
//     kernel.ErrBadCredentials with nothing stored and no failed login
//     counted, and one warning is logged after the transaction has
//     returned. Only the stored mark decides. A recheck
//     (currentPasswordProof) refuses a password or provider principal
//     whose user is pending, so a transient session opened under a name
//     before SCIM created it does not act as the provisioned user.
//   - Registered external providers count like directories toward the
//     internal password switch (externalEnabled, forceInternalPasswords).
//   - A directory outage is no failed login: it counts toward neither the
//     lock policy nor the suspension. A refusal counts as a wrong internal
//     password does.
//   - Internal password login off (basic_authentication_enabled false)
//     turns off internal passwords and the encrypted passwords standing for
//     them, never a directory's: with a directory enabled every Basic
//     password goes to it, a local user's included; with none, a password
//     login or its recheck writes the switch back on (7.161.26's
//     SecurityUtils.forceEnableBasicAuthIfNeeded), and only when that
//     cannot be done does every password answer ErrBasicAuthDisabled. No
//     user is exempt, the local administrator included (decision 0019).
//   - The password encryption policy: required refuses a clear-text
//     password outside a UI request (WithUIRequest) with
//     ErrClearTextPassword before the user is read, unsupported refuses the
//     encrypted password, and Current rechecks both.
//   - A directory login's principal carries the login's proof as its
//     PasswordRevision, so Current, CurrentRegistry and RestoreDownload end
//     it as soon as the connection is disabled, changed or deleted.
//
// # References
//
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md.
//   - Decision 0006: docs/research/decisions/0006-authorization-native-permission-model.md
//     (Authorize and the decider in the context).
//   - Decision 0019: docs/research/decisions/0019-human-authentication-tiers.md
//     (local users and tokens first, then LDAP with the local administrator
//     as fallback).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md.
//   - Research: docs/research/05-platform-identity-and-security-apis.md (the
//     built-in principals) and docs/research/21-oidc-token-exchange.md
//     (transient users).
//   - Research 45: docs/research/45-scim-provisioning.md, "First sign-in of
//     a provisioned user" (SR-30 to SR-34).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (core/authn), "Access and identity" (its files) and
//     "Package mapping" (the package mapping row).
//   - Plan: docs/implementation/plan.md#p4-identity-and-authorization and
//     #p9d-modular-monolith-migration, epic ACC
//     (https://github.com/weaveplatform/artifactweave/issues/940).
//   - https://github.com/weaveplatform/artifactweave/issues/1064
//
// # Status
//
// Implemented P4: Basic authentication and the seeded principals (pull
// request 56), token authentication (pull request 95), the lock and expiry
// policies (pull request 97), a request's permissions evaluated once (pull
// request 101), the basic authentication switch (pull request 105), refresh
// with an expired access token (pull request 108) and the identities of OIDC
// exchanged tokens (pull request 145). Registry tokens came with the Docker
// registry (pull requests 246 and 305), and later changes aligned token
// expiry, transient users and the admin scope with 7.x (pull request 449)
// and added login suspension (pull request 470). P9 added the rechecks for
// work that outlives its request: Current (pull request 648),
// CurrentRegistry (pull request 664) and RestoreDownload (pull request 674);
// API restrictions came with retry safety and bounded API execution (pull
// request 905). Moved here in P9d, where the seed creates the build-info
// repository through the artifacts module's Repositories. P12 added
// directory logins (LDAP-02, #1833), then internal password login as 7.x's
// "Disable Internal Password Login" beside directories and the password
// encryption policy (CFG-04, #1828), then the LDAP group memberships a fresh
// directory login publishes (LDAP-03, #1834). P15 seeds the release-bundles
// system repository (RB-04, #2083). The guarded write of the anonymous
// access switch (anonymous.go) moved here from the module root (DRIFT-03f).
// P22 LIFE-01a (#2689) adds the first-sign-in gate of a provisioned user
// (pending.go) with Options.ProvisionedViaDirectory, SCIMSignInProvider and
// Log, and ExternalLogin.Designated.
//
// # Testing
//
//   - auth_test.go: TestMain lowers the hash cost for the package's tests;
//     TestUnitHashAndCheck, TestUnitProductionHashParams,
//     TestUnitHashParamsReachTheHashAndTheDummy,
//     TestUnitCheckPasswordRejectsMalformedHashes, TestUnitRequire,
//     TestUnitBasic, TestUnitBasicErrors, TestUnitAnonymousAllowed and
//     TestUnitCacheBound.
//   - token_test.go: TestUnitTokenPrincipal, TestUnitExpiredToken,
//     TestUnitEncryptedPasswordToken, TestUnitOIDCTokenIdentities,
//     TestUnitTransientTokenScopes and TestUnitRegistryTokenPrincipal.
//   - policy_test.go: TestUnitPasswordExpired, TestUnitLockoutThroughBasic,
//     TestUnitLockBeforeSuspensionAndPassword, TestUnitExpiryThroughBasic
//     and TestUnitPolicyReadErrors.
//   - suspension_test.go: TestUnitSuspensionDelay,
//     TestUnitSuspendedForMessage, TestUnitSuspensionThroughBasic,
//     TestUnitSuspensionBeforeHashing, TestUnitSuspensionSettings,
//     TestUnitSuspensionsBounded and TestUnitSuspensionsForgetStale.
//   - current_test.go, current_registry_test.go and download_test.go:
//     TestUnitCurrentPrincipalRechecksIdentity,
//     TestUnitCurrentRegistryKeepsGrantAndRechecksCredential,
//     TestUnitDownloadCredentialRestoration and
//     TestUnitDownloadCredentialRejectsUnverifiedAndMixedReferences.
//   - api_restriction_test.go: TestUnitAPIRestrictionCredentialsAndRecovery.
//   - directory_test.go, over a fake Directory: TestUnitDirectoryNeedsPublication,
//     TestUnitDirectoryAutoCreate, TestUnitDirectoryTransient,
//     TestUnitDirectoryAndInternalPasswords, TestUnitDirectoryRefusals (a
//     user disabled or locked and a connection changed while the directory
//     answered), TestUnitDirectoryPublicationFailures and
//     TestUnitDirectoryPublishesGroups. The real
//     directory and both SQL stores are access/adapters/ldap's
//     TestAccLDAPLoginPublication and test/server/access's TestAccLDAPLogin.
//   - external_test.go, over a fake External: TestUnitExternalNeedsPublication,
//     TestUnitExternalAutoCreate, TestUnitExternalTransient,
//     TestUnitExternalRefusals, TestUnitExternalLinking (with
//     email_only_match), TestUnitExternalPasswordsHook and
//     TestUnitExternalInternalPasswordSwitch. The real registry and linking
//     are access/core/federated's tests.
//   - pending_test.go: TestUnitPendingUserGate (pending by designated by
//     provider kind, the directory included; nothing stored and one warning
//     per refusal, logged outside the transaction),
//     TestUnitPendingUserGateSession (rechecks before and after the mark is
//     cleared) and TestUnitPendingUserGateEdges. The assembled server is
//     test/server/access's TestAccSCIMFirstSignIn tests.
//   - username_test.go: TestUnitUsernamesFold and TestUnitUsernameLockFolds
//     (logins, locks and restrictions name a user in any case, #1432).
//   - authorize_test.go and principal_test.go: TestUnitAuthorize,
//     TestUnitDeciderFrom, TestUnitWithAuthorized and
//     TestUnitDeciderSharedWithAccessAPI (one context key for this package
//     and access/api).
//   - seed_test.go: TestUnitSeedInMemory, TestAccSeedSQLite,
//     TestAccSeedPostgres, TestUnitSeedLosesARace and TestUnitSeedErrors,
//     with a stand-in for the artifacts Repositories (internal/app's seed
//     tests check the real one). The two acceptance tests seed the
//     metadata store's SQLite and PostgreSQL stores; the PostgreSQL test
//     needs Docker and skips without it.
//     TestUnitSeededAt reads the seed time back, and a store without one is
//     a failure.
//   - seed_lifecycle_test.go: TestUnitSeedStagesNoLifecycleEvent (the seed
//     reports nothing to a collector bound around it, a group write after
//     it does, and a seeded in-memory store's outbox is empty).
//   - anonymous_test.go: TestUnitSetAnonymousAccess (the switch written in
//     the caller's transaction, and nothing behind a refusing guard).
//
// The other tests run on the metadata store's in-memory store.
package authn
