// Package crowd is the access module's Atlassian Crowd client and its
// approval-page cookie sign-in: our own net/http client of Crowd's
// usermanagement REST API (owner decision 9), with no Crowd library.
//
// # Role
//
// access module, adapter layer (Crowd). Client implements
// access/core/crowd's Server; the composition root (internal/app) gives it
// to core/crowd's Logins, which the authenticator asks after the internal
// password and every LDAP connection, and to SignIn, whose Provider and
// Adapter the approval page lists and mounts (access/adapters/http/login).
// No core package imports it (decision 0044, dependency rules).
//
// # Inputs
//
//   - A core/crowd Snapshot: the settings, the sealed application password
//     and the revision, read outside any metadata transaction.
//   - A user name and password (Basic or the approval page's password
//     form), or the browser's Crowd SSO cookie on the callback
//     GET /ui/native-login/sso/crowd, with the raw TCP peer as the
//     remote_address validation factor.
//   - Client's options: the revocation set, the CA pool (the system's when
//     nil), the per-call timeout (10 s when zero), and, for tests, the
//     resolver and the environment-proxy function.
//   - SignIn's native_login.enabled and native_login.origin, the router's
//     own values, and the session service's clock.
//
// # Outputs
//
//   - The Server calls: a Crowd user, a session's user name, nested group
//     names (at most core/crowd.MaxGroups), the cookie configuration;
//     core/crowd.ErrRefused for a 400, a 404 token or an inactive user, and
//     a *core/crowd.ServerError for a 401 (the application's own
//     credentials), a 5xx, a timeout, a connection failure, a redirect or an
//     unreadable answer. No error, log line or metric holds a password, a
//     token or the application password.
//   - SignIn's login.Provider ("Sign in with Crowd"), with login.Revalidator
//     (session_validation_interval) and login.SignOuter
//     (DELETE /session/{token}); its login.Adapter's callback hands ID-03's
//     Complete the assertion and, as ProviderState, the token and the
//     validation factor, which never leave the server.
//
// # Invariants
//
//   - One outbound.Client per settings revision: a new revision builds a
//     new one, with server_url's origin (and the environment proxy's, when
//     use_default_proxy is on) granted as private, and closes the last. A
//     redirect is never followed, and every answer is read up to 1 MiB.
//   - The callback answers 404 before any Crowd call unless Crowd is
//     enabled, direct_authentication is off and native login is on with an
//     origin (owner decision 16).
//
// # References
//
//   - Research 05, "Crowd login":
//     docs/research/05-platform-identity-and-security-apis.md.
//   - Research 44: docs/research/44-external-identity-sessions-mfa.md.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - Atlassian, "Crowd REST Resources" and "JSON Requests and Responses".
//   - https://github.com/weaveplatform/artifactweave/issues/2634
//
// # Status
//
// Implemented P21: Crowd password sign-in, group synchronisation and the
// approval page's cookie sign-in (CRWD-02, #2634).
//
// # Testing
//
// Every test runs against the Crowd model (accesstest.StartCrowd), never
// live Crowd (owner decision 3): client_test.go's TestUnitCrowdClientFaults,
// TestUnitCrowdClientProxy and TestUnitCrowdClientPolicy, and
// revocation_test.go's TestUnitCrowdClientRevocation; login_test.go's
// TestUnitCrowdLogin tests of core/crowd's Logins through this client; and
// signin_test.go's TestUnitCrowdLoginCookieSignIn for the callback's,
// revalidation's and sign-out's error branches. The sign-in runs end to
// end in test/server/access's crowd_sso_test.go.
package crowd
