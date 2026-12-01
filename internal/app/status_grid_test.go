package app

// Grid's JPD list (#2005), topologies (#2010) and monitoring (#2011),
// whose statuses TestAccGridMonitoringOverStores drives from synthetic
// cursors. The fixture has no peers,
// so an administrator sees this instance alone and no topology can gain the
// two sites one needs; test/peers lists three paired instances and follows
// their status through a partition, and TestAccGridJPDsOverStores and
// TestAccGridTopologiesOverStores read synthetic peers on SQLite and
// PostgreSQL.

const (
	stGridJPDs    = "GET /grid/api/v1/jpds"
	stGridJPDsURL = "/grid/api/v1/jpds"

	stGridTopologies     = "GET /grid/api/v1/topology"
	stGridTopologyCreate = "POST /grid/api/v1/topology"
	stGridTopology       = "GET /grid/api/v1/topology/{key}"
	stGridTopologyUpdate = "PATCH /grid/api/v1/topology/{key}"
	stGridTopologyDelete = "DELETE /grid/api/v1/topology/{key}"
	stGridTopologyURL    = "/grid/api/v1/topology"
	stGridMissingURL     = stGridTopologyURL + "/missing"
	stGridEntities       = "GET /grid/api/v1/topology/{key}/monitoring/entities"
	stGridSummary        = "GET /grid/api/v1/topology/{key}/monitoring/entities/summary"
	stGridEntity         = "GET /grid/api/v1/topology/{key}/monitoring/entities/{entity_type}/{entity_id}"
	stGridEntitiesURL    = stGridMissingURL + "/monitoring/entities?entity_type=users"
	stGridSummaryURL     = stGridMissingURL + "/monitoring/entities/summary"
	stGridEntityURL      = stGridMissingURL + "/monitoring/entities/users/admin"
	// stGridUnknownSites names no JPD the fixture knows.
	stGridUnknownSites = `{"name":"grid","sites":[{"site_name":"nowhere"},{"site_name":"elsewhere"}]}`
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

			{stGridTopologies, stGridTopologyURL, "admin", "", 200},
			{stGridTopologies, stGridTopologyURL, "admin-token", "", 200},
			{stGridTopologies, stGridTopologyURL, "", "", 401},
			{stGridTopologies, stGridTopologyURL, "user", "", 403},
			{stGridTopologyCreate, stGridTopologyURL, "admin", stGridUnknownSites, 400},
			{stGridTopologyCreate, stGridTopologyURL, "admin", `{"name":"","sites":[]}`, 400},
			{stGridTopologyCreate, stGridTopologyURL, "", stGridUnknownSites, 401},
			// Refused before validation, so a non-administrator learns
			// nothing of the JPDs.
			{stGridTopologyCreate, stGridTopologyURL, "user", stGridUnknownSites, 403},
			{stGridTopology, stGridMissingURL, "admin", "", 404},
			{stGridTopology, stGridMissingURL, "user", "", 403},
			{stGridTopologyUpdate, stGridMissingURL, "admin", `{"name":"x"}`, 404},
			{stGridTopologyUpdate, stGridMissingURL + "?force=true", "admin", `{}`, 404},
			{stGridTopologyUpdate, stGridMissingURL, "user", `{}`, 403},
			{stGridTopologyDelete, stGridMissingURL, "admin", "", 404},
			{stGridTopologyDelete, stGridMissingURL + "?force=true", "admin", "", 404},
			{stGridTopologyDelete, stGridMissingURL, "", "", 401},
			{stGridTopologyDelete, stGridMissingURL, "user-token", "", 403},

			{stGridEntities, stGridEntitiesURL, "admin", "", 404},
			{stGridEntities, stGridEntitiesURL, "", "", 401},
			// Refused before the topology is looked up.
			{stGridEntities, stGridEntitiesURL, "user", "", 403},
			{stGridSummary, stGridSummaryURL, "admin-token", "", 404},
			{stGridSummary, stGridSummaryURL, "user-token", "", 403},
			{stGridEntity, stGridEntityURL, "admin", "", 404},
			{stGridEntity, stGridEntityURL, "user", "", 403},
		}
	},
}

var gridMatrixPart = matrixPart{
	rows: func() []matrixRow {
		return []matrixRow{
			at(stGridJPDs, "", administrators, 200),
			at(stGridTopologies, "", administrators, 200),
			row(stGridTopologyCreate, stGridTopologyURL, stGridUnknownSites, administrators, 400),
			row(stGridTopology, stGridMissingURL, "", administrators, 404),
			row(stGridTopologyUpdate, stGridMissingURL, `{}`, administrators, 404),
			row(stGridTopologyDelete, stGridMissingURL, "", administrators, 404),
			row(stGridEntities, stGridEntitiesURL, "", administrators, 404),
			row(stGridSummary, stGridSummaryURL, "", administrators, 404),
			row(stGridEntity, stGridEntityURL, "", administrators, 404),
		}
	},
}
