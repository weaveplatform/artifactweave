// Package oidcidp is human sign-in through the OAuth SSO providers of
// 7.x's four types, openId, github, google and cloudfoundry: the
// authorization code flow with PKCE (S256) and state, a nonce and a
// verified ID token for openId, over golang.org/x/oauth2 and
// github.com/coreos/go-oidc/v3.
//
// # Role
//
// access module, adapter layer (OAuth sign-in). SignIn is the approval
// page's login.Source (Providers) and the login.Adapter that serves the two
// 7.x callbacks; FederatedSource is the access/core/federated source the
// composition root adds for kind "oauth". It reads the settings through
// access/core/oauth's Source. It is not workload OIDC: access/core/oidc
// and access/core/idtoken exchange workload tokens, and internal/layout
// refuses an import between them and this package (decision 0019).
//
// # Inputs
//
//   - Config: the oauth.Source snapshot, native_login.origin and whether
//     browser sign-in can exist (accessapi.Settings.SignInAvailable), the
//     NewClient client, a clock and a logger.
//   - Options: the runtime's revocation set and, in tests, the CAs the
//     identity providers' certificates chain to.
//   - The callbacks' state, code or error, at
//     /artifactory/api/oauth2/loginResponse (openId, github, cloudfoundry)
//     and /artifactory/api/auth/oauth2/loginResponse (google).
//
// # Outputs
//
//   - login.Provider per provider: Origins is authUrl's origin alone, and
//     Redirect an authorization URL with a recorded verifier and nonce.
//   - One login.Completion per callback, with an accessapi.ExternalAssertion
//     (realm oauth through federated.Settings, no groups) or a refusal whose
//     text holds nothing the provider or browser sent.
//   - federated.Provider per provider, enabled while enableIntegration, the
//     provider's enabled and SignInAvailable all hold, with the revision of
//     the provider and the switches.
//
// # Invariants
//
//   - Every provider call goes through NewClient's client: revocation
//     checked, each answer capped at 1 MiB and refused past it, no redirect
//     followed. No metadata transaction is open during any.
//   - A flow record is keyed by the SHA-256 of its state, bounded at 1,024,
//     expires with the state after 300 s, and is removed before the token
//     exchange, so a state is redeemed at most once and only on its type's
//     callback path.
//   - An ID token's issuer must be on authUrl's origin before it is
//     contacted, discovery's endpoints must be the configured ones, and the
//     signature (RS, ES or PS only), audience, azp, nonce, expiry within
//     60 s and the userinfo subject are all checked.
//   - The settings revision read at Redirect is the assertion's, so a
//     provider changed mid-flow publishes nothing (research 44, XR-13).
//
// # References
//
//   - Research 05: docs/research/05-platform-identity-and-security-apis.md,
//     "OAuth sign-in".
//   - Research 44: docs/research/44-external-identity-sessions-mfa.md,
//     XR-03, XR-06, XR-10, XR-13 to XR-15.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - JFrog OAuth SSO: https://docs.jfrog.com/administration/docs/oauth-sso.
//
// # Status
//
// Implemented (P21 OAUTH-02): sign-in for every type, through native login
// only. No groups are mapped and there is no provider logout, as in 7.x.
package oidcidp
