package app

import "strings"

func apiReviewNativeLogin(e *apiReviewOperation) {
	_, path, _ := strings.Cut(e.Route, " ")
	if path == "/ui/mfa" {
		apiReviewMFAPage(e)
		return
	}
	if path != "/ui/native-login" && path != "/ui/native-login/sso/complete" && path != "/ui/terraform/oauth2/authorize" && path != "/artifactory/api/oauth2/token" &&
		path != "/artifactory/api/npm/{repoKey}/-/v1/login" &&
		path != "/artifactory/api/npm/{repoKey}/-/v1/done" {
		return
	}
	e.Family = "native-client-approval"
	e.State = "implemented when native_login.enabled; absent by default"
	e.Admission = "explicit trusted canonical origin; bounded process-local capabilities; browser session and CSRF plus exact Origin for form mutations; current user, realm and UI eligibility (research 44 XR-16) and npm repository incarnation/class/owner/visibility rechecked under shared administration guard"
	e.Pagination = "not a collection; at most1024 outstanding approvals, pending sign-ins and completions, 1024 SSO sessions, lazy expiry, no transaction across password authentication, directory or identity-provider I/O"
	e.Effects = "browser/session approval state only; no credential issued before authenticated consent; restart cancels outstanding state"
	e.Retry = "no Idempotency-Key; reconcile approval status; a new start allocates a distinct approval"
	if path == "/artifactory/api/npm/{repoKey}/-/v1/done" || path == "/artifactory/api/oauth2/token" {
		e.Effects = "single-winner capability consumption and guarded P4 revocable finite token issuance; no refresh token or token replay storage; HEAD never redeems"
		e.Retry = "pending npm202 honors Retry-After; do not repeat a delivered, denied, expired or consumed capability; issuance failure or response loss requires a new login, never a second mint"
	}
	e.Evidence = []string{
		"internal/access/core/session/service.go",
		"internal/access/core/session/sso.go",
		"internal/access/adapters/http/login/http.go",
		"internal/access/adapters/http/login/provider.go",
		"internal/access/module.go",
		"internal/app/status_native_login_test.go",
		"test/server/access/native_login_test.go",
		"test/server/access/native_login_sso_test.go",
		"test/acceptance/features/native_login.feature",
		"docs/research/decisions/0019-human-authentication-tiers.md",
	}
}

// apiReviewMFAPage records the TOTP enrolment page (P21 ID-04).
func apiReviewMFAPage(e *apiReviewOperation) {
	e.Family = "native-client-approval"
	e.State = "implemented when native_login.enabled and mfa.enabled; absent by default"
	e.Admission = "explicit trusted canonical origin; exact Origin on every POST; password sign-in with the approval page's lock and eligibility (disable_ui_access refused, research 44 XR-19); Strict aw_mfa_session cookie plus CSRF for confirm and logout"
	e.Pagination = "not a collection; at most 1024 enrolment sessions of five minutes, lazy expiry, no transaction across password authentication or directory I/O"
	e.Effects = "GET renders the sign-in form only; POST login writes an unconfirmed sealed TOTP secret shown once, confirm marks it confirmed and records the used step, five wrong codes end the session and each counts toward the lock policy"
	e.Retry = "no Idempotency-Key; a lost answer to login is recovered by signing in again, which replaces the unconfirmed secret; a confirmed enrolment is reset by an administrator"
	e.Evidence = []string{
		"internal/access/core/session/mfa_page.go",
		"internal/access/core/federated/mfa.go",
		"internal/access/core/federated/totp.go",
		"internal/access/adapters/http/login/mfa.go",
		"internal/access/module.go",
		"test/server/access/mfa_test.go",
		"docs/research/decisions/0019-human-authentication-tiers.md",
	}
}
