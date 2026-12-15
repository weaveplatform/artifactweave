package peers_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccFederatedRestoreSQLite(t *testing.T) {
	t.Parallel()
	testFederatedRestore(t, peers.SQLite)
}

func TestAccFederatedRestorePostgres(t *testing.T) {
	t.Parallel()
	testFederatedRestore(t, peers.Postgres)
}

func testFederatedRestore(t *testing.T, driver peers.Driver) {
	for _, name := range []string{
		"push_head_past_peer", "push_head_below_peer", "pull_member", "quiet_member", "quiet_member_peer_down_at_start",
		"pull_member_unreachable", "pull_member_unreachable_forced", "reset_before_detection", "receiver_member", "clone", "forced_from_restored_member",
		"readded_member_entry_held", "readded_member_entry_pruned", "lagging_member_on_stream", "lagging_member_diverged",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			switch name {
			case "readded_member_entry_held", "readded_member_entry_pruned":
				testReaddedRestoreMember(t, driver, name == "readded_member_entry_pruned")
			case "lagging_member_on_stream", "lagging_member_diverged":
				testLaggingRestoreMember(t, driver, name == "lagging_member_diverged")
			default:
				testRepositoryRestore(t, driver, name)
			}
		})
	}
}

const restoredRepoStream = "repo:fed"

func uploadRestoredFile(t *testing.T, in *peers.Instance, key string) {
	t.Helper()
	do(t, in, http.MethodPut, "/artifactory/fed/"+key, key, http.StatusCreated)
}

func expectRestoredFile(t *testing.T, all []*peers.Instance, key string) {
	t.Helper()
	path := "fed/" + key
	awaitFile(t, all, path, key)
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	for _, in := range all {
		if got := sha256Of(t, in, path); got != want {
			t.Fatalf("storage checksum for %s on %s: %s, want %s", path, in.Name, got, want)
		}
	}
}

func syncFrom(t *testing.T, source *peers.Instance, forced bool) {
	t.Helper()
	operation := "fullSync"
	if forced {
		operation = "forceFullSync"
	}
	do(t, source, http.MethodPost, "/artifactory/api/federation/"+operation+"/fed", "", http.StatusOK)
}

// expectRestoreWarning checks the complete WARN message so an unrelated
// delivery failure cannot satisfy a divergence assertion.
func expectRestoreWarning(t *testing.T, in *peers.Instance, message string) {
	t.Helper()
	eventually(t, in, "recorded restore warning", func() (bool, string) {
		data, err := os.ReadFile(in.LogPath())
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(data) {
			if bytes.Contains(line, []byte("level=WARN")) && bytes.Contains(line, []byte(fmt.Sprintf("msg=%q", message))) {
				return true, ""
			}
		}
		return false, message
	})
}

func expectDivergedStream(t *testing.T, source, receiver *peers.Instance, stream string, at outbox.AppliedMarker) {
	t.Helper()
	expectDivergenceDiagnostics(t, source, receiver, stream, at)
	if stream == restoredRepoStream {
		expectMirrorStatus(t, source, receiver, "OUT_OF_SYNC", "ERROR_OUT_OF_SYNC")
		expectMirrorStatus(t, receiver, source, "OUT_OF_SYNC", "ERROR_OUT_OF_SYNC")
	}
}

func expectDivergenceDiagnostics(t *testing.T, source, receiver *peers.Instance, stream string, at outbox.AppliedMarker) {
	t.Helper()
	sourceID, receiverID := source.Identity(t).InstanceID, receiver.Identity(t).InstanceID
	senderMessage := fmt.Sprintf(
		"stream %s has diverged from peer %s: the peer holds entry %d (%s) of stream id %s, which this instance never sent; run a full sync of the stream",
		stream,
		receiverID,
		at.LastSeq,
		at.LastID,
		at.StreamID,
	)
	receiverMessage := fmt.Sprintf(
		"stream %s from peer %s has diverged: this instance applied entry %d (%s) of stream id %s, which the peer does not hold; run a full sync of the stream",
		stream,
		sourceID,
		at.LastSeq,
		at.LastID,
		at.StreamID,
	)
	expectRestoreWarning(t, source, senderMessage)
	expectRestoreWarning(t, receiver, receiverMessage)
	t.Logf("%s WARN %s\n%s WARN %s", source.Name, senderMessage, receiver.Name, receiverMessage)
	c := source.StreamCursor(t, receiverID, stream)
	m := receiver.AppliedMarker(t, sourceID, stream)
	if c.LastError != senderMessage || c.DivergedAt.IsZero() || m.DivergedMessage != receiverMessage || m.DivergedAt.IsZero() || m.Position() != at.Position() {
		t.Fatalf("restore refusal for %s at %+v: cursor %+v marker %+v", stream, at.Position(), c, m)
	}
}

func expectMirrorStatus(t *testing.T, in, other *peers.Instance, v1, v2 string) {
	t.Helper()
	for _, api := range []struct{ path, want string }{
		{"/artifactory/api/federation/status/repo/fed", v1},
		{"/artifactory/api/v2/federation/status/repo/fed", v2},
	} {
		eventually(t, in, other.Name+" "+api.want+" at "+api.path, func() (bool, string) {
			status, body := in.Do(t, http.MethodGet, api.path, "")
			var dto struct {
				MirrorEventsStatusInfo []struct{ RemoteURL, RemoteRepoKey, Status string }
			}
			if status != http.StatusOK || json.Unmarshal([]byte(body), &dto) != nil {
				return false, body
			}
			for _, r := range dto.MirrorEventsStatusInfo {
				if strings.TrimSuffix(r.RemoteURL, "/artifactory") == other.URL && r.RemoteRepoKey == "fed" {
					return r.Status == api.want, r.Status
				}
			}
			return false, body
		})
	}
	t.Logf("%s reports %s on legacy and %s on v2 for %s", in.Name, v1, v2, other.Name)
}

func expectSnapshotAdopted(t *testing.T, source, receiver *peers.Instance, stream, previousID string) {
	t.Helper()
	sourceID, receiverID := source.Identity(t).InstanceID, receiver.Identity(t).InstanceID
	eventually(t, receiver, "adopted and acknowledged snapshot", func() (bool, string) {
		m := receiver.AppliedMarker(t, sourceID, stream)
		c := source.StreamCursor(t, receiverID, stream)
		return m.StreamID != "" && m.StreamID != previousID && m.DivergedAt.IsZero() && c.DivergedAt.IsZero() && c.ResetRequestedAt.IsZero() && c.AckedSeq == m.LastSeq,
			fmt.Sprintf("marker at %s/%d, cursor acknowledged %d, diverged %v", m.StreamID, m.LastSeq, c.AckedSeq, !c.DivergedAt.IsZero())
	})
}

func testRepositoryRestore(t *testing.T, driver peers.Driver, scenario string) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver})
	all := c.Instances
	a, b := all[0], all[1]
	if scenario == "receiver_member" {
		pairReceiver(t, a, b)
		body := fmt.Sprintf(`{"rclass":"federated","packageType":"generic","members":[{"url":%q},{"url":%q,"mode":"receiver"}]}`, member(a, "fed"), member(b, "fed"))
		do(t, a, http.MethodPut, "/artifactory/api/repositories/fed", body, http.StatusOK)
		await(t, b, "fed", "receiver membership", func(r federatedRepo) bool { return len(r.Members) == 2 })
	} else {
		pair(t, a, b)
		federate(t, all, "fed", "generic")
	}
	pull := strings.HasPrefix(scenario, "pull_member")
	if pull {
		a.SetPeerDelivery(t, b.Identity(t).InstanceID, model.DeliveryPulled)
		b.SetPeerDelivery(t, a.Identity(t).InstanceID, model.DeliveryPull)
	}
	uploadRestoredFile(t, a, "before")
	expectRestoredFile(t, all, "before")
	if scenario == "receiver_member" {
		c.Partition(0, 1)
		syncFrom(t, a, false)
		if a.StreamCursor(t, b.Identity(t).InstanceID, restoredRepoStream).ResetRequestedAt.IsZero() {
			t.Fatal("backup has no pending operator request")
		}
	}
	var logOffset int64
	if scenario == "quiet_member" || scenario == "quiet_member_peer_down_at_start" {
		peerID := b.Identity(t).InstanceID
		mark := b.AppliedMarker(t, a.Identity(t).InstanceID, restoredRepoStream)
		eventually(t, a, "acknowledged baseline", func() (bool, string) {
			cursor := a.StreamCursor(t, peerID, restoredRepoStream)
			return cursor.AckedSeq == mark.LastSeq, fmt.Sprint(cursor.AckedSeq)
		})
	}
	backup := c.Backup(0)
	if scenario == "quiet_member" {
		info, err := os.Stat(b.LogPath())
		if err != nil {
			t.Fatal(err)
		}
		logOffset = info.Size()
	}
	c.Restart(0)
	if scenario == "quiet_member" {
		measureStartupPositionCheck(t, b, logOffset)
	}
	if scenario == "receiver_member" {
		c.Heal(0, 1)
	}
	later := []string{"later-1", "later-2", "later-3"}
	for _, key := range later {
		uploadRestoredFile(t, a, key)
	}
	for _, key := range later {
		expectRestoredFile(t, all, key)
	}
	at := b.AppliedMarker(t, a.Identity(t).InstanceID, restoredRepoStream)
	if at.StreamID == "" || at.LastID == "" {
		t.Fatalf("no identity at receiver checkpoint %+v", at)
	}
	if scenario == "clone" {
		testCloneRestore(t, c, backup, at, later)
		return
	}

	c.Partition(0, 1)
	if scenario == "quiet_member_peer_down_at_start" {
		c.Stop(1)
	}
	c.Rewind(0, backup)
	c.Restart(0)
	var newFiles []string
	switch scenario {
	case "push_head_past_peer":
		newFiles = []string{"new-1", "new-2", "new-3", "new-4"}
	case "push_head_below_peer", "pull_member":
		newFiles = []string{"new-1"}
	case "reset_before_detection":
		syncFrom(t, a, false)
	}
	for _, key := range newFiles {
		uploadRestoredFile(t, a, key)
	}
	if scenario == "quiet_member_peer_down_at_start" {
		peerID := b.Identity(t).InstanceID
		eventually(t, a, "failed startup position check while peer is down", func() (bool, string) {
			cursor := a.StreamCursor(t, peerID, restoredRepoStream)
			return cursor.LastError != "" && cursor.DivergedAt.IsZero(), cursor.LastError
		})
		c.Restart(1)
	}
	unreachable := strings.HasPrefix(scenario, "pull_member_unreachable")
	if unreachable {
		c.Restore(1, 0)
	} else {
		c.Heal(0, 1)
	}
	if scenario != "reset_before_detection" {
		expectDivergedStream(t, a, b, restoredRepoStream, at)
		for _, key := range newFiles {
			if _, ok := file(t, b, "fed/"+key); ok {
				t.Fatalf("unexpected delivery before reset: %s", key)
			}
		}
	}
	if scenario == "receiver_member" {
		origin := a.Identity(t).InstanceID
		expectAutomaticSnapshotRefused(t, b, origin, restoredRepoStream, 0)
		before := b.LatestRestoreRun(t, origin, restoredRepoStream)
		do(t, a, http.MethodPost, "/artifactory/api/federation/removeMember", b.URL, http.StatusOK)
		await(t, a, "fed", "removed receiver", func(r federatedRepo) bool { return len(r.Members) == 1 })
		body := fmt.Sprintf(`{"members":[{"url":%q},{"url":%q,"mode":"receiver"}]}`, member(a, "fed"), member(b, "fed"))
		do(t, a, http.MethodPost, "/artifactory/api/repositories/fed", body, http.StatusOK)
		expectAutomaticSnapshotRefused(t, b, origin, restoredRepoStream, before.ID)
		for _, key := range later {
			expectRestoredFile(t, []*peers.Instance{b}, key)
		}
	}

	forceRequested := scenario == "forced_from_restored_member" || scenario == "pull_member_unreachable_forced"
	forced := forceRequested || scenario == "receiver_member"
	switch {
	case forced || unreachable:
		syncFrom(t, a, forceRequested)
	case scenario == "reset_before_detection":
	default:
		syncFrom(t, b, false)
		for _, key := range later {
			expectRestoredFile(t, []*peers.Instance{a}, key)
		}
		syncFrom(t, a, false)
	}
	expectSnapshotAdopted(t, a, b, restoredRepoStream, at.StreamID)
	if unreachable {
		run := b.LatestRestoreRun(t, a.Identity(t).InstanceID, restoredRepoStream)
		if run.ID == 0 || run.Forced != forceRequested {
			t.Fatalf("pull-only reset forced=%v, want %v (run %d)", run.Forced, forceRequested, run.ID)
		}
		// Check the result before the queued sender request can reach the
		// peer or the reverse sync can bring the missing keys back.
		for _, key := range later {
			if forceRequested {
				if _, ok := file(t, b, "fed/"+key); ok {
					t.Fatalf("forced pull-only reset kept %s", key)
				}
			} else {
				expectRestoredFile(t, []*peers.Instance{b}, key)
			}
		}
		c.Restore(0, 1)
	}
	if forced {
		for _, key := range later {
			awaitFile(t, all, "fed/"+key, "")
		}
	} else {
		if unreachable || scenario == "reset_before_detection" {
			syncFrom(t, b, false)
		}
		for _, key := range append(later, newFiles...) {
			expectRestoredFile(t, all, key)
		}
	}
	uploadRestoredFile(t, a, "after-reset")
	expectRestoredFile(t, all, "after-reset")
	v2 := "HEALTHY"
	if scenario == "receiver_member" {
		v2 = "READ_ONLY"
	}
	expectMirrorStatus(t, a, b, "SYNCED", v2)
	expectMirrorStatus(t, b, a, "SYNCED", "HEALTHY")
}

func testCloneRestore(t *testing.T, c *peers.Cluster, backup peers.Backup, at outbox.AppliedMarker, later []string) {
	all := c.Instances
	a, b := all[0], all[1]
	origin, peer := a.Identity(t).InstanceID, b.Identity(t).InstanceID
	eventually(t, a, "original dispatch completed", func() (bool, string) {
		cursor := a.StreamCursor(t, peer, restoredRepoStream)
		return cursor.AckedSeq == at.LastSeq && a.StreamDispatchSettled(t, peer, restoredRepoStream), fmt.Sprint(cursor.AckedSeq)
	})
	// Both writers use the proxy in the backup. Hold their outbound traffic
	// until the copy has a different entry at the very same sequence.
	c.Cut(0, 1)
	clone := c.StartCopy(0, backup)
	if clone.URL == a.URL || clone.Identity(t).InstanceID != origin {
		t.Fatal("copy must have a separate address and the original instance identity")
	}
	other := []string{"copy-1", "copy-2", "copy-3"}
	for _, key := range other {
		uploadRestoredFile(t, clone, key)
	}
	h := clone.StreamHead(t, restoredRepoStream)
	if h.StreamID != at.StreamID || h.LastSeq != at.LastSeq || h.LastID == "" || h.LastID == at.LastID {
		t.Fatalf("expected conflicting entries at the same position: copy %+v, peer %+v", h, at)
	}
	logStart, err := os.Stat(b.LogPath())
	if err != nil {
		t.Fatal(err)
	}
	c.Restore(0, 1)
	expectDivergenceDiagnostics(t, clone, b, restoredRepoStream, at)
	expectMirrorStatus(t, clone, b, "OUT_OF_SYNC", "ERROR_OUT_OF_SYNC")
	// The receiver has one member row for the shared origin, at its paired URL.
	expectMirrorStatus(t, b, a, "OUT_OF_SYNC", "ERROR_OUT_OF_SYNC")
	marked := b.AppliedMarker(t, origin, restoredRepoStream)
	refused := clone.StreamCursor(t, peer, restoredRepoStream)
	uploadRestoredFile(t, clone, "copy-after-refusal")
	other = append(other, "copy-after-refusal")
	eventually(t, clone, "dispatch settled after refusal", func() (bool, string) {
		return clone.StreamDispatchSettled(t, peer, restoredRepoStream), peer
	})
	expectCloneRefusal(t, b, logStart.Size())
	uploadRestoredFile(t, a, "original-next")
	expectRestoredFile(t, all, "original-next")
	next := a.StreamHead(t, restoredRepoStream)
	m := b.AppliedMarker(t, origin, restoredRepoStream)
	if m.LastSeq != at.LastSeq+1 || m.LastID != next.LastID || m.StreamID != at.StreamID ||
		m.DivergedAt != marked.DivergedAt || m.DivergedMessage != marked.DivergedMessage {
		t.Fatalf("expected the original's next entry with the same divergence mark: before %+v, after %+v, head %+v", marked, m, next)
	}
	cursor := clone.StreamCursor(t, peer, restoredRepoStream)
	if cursor.DivergedAt != refused.DivergedAt || cursor.SentSeq != refused.SentSeq || cursor.AckedSeq != refused.AckedSeq || cursor.NoticePending {
		t.Fatalf("refused writer still sending: before %+v, after %+v", refused, cursor)
	}
	for _, key := range other {
		if _, ok := file(t, b, "fed/"+key); ok {
			t.Fatalf("peer applied %s from the refused copy", key)
		}
	}
	expectMirrorStatus(t, b, a, "OUT_OF_SYNC", "ERROR_OUT_OF_SYNC")

	// Take both writers offline and keep the refused copy at the paired
	// address. Only the operator's second full sync may clear the mark.
	c.Rewind(0, c.Backup(2))
	c.Restart(0)
	prior := a.LatestRestoreRun(t, peer, restoredRepoStream)
	syncFrom(t, b, false)
	eventually(t, a, "completed full sync from the peer", func() (bool, string) {
		run := a.LatestRestoreRun(t, peer, restoredRepoStream)
		return run.ID > prior.ID && run.Status == retentionapi.RunCompleted, fmt.Sprint(run.Status)
	})
	if b.AppliedMarker(t, origin, restoredRepoStream) != m || a.StreamCursor(t, peer, restoredRepoStream).DivergedAt != refused.DivergedAt {
		t.Fatal("restart or reverse full sync cleared divergence")
	}
	syncFrom(t, a, false)
	expectSnapshotAdopted(t, a, b, restoredRepoStream, at.StreamID)
	allFiles := append([]string{"before", "original-next"}, later...)
	for _, key := range append(allFiles, other...) {
		expectRestoredFile(t, all, key)
	}
	uploadRestoredFile(t, a, "after-reset")
	expectRestoredFile(t, all, "after-reset")
	expectMirrorStatus(t, a, b, "SYNCED", "HEALTHY")
	expectMirrorStatus(t, b, a, "SYNCED", "HEALTHY")
	t.Logf("original advanced %d to %d while marked, both histories recovered, after-reset delivered", at.LastSeq, next.LastSeq)
}

// Only the copy has outstanding sends in this window. Its first push and
// the empty notice both answer 409. The post-refusal write sends nothing.
func expectCloneRefusal(t *testing.T, receiver *peers.Instance, offset int64) {
	t.Helper()
	data, err := os.ReadFile(receiver.LogPath())
	if err != nil {
		t.Fatal(err)
	}
	var pushes int
	for line := range bytes.Lines(data[offset:]) {
		if !bytes.Contains(line, []byte("method=POST")) || !bytes.Contains(line, []byte("/streams/repo:fed/events")) {
			continue
		}
		if !bytes.Contains(line, []byte("status=409")) {
			t.Fatalf("unexpected response to the copy's push %d", pushes+1)
		}
		pushes++
	}
	if pushes != 2 {
		t.Fatalf("copy made %d pushes, want only the refused batch and the divergence notice", pushes)
	}
}

func testReaddedRestoreMember(t *testing.T, driver peers.Driver, pruned bool) {
	opts := peers.Options{Instances: 3, Driver: driver, Retention: 3 * time.Minute}
	if pruned {
		opts.Retention = retention
	}
	c := peers.Start(t, opts)
	all := c.Instances
	a, b, d := all[0], all[1], all[2]
	pair(t, a, b)
	pair(t, a, d)
	pair(t, b, d)
	federate(t, all, "fed", "generic")
	uploadRestoredFile(t, a, "baseline")
	expectRestoredFile(t, all, "baseline")
	if !pruned {
		// A pruned prefix makes the re-added peer answer a position check for
		// an entry it already applied. D holds the following checkpoint in A’s outbox.
		baseline := b.AppliedMarker(t, a.Identity(t).InstanceID, restoredRepoStream)
		eventually(t, a, "acknowledged prefix pruned", func() (bool, string) {
			return !a.HoldsStreamEntry(t, restoredRepoStream, baseline.Position()), fmt.Sprint(baseline.LastSeq)
		})
		c.Partition(0, 2)
	}
	uploadRestoredFile(t, a, "checkpoint")
	expectRestoredFile(t, []*peers.Instance{b}, "checkpoint")
	origin := a.Identity(t).InstanceID
	at := b.AppliedMarker(t, origin, restoredRepoStream)
	do(t, a, http.MethodPost, "/artifactory/api/federation/removeMember", b.URL, http.StatusOK)
	await(t, a, "fed", "two remaining members", func(r federatedRepo) bool { return len(r.Members) == 2 })
	uploadRestoredFile(t, a, "while-away")
	if pruned {
		expectRestoredFile(t, []*peers.Instance{d}, "while-away")
		eventually(t, a, "pruned previous subscriber checkpoint", func() (bool, string) { return !a.HoldsStreamEntry(t, restoredRepoStream, at.Position()), at.LastID })
	} else if !a.HoldsStreamEntry(t, restoredRepoStream, at.Position()) {
		t.Fatal("peer checkpoint pruned despite the other member being behind")
	}
	do(t, a, http.MethodPost, "/artifactory/api/repositories/fed", membersBody(all, "fed", nil), http.StatusOK)
	await(t, b, "fed", "restored membership", func(r federatedRepo) bool { return len(r.Members) == 3 })
	uploadRestoredFile(t, a, "readded")
	if !pruned {
		expectRestoredFile(t, []*peers.Instance{b}, "while-away")
		expectRestoredFile(t, []*peers.Instance{b}, "readded")
		c.Heal(0, 2)
	}
	expectRestoredFile(t, all, "while-away")
	expectRestoredFile(t, all, "readded")
	m := b.AppliedMarker(t, origin, restoredRepoStream)
	cursor := a.StreamCursor(t, b.Identity(t).InstanceID, restoredRepoStream)
	if m.StreamID != at.StreamID || !m.DivergedAt.IsZero() || !cursor.DivergedAt.IsZero() {
		t.Fatalf("re-added peer with compatible checkpoint lost its stream: marker %+v cursor %+v", m, cursor)
	}
}

func testLaggingRestoreMember(t *testing.T, driver peers.Driver, foreign bool) {
	c, all := federation(t, driver)
	a, b, d := all[0], all[1], all[2]
	federate(t, all, "fed", "generic")
	uploadRestoredFile(t, a, "before")
	expectRestoredFile(t, all, "before")
	backup := c.Backup(0)
	c.Restart(0)
	suspend := func() { c.Partition(0, 2); c.Partition(1, 2) }
	if !foreign {
		suspend()
	}
	for _, key := range []string{"later-1", "later-2", "later-3"} {
		uploadRestoredFile(t, a, key)
		expectRestoredFile(t, []*peers.Instance{b}, key)
	}
	if foreign {
		expectRestoredFile(t, []*peers.Instance{d}, "later-3")
		suspend()
	}
	origin := a.Identity(t).InstanceID
	priorRun := d.LatestRestoreRun(t, origin, restoredRepoStream)
	at := b.AppliedMarker(t, origin, restoredRepoStream)
	c.Rewind(0, backup)
	c.Restart(0)
	expectDivergedStream(t, a, b, restoredRepoStream, at)
	if foreign {
		syncFrom(t, a, false)
	} else {
		do(t, a, http.MethodPost, "/artifactory/api/federation/fullSync/fed?mirror="+member(b, "fed"), "", http.StatusOK)
	}
	expectSnapshotAdopted(t, a, b, restoredRepoStream, at.StreamID)
	c.Heal(0, 2)
	c.Heal(1, 2)
	uploadRestoredFile(t, a, "after")
	expectRestoredFile(t, all, "after")
	expectSnapshotAdopted(t, a, d, restoredRepoStream, at.StreamID)
	if !foreign && d.LatestRestoreRun(t, origin, restoredRepoStream).ID != priorRun.ID {
		t.Fatal("healthy member needed a snapshot to adopt the new stream")
	}
	syncFrom(t, b, false)
	for _, key := range []string{"later-1", "later-2", "later-3"} {
		expectRestoredFile(t, all, key)
	}
	for _, remote := range []*peers.Instance{b, d} {
		expectMirrorStatus(t, a, remote, "SYNCED", "HEALTHY")
		expectMirrorStatus(t, remote, a, "SYNCED", "HEALTHY")
	}
	if !foreign {
		contents, err := os.ReadFile(d.LogPath())
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(contents, []byte("which the peer does not hold")) {
			t.Fatal("healthy lagging member reported divergence")
		}
	}
}

// The source has acknowledged the receiver's checkpoint before its clean
// restart. Neither member writes again until its empty position check returns.
func measureStartupPositionCheck(t *testing.T, receiver *peers.Instance, offset int64) {
	t.Helper()
	var count int
	var serving time.Duration
	eventually(t, receiver, "successful position check for the quiescent stream", func() (bool, string) {
		data, err := os.ReadFile(receiver.LogPath())
		if err != nil {
			t.Fatal(err)
		}
		count, serving = 0, 0
		for line := range bytes.Lines(data[offset:]) {
			if !bytes.Contains(line, []byte("method=POST")) || !bytes.Contains(line, []byte("/streams/repo:fed/events")) || !bytes.Contains(line, []byte("status=200")) {
				continue
			}
			for field := range strings.FieldsSeq(string(line)) {
				if raw, ok := strings.CutPrefix(field, "duration="); ok {
					d, err := time.ParseDuration(raw)
					if err != nil {
						t.Fatal(err)
					}
					count++
					serving += d
				}
			}
		}
		return count > 0, fmt.Sprint(count)
	})
	t.Logf("quiet startup: %d empty batch(es) for one current stream and peer, aggregate HTTP serving time %s", count, serving)
}
