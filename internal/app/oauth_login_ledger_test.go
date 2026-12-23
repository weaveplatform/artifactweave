package app

import "strings"

// apiReviewOAuthLogin reviews the 7.x OAuth callback every provider type
// shares (OAUTH-02; research 44, XR-15).
// apiReviewNativeLogin matches /artifactory/api/oauth2/token exactly, so
// the two never review the same route.
func apiReviewOAuthLogin(e *apiReviewOperation) {
	_, path, _ := strings.Cut(e.Route, " ")
	if path != "/artifactory/api/oauth2/loginResponse" {
		return
	}
	e.Family = "oauth-sign-in"
	e.State = "implemented when native_login.enabled and a provider is enabled"
	e.Admission = "public; single-use state bound to the starting browser by the completion page's aw_sso_state, PKCE, nonce and ID-token checks; the provider and its type are found from the state record, never the request path"
	e.Pagination = "not a collection; at most 1024 flow records, expiring with their 300 s state"
	e.Effects = "one completion per state; publication through the federated core outside any caller transaction"
	e.Retry = "a reused state or code is refused; start a new sign-in"
	e.Evidence = oauthLoginEvidence
}

// apiReviewOAuthLogout reviews OIDC back-channel logout (research 44,
// XR-12; owner decision 26).
func apiReviewOAuthLogout(e *apiReviewOperation) {
	if e.Route != "POST /ui/native-login/oauth/{provider}/backchannel-logout" {
		return
	}
	e.Family = "oauth-sign-in"
	e.State = "implemented when native_login.enabled and the openId provider is enabled"
	e.Admission = "public; the logout token must verify against the provider's issuer on authUrl's origin, its JWKS as it is now, aud = clientId and the back-channel event"
	e.Pagination = "not a collection; at most 4096 live token IDs remembered, each until its exp plus 60 s"
	e.Effects = "ends that provider's browser SSO sessions with the token's sid, or its sub without one; approved approvals stay redeemable"
	e.Retry = "each jti is accepted once; a resend of an accepted token answers 400"
	e.Evidence = append([]string{"internal/access/adapters/oidcidp/logout.go"}, oauthLoginEvidence...)
}

var oauthLoginEvidence = []string{
	"internal/access/adapters/oidcidp/signin.go",
	"internal/access/adapters/oidcidp/trust.go",
	"internal/access/adapters/oidcidp/identity.go",
	"internal/access/adapters/oidcidp/client.go",
	"internal/app/oauth_login_status_test.go",
	"test/server/access/oauth_login_test.go",
	"test/acceptance/features/native_login.feature",
	"docs/research/decisions/0019-human-authentication-tiers.md",
}
