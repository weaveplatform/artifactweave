package peers_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccAccessFederationRestoreSQLite(t *testing.T) {
	t.Parallel()
	testAccessFederationRestore(t, peers.SQLite)
}

func TestAccAccessFederationRestorePostgres(t *testing.T) {
	t.Parallel()
	testAccessFederationRestore(t, peers.Postgres)
}

func testAccessFederationRestore(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver, PeerProbeInterval: convergeProbeInterval})
	w := &accessWorld{t: t, c: c, a: c.Instances[0], b: c.Instances[1]}
	pw := &pairingWorld{t: t, a: w.a, b: w.b}
	pw.expect(w.b, http.MethodPut, stPairing+"access-federation", tokenBody(pw.token(w.a, stAccess+"access-federation")),
		http.StatusOK, `{"message":"Trust with service access-federation was established successfully"}`)
	const groups = "/access/api/v2/groups"
	w.must(w.a, http.MethodPost, accessFeds, fmt.Sprintf(`{"name":"b","url":%q,"entities":["groups"]}`, w.b.URL+"/access"), http.StatusCreated)
	create := func(name string) {
		w.must(w.a, http.MethodPost, groups, fmt.Sprintf(`{"name":%q}`, name), http.StatusCreated)
	}
	create("restore-baseline")
	w.await(w.b, groups+"/restore-baseline", http.StatusOK)
	backup := c.Backup(0)
	c.Restart(0)
	create("restore-later")
	w.await(w.b, groups+"/restore-later", http.StatusOK)
	at := w.b.AppliedMarker(t, w.a.Identity(t).InstanceID, model.AccessStream)
	c.Rewind(0, backup)
	c.Restart(0)
	expectDivergedStream(t, w.a, w.b, model.AccessStream, at)

	// A changed selection schedules its own snapshot. The target's later
	// group must survive this automatic run.
	previousRun := w.b.LatestRestoreRun(t, w.a.Identity(t).InstanceID, model.AccessStream)
	w.must(w.a, http.MethodPatch, accessFeds+"/b", `{"group_filters":{"include_patterns":["restore-*"]}}`, http.StatusOK)
	expectAutomaticSnapshotRefused(t, w.b, w.a.Identity(t).InstanceID, model.AccessStream, previousRun.ID)
	w.await(w.b, groups+"/restore-later", http.StatusOK)
	previousRun = w.b.LatestRestoreRun(t, w.a.Identity(t).InstanceID, model.AccessStream)
	w.must(w.a, http.MethodDelete, accessFeds+"/b", "", http.StatusNoContent)
	w.must(w.a, http.MethodPost, accessFeds, fmt.Sprintf(`{"name":"b","url":%q,"entities":["groups"]}`, w.b.URL+"/access"), http.StatusCreated)
	expectAutomaticSnapshotRefused(t, w.b, w.a.Identity(t).InstanceID, model.AccessStream, previousRun.ID)
	w.await(w.b, groups+"/restore-later", http.StatusOK)
	code, body := w.a.Do(t, http.MethodPut, accessFeds+"/b/full_broadcast", "")
	if code != http.StatusNoContent && code != http.StatusAccepted {
		t.Fatalf("full_broadcast: %d %s", code, body)
	}
	expectSnapshotAdopted(t, w.a, w.b, model.AccessStream, at.StreamID)
	w.await(w.b, groups+"/restore-later", http.StatusNotFound)
	w.await(w.b, groups+"/restore-baseline", http.StatusOK)
	create("restore-after")
	w.await(w.b, groups+"/restore-after", http.StatusOK)
}

func expectAutomaticSnapshotRefused(t *testing.T, receiver *peers.Instance, sourceID, stream string, previous int64) {
	t.Helper()
	eventually(t, receiver, "an automatically scheduled snapshot refused", func() (bool, string) {
		m := receiver.AppliedMarker(t, sourceID, stream)
		run := receiver.LatestRestoreRun(t, sourceID, stream)
		msg := run.Message
		return run.ID > previous && !run.Finished.IsZero() && !m.DivergedAt.IsZero() && msg != "" && msg == m.DivergedMessage, msg
	})
}
