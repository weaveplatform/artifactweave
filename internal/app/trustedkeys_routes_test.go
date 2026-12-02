package app

import (
	"encoding/json"
)

// trustedKeyBody is a trusted key create body in field, public_key (the
// spec's) or key (the Terraform provider's).
func trustedKeyBody(alias, field, key string) string {
	body, err := json.Marshal(map[string]string{"alias": alias, field: key})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// trustedKeyStatusRows are the trusted key operations' answers (#2080):
// 201 for either body form, 400 for a refusal, 404 for an unknown kid, and
// the administrator gate. The 204 of a delete needs a kid the server chose;
// the handler tests and the Terraform scenario cover it.
func trustedKeyStatusRows() []statusCase {
	const (
		list   = "GET /artifactory/api/security/keys/trusted"
		create = "POST /artifactory/api/security/keys/trusted"
		del    = "DELETE /artifactory/api/security/keys/trusted/{keyId}"
		keys   = "/artifactory/api/security/keys/trusted"
	)
	k := testKeys()
	good := trustedKeyBody("status-provider", "key", k.gpgPublic)
	return []statusCase{
		{list, keys, "admin", "", 200},
		{list, keys, "user", "", 403},
		{list, keys, "", "", 401},

		{create, keys, "admin", good, 201},
		{create, keys, "admin", trustedKeyBody("status-documented", "public_key", k.gpgPublic), 201},
		{create, keys, "admin", good, 400},
		{create, keys, "admin", trustedKeyBody("status-private", "key", k.gpgPrivate), 400},
		{create, keys, "admin", `{"alias":"status-empty"}`, 400},
		{create, keys, "user", good, 403},
		{create, keys, "", good, 401},

		{del, keys + "/0123456789abcdef0123456789abcdef", "admin", "", 404},
		{del, keys + "/0123456789abcdef0123456789abcdef", "user", "", 403},
		{del, keys + "/0123456789abcdef0123456789abcdef", "", "", 401},
	}
}

// trustedKeyMatrix: every trusted key operation is the administrators'.
func trustedKeyMatrix() []matrixRow {
	const keys = "/artifactory/api/security/keys/trusted"
	k := testKeys()
	return []matrixRow{
		at("GET "+keys, "", administrators, 200),
		at("POST "+keys, trustedKeyBody("matrix-{p}", "key", k.gpgPublic), administrators, 201),
		// The kid is the server's choice, and seeding one would reach into
		// access core, so an administrator's delete names none and answers
		// 404; the handler and Terraform tests cover the 204.
		row("DELETE "+keys+"/{keyId}", keys+"/kid-{p}", "", administrators, 404),
	}
}
