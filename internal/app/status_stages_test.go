package app

// Lifecycle stages and the lifecycle (research 47, "Stages and lifecycle").
// The rows create, change, rename and delete one stage of their own and set
// the global lifecycle to its default, so they leave the fixture's environments
// as they found them. TestAccStages and TestAccLifecycle prove the bodies, the
// project scope and the error texts on SQLite and PostgreSQL.

const (
	stStageList    = "GET /access/api/v2/stages"
	stStageCreate  = "POST /access/api/v2/stages"
	stStageGet     = "GET /access/api/v2/stages/{stageName}"
	stStageUpdate  = "PATCH /access/api/v2/stages/{stageName}"
	stStageRename  = "POST /access/api/v2/stages/{stageName}/rename"
	stStageDelete  = "DELETE /access/api/v2/stages/{stageName}"
	stLifecycleGet = "GET /access/api/v2/lifecycle"
	stLifecycleSet = "PATCH /access/api/v2/lifecycle"

	stStages     = "/access/api/v2/stages"
	stStageMade  = stStages + "/P24-STAGE"
	stStageMoved = stStages + "/P24-MOVED"
	stLifecycle  = "/access/api/v2/lifecycle"
	stStageBody  = `{"name":"P24-STAGE"}`
)

var stagesStatusPart = statusPart{
	rows: func() []statusCase {
		return []statusCase{
			{stStageList, stStages, "admin", "", 200},
			{stStageList, stStages + "/", "admin", "", 200},
			{stStageList, stStages + "?scope=project", "admin", "", 200},
			{stStageList, stStages + "?scope=other", "admin", "", 400},
			{stStageList, stStages + "?project_key=absent", "admin", "", 404},
			{stStageList, stStages, "", "", 401},
			{stStageList, stStages, "user", "", 403},

			{stStageCreate, stStages, "admin", stStageBody, 201},
			{stStageCreate, stStages, "admin", stStageBody, 409},
			{stStageCreate, stStages, "admin", `{"name":"DEV"}`, 409},
			{stStageCreate, stStages, "admin", `{"name":"1st"}`, 400},
			{stStageCreate, stStages, "admin", `[]`, 400},
			{stStageCreate, stStages, "admin", `{"name":"X","category":"code"}`, 400},
			{stStageCreate, stStages, "admin", `{"name":"absent-X","project_key":"absent"}`, 404},
			{stStageCreate, stStages, "", stStageBody, 401},
			{stStageCreate, stStages, "user", stStageBody, 403},

			{stStageGet, stStageMade, "admin", "", 200},
			{stStageGet, stStageMoved, "admin", "", 404},
			{stStageGet, stStageMade, "", "", 401},
			{stStageGet, stStageMade, "user", "", 403},

			{stStageUpdate, stStageMade, "admin", `{"category":"none"}`, 200},
			{stStageUpdate, stStageMade, "admin", `{"category":"other"}`, 400},
			{stStageUpdate, stStages + "/PROD", "admin", `{"category":"none"}`, 400},
			{stStageUpdate, stStageMoved, "admin", `{"category":"none"}`, 404},
			{stStageUpdate, stStageMade, "", `{"category":"none"}`, 401},
			{stStageUpdate, stStageMade, "user", `{"category":"none"}`, 403},

			{stLifecycleGet, stLifecycle, "admin", "", 200},
			{stLifecycleGet, stLifecycle + "/", "admin", "", 200},
			{stLifecycleGet, stLifecycle + "?project_key=absent", "admin", "", 404},
			{stLifecycleGet, stLifecycle, "", "", 401},
			{stLifecycleGet, stLifecycle, "user", "", 403},
			{stLifecycleSet, stLifecycle, "admin", `{"promote_stages":["DEV"]}`, 200},
			{stLifecycleSet, stLifecycle, "admin", `{}`, 400},
			{stLifecycleSet, stLifecycle, "admin", `{"promote_stages":["PROD"]}`, 400},
			{stLifecycleSet, stLifecycle, "admin", `{"promote_stages":["P24-MOVED"]}`, 404},
			{stLifecycleSet, stLifecycle, "", `{"promote_stages":["DEV"]}`, 401},
			{stLifecycleSet, stLifecycle, "user", `{"promote_stages":["DEV"]}`, 403},

			{stStageRename, stStageMade + "/rename", "", `{"new_name":"P24-MOVED"}`, 401},
			{stStageRename, stStageMade + "/rename", "user", `{"new_name":"P24-MOVED"}`, 403},
			{stStageRename, stStageMade + "/rename", "admin", `{"new_name":"bad name"}`, 400},
			{stStageRename, stStageMade + "/rename", "admin", `{"new_name":"PROD"}`, 409},
			{stStageRename, stStageMade + "/rename", "admin", `{"new_name":"P24-MOVED"}`, 200},
			{stStageRename, stStageMade + "/rename", "admin", `{"new_name":"P24-MOVED"}`, 404},

			{stStageDelete, stStageMoved, "", "", 401},
			{stStageDelete, stStageMoved, "user", "", 403},
			{stStageDelete, stStages + "/DEV", "admin", "", 400},
			{stStageDelete, stStageMoved, "admin", "", 204},
			{stStageDelete, stStageMoved, "admin", "", 404},
		}
	},
}

// stagesMatrixPart uses the fixture's environment E-{p} of each principal,
// which is a stage as every environment is.
var stagesMatrixPart = matrixPart{
	rows: func() []matrixRow {
		const own = stStages + "/E-{p}"
		return []matrixRow{
			at(stStageList, "", administrators, 200),
			at(stStageCreate, `{"name":"S-{p}"}`, administrators, 201),
			row(stStageGet, own, "", administrators, 200),
			row(stStageUpdate, own, `{"category":"none"}`, administrators, 200),
			row(stStageRename, own+"/rename", `{"new_name":"T-{p}"}`, administrators, 200),
			row(stStageDelete, own, "", administrators, 204),
			at(stLifecycleGet, "", administrators, 200),
			// DEV alone: a principal's own stage in the one global lifecycle
			// could no longer be renamed or deleted by the rows after this.
			at(stLifecycleSet, `{"promote_stages":["DEV"]}`, administrators, 200),
		}
	},
}
