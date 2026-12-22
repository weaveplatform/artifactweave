package app

import "strings"

// apiReviewOAuthLogin reviews the two 7.x OAuth callbacks (OAUTH-02).
// apiReviewNativeLogin matches /artifactory/api/oauth2/token exactly, so
// the two never review the same route.
func apiReviewOAuthLogin(e *apiReviewOperation) {
	_, path, _ := strings.Cut(e.Route, " ")
	if path != "/artifactory/api/oauth2/loginResponse" && path != "/artifactory/api/auth/oauth2/loginResponse" {
		return
	}
	e.Family = "oauth-sign-in"
	e.State = "implemented when native_login.enabled and a provider is enabled"
	e.Admission = "public; single-use state bound to the starting browser by the completion page's aw_sso_state, PKCE, nonce and ID-token checks; the provider is found from the state record, never the request"
	e.Pagination = "not a collection; at most 1024 flow records, expiring with their 300 s state"
	e.Effects = "one completion per state; publication through the federated core outside any caller transaction"
	e.Retry = "a reused state or code is refused; start a new sign-in"
	e.Evidence = []string{
		"internal/access/adapters/oidcidp/signin.go",
		"internal/access/adapters/oidcidp/trust.go",
		"internal/access/adapters/oidcidp/identity.go",
		"internal/access/adapters/oidcidp/client.go",
		"internal/app/oauth_login_status_test.go",
		"test/server/access/oauth_login_test.go",
		"test/acceptance/features/native_login.feature",
		"docs/research/decisions/0019-human-authentication-tiers.md",
	}
}
