package distribution

import (
	"context"
	"errors"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// releasedItems records the content Receiver.Discard releases.
type releasedItems struct {
	artifactsapi.BundleItems
	released []string
}

func (r *releasedItems) Release(_ context.Context, sha256 string) error {
	r.released = append(r.released, sha256)
	return nil
}

// TestAccPrepareClone: a clone fails its source jobs that were not final
// with "Instance was cloned", discards the received jobs it had not
// finished with the content they held, and keeps finished ones as history.
func TestAccPrepareClone(t *testing.T) {
	ctx := t.Context()
	st := relinmem.New(memtx.New())
	if err := st.Instance().Init(ctx, instance.InstanceIdentity{InstanceID: "jfrt@00000000-0000-4000-8000-000000000001"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	tracker, err := st.Distribution().CreateTracker(ctx,
		model.DistributionTracker{BundleName: "app", BundleVersion: "1", Kind: model.TrackerDistribute, Created: now},
		[]model.DistributionJob{
			{PeerInstanceID: "edge-1", Stream: "dist:1", Status: model.JobInProgress},
			{PeerInstanceID: "edge-2", Stream: "dist:2", Status: model.JobCompleted},
		})
	if err != nil {
		t.Fatal(err)
	}
	sha := "0000000000000000000000000000000000000000000000000000000000000001"
	for _, err := range []error{
		st.Received().PutStaged(ctx, model.StagedBundle{Origin: "src", Stream: "dist:9", Name: "app", Version: "2"}),
		st.Received().StageArtifact(ctx, model.StagedArtifact{
			Origin: "src", Stream: "dist:9", Repository: "libs", Path: "a.jar", Held: true,
			Checksums: kernel.Checksums{SHA256: sha}, Size: 1,
		}),
		st.Received().PutReceipt(ctx, model.BundleReceipt{
			Origin: "src", Stream: "dist:8", Status: model.ImportCompleted, BundleName: "app", BundleVersion: "0", Finished: now,
		}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	items := &releasedItems{}
	var r instance.CloneReport
	if err := st.Tx(ctx, func(ctx context.Context) error { return PrepareClone(ctx, st, items, &r) }); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.Distribution().Jobs(ctx, tracker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if jobs[0].Status != model.JobFailed || jobs[0].GeneralError != releasesapi.GeneralCloned || jobs[1].Status != model.JobCompleted {
		t.Fatalf("jobs after the clone: %+v", jobs)
	}
	if got, err := st.Distribution().Tracker(ctx, tracker.ID); err != nil || got.Finished.IsZero() || got.Status != model.JobFailed {
		t.Fatalf("tracker after the clone: %+v %v", got, err)
	}
	if _, err := st.Received().Staged(ctx, "src", "dist:9"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unfinished received job kept: %v", err)
	}
	if len(items.released) != 1 || items.released[0] != sha {
		t.Fatalf("released %q", items.released)
	}
	if _, err := st.Received().Receipt(ctx, "src", "dist:8"); err != nil {
		t.Fatalf("finished received job lost: %v", err)
	}
	if n, ok := r.Counted(instance.CloneChanged, "distribution jobs failed as Instance was cloned"); !ok || n != 1 {
		t.Fatalf("failed jobs counted %d %v", n, ok)
	}
	if n, ok := r.Counted(instance.CloneDiscarded, "unfinished received distribution jobs"); !ok || n != 1 {
		t.Fatalf("discarded jobs counted %d %v", n, ok)
	}
}

// brokenDistribution fails the reads PrepareClone starts from.
type brokenDistribution struct {
	*relinmem.Store
	distribution, received bool
}

func (b brokenDistribution) Distribution() port.DistributionStore {
	if b.distribution {
		return failingDistribution{b.Store.Distribution()}
	}
	return b.Store.Distribution()
}

func (b brokenDistribution) Received() port.ReceiveStore {
	if b.received {
		return failingReceived{b.Store.Received()}
	}
	return b.Store.Received()
}

type failingDistribution struct{ port.DistributionStore }

func (failingDistribution) Unfinished(context.Context) ([]model.DistributionTracker, error) {
	return nil, errBroken
}

type failingReceived struct{ port.ReceiveStore }

func (failingReceived) Jobs(context.Context) ([]model.ReceivedJob, error) { return nil, errBroken }

func TestAccPrepareCloneFails(t *testing.T) {
	for name, st := range map[string]brokenDistribution{
		"trackers": {Store: relinmem.New(memtx.New()), distribution: true},
		"received": {Store: relinmem.New(memtx.New()), received: true},
	} {
		t.Run(name, func(t *testing.T) {
			var r instance.CloneReport
			if err := PrepareClone(t.Context(), st, &releasedItems{}, &r); !errors.Is(err, errBroken) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// The clone's transport sends nothing and closes nothing.
func TestUnitClonedTransport(t *testing.T) {
	ctx := t.Context()
	var tr releasesapi.DistributionTransport = clonedTransport{}
	if _, err := tr.Open(ctx, 1, "edge", 0); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Open: %v", err)
	}
	if err := tr.Append(ctx, "dist:1", releasesapi.Entry{}); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Append: %v", err)
	}
	sent, acked, err := tr.Progress(ctx, "dist:1")
	if err := errors.Join(err, tr.Wake(ctx, "dist:1"), tr.Cancel(ctx, "dist:1"), tr.Close(ctx, "dist:1")); err != nil || sent != 0 || acked != 0 {
		t.Fatalf("no-op calls: %d %d %v", sent, acked, err)
	}
	if diverged, err := tr.Diverged(ctx, "dist:1"); err != nil || diverged {
		t.Fatalf("Diverged: %v %v", diverged, err)
	}
	if err := tr.Abandon(ctx, "dist:1"); err != nil {
		t.Fatalf("Abandon: %v", err)
	}
}
