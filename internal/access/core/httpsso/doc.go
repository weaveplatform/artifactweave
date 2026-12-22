// Package httpsso holds the access module's HTTP single sign-on settings:
// the five 7.x fields that the Access API (/access/api/v1/httpsso) and the
// descriptor's security.httpSsoSettings section share, their validation, the
// revisioned Snapshot through which HTTP SSO login (HSSO-02) reads them, and
// the federated provider that login publishes through.
//
// # Role
//
// access module, core layer (HTTP SSO settings). The access HTTP adapter
// serves /access/api/v1/httpsso through Service, and the module root binds
// access/api's HTTPSSOSettings, which the configuration descriptor applies
// through, over the same Service, so both surfaces store one document. app
// registers Source with the federated registry. The package imports the
// standard library, the kernel, access/api, access/core/federated and
// access/core/model, and platform/configdoc, platform/settings and
// platform/tx, and no adapter (decision 0044).
//
// # Inputs
//
//   - Service: the configuration document port, and for Snapshot the
//     transaction runner and the administration guard; the store of the
//     internal password switch; the count of http_sso.trusted_proxies;
//     optionally the clock and the source of random revisions.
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
//   - Provider and Source: the one federated provider, httpsso:default, once
//     settings are stored; its Settings are read again on every call.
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
//     boundary, and access/adapters/httpsso enforces it.
//   - A change that sets http_sso_proxied true is refused while no proxy is
//     trusted. A document stored enabled stays readable; with an empty list
//     it trusts no peer, and the provider is disabled.
//   - A write that enables HTTP SSO turns the internal password switch off
//     when it was never written (7.104.5); nothing here turns it back on.
//   - The provider's users are of realm http-sso, and its groups replace the
//     user's ldap-realm groups (sync_ldap_groups, decision 19).
//   - The trusted proxies are not here: they are the application setting
//     http_sso.trusted_proxies, never writable through an API.
//
// # References
//
//   - Research 05: docs/research/05-platform-identity-and-security-apis.md,
//     "HTTP SSO settings" and "HTTP SSO login".
//   - Research 44: docs/research/44-external-identity-sessions-mfa.md.
//   - Decision 0019: docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2627
//   - https://github.com/weaveplatform/artifactweave/issues/2635
//
// # Status
//
// Implemented by P21: the settings (HSSO-01) and the provider HTTP SSO login
// publishes through (HSSO-02).
//
// # Testing
//
// httpsso_test.go runs on the platform's in-memory configuration store:
// TestUnitHTTPSSOHeaderNames, and the defaults, replace, plan, apply,
// snapshot and corrupt-document cases. provider_test.go covers the
// trust-list refusal, the internal password default and the provider. The
// HTTP and descriptor surfaces are proved in test/server/access,
// test/server/configuration and internal/app.
package httpsso
