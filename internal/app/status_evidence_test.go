package app

// Evidence's two served reads (#2761, FND-01). Its nine other operations are
// stubs, which TestAccEvidenceWildcardRoutes and
// TestAccUnimplementedOperationsAnswer501 hold; test/server/evidence reads
// the configuration's body at both spellings on SQLite and PostgreSQL.

const (
	stEvdVersion = "GET /evidence/api/v1/system/version"
	stEvdConfig  = "GET /evidence/api/v1/config"
	// stEvdConfigSlash is the spelling the 7.x capture used.
	stEvdConfigSlash = "/evidence/api/v1/config/"
)

var evidenceStatusPart = statusPart{
	generated: map[string]bool{stEvdVersion: true, stEvdConfig: true},
	rows: func() []statusCase {
		const version, config = "/evidence/api/v1/system/version", "/evidence/api/v1/config"
		return []statusCase{
			// jf reads the version before it signs in to anything else.
			{stEvdVersion, version, "", "", 200},
			{stEvdVersion, version, "anonymous", "", 200},
			{stEvdVersion, version, "user", "", 200},
			// Authentication is skipped, so a bad credential is never read.
			{stEvdVersion, version, "forged", "", 200},

			{stEvdConfig, config, "admin", "", 200},
			{stEvdConfig, stEvdConfigSlash, "admin", "", 200},
			{stEvdConfig, config, "user", "", 200},
			{stEvdConfig, config, "user-token", "", 200},
			{stEvdConfig, config, "", "", 401},
			{stEvdConfig, stEvdConfigSlash, "", "", 401},
			// Anonymous access admits no one here (research 46, register).
			{stEvdConfig, config, "anonymous", "", 401},
			{stEvdConfig, stEvdConfigSlash, "anonymous", "", 401},
			{stEvdConfig, config, "forged", "", 401},
		}
	},
}

var evidenceMatrixPart = matrixPart{
	rows: func() []matrixRow {
		return []matrixRow{
			open(at(stEvdVersion, "", noCredentials, 200)),
			at(stEvdConfig, "", signedIn, 200),
			row(stEvdConfig, stEvdConfigSlash, "", signedIn, 200),
		}
	},
}
