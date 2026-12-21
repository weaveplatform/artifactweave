// Package httpsso holds the access module's HTTP single sign-on settings:
// the five 7.x fields that the Access API (/access/api/v1/httpsso) and the
// descriptor's security.httpSsoSettings section share, their validation, and
// the revisioned Snapshot through which HTTP SSO login (HSSO-02) reads them.
//
// # Role
//
// access module, core layer (HTTP SSO settings). The access HTTP adapter
// serves /access/api/v1/httpsso through Service, and the module root binds
// access/api's HTTPSSOSettings, which the configuration descriptor applies
// through, over the same Service, so both surfaces store one document. The
// package imports the standard library, the kernel, access/api,
// platform/configdoc and platform/tx, and no adapter (decision 0044).
//
// # Inputs
//
//   - Service: the configuration document port, and for Snapshot the
//     transaction runner and the administration guard; optionally the clock
//     and the source of random revisions.
//   - accessapi.HTTPSSOChange: the fields a request or descriptor sets. Put
//     starts from Defaults (the Access PUT replaces the document); Plan and
//     Apply start from the stored settings, field by field (the descriptor).
//
// # Outputs
//
//   - accessapi.HTTPSSOConfig: the effective settings; Defaults before any
//     write.
//   - accessapi.HTTPSSOOutcome: a descriptor change's outcome.
//   - Snapshot: the settings with a revision, and Stored false with an empty
//     revision when nothing was written.
//   - Refusals as *accessapi.HTTPSSOInvalid (matching kernel.ErrInvalid);
//     store failures wrapped, and kernel.ErrStore for a corrupt document.
//
// # Invariants
//
//   - The settings are one document of kind configdoc.ConfigHTTPSSO under the
//     key "default"; its Enabled mirrors http_sso_proxied.
//   - Every write draws a new random revision; a descriptor that changes
//     nothing writes nothing and keeps it.
//   - remote_user_request_variable is an RFC 9110 field-name token of at most
//     128 characters that names no credential, routing or hop-by-hop header
//     [I]. The list guards against misconfiguration; peer trust is the
//     boundary, and HSSO-02 enforces it.
//   - The service never reads or writes the internal password switch and
//     registers no federated provider: while HTTP SSO is inert it must not
//     turn internal passwords off.
//   - The trusted proxies are not here: they are the application setting
//     http_sso.trusted_proxies, never writable through an API.
//
// # References
//
//   - Research 05: docs/research/05-platform-identity-and-security-apis.md,
//     "HTTP SSO settings".
//   - Decision 0019: docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2627
//
// # Status
//
// Settings stored and inert until HSSO-02
// (https://github.com/weaveplatform/artifactweave/issues/2635).
//
// # Testing
//
// httpsso_test.go runs on the platform's in-memory configuration store:
// TestUnitHTTPSSOHeaderNames, and the defaults, replace, plan, apply,
// snapshot and corrupt-document cases. The HTTP and descriptor surfaces are
// proved in test/server/access, test/server/configuration and internal/app.
package httpsso
