package app

// pfed's follower JPDs (#2008) and federations (#2009). The fixture has no
// peers, so these rows hold what one instance answers alone: the
// administrator boundary in pfed's envelope, the empty lists, and the
// refusals that need no follower. test/peers adds, moves and removes a
// real follower and federates it, and TestAccPfedFollowersOverStores and
// TestAccPfedFederationsOverStores use synthetic followers on SQLite and
// PostgreSQL.

const (
	stPfedList   = "GET /pfed/api/v1/jpd"
	stPfedAdd    = "POST /pfed/api/v1/jpd"
	stPfedGet    = "GET /pfed/api/v1/jpd/{id}"
	stPfedUpdate = "PUT /pfed/api/v1/jpd/{id}"
	stPfedDelete = "DELETE /pfed/api/v1/jpd/{id}"

	stPfedJPD     = "/pfed/api/v1/jpd"
	stPfedAbsent  = stPfedJPD + "/absent"
	stPfedAddBody = `{"id":"f1","url":"https://f1.example","pairing_token":"not-a-token"}`
	stPfedPutBody = `{"url":"https://f1.example","pairing_token":"not-a-token"}`

	// pfed's platform federations (#2009). Without followers, a federation
	// naming one is refused (400) and one naming none is stored.
	stPfedFedList   = "GET /pfed/api/v1/federations"
	stPfedFedCreate = "POST /pfed/api/v1/federations"
	stPfedFedGet    = "GET /pfed/api/v1/federations/{id}"
	stPfedFedDelete = "DELETE /pfed/api/v1/federations/{id}"

	stPfedFeds      = "/pfed/api/v1/federations"
	stPfedFedAbsent = stPfedFeds + "/fed-absent"
	stPfedFedBody   = `{"name":"curation","connection_groups":{"source-jpd":{"target_jpd_ids":["f1"]}},` +
		`"entities":[{"type":"catalog.customLabels"},{"type":"xray.curationCondition"},` +
		`{"type":"xray.curationPkgType"},{"type":"xray.curationPolicy"}]}`
)

var pfedStatusPart = statusPart{
	rows: func() []statusCase {
		return []statusCase{
			{stPfedList, stPfedJPD, "admin", "", 200},
			{stPfedList, stPfedJPD, "admin-token", "", 200},
			{stPfedList, stPfedJPD, "", "", 401},
			{stPfedList, stPfedJPD, "user", "", 403},
			{stPfedList, stPfedJPD, "user-token", "", 403},
			// A token that is not one is refused before any instance is
			// called, as are an id and a URL pfed cannot use.
			{stPfedAdd, stPfedJPD, "admin", stPfedAddBody, 400},
			{stPfedAdd, stPfedJPD, "admin", `{"id":"","url":"https://f1.example","pairing_token":"t"}`, 400},
			{stPfedAdd, stPfedJPD, "admin", `{"id":"a/b","url":"https://f1.example","pairing_token":"t"}`, 400},
			{stPfedAdd, stPfedJPD, "admin", `{"id":"f1","url":"f1.example","pairing_token":"t"}`, 400},
			{stPfedAdd, stPfedJPD, "", stPfedAddBody, 401},
			// The caller is checked before the body, so an invalid one
			// tells a non-administrator nothing.
			{stPfedAdd, stPfedJPD, "user", `{"id":""}`, 403},
			{stPfedGet, stPfedAbsent, "admin", "", 404},
			{stPfedGet, stPfedAbsent, "", "", 401},
			{stPfedGet, stPfedAbsent, "user", "", 403},
			{stPfedUpdate, stPfedAbsent, "admin", stPfedPutBody, 404},
			{stPfedUpdate, stPfedAbsent, "admin", `{"url":"ftp://f1.example","pairing_token":"t"}`, 400},
			{stPfedUpdate, stPfedAbsent, "", stPfedPutBody, 401},
			{stPfedUpdate, stPfedAbsent, "user", stPfedPutBody, 403},
			{stPfedDelete, stPfedAbsent, "admin", "", 404},
			{stPfedDelete, stPfedAbsent, "", "", 401},
			{stPfedDelete, stPfedAbsent, "user", "", 403},
			{stPfedFedList, stPfedFeds, "admin", "", 200},
			{stPfedFedList, stPfedFeds, "", "", 401},
			{stPfedFedList, stPfedFeds, "user", "", 403},
			{stPfedFedCreate, stPfedFeds, "admin", stPfedFedBody, 400},
			{stPfedFedCreate, stPfedFeds, "admin", `{"name":"x","connection_groups":{"other":{"target_jpd_ids":[]}}}`, 400},
			{stPfedFedCreate, stPfedFeds, "", stPfedFedBody, 401},
			{stPfedFedCreate, stPfedFeds, "user", `{}`, 403},
			{stPfedFedGet, stPfedFedAbsent, "admin", "", 404},
			{stPfedFedGet, stPfedFedAbsent, "", "", 401},
			{stPfedFedGet, stPfedFedAbsent, "user", "", 403},
			{stPfedFedDelete, stPfedFedAbsent, "admin", "", 404},
			{stPfedFedDelete, stPfedFedAbsent, "", "", 401},
			{stPfedFedDelete, stPfedFedAbsent, "user", "", 403},
		}
	},
}

var pfedMatrixPart = matrixPart{
	rows: func() []matrixRow {
		return []matrixRow{
			at(stPfedList, "", administrators, 200),
			at(stPfedAdd, stPfedAddBody, administrators, 400),
			row(stPfedGet, stPfedAbsent, "", administrators, 404),
			row(stPfedUpdate, stPfedAbsent, stPfedPutBody, administrators, 404),
			row(stPfedDelete, stPfedAbsent, "", administrators, 404),
			at(stPfedFedList, "", administrators, 200),
			at(stPfedFedCreate, stPfedFedBody, administrators, 400),
			row(stPfedFedGet, stPfedFedAbsent, "", administrators, 404),
			row(stPfedFedDelete, stPfedFedAbsent, "", administrators, 404),
		}
	},
}
