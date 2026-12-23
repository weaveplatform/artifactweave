package app

import (
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// seedSCIMTokens issues one token for each action of the identities area,
// for the plain user: tok-identities-r, -w and -d. A status row names one
// in its as field, so each SCIM route shows that its own action admits and
// the other two do not (research 45 SR-02).
func seedSCIMTokens(t *testing.T, tokens *token.Service, secrets statusSecrets) {
	t.Helper()
	for _, action := range []string{"r", "w", "d"} {
		scope, err := kernel.ParseScope("system:identities:" + action)
		if err != nil {
			t.Fatal(err)
		}
		hour := time.Hour
		issued, err := tokens.Issue(t.Context(), token.Request{Username: "user", Scope: scope, ExpiresIn: &hour, ByAdmin: true})
		if err != nil {
			t.Fatal(err)
		}
		secrets["tok-identities-"+action+"-access"] = issued.AccessToken
	}
}

// seedSCIMFixture seeds what the SCIM rows read and write. The discovery
// rows need nothing stored.
func seedSCIMFixture(t *testing.T, _ RouterStore) {
	t.Helper()
}

// scimStatusRows covers the SCIM discovery reads: an administrator and a
// token scoped system:identities:r are admitted; a token of another action,
// a user without the scope and no credentials are refused. Every refusal is
// checked against the SCIM error body, the profile of these paths.
func scimStatusRows() []statusCase {
	const base = "/access/api/v1/scim/v2"
	var rows []statusCase
	for _, r := range []struct{ route, path string }{
		{"GET " + base + "/ServiceProviderConfig", base + "/ServiceProviderConfig"},
		{"GET " + base + "/ResourceTypes", base + "/ResourceTypes"},
		{"GET " + base + "/Schemas", base + "/Schemas"},
		{"GET " + base + "/Schemas/{schemaId}", base + "/Schemas/urn:ietf:params:scim:schemas:core:2.0:Group"},
	} {
		rows = append(rows,
			statusCase{r.route, r.path, "admin", "", 200},
			statusCase{r.route, r.path, "tok-identities-r", "", 200},
			statusCase{r.route, r.path, "tok-identities-w", "", 403},
			statusCase{r.route, r.path, "tok-identities-d", "", 403},
			statusCase{r.route, r.path, "user", "", 403},
			statusCase{r.route, r.path, "", "", 401},
		)
	}
	return append(rows, statusCase{
		"GET " + base + "/Schemas/{schemaId}", base + "/Schemas/urn:example:none", "admin", "", 404,
	})
}
