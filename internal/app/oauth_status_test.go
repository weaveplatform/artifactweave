package app

import "net/http"

// oauthPath is the OAuth SSO settings read, which artifactory_oauth_settings
// refreshes from. The matrix and the status table both name it.
const oauthPath = "/artifactory/api/oauth"

func oauthStatusRows() []statusCase {
	const route = "GET " + oauthPath
	return []statusCase{
		{route, oauthPath, "admin", "", http.StatusOK},
		{route, oauthPath, "user", "", http.StatusForbidden},
		{route, oauthPath, "", "", http.StatusUnauthorized},
	}
}
