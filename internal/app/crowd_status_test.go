package app

// crowdStatusRows covers the Crowd settings (CRWD-01, #2626): a singleton, so
// the rows need no fixture. Both operations refuse callers who are not
// administrators. Enabling the integration signs Crowd users in (CRWD-02,
// #2634) and may turn internal passwords off, so that row authenticates with
// the administrator's token; its server_url is an unused loopback port, and
// no row attempts a Crowd login.
func crowdStatusRows() []statusCase {
	const (
		get  = "GET /access/api/v1/crowd"
		put  = "PUT /access/api/v1/crowd"
		path = "/access/api/v1/crowd"
		body = `{"enable_integration":false,"server_url":"https://crowd.example.com/crowd","application_name":"artifactweave","password":"app-secret","session_validation_interval":5}`
		on   = `{"enable_integration":true,"server_url":"https://127.0.0.1:1/crowd","application_name":"artifactweave"}`
	)
	return []statusCase{
		{get, path, "admin", "", 200},
		{get, path, "user", "", 403},
		{get, path, "", "", 401},

		{put, path, "admin", body, 200},
		{put, path, "admin", `{"session_validation_interval":-1}`, 400},
		{put, path, "admin-token", on, 200},
		{put, path, "user", body, 403},
		{put, path, "", body, 401},
	}
}
