// Package oauth holds the access module's OAuth SSO settings: the switches
// and providers that the descriptor's security.oauthSettings section and
// GET /artifactory/api/oauth share, their validation and sealed client
// secrets, and the revisioned snapshot through which sign-in will read them.
//
// # Role
//
// access module, core layer. The module root binds access/api's
// OAuthSettings over Service, which the configuration descriptor applies
// through and the access HTTP adapter reads through, so both surfaces see
// one document per provider. The package imports the standard library, the
// kernel, access/api, platform/configdoc and platform/tx. It is not the
// workload OIDC exchange (access/core/oidc), whose provider vocabulary is
// different and must stay apart (ADR 0019).
//
// # Inputs
//
//   - Service: the configuration document port, and for Snapshot the
//     transaction runner and the administration guard; optionally the clock
//     and the source of random revisions.
//   - accessapi.OAuthChange: the switches and provider set a descriptor
//     writes. Omitted switches keep their stored value; a present provider
//     set is the complete set.
//
// # Outputs
//
//   - accessapi.OAuthGeneral and accessapi.OAuthProvider: the effective
//     settings, never a client secret.
//   - accessapi.OAuthResult: each change's outcome.
//   - Snapshot, General, Provider and Secret: every provider with its
//     secret, which only Secret.Reveal returns, and a revision per provider
//     and for the whole set. Source is the port sign-in will take.
//   - *accessapi.OAuthInvalid for a refused setting.
//
// # Invariants
//
//   - A client secret is stored only as the sealed secret "secret" of its
//     provider document. It is never in the JSON document, an answer, a
//     refusal or a log, and Secret prints as [redacted] through fmt, slog,
//     JSON and text.
//   - Every provider write draws a new random revision; an unchanged
//     provider keeps its revision, so applying the same settings again
//     writes nothing.
//   - Plan checks everything Apply would write, so a refused change writes
//     nothing.
//
// # References
//
//   - docs/research/05-platform-identity-and-security-apis.md, "OAuth SSO
//     settings".
//   - docs/research/06-system-configuration-and-descriptor.md, the security
//     section.
//   - docs/research/decisions/0019-human-authentication-tiers.md.
//
// # Status
//
// Implemented (P21 OAUTH-01 settings; OAUTH-02 reads them). Sign-in is
// access/adapters/oidcidp's, over Source. Apply's one other effect is the
// internal password default: the first write that leaves a provider signing
// in (SignsIn) writes a never-written switch off.
package oauth
