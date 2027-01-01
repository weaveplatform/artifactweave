package app

import "net/http"

const (
	bundleV2Update       = "PATCH /lifecycle/api/v2/release_bundle"
	bundleV2Finalize     = "POST /lifecycle/api/v2/release_bundle/{name}/{version}/finalize"
	bundleV2FinalizePath = "/lifecycle/api/v2/release_bundle"
)

// lifecycleDraftStatusRows: the update and the finalize of a draft (RB-05).
// The fixture stores no release bundle v2 version, so the administrator's
// answer is the 404 of a version that is not recorded, which an update
// gives before it reads a source. Create on the bundle is asked before
// anything is looked up, so the user is refused the same for any name;
// only the form of the request is checked before that.
func lifecycleDraftStatusRows() []statusCase {
	const (
		finalize = bundleV2FinalizePath + "/st-app/1.0.0/finalize"
		update   = `{"release_bundle_name":"st-app","release_bundle_version":"1.0.0","add_sources":[` +
			`{"source_type":"artifacts","artifacts":[{"path":"st-nowhere/app.txt"}]}]}`
		nameless   = `{"release_bundle_version":"1.0.0"}`
		sourceless = `{"release_bundle_name":"st-app","release_bundle_version":"1.0.0","add_sources":[]}`
	)
	return []statusCase{
		{bundleV2Update, bundleV2CreatePath, "admin", update, 404},
		{bundleV2Update, bundleV2CreatePath, "admin", nameless, 400},
		{bundleV2Update, bundleV2CreatePath, "user", nameless, 400},
		{bundleV2Update, bundleV2CreatePath, "admin", sourceless, 400},
		{bundleV2Update, bundleV2CreatePath, "admin", `{`, 400},
		{bundleV2Update, bundleV2CreatePath + "?dry_run=perhaps", "admin", update, 404},
		{bundleV2Update, bundleV2CreatePath + "?conflict_resolution=zz", "admin", update, 400},
		{bundleV2Update, bundleV2CreatePath, "user", update, 403},
		{bundleV2Update, bundleV2CreatePath, "", update, 401},
		{bundleV2Update, bundleV2CreatePath, "anonymous", update, 401},
		{bundleV2Finalize, finalize, "admin", "", 404},
		{bundleV2Finalize, finalize + "?async=perhaps", "admin", "", 404},
		{bundleV2Finalize, finalize, "user", "", 403},
		{bundleV2Finalize, finalize, "", "", 401},
		{bundleV2Finalize, finalize, "anonymous", "", 401},
	}
}

// lifecycleDraftMatrixRows: an update and a finalize need Read and Write on
// the bundle in the release bundle section of the permissions, as a create
// does, and no principal of the matrix holds anything in that section, so
// the rule is the administrators' (lifecycleMatrixRows).
// TestAccBundleV2DraftRights has the holders of the two and of one.
func lifecycleDraftMatrixRows() []matrixRow {
	return []matrixRow{
		row(bundleV2Update, bundleV2CreatePath,
			`{"release_bundle_name":"m-{p}","release_bundle_version":"1","add_sources":[`+
				`{"source_type":"artifacts","artifacts":[{"path":"libs-local/rb2/{p}.txt"}]}]}`,
			administrators, http.StatusNotFound),
		row(bundleV2Finalize, bundleV2FinalizePath+"/m-{p}/1/finalize", "", administrators, http.StatusNotFound),
	}
}
