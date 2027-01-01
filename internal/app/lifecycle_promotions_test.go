package app

import "net/http"

const (
	promotionRecords  = "/lifecycle/api/v2/promotion/records"
	promotionStatuses = "/lifecycle/api/v2/promotion/statuses"
	promotionByStage  = "/lifecycle/api/v2/promotion/release-bundles-by-environment"
	promotionByFile   = "/lifecycle/api/v2/promotion/libs-local/rb2/app.txt"

	promotionCreate      = "POST " + promotionRecords + "/{name}/{version}"
	promotionsOfVersion  = "GET " + promotionRecords + "/{name}/{version}"
	promotionsOfName     = "GET " + promotionRecords + "/{name}"
	promotionDetails     = "GET " + promotionRecords + "/{name}/{version}/{created}"
	promotionStatus      = "GET " + promotionStatuses + "/{name}/{version}/{created}"
	promotionsAtStage    = "GET " + promotionByStage + "/{environment}"
	promotionsByArtifact = "GET /lifecycle/api/v2/promotion/{repositoryPath}"
)

// lifecyclePromotionStatusPart: the promotion and its six reads (PRO-01).
// The fixture stores no release bundle v2 version. An operation that names
// a bundle asks its permission before it looks anything up, so the user is
// refused and the administrator gets the answer of a version that is
// absent; a list of such a bundle is empty. The two reads that name none
// refuse nobody who is signed in. A parameter's form is checked before the
// permission, so its refusal is the user's as well.
var lifecyclePromotionStatusPart = statusPart{
	generated: map[string]bool{
		promotionCreate: true, promotionsOfVersion: true, promotionsOfName: true,
		promotionDetails: true, promotionStatus: true, promotionsAtStage: true,
	},
	handwritten: map[string]bool{promotionsByArtifact: true},
	rows: func() []statusCase {
		const (
			version = promotionRecords + "/st-app/1.0.0"
			name    = promotionRecords + "/st-app"
			details = version + "/1798658758255"
			status  = promotionStatuses + "/st-app/1.0.0/1798658758255"
			atStage = promotionByStage + "/DEV"
			toDev   = `{"stage":"DEV"}`
		)
		return []statusCase{
			{promotionCreate, version, "admin", toDev, 404},
			{promotionCreate, version + "?async=false", "admin", toDev, 404},
			// No boolean is refused: one that is not "true" is false.
			{promotionCreate, version + "?async=perhaps", "admin", toDev, 404},
			{promotionCreate, version, "admin", `{`, 400},
			{promotionCreate, version, "admin", `{}`, 400},
			{promotionCreate, version, "user", `{}`, 400},
			{promotionCreate, version + "?operation=link", "admin", toDev, 400},
			{promotionCreate, version, "admin", `{"stage":"DEV","promotion_authorization_type":"app_trust_authorized_promotion"}`, 400},
			{promotionCreate, version, "user", toDev, 403},
			{promotionCreate, version, "", toDev, 401},
			{promotionCreate, version, "anonymous", toDev, 401},

			{promotionsOfVersion, version, "admin", "", 200},
			{promotionsOfVersion, version + "?order_by=release_bundle_version", "admin", "", 400},
			{promotionsOfVersion, version + "?limit=0", "user", "", 400},
			{promotionsOfVersion, version, "user", "", 403},
			{promotionsOfVersion, version, "", "", 401},
			{promotionsOfVersion, version, "anonymous", "", 401},

			{promotionsOfName, name, "admin", "", 200},
			{promotionsOfName, name + "?order_by=release_bundle_version&order_asc=perhaps", "admin", "", 200},
			{promotionsOfName, name + "?order_by=size", "user", "", 400},
			{promotionsOfName, name + "?limit=1001", "admin", "", 400},
			{promotionsOfName, name, "user", "", 403},
			{promotionsOfName, name, "", "", 401},
			{promotionsOfName, name, "anonymous", "", 401},

			{promotionDetails, details, "admin", "", 404},
			// A creation time that is not a number names no promotion.
			{promotionDetails, version + "/soon", "admin", "", 404},
			{promotionDetails, details, "user", "", 403},
			{promotionDetails, version + "/soon", "user", "", 403},
			{promotionDetails, details, "", "", 401},
			{promotionDetails, details, "anonymous", "", 401},

			{promotionStatus, status, "admin", "", 404},
			{promotionStatus, promotionStatuses + "/st-app/1.0.0/soon", "admin", "", 404},
			{promotionStatus, status, "user", "", 403},
			{promotionStatus, status, "", "", 401},
			{promotionStatus, status, "anonymous", "", 401},

			{promotionsAtStage, atStage, "admin", "", 200},
			{promotionsAtStage, atStage, "user", "", 200},
			{promotionsAtStage, atStage + "?limit=0", "user", "", 400},
			{promotionsAtStage, atStage + "?offset=-1", "admin", "", 400},
			{promotionsAtStage, atStage, "", "", 401},
			{promotionsAtStage, atStage, "anonymous", "", 401},

			{promotionsByArtifact, promotionByFile, "admin", "", 200},
			{promotionsByArtifact, promotionByFile, "user", "", 200},
			{promotionsByArtifact, "/lifecycle/api/v2/promotion/libs-local", "user", "", 200},
			{promotionsByArtifact, promotionByFile + "?limit=0", "user", "", 400},
			{promotionsByArtifact, promotionByFile + "?limit=many", "admin", "", 400},
			{promotionsByArtifact, promotionByFile + "?offset=-1", "admin", "", 400},
			{promotionsByArtifact, promotionByFile, "", "", 401},
			{promotionsByArtifact, promotionByFile, "anonymous", "", 401},
		}
	},
}

// lifecyclePromotionMatrixRows: a promotion needs Read and distribute on
// the bundle, and a read that names a bundle Read, in the release bundle
// section of the permissions, where no principal of the matrix holds
// anything, so the rule is the administrators' (lifecycleMatrixRows). The
// two reads that name no bundle answer every signed-in caller with the
// entries that caller may read. TestAccPromotePermissions has the holders
// of each right.
func lifecyclePromotionMatrixRows() []matrixRow {
	return []matrixRow{
		row(promotionCreate, promotionRecords+"/m-{p}/1", `{"stage":"DEV"}`, administrators, http.StatusNotFound),
		row(promotionsOfVersion, promotionRecords+"/m-{p}/1", "", administrators, http.StatusOK),
		row(promotionsOfName, promotionRecords+"/m-{p}", "", administrators, http.StatusOK),
		row(promotionDetails, promotionRecords+"/m-{p}/1/1798658758255", "", administrators, http.StatusNotFound),
		row(promotionStatus, promotionStatuses+"/m-{p}/1/1798658758255", "", administrators, http.StatusNotFound),
		row(promotionsAtStage, promotionByStage+"/DEV", "", signedIn, http.StatusOK),
		row(promotionsByArtifact, promotionByFile, "", signedIn, http.StatusOK),
	}
}
