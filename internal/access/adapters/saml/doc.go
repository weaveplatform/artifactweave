// Package saml is the SAML 2.0 sign-in adapter of the access module:
// SP-initiated Web Browser SSO through crewjam/saml's x/samlsp, with the
// HTTP-Redirect binding out and HTTP-POST back to the assertion consumer
// service (ACS), for the native-login approval page.
//
// # Role
//
// access module, adapter layer (SAML). It implements ID-03's login.Provider
// and login.Adapter (access/adapters/http/login) and ID-02's
// federated.Provider and federated.Source (access/core/federated) over the
// SAML settings of access/core/saml. It publishes nothing itself: the
// verified identity goes to login.Complete, which publishes it through
// accessapi.ExternalIdentities.
//
// # Inputs
//
//   - Deps: the settings (Settings: the revisioned snapshot, in its own
//     guarded transaction or the caller's, and the sealed SP key),
//     native_login.enabled and native_login.origin, the LDAP lookup behind
//     ldap_group_settings (LDAPGroups), an optional clock and a logger.
//   - The IdP's Response, posted to ACSPattern or 7.x's LegacyACSPattern,
//     and requests for the SP metadata at MetadataPattern.
//
// # Outputs
//
//   - Service.Providers, the login.Source of one provider per setting, each
//     a login.AutoRedirector answering auto_redirect, and Service itself,
//     the login.Adapter of the three routes.
//   - FederatedSource, one federated.Provider per setting, read per call.
//   - An accessapi.ExternalAssertion per verified Response, through
//     login.Complete; a 303 to the approval page for an unsolicited one;
//     404 for a missing or disabled setting, 400 for a body that is no SAML
//     message and 413 above MaxResponse; at the legacy ACS, 307 to the ACS
//     of the setting the RelayState's request record names.
//   - With ldap_group_settings, the groups each named LDAP group setting
//     finds for the user, added to the assertion's.
//
// # Invariants
//
//   - Every Response is verified by x/samlsp with the request ID and the
//     expected issuer recorded at Redirect: an unsigned, wrongly signed,
//     wrapped, SHA-1-signed, misdirected (audience or destination), expired
//     or not-yet-valid (beyond 60 s of skew) assertion is refused, as is
//     one this process has accepted before, across Config rebuilds, since
//     every Config shares one replay record.
//   - The request record is consumed before the Response is verified, so a
//     resubmitted Response finds none.
//   - A setting with use_encrypted_assertion refuses a plaintext assertion
//     before parsing, and only such a setting's metadata publishes an
//     encryption key.
//   - No transaction is open while a Response is verified, while the LDAP
//     directory is searched or while complete runs: the snapshots and the SP
//     key are read in their own short transactions first.
//   - A group setting that is missing or a directory that cannot answer is
//     skipped with a warning; the sign-in goes on.
//   - Every URL is built from native_login.origin, the SP entity ID; the IdP
//     URLs come only from login_url and logout_url, whose origins Origins
//     lists.
//   - Logs name the setting and the error class only.
//
// # References
//
//   - Research 44: docs/research/44-external-identity-sessions-mfa.md,
//     XR-03, XR-06, XR-10, XR-12, XR-14 and XR-15.
//   - Research 05: docs/research/05-platform-identity-and-security-apis.md,
//     "SAML sign-in".
//   - Decision 0019: docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2632
//
// # Status
//
// Implemented P21: SAML sign-in for native-login approval (SAML-02, #2632).
// Single logout, IdP-initiated sign-in and the artifact binding are not
// served.
package saml
