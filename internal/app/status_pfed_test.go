package app

// pfed's follower JPDs (#2008). The fixture has no peers, so these rows
// hold what one instance answers alone: the administrator boundary in
// pfed's envelope, the empty list, and the refusals that need no follower.
// test/peers adds, moves and removes a real follower, and
// TestAccPfedFollowersOverStores reads synthetic followers on SQLite and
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
		}
	},
}
