package app

// httpSSOStatusRows covers the HTTP SSO settings (HSSO-01). Both operations
// are administrator-only; the settings are stored and inert, so an enabling
// body is accepted (ruling R10), and a variable that names a credential
// header is refused before anything is written.
func httpSSOStatusRows() []statusCase {
	const (
		get  = "GET /access/api/v1/httpsso"
		put  = "PUT /access/api/v1/httpsso"
		base = "/access/api/v1/httpsso"
	)
	return []statusCase{
		{get, base, "admin", "", 200},
		{get, base, "user", "", 403},
		{get, base, "", "", 401},

		{put, base, "admin", `{"http_sso_proxied":false,"remote_user_request_variable":"REMOTE_USER"}`, 200},
		{put, base, "admin", `{"remote_user_request_variable":"Authorization"}`, 400},
		{put, base, "admin", `{"http_sso_proxied":true}`, 200},
		{put, base, "user", `{"http_sso_proxied":false}`, 403},
		{put, base, "", `{"http_sso_proxied":false}`, 401},
	}
}
