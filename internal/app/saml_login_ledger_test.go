package app

import (
	"strings"

	samlsignin "github.com/weaveplatform/artifactweave/internal/access/adapters/saml"
)

// apiReviewSAMLLogin describes SAML-02's two browser callbacks (#2632).
func apiReviewSAMLLogin(e *apiReviewOperation) {
	method, path, _ := strings.Cut(e.Route, " ")
	if path != samlsignin.ACSPattern && path != samlsignin.MetadataPattern {
		return
	}
	e.Family = "saml-sign-in"
	e.State = "implemented when native_login.enabled, the SAML general switch and the setting's enable_integration are on; 404 otherwise, read per request"
	e.Admission = "unauthenticated browser callback; the ACS accepts only a Response to an AuthnRequest this process issued for that setting and revision (RelayState record, InResponseTo), signed by the setting's certificate with RSA-SHA256 or stronger, for this SP's entity ID and ACS, inside its conditions with 60 s of clock skew"
	e.Pagination = "not a collection; at most 1024 outstanding sign-in records of 5 minutes, and a process-local assertion replay record kept until each assertion expires"
	e.Effects = "consumes the sign-in record and hands the verified identity to the native login completion, which publishes it (ID-02) and approves the pending login; no transaction is open while the Response is verified"
	e.Retry = "do not resubmit a Response: a consumed or unknown record answers 303 to the approval page, a replayed assertion is refused; start a new sign-in"
	if method == "GET" {
		e.Effects = "reads the setting and the SP key, generating and storing the key once; the same document on every read until the setting or key changes"
		e.Retry = "safe to repeat; HEAD answers the GET's headers"
		e.Admission = "unauthenticated: the document is what the identity provider's administrator imports, and holds only public keys"
	}
	e.Evidence = []string{
		"internal/access/adapters/saml/http.go",
		"internal/access/adapters/saml/sp.go",
		"internal/access/adapters/saml/identity.go",
		"internal/access/core/saml/spkey.go",
		"internal/app/saml_login_status_test.go",
		"internal/access/adapters/saml/saml_test.go",
		"internal/access/adapters/saml/login_test.go",
		"test/server/access/saml_login_test.go",
		"test/acceptance/features/native_login.feature",
		"docs/research/decisions/0019-human-authentication-tiers.md",
	}
}
