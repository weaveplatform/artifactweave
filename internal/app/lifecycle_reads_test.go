package app

import "net/http"

const (
	bundleV2Records     = "/lifecycle/api/v2/release_bundle/records"
	bundleV2Record      = "GET " + bundleV2Records + "/{name}/{version}"
	bundleV2Versions    = "GET " + bundleV2Records + "/{name}"
	bundleV2Latest      = "GET " + bundleV2Records + "/{name}/latest"
	bundleV2Names       = "GET /lifecycle/api/v2/release_bundle/names"
	bundleV2Groups      = "GET /lifecycle/api/v2/release_bundle/groups"
	bundleV2Existence   = "GET /lifecycle/api/v2/release_bundle/existence/{name}/{version}"
	bundleV2Search      = "GET /lifecycle/api/v2/release_bundle/search-by-artifact"
	bundleV2SetTag      = "PUT " + bundleV2Records + "/{name}/{version}/tag"
	bundleV2DeleteTag   = "DELETE " + bundleV2Records + "/{name}/{version}/tag"
	bundleV2NamesPath   = "/lifecycle/api/v2/release_bundle/names"
	bundleV2GroupsPath  = "/lifecycle/api/v2/release_bundle/groups"
	bundleV2ExistsPath  = "/lifecycle/api/v2/release_bundle/existence"
	bundleV2SearchPath  = "/lifecycle/api/v2/release_bundle/search-by-artifact"
	bundleV2SearchAFile = bundleV2SearchPath + "?artifact_path=app.txt"
)

// lifecycleReadStatusRows: the reads, the tag and its removal (RB-04). The
// fixture stores no release bundle v2 version. A read that names a bundle
// asks Read on it before it looks anything up, so the user is refused and
// the administrator gets the answer of a version that is absent. A read
// that names none refuses nobody who is signed in while the repository has
// no name, and answers its empty list. A parameter's form is checked
// before the permission, so its refusal is the user's as well.
func lifecycleReadStatusRows() []statusCase {
	const (
		record = bundleV2Records + "/st-app/1.0.0"
		list   = bundleV2Records + "/st-app"
		latest = bundleV2Records + "/st-app/latest"
		exists = bundleV2ExistsPath + "/st-app/1.0.0"
		tag    = record + "/tag"
		tagged = `{"tag":"rc-1"}`
	)
	return []statusCase{
		{bundleV2Record, record, "admin", "", 404},
		{bundleV2Record, record + "?limit=0", "admin", "", 400},
		{bundleV2Record, record, "user", "", 403},
		{bundleV2Record, record, "", "", 401},
		{bundleV2Record, record, "anonymous", "", 401},
		{bundleV2Versions, list, "admin", "", 200},
		{bundleV2Versions, list + "?limit=1001", "admin", "", 400},
		{bundleV2Versions, list + "?order_by=size", "user", "", 400},
		{bundleV2Versions, list, "user", "", 403},
		{bundleV2Versions, list, "", "", 401},
		{bundleV2Versions, list, "anonymous", "", 401},
		{bundleV2Latest, latest, "admin", "", 404},
		{bundleV2Latest, latest + "?release_status=SHIPPED", "admin", "", 400},
		{bundleV2Latest, latest, "user", "", 403},
		{bundleV2Latest, latest, "", "", 401},
		{bundleV2Latest, latest, "anonymous", "", 401},
		{bundleV2Names, bundleV2NamesPath, "admin", "", 200},
		{bundleV2Names, bundleV2NamesPath, "user", "", 200},
		{bundleV2Names, bundleV2NamesPath, "", "", 401},
		{bundleV2Names, bundleV2NamesPath, "anonymous", "", 401},
		{bundleV2Groups, bundleV2GroupsPath, "admin", "", 200},
		{bundleV2Groups, bundleV2GroupsPath + "?event=created", "admin", "", 400},
		{bundleV2Groups, bundleV2GroupsPath, "user", "", 200},
		{bundleV2Groups, bundleV2GroupsPath, "", "", 401},
		{bundleV2Groups, bundleV2GroupsPath, "anonymous", "", 401},
		{bundleV2Existence, exists, "admin", "", 200},
		{bundleV2Existence, exists, "user", "", 403},
		{bundleV2Existence, exists, "", "", 401},
		{bundleV2Existence, exists, "anonymous", "", 401},
		{bundleV2Search, bundleV2SearchAFile, "admin", "", 200},
		{bundleV2Search, bundleV2SearchPath, "admin", "", 400},
		{bundleV2Search, bundleV2SearchAFile, "user", "", 200},
		{bundleV2Search, bundleV2SearchAFile, "", "", 401},
		{bundleV2Search, bundleV2SearchAFile, "anonymous", "", 401},
		{bundleV2SetTag, tag, "admin", tagged, 404},
		{bundleV2SetTag, tag, "admin", `{"tag":"a b"}`, 400},
		{bundleV2SetTag, tag, "admin", `{`, 400},
		{bundleV2SetTag, tag, "user", tagged, 403},
		{bundleV2SetTag, tag, "", tagged, 401},
		{bundleV2SetTag, tag, "anonymous", tagged, 401},
		{bundleV2DeleteTag, tag, "admin", "", 404},
		{bundleV2DeleteTag, tag, "user", "", 403},
		{bundleV2DeleteTag, tag, "", "", 401},
		{bundleV2DeleteTag, tag, "anonymous", "", 401},
	}
}

// lifecycleReadMatrixRows: a read that names a bundle needs Read on it in
// the release bundle section of the permissions, and the tag Annotate as
// well; no principal of the matrix holds anything in that section, so the
// rule is the administrators', as lifecycleMatrixRows says. A read that
// names no bundle answers every signed-in caller while the storing
// repository has no name, which is so here: no row stores a version.
// TestAccBundleV2ReadRights has the holders of Read on some names and none.
func lifecycleReadMatrixRows() []matrixRow {
	return []matrixRow{
		row(bundleV2Record, bundleV2Records+"/m-{p}/1", "", administrators, http.StatusNotFound),
		row(bundleV2Versions, bundleV2Records+"/m-{p}", "", administrators, http.StatusOK),
		row(bundleV2Latest, bundleV2Records+"/m-{p}/latest", "", administrators, http.StatusNotFound),
		row(bundleV2Existence, bundleV2ExistsPath+"/m-{p}/1", "", administrators, http.StatusOK),
		row(bundleV2Names, bundleV2NamesPath, "", signedIn, http.StatusOK),
		row(bundleV2Groups, bundleV2GroupsPath, "", signedIn, http.StatusOK),
		row(bundleV2Search, bundleV2SearchAFile, "", signedIn, http.StatusOK),
		row(bundleV2SetTag, bundleV2Records+"/m-{p}/1/tag", `{"tag":"rc-1"}`, administrators, http.StatusNotFound),
		row(bundleV2DeleteTag, bundleV2Records+"/m-{p}/1/tag", "", administrators, http.StatusNotFound),
	}
}
