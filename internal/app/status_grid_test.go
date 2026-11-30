package app

// Grid's JPD list (#2005). The fixture has no peers, so an administrator
// sees this instance alone; test/peers lists three paired instances and
// follows their status through a partition, and
// TestAccGridJPDsOverStores reads synthetic peers on SQLite and PostgreSQL.

const (
	stGridJPDs    = "GET /grid/api/v1/jpds"
	stGridJPDsURL = "/grid/api/v1/jpds"
)

var gridStatusPart = statusPart{
	rows: func() []statusCase {
		return []statusCase{
			{stGridJPDs, stGridJPDsURL, "admin", "", 200},
			{stGridJPDs, stGridJPDsURL + "?name=*&url=*&tag=*&status=ONLINE", "admin", "", 200},
			{stGridJPDs, stGridJPDsURL + "?status=BOGUS", "admin", "", 400},
			{stGridJPDs, stGridJPDsURL, "admin-token", "", 200},
			{stGridJPDs, stGridJPDsURL, "", "", 401},
			{stGridJPDs, stGridJPDsURL, "user", "", 403},
			// The caller is checked before the filter, so an invalid one
			// tells a non-administrator nothing.
			{stGridJPDs, stGridJPDsURL + "?status=BOGUS", "user", "", 403},
			{stGridJPDs, stGridJPDsURL, "user-token", "", 403},
		}
	},
}

var gridMatrixPart = matrixPart{
	rows: func() []matrixRow {
		return []matrixRow{at(stGridJPDs, "", administrators, 200)}
	},
}
