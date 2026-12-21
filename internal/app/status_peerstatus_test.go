package app

// The peer API's status read (#1949) and federated repository
// configuration (#1930). Only a paired peer's signed request reaches them;
// test/peers reads status between running instances and
// TestAccPeerOperationsSignedBetweenInstances sends both signed. These
// rows hold what one instance answers a request without the protocol
// header: 400, before its signature is read, whoever sends it.

const (
	stPeerDownloads     = "POST /artifactweave/peer/v1/repositories/{repoKey}/downloads"
	stPeerDownloadsURL  = "/artifactweave/peer/v1/repositories/libs-fed/downloads"
	stPeerDownloadsBody = `{"sourceRepository":"libs-fed","packageType":"npm","challenge":"fresh-unique-challenge","versions":[{"package":"widget","version":"1"}]}`
	stPeerStatus        = "GET /artifactweave/peer/v1/status"
	stPeerStatusURL     = "/artifactweave/peer/v1/status"
	stPeerRepoConfig    = "PUT /artifactweave/peer/v1/repositories/{repoKey}"
	stPeerRepoURL       = "/artifactweave/peer/v1/repositories/libs-fed"
	stPeerRepoBody      = `{"configuration":{"key":"libs-fed","rclass":"federated"}}`
	// The read (FED-01) and the cleanup coordination (#1424) are served by
	// the same adapter as the write, yet the ledger recorded both as 501
	// stubs until they were listed here.
	stPeerRepoRead    = "GET /artifactweave/peer/v1/repositories/{repoKey}"
	stPeerCleanup     = "POST /artifactweave/peer/v1/repositories/{repoKey}/cleanup-exclusions"
	stPeerCleanupURL  = "/artifactweave/peer/v1/repositories/libs-fed/cleanup-exclusions"
	stPeerCleanupBody = `{}`
)

var peerStatusStatusPart = statusPart{
	generated: map[string]bool{
		stPeerStatus: true, stPeerRepoConfig: true, stPeerDownloads: true, stPeerRepoRead: true, stPeerCleanup: true,
	},
	rows: func() []statusCase {
		return []statusCase{
			{stPeerStatus, stPeerStatusURL, "", "", 400},
			{stPeerStatus, stPeerStatusURL, "admin", "", 400},
			{stPeerRepoConfig, stPeerRepoURL, "", stPeerRepoBody, 400},
			{stPeerRepoConfig, stPeerRepoURL, "admin", stPeerRepoBody, 400},
			{stPeerDownloads, stPeerDownloadsURL, "", stPeerDownloadsBody, 400},
			{stPeerDownloads, stPeerDownloadsURL, "admin", stPeerDownloadsBody, 400},
			{stPeerRepoRead, stPeerRepoURL, "", "", 400},
			{stPeerCleanup, stPeerCleanupURL, "", stPeerCleanupBody, 400},
		}
	},
}

var peerStatusMatrixPart = matrixPart{
	rows: func() []matrixRow {
		return []matrixRow{
			// A user credential means nothing to the peer API, a failing one
			// included.
			{route: stPeerStatus, path: stPeerStatusURL, who: noCredentials, ok: 400, open: true},
			{route: stPeerRepoConfig, path: stPeerRepoURL, body: stPeerRepoBody, who: noCredentials, ok: 400, open: true},
			{route: stPeerDownloads, path: stPeerDownloadsURL, body: stPeerDownloadsBody, who: noCredentials, ok: 400, open: true},
			{route: stPeerRepoRead, path: stPeerRepoURL, who: noCredentials, ok: 400, open: true},
			{route: stPeerCleanup, path: stPeerCleanupURL, body: stPeerCleanupBody, who: noCredentials, ok: 400, open: true},
		}
	},
}
