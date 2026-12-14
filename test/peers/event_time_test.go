package peers_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/test/peers"
)

const fastEventClock = "fast-event-clock"

// TestAccPeerEventTimeInstance adjusts only the test source's stream clock
// on the marked start. Signing, transport, workers and the OS keep real time.
func TestAccPeerEventTimeInstance(t *testing.T) {
	peers.RunInstanceWith(t, func(ctx context.Context, cfg config.Config, log *slog.Logger, opts app.RuntimeOptions) error {
		_, statErr := os.Stat(filepath.Join(cfg.DataDir, fastEventClock))
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		if statErr == nil {
			// Within the default, outside this cluster's YAML override.
			opts.FederationStreamClock = func() time.Time { return time.Now().Add(4 * time.Minute) }
		}
		rt, err := app.OpenRuntime(ctx, cfg, log, opts)
		if err != nil {
			return err
		}
		return app.RunRuntime(ctx, cfg, rt)
	})
}

func TestAccPeerEventTimeRecoverySQLite(t *testing.T) {
	t.Parallel()
	testPeerEventTimeRecovery(t, peers.SQLite)
}

func TestAccPeerEventTimeRecoveryPostgres(t *testing.T) {
	t.Parallel()
	testPeerEventTimeRecovery(t, peers.Postgres)
}

func testPeerEventTimeRecovery(t *testing.T, driver peers.Driver) {
	const stream, allowance = restoredRepoStream, 30 * time.Second
	c := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver, InstanceTest: "TestAccPeerEventTimeInstance", FutureEventAllowance: allowance,
	})
	a, b := c.Instances[0], c.Instances[1]
	origin, peer := a.Identity(t).InstanceID, b.Identity(t).InstanceID
	pair(t, a, b)
	federate(t, c.Instances, "fed", "generic")
	uploadRestoredFile(t, a, "baseline")
	expectRestoredFile(t, c.Instances, "baseline")
	checkpoint := acknowledgedEvent(t, a, b, 1)
	backup := c.Backup(0)
	c.Restart(0)
	// The backup predates one valid delivery. This forces an actual
	// authorized stream reset when we restore it after the refusal.
	uploadRestoredFile(t, a, "accepted")
	expectRestoredFile(t, c.Instances, "accepted")
	at := acknowledgedEvent(t, a, b, checkpoint.Expect())
	c.Stop(0)
	mark := filepath.Join(a.DataDir, fastEventClock)
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.Restart(0)
	const path = "fed/item"
	do(t, a, http.MethodPut, "/artifactory/"+path, "original", http.StatusCreated)
	saved := a.QueuedEventTime(t, stream, at.Expect())
	refused := func() {
		t.Helper()
		const reason = "peer event time exceeds the future allowance. Correct the source clock. " +
			"For saved events still outside the allowance, restore a known-good source checkpoint and run fullSync"
		expectRestoreWarning(t, b, fmt.Sprintf("stream %s from peer %s refused: %s", stream, origin, reason))
		eventually(t, a, "signed clock refusal on sender cursor", func() (bool, string) {
			cursor := a.StreamCursor(t, peer, stream)
			return cursor.AckedSeq == at.LastSeq && strings.Contains(cursor.LastError, reason), fmt.Sprint(cursor.AckedSeq)
		})
		expectMirrorStatus(t, a, b, "OUT_OF_SYNC", "ERROR_GENERIC")
		if b.AppliedMarker(t, origin, stream) != at || a.QueuedEventTime(t, stream, at.Expect()) != saved ||
			saved.Wall <= time.Now().Add(allowance).UnixMilli() || len(b.DeploymentHistory(t, "fed", "item")) != 0 {
			t.Fatal("expected intact receiver checkpoint and the same out-of-policy queued event")
		}
		if _, ok := file(t, b, path); ok {
			t.Fatal("refused content became visible")
		}
		t.Logf("WARN %s. Position %d unchanged.", reason, at.LastSeq)
	}
	refused()

	// A clean restart resets the source's in-memory HLC. Restarting B
	// gives it a fresh log so the first warning cannot satisfy the second.
	c.Stop(0)
	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	c.Stop(1)
	c.Restart(1)
	c.Restart(0)
	refused()
	original, ok := file(t, a, path)
	if !ok || original != "original" {
		t.Fatal("source data unavailable for recovery")
	}

	c.Rewind(0, backup)
	c.Restart(0)
	expectDivergedStream(t, a, b, stream, at)
	syncFrom(t, b, false)
	expectRestoredFile(t, c.Instances, "accepted")
	syncFrom(t, a, false)
	expectSnapshotAdopted(t, a, b, stream, at.StreamID)
	eventually(t, b, "completed operator reset", func() (bool, string) {
		run := b.LatestRestoreRun(t, origin, stream)
		return run.Status == retentionapi.RunCompleted && !run.Forced && run.SnapshotSeq == checkpoint.LastSeq, fmt.Sprint(run.Status)
	})
	adopted := acknowledgedEvent(t, a, b, checkpoint.LastSeq)
	if adopted.LastID != checkpoint.LastID || adopted.Receipt == "" || a.StreamHead(t, stream).PreviousStreamID != at.StreamID {
		t.Fatal("missing authorized adoption of the known-good source checkpoint")
	}
	var history []string
	for _, value := range []string{original, "subsequent"} {
		do(t, a, http.MethodPut, "/artifactory/"+path, value, http.StatusCreated)
		adopted = acknowledgedEvent(t, a, b, adopted.Expect())
		history = append(history, fmt.Sprintf("%x", sha256.Sum256([]byte(value))))
		for _, in := range c.Instances {
			if got, ok := file(t, in, path); !ok || got != value || !slices.Equal(in.DeploymentHistory(t, "fed", "item"), history) {
				t.Fatalf("%s did not commit the expected %d ordered deployments exactly once", in.Name, len(history))
			}
		}
	}
	expectMirrorStatus(t, a, b, "SYNCED", "HEALTHY")
	t.Logf("Operator fullSync adopted checkpoint %d. Two ordered deployments committed once through %d.", checkpoint.LastSeq, adopted.LastSeq)
}

func acknowledgedEvent(t *testing.T, source, receiver *peers.Instance, seq int64) outbox.AppliedMarker {
	t.Helper()
	const stream = restoredRepoStream
	origin, peer := source.Identity(t).InstanceID, receiver.Identity(t).InstanceID
	var at outbox.AppliedMarker
	eventually(t, receiver, "exactly acknowledged checkpoint", func() (bool, string) {
		at = receiver.AppliedMarker(t, origin, stream)
		head := source.StreamHead(t, stream)
		cursor := source.StreamCursor(t, peer, stream)
		return at.LastSeq == seq && head.LastSeq == seq && at.LastID == head.LastID && at.StreamID == head.StreamID &&
				at.DivergedAt.IsZero() && cursor.AckedSeq == seq && cursor.LastError == "" && cursor.ResetRequestedAt.IsZero(),
			fmt.Sprintf("head %d, applied %d, acknowledged %d", head.LastSeq, at.LastSeq, cursor.AckedSeq)
	})
	return at
}
