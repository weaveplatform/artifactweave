package app

// crowdStatusRows covers the Crowd settings (CRWD-01, #2626): a singleton, so
// the rows need no fixture. Both operations refuse callers who are not
// administrators. Enabling the integration is accepted and stored; it is inert
// until Crowd login lands, so the 200 row has no side effect on logins.
func crowdStatusRows() []statusCase {
	const (
		get  = "GET /access/api/v1/crowd"
		put  = "PUT /access/api/v1/crowd"
		path = "/access/api/v1/crowd"
		body = `{"enable_integration":false,"server_url":"https://crowd.example.com/crowd","application_name":"artifactweave","password":"app-secret","session_validation_interval":5}`
		on   = `{"enable_integration":true,"server_url":"https://crowd.example.com/crowd","application_name":"artifactweave"}`
	)
	return []statusCase{
		{get, path, "admin", "", 200},
		{get, path, "user", "", 403},
		{get, path, "", "", 401},

		{put, path, "admin", body, 200},
		{put, path, "admin", `{"session_validation_interval":-1}`, 400},
		{put, path, "admin", on, 200},
		{put, path, "user", body, 403},
		{put, path, "", body, 401},
	}
}
