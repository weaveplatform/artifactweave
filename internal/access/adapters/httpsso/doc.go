// Package httpsso is the adapter for trusted-proxy HTTP single sign-on: the
// request boundary that decides whether a remote-user header names the
// caller, and the hook that publishes that caller.
//
// # Role
//
// access module, adapter layer (HTTP-SSO). app mounts Trust.Middleware in
// the router's global chain, after panic recovery and before the access log,
// and passes Trust.Asserted to accesshttp.Authenticate.
//
// # Inputs
//
//   - Trust.Prefixes: http_sso.trusted_proxies, the application setting
//     no API writes.
//   - Trust.Settings: access/core/httpsso's Snapshot, read at most once per
//     DefaultSettingsTTL and again after Invalidate.
//   - Each request's raw TCP peer (Request.RemoteAddr) and its headers that
//     compare as remote_user_request_variable or REMOTE_USER (case-blind,
//     "-" and "_" alike).
//   - Trust.Publisher (federated.Publisher) and Trust.Groups (the LDAP
//     lookup behind sync_ldap_groups).
//
// # Outputs
//
//   - Every request leaves Middleware without a remote-user header, under
//     any spelling: trusted or not, on or off, settings readable or not.
//   - From a trusted peer while HTTP SSO is on, an assertion in the
//     request's context: the folded user, or Invalid for two or more
//     values, an empty one, a control byte or more than 256 bytes.
//   - Asserted: the published principal, kernel.ErrBadCredentials for an
//     invalid assertion and every publication refusal, or asserted false.
//
// # Invariants
//
//   - Trust comes from the raw TCP peer alone. X-Forwarded-For, Forwarded
//     and chi's middleware.RealIP are never consulted (decision 10;
//     internal/layout's TestUnitNoRealIP keeps RealIP out).
//   - A failed settings read is HTTP SSO off for that request, and the
//     last variable read is still stripped.
//   - Invalidate drops the settings read and every remembered sign-in, and
//     a read or publication that started before it is not kept.
//   - Remembered sign-ins are keyed by folded name and settings revision,
//     bounded at 4,096 and kept for DefaultLoginTTL; refusals are never
//     remembered, and none counts toward the lock policy.
//   - Trailers are not stripped; no handler reads the variable from them.
//
// # References
//
//   - Research 05: docs/research/05-platform-identity-and-security-apis.md,
//     "HTTP SSO login".
//   - Research 44: docs/research/44-external-identity-sessions-mfa.md.
//   - Operations: docs/operations/reverse-proxy.md, "HTTP SSO".
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2635
//
// # Status
//
// Implemented by P21 (HSSO-02).
//
// # Testing
//
// middleware_test.go (TestUnitHTTPSSOMiddleware) and asserted_test.go
// (TestUnitHTTPSSOAsserted) reach every branch with crafted RemoteAddr
// values and no network. test/server/access's TestAccHTTPSSOLogin* tests
// run the real router, and test/acceptance's http-sso.feature runs a real
// proxy.
package httpsso
