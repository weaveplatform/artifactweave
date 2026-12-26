// Package session implements bounded browser approval, session-bound CSRF,
// native-client PKCE and callback validation, and sign-in through external
// identity providers with a browser SSO session.
//
// # Role
//
// access module, core layer.
//
// # Inputs
//
// Browser password/consent, npm polling capabilities and Terraform S256
// challenges/verifiers with exact localhost callbacks. Identity, authority,
// repository and token ports belong to the access module. External sign-in
// takes a provider's verified accessapi.ExternalAssertion, which
// Deps.PublishExternal publishes (accessapi.ExternalIdentities), and the
// providers' revalidation and sign-out through accessapi.SSOProviders.
//
// # Outputs
//
// Expiring process-local sessions and approvals, current-authority checks
// and single-winner P4 token delivery; no password or issued token retained
// in approval state and no metadata transaction across authentication I/O.
// Browser SSO sessions with idle and absolute lifetimes that sign further
// approvals in without the identity provider. Lifetimes, BrowserEligible
// and MFAPolicy (policy.go) are the policies the module root binds into
// Deps: the session lifetimes' defaults, the refusal of a disable_ui_access
// user or a user of a realm that may not approve, and the MFA policy's
// status as the session's MFAState. EndUserSessions ends every session and
// deletes every approval of one user, approved ones included, for a write
// that deactivated or deleted that user.
//
// # Invariants
//
//   - Every map keys on the SHA-256 of a capability, never the capability.
//   - Approvals, pending sign-ins and completions share 1,024 entries;
//     sessions have their own 1,024, and one session signs in at most 64
//     approvals.
//   - A sign-in's state and completion are each consumed once; the completion
//     only with the state cookie BeginSSO issued, so an answer cannot be fed
//     to another browser.
//   - Providers are asked, and assertions published, outside every
//     transaction and with the mutex released; the approval is reserved
//     meanwhile, so a concurrent transition on it answers ErrNativeLogin.
//   - A refusal of an SSO session's principal or of its provider ends the
//     session and signs its unapproved approvals out; a guard or store
//     failure ends nothing.
//   - A session of a disabled or deleted user never signs an approval in,
//     and an approval of one never redeems a token, whether or not
//     EndUserSessions ran: every use rechecks the user. EndUserSessions
//     asks no provider and does no I/O.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Access and identity".
//   - Plan:
//     docs/implementation/plan.md#p21-browser-and-enterprise-authentication.
//   - Context map: the access row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - https://github.com/weaveplatform/artifactweave/issues/262
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Implemented for #262, and for external identity providers by ID-03
// (#2630). A browser login's token asks no BEFORE_CREATE_TOKEN worker
// (HOOK-08, #2263). ID-04 (#2631) added the MFA code step: a password
// sign-in waits as pending until Deps.VerifyMFA accepts a code for the same
// user (mfaUser), check's gate applies Deps.MFARequired on every recheck and
// refuses on any error, and SSO sign-ins are exempt (XR-23); MFAPages is the
// /ui/mfa enrolment page's state. Shared HA sessions remain with P35.
// The session lifetimes, the approval realms, the browser eligibility check
// and the MFA policy adapter (policy.go) moved here from the module root
// (DRIFT-03f); MFAPolicy takes federated.MFA.Required as a function, so this
// package does not import core/federated. P22 LIFE-02 (#2691) added
// EndUserSessions (research 45, "Deactivation, deletion and membership
// change"); sso_test.go's TestUnitEndUserSessions and
// TestUnitSessionRefusesDisabledUserWithoutEnding test it and the recheck
// it does not replace.
package session
