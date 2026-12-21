package app

// The peer API's stream, snapshot and blob operations (#1928, #1929). Only a paired peer's
// signed request reaches them; two instances exchanging entries run in
// test/server/federation. These rows hold what one instance answers a
// request without the protocol header: 400, before its signature is read,
// whoever sends it.

const (
	stPeerPush    = "POST /artifactweave/peer/v1/streams/{stream}/events"
	stPeerPull    = "GET /artifactweave/peer/v1/streams/{stream}/events"
	stPeerBlob    = "GET /artifactweave/peer/v1/blobs/{sha256}"
	stPeerSnap    = "GET /artifactweave/peer/v1/streams/{stream}/snapshot"
	stPeerSnapURL = "/artifactweave/peer/v1/streams/test:s/snapshot"
	stPeerEvents  = "/artifactweave/peer/v1/streams/test:s/events"
	stPeerBlobURL = "/artifactweave/peer/v1/blobs/0000000000000000000000000000000000000000000000000000000000000000"
	stPeerBatch   = `{"origin":"jfrt@x","from_seq":1,"events":[]}`
	// The resync a member asks for (FED-04) is served by the stream
	// adapter; the ledger recorded it as a 501 stub until it was listed.
	stPeerResync     = "POST /artifactweave/peer/v1/streams/{stream}/resync"
	stPeerResyncURL  = "/artifactweave/peer/v1/streams/test:s/resync"
	stPeerResyncBody = `{"forced":false}`
)

var peerStreamsStatusPart = statusPart{
	generated: map[string]bool{stPeerPush: true, stPeerPull: true, stPeerBlob: true, stPeerSnap: true, stPeerResync: true},
	rows: func() []statusCase {
		return []statusCase{
			{stPeerPush, stPeerEvents, "", stPeerBatch, 400},
			{stPeerPush, stPeerEvents, "admin", stPeerBatch, 400},
			{stPeerPull, stPeerEvents, "", "", 400},
			{stPeerBlob, stPeerBlobURL, "", "", 400},
			{stPeerSnap, stPeerSnapURL, "", "", 400},
			{stPeerResync, stPeerResyncURL, "", stPeerResyncBody, 400},
		}
	},
}

var peerStreamsMatrixPart = matrixPart{
	rows: func() []matrixRow {
		return []matrixRow{
			// A user credential means nothing to the peer API, a failing one
			// included.
			{route: stPeerPush, path: stPeerEvents, body: stPeerBatch, who: noCredentials, ok: 400, open: true},
			{route: stPeerPull, path: stPeerEvents, who: noCredentials, ok: 400, open: true},
			{route: stPeerBlob, path: stPeerBlobURL, who: noCredentials, ok: 400, open: true},
			{route: stPeerSnap, path: stPeerSnapURL, who: noCredentials, ok: 400, open: true},
			{route: stPeerResync, path: stPeerResyncURL, body: stPeerResyncBody, who: noCredentials, ok: 400, open: true},
		}
	},
}
