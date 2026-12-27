// Package accesstest gives other modules' tests the real access module over a
// store: the authenticator, the permission evaluator and the token service
// that a running server builds, bound through access.New as app binds them,
// so that a test authenticates and authorises without importing access
// internals. It also holds the controlled identity providers P21's sign-in
// tests run against: models of a SAML IdP, an OpenID Provider, the GitHub,
// Google and Cloud Foundry UAA OAuth APIs, Crowd's REST API and a trusted
// reverse proxy, each of which misbehaves on demand.
//
// # Role
//
// access module, test support: the real access module for other modules'
// tests, and the access module's supported entry point for them (decision
// 0044). Any module's test files may import it, as test support (dependency
// rule 1). It imports its own module root under rule 7's one named
// exception, which lets a module's test kit <m>/<m>test import its own root
// <m> and nothing wider. Tests that need access's answers without a store
// use the access/api/accessapitest fakes instead. The identity-provider
// fixtures are protocol-level models, apart from SignInProviders, the
// session-level sign-in model of ID-03; they model the protocol, not any vendor's product (owner
// decision 3), and stand in for a vendor IdP container (revised ruling
// R1).
//
// # Inputs
//
//   - A testing.TB, which New and Over fail when the module cannot be built,
//     and which Middleware reports a failed authorisation to.
//   - A Store, access.Store with the instance identity, holding the users,
//     groups, permissions, settings, tokens and API restrictions that every
//     answer reads: a fresh in-memory store from New, the access module's
//     and the platform's in-memory stores over one unit of work, or the
//     test's own through Over.
//   - The options: WithNow, WithTokens, WithTokenVerifier and WithSettings.
//   - For the identity-provider fixtures, a testing.TB that each Start
//     function fails on a key or server it cannot make and whose Cleanup
//     stops the fixture; the identities a test queues (SAMLIdentity,
//     Identity, OAuthUser), each with the faults it chooses; the service
//     provider metadata a SAML provider trusts, the clients an issuer
//     registers, Crowd's application and users, and the proxy's options.
//
// # Outputs
//
//   - Kit.API: the module's accessapi.API, as app's module publishes it.
//   - Kit.Authorize: a context carrying an authorised principal and its
//     decider.
//   - Kit.Decide: a decider for a subject that no request authenticated.
//   - Kit.Middleware: a middleware that authorises each request's principal.
//   - Kit.Verify: the stored record of a token the kit's token service
//     issued.
//   - Kit.RotateTokenKeys: a rotated signing key, for the token keys an
//     access-federation peer is sent.
//   - HashPassword and ErrLoginSuspended: cheap password hashes for the
//     users a test stores, and the suspended-login sentinel, which the
//     kernel does not declare.
//   - DirectoryUsers (Alice, Bob, Carol, Dave and Erin) and SeedDirectory:
//     the users an LDAP test directory holds, with their passwords and
//     emails, and the seed that writes them into a containertest OpenLDAP
//     container. Carol has no password, so her binds always fail; Erin's
//     name holds the characters a DN and a filter must escape.
//   - ProjectAdministration: real project lifecycle operations over a composite
//     store and canonical repository API for SQL rollback/concurrency proofs.
//   - The access records a test stores (User, Group, Permission, Token,
//     Project, Role and the rest), the store ports a fake wraps (UserStore
//     with UserFilter, PermissionStore with PermissionQuery, TokenStore
//     with TokenFilter, and APIRestriction) and
//     the constants a test sets (UserDisabled, UserLocked and
//     RoleCustomGlobal): aliases of access/core/model and access/core/port,
//     which a test outside access may not import.
//   - The permission, user and group wire converters for bundled-schema
//     contract tests, forwarded to the access model.
//   - StartSAMLIdP: a pair, Primary and Other, of SAMLProvider, which serves
//     signed metadata (Metadata, MetadataURL), names what a service
//     provider's settings need (EntityID, SSOURL, Certificate), answers
//     AuthnRequests by HTTP-Redirect or HTTP-POST (SignIn), records them
//     (Requests), answers IdP-initiated Responses (Unsolicited), addresses a
//     Response to another listed ACS (SAMLIdentity.ACS), and injects
//     SAMLFaults: wrong-signature, wrapped-assertion, wrong-issuer,
//     wrong-audience, expired, replayed-assertion, wrong-in-response-to,
//     unsigned and sha1.
//   - StartIssuer: a pair, Primary and Other, of OIDCProvider, with
//     discovery, a JWKS with x5c and x5t#S256, the code flow with PKCE,
//     userinfo, Rotate, Requests and SignIn, and the Faults wrong-nonce,
//     wrong-issuer, wrong-audience, hs256, alg-none, unknown-kid, empty-sub,
//     no-auth-time, old-auth-time and rotated-key.
//   - StartGitHub, StartGoogle and StartUAA: an OAuthProvider serving the
//     type's authorize, token and user endpoints (AuthURL, TokenURL,
//     APIURL), recording each request's redirect_uri, with the faults
//     error-answer, wrong-state and missing-email.
//   - StartCrowd: a Crowd model of authentication, sessions with validation
//     factors, users, paged nested groups and the cookie configuration,
//     with AddUser, IssueToken, ExpireToken, Fault (down, 5xx, slow,
//     redirect, malformed, and a 5xx of the group endpoint alone) and
//     Calls.
//   - StartTrustedProxy: a Proxy asserting a remote-user header over plain
//     HTTP, optionally passing the client's header, forging forwarded
//     headers, duplicating the header and dialing from a chosen loopback
//     source, with URL and Requests.
//   - NewSignInProviders: a model of the approval page's browser sign-in
//     providers over a chi model IdP (SignInProvider), with the federated
//     registry they publish through (External, Publisher), the Source and
//     Adapter the router takes, and the settings and optional
//     Revalidator and SignOuter a test toggles (SetRevision, SetEnabled,
//     SetAutoCreate, SetUser, SetRevalidator, SetSignOuter, Counts).
//   - OktaUserSteps, OktaGroupSteps, EntraUserSteps and EntraGroupSteps: the
//     SCIM requests each provider documents, one SCIMStep per request with
//     the URL of the page that shows it, and SCIMStepNames and SCIMStepNamed.
//     Okta documents no user delete and Entra no replacement of a group's
//     members, so those two sequences lack that step.
//   - NewOktaSCIM and NewEntraSCIM: a SCIMClient that sends a sequence to a
//     server with a bearer token and the headers its provider documents
//     (Do, Run, Requests), and returns each SCIMAnswer unjudged.
//   - Every fixture but the proxy and the sign-in model: URL, CAPEM,
//     CertPool and Calls.
//
// # Invariants
//
//   - The kit builds the module as app does: the authenticator over the
//     store's users and settings, with its groups, its API restrictions and
//     the token verifier, then access.New. Only the costs differ, so tests
//     stay fast: passwords hash with 64 KiB and one pass, and signing keys
//     have 1024 bits.
//   - Authorize and Middleware store a principal and its decider together,
//     with accessapi.WithCaller, never the principal alone, so a handler
//     finds the decider the server's middleware would have stored (decision
//     0006, "Once per request").
//   - Middleware reports a failed authorisation with tb.Errorf and answers
//     500. It never calls tb.Fatal, which must not run off the goroutine
//     running the test, where handlers may run.
//   - Every answer reads the store when it is asked for, so what a test
//     stores after building the kit applies from its next call.
//   - Every identity-provider fixture but the proxy serves TLS on loopback
//     under a CA made for it alone, so a client trusting one fixture's
//     CertPool is refused by every other. The proxy serves plain HTTP,
//     because HTTP SSO trusts the TCP peer.
//   - Keys are generated in each Start function, never committed.
//   - A fixture never validates what a client must validate: it only signs
//     and misbehaves. A fault named for an issuer still signs with the
//     trusted key, so only the issuer check can refuse it.
//   - The fixtures expose plain types, so test packages import accesstest
//     and no access internals (decision 0044).
//   - The SCIM sequences and clients are scripted: replays of the requests
//     Okta and Microsoft document, not Okta, not Microsoft Entra ID and not
//     evidence from either service (owner decision 38). A step is written only
//     if research 45's "Provisioning clients" table records it for that
//     provider, and a client never validates an answer, retries or sends a
//     request the table does not show.
//
// # References
//
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules" (rule 7's named exception) and "Names the migration
//     introduces".
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md:
//     the kit's tokens are the real service's, so tests never mint them by
//     hand.
//   - Decision 0006:
//     docs/research/decisions/0006-authorization-native-permission-model.md,
//     "Once per request": the kit evaluates through the Authorizer the server
//     uses, so test outcomes match production.
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md:
//     tests run against the real module over an in-memory or SQL store, not
//     a fake.
//   - Plan: docs/implementation/plan.md#p9d-modular-monolith-migration, "ACC
//     tickets (access module)".
//   - https://github.com/weaveplatform/artifactweave/issues/1007
//   - The identity-provider fixtures:
//     https://github.com/weaveplatform/artifactweave/issues/2628, ruling R8
//     (the SAML hardening the faults cover) and decision 0015
//     ("Verification"): protocol models stand in for vendor IdPs.
//   - The SCIM sequences: docs/research/45-scim-provisioning.md, "Provisioning
//     clients", which records each request with the page it was read from and
//     the read date (2026-12-23), and owner decision 38.
//   - The OAuth models' paths: JFrog's OAuth SSO page,
//     docs.jfrog.com/administration/docs/oauth-sso, "Add a New OAuth
//     Provider" (read 2026-12-21). Crowd's shapes: Atlassian's "Crowd REST
//     Resources" and "JSON Requests and Responses" (read 2026-12-21).
//
// # Status
//
// Implemented P9d. Over takes the access Store with the instance identity
// (https://github.com/weaveplatform/artifactweave/issues/1073), and New
// builds over the access module's and the platform's in-memory adapters
// (https://github.com/weaveplatform/artifactweave/issues/1098). The record
// and port aliases serve the tests that named access internals
// (https://github.com/weaveplatform/artifactweave/issues/1100). The
// identity-provider fixtures are implemented P21
// (https://github.com/weaveplatform/artifactweave/issues/2628).
//
// # Testing
//
// A test outside access that needs an authenticator, a decider or tokens
// builds them with this kit (Over, Authorize, Middleware, Decide, API,
// Verify, HashPassword) rather than from access internals;
// TestUnitTestsAvoidAccessInternals (internal/layout) enforces it outside
// the composition root and the server suites.
//
// The kit's own tests:
//
//   - TestUnitAuthorizeAndDecideReadTheTestStore: a permission the test
//     stores allows a read through Authorize and Decide, and without it the
//     read is denied; Over keeps the test's store and settings, and
//     Authorize keeps the binding's error text.
//   - TestUnitAnonymousAccessOffGrantsNothing: with anonymous access off,
//     the anonymous principal gets nothing.
//   - TestUnitMiddleware: the principal and decider the middleware stores
//     read back through the kernel, access/api and authn.DeciderFrom; a
//     failed authorisation is reported on the test and answers 500.
//   - TestUnitWithTokens: the instance identity is created when missing and
//     kept when present, the signing key exists once the kit is built, an
//     issued token verifies, and a store that cannot give the identity or
//     the keys fails the test; without the option every token is refused.
//   - TestUnitVerify: the record of an issued token, on the kit's clock, and
//     a failed test on a kit without a token service.
//   - TestUnitRotateTokenKeys: a rotation adds a shared key, runs the
//     rotation callbacks and keeps the old key verifying; a kit without a
//     token service fails the test.
//   - TestUnitWithTokenVerifier: the verifier answers the authenticator,
//     with or without the token service, and a transient user joins the
//     store's auto-join groups.
//   - TestUnitHashPassword: the cheap hash passes Basic, and the store's API
//     restrictions apply.
//   - TestUnitErrLoginSuspended: a suspended login matches
//     ErrLoginSuspended until the kit's clock passes the suspension.
//
// The identity-provider fixtures' own tests. Each fault is proven by a
// minimal client written in the test:
//
//   - TestUnitSAMLIdPFaults: crewjam/saml's ParseResponse accepts the clean
//     answer and refuses wrong-signature, wrapped-assertion, wrong-issuer,
//     wrong-audience, expired, wrong-in-response-to and unsigned, each for
//     its own reason. ParseResponse alone accepts replayed-assertion and
//     sha1, which shows each is otherwise valid; the test's replay set
//     refuses the first and its signature-algorithm check the second, as do
//     the library's opt-in ReplayCache and RejectSHA1Signatures.
//   - TestUnitSAMLIdPWrappedAssertionShape: the XSW fault wraps the signed
//     assertion inside an unsigned one naming mallory.
//   - TestUnitSAMLIdPBindingsAndRequests: signed metadata, both bindings,
//     recorded requests, unsolicited Responses and the refusals.
//   - TestUnitSAMLIdPSHA1Sum: the SHA-1 the fault signs with matches
//     crypto/sha1.
//   - TestUnitIssuerFaults: go-oidc's verifier refuses wrong-issuer,
//     wrong-audience, hs256, alg-none, unknown-kid and rotated-key; the
//     test's nonce, subject and auth_time checks, which go-oidc leaves to
//     its caller, refuse wrong-nonce, empty-sub, no-auth-time and
//     old-auth-time; the clean sign-in is accepted.
//   - TestUnitIssuerRotatedKeyNeedsAFreshKeySet: a cached key set still
//     accepts the dropped key, and the JWKS publishes two keys after two
//     rotations.
//   - TestUnitIssuerEnforcesPKCE: a mismatched code_verifier is refused
//     with invalid_grant, and the matching one succeeds.
//   - TestUnitIssuerEndpoints: userinfo, and the refusals of authorize and
//     token.
//   - TestUnitOAuthProviders and TestUnitOAuthProvidersGitHub: a sign-in
//     through each model, its user document and each fault.
//   - TestUnitCrowdModel: every endpoint and fault toggle, with call
//     counts.
//   - TestUnitTrustedProxy and TestUnitTrustedProxyBadTarget: the header
//     overwritten by default, passed through on request, another spelling
//     passed through, forged forwarded headers, duplicates, and the
//     loopback source on Linux.
//   - TestUnitFixturesTLS: a client from each fixture's CertPool or CAPEM
//     verifies it, a client trusting another fixture is refused, and the
//     request is counted.
//
// The scripted SCIM sequences and clients' own tests:
//
//   - TestUnitSCIMStepsCiteTheirSource: every step of the four sequences
//     names an https page on its provider's documentation host, has a method
//     and a path, uses only the five placeholders and is JSON once they are
//     substituted; step names are unique and each sequence's names equal the
//     list written in the test.
//   - TestUnitSCIMClientSendsTheSteps: each client runs its sequences against
//     a recording chi server over TLS, and the method, path, query, body and
//     headers received equal the step after substitution, byte for byte.
//   - TestUnitSCIMClientFailsOnMisuse: an unsubstituted placeholder, an
//     unknown variable, a value that needs escaping and a transport error
//     fail the test, and a status never does.
package accesstest
