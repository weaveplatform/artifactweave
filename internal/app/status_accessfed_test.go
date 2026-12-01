package app

// Access Federation targets (#2007). The fixture has no peers, so these
// rows hold what one instance answers alone: the administrator boundary in
// the access envelope, the empty list, an unpaired URL (400), an invalid
// body (400) and an unknown target (404). TestAccAccessFederationTargetsOverStores
// registers synthetic peers on SQLite and PostgreSQL, and test/peers
// federates a real target over the API.

const (
	stAFedList      = "GET /access/api/v1/system/federation"
	stAFedRegister  = "POST /access/api/v1/system/federation"
	stAFedValidate  = "POST /access/api/v1/system/federation/validate_server"
	stAFedGet       = "GET /access/api/v1/system/federation/{serverName}"
	stAFedUpdate    = "PATCH /access/api/v1/system/federation/{serverName}"
	stAFedDelete    = "DELETE /access/api/v1/system/federation/{serverName}"
	stAFedBroadcast = "PUT /access/api/v1/system/federation/{serverName}/full_broadcast"

	stAFeds         = "/access/api/v1/system/federation"
	stAFedValidURL  = stAFeds + "/validate_server"
	stAFedAbsent    = stAFeds + "/absent"
	stAFedBroadcURL = stAFedAbsent + "/full_broadcast"
	// stAFedBody names a URL no peer of the fixture has.
	stAFedBody = `{"name":"t1","url":"https://nowhere.example/access"}`
)

var accessFedStatusPart = statusPart{
	rows: func() []statusCase {
		return []statusCase{
			{stAFedList, stAFeds, "admin", "", 200},
			{stAFedList, stAFeds, "admin-token", "", 200},
			{stAFedList, stAFeds, "", "", 401},
			{stAFedList, stAFeds, "user", "", 403},
			{stAFedRegister, stAFeds, "admin", stAFedBody, 400},
			{stAFedRegister, stAFeds, "admin", `{"name":"t1"}`, 400},
			{stAFedRegister, stAFeds, "admin", `{"name":"t1","url":"https://x.example/access","entities":["robots"]}`, 400},
			{stAFedRegister, stAFeds, "", stAFedBody, 401},
			// Refused before the body is read, so a non-administrator
			// learns nothing of the peers.
			{stAFedRegister, stAFeds, "user", `{}`, 403},
			{stAFedValidate, stAFedValidURL, "admin", `{"url":"https://nowhere.example/access"}`, 400},
			{stAFedValidate, stAFedValidURL, "admin", `{}`, 400},
			{stAFedValidate, stAFedValidURL, "", `{}`, 401},
			{stAFedValidate, stAFedValidURL, "user-token", `{}`, 403},
			{stAFedGet, stAFedAbsent, "admin", "", 404},
			{stAFedGet, stAFedAbsent, "", "", 401},
			{stAFedGet, stAFedAbsent, "user", "", 403},
			{stAFedUpdate, stAFedAbsent, "admin", `{"active":false}`, 404},
			{stAFedUpdate, stAFedAbsent, "admin", `{"entities":["robots"]}`, 400},
			{stAFedUpdate, stAFedAbsent, "user", `{}`, 403},
			{stAFedDelete, stAFedAbsent, "admin", "", 404},
			{stAFedDelete, stAFedAbsent, "", "", 401},
			{stAFedDelete, stAFedAbsent, "user", "", 403},
			{stAFedBroadcast, stAFedBroadcURL, "admin", "", 404},
			{stAFedBroadcast, stAFedBroadcURL, "", "", 401},
			{stAFedBroadcast, stAFedBroadcURL, "user-token", "", 403},
		}
	},
}

var accessFedMatrixPart = matrixPart{
	rows: func() []matrixRow {
		return []matrixRow{
			at(stAFedList, "", administrators, 200),
			at(stAFedRegister, stAFedBody, administrators, 400),
			at(stAFedValidate, `{"url":"https://nowhere.example/access"}`, administrators, 400),
			row(stAFedGet, stAFedAbsent, "", administrators, 404),
			row(stAFedUpdate, stAFedAbsent, `{}`, administrators, 404),
			row(stAFedDelete, stAFedAbsent, "", administrators, 404),
			row(stAFedBroadcast, stAFedBroadcURL, "", administrators, 404),
		}
	},
}
