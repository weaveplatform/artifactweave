package storetest

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// fxTracker builds a distribution tracker for a bundle version.
func fxTracker(name, version string, i int) model.DistributionTracker {
	return model.DistributionTracker{
		BundleName:                    name,
		BundleVersion:                 version,
		Kind:                          model.TrackerDistribute,
		DryRun:                        i%2 == 0,
		AutoCreateMissingRepositories: true,
		Rules: []model.DistributionRule{
			{SiteName: "edge-*", CountryCodes: []string{"GB", "IE"}, Priority: model.PriorityOfLevel(i)},
		},
		Priority:  model.PriorityLow,
		Status:    model.JobInQueue,
		Created:   storekit.At(i),
		CreatedBy: "admin",
	}
}

// fxDeleteTracker is a remote delete tracker of a bundle version.
func fxDeleteTracker(name, version string, i int) model.DistributionTracker {
	t := fxTracker(name, version, i)
	t.Kind, t.OnSuccess = model.TrackerDelete, model.OnSuccessDelete
	return t
}

func testDistribution(t *testing.T, s port.Store) {
	ctx := context.Background()
	ds := s.Distribution()
	t1 := fxTracker("app", "1.0", 1)
	jobB := model.DistributionJob{
		PeerInstanceID: "edge-b", SiteName: "berlin", Status: model.JobInQueue, Priority: model.PriorityHigh,
		Stream: "distribution:1:edge-b", TotalFiles: 3, TotalBytes: 300,
	}
	jobA := model.DistributionJob{
		PeerInstanceID: "edge-a", Status: model.JobInProgress, Priority: model.PriorityMedium,
		Started: storekit.At(2),
	}
	got := storekit.Get[model.DistributionTracker](t)(ds.CreateTracker(ctx, t1, []model.DistributionJob{jobB, jobA}))
	if got.ID <= 0 || got.FriendlyID != 1 {
		t.Fatalf("tracker ID = %d, friendly %d", got.ID, got.FriendlyID)
	}
	t1.ID, t1.FriendlyID = got.ID, 1
	storekit.Same(t, "CreateTracker", t1, got)
	storekit.Same(t, "Tracker", t1, storekit.Get[model.DistributionTracker](t)(ds.Tracker(ctx, t1.ID)))
	jobA.TrackerID, jobB.TrackerID = t1.ID, t1.ID
	storekit.Same(t, "Jobs", []model.DistributionJob{jobA, jobB}, storekit.Get[[]model.DistributionJob](t)(ds.Jobs(ctx, t1.ID)))
	storekit.Same(t, "JobByStream", jobB, storekit.Get[model.DistributionJob](t)(ds.JobByStream(ctx, jobB.Stream)))
	for _, stream := range []string{"distribution:9:edge-b", ""} {
		_, err := ds.JobByStream(ctx, stream)
		storekit.WantErr(t, err, kernel.ErrNotFound)
	}

	_, err := ds.CreateTracker(ctx, fxTracker("app", "1.0", 9), []model.DistributionJob{jobA, jobA})
	storekit.WantErr(t, err, kernel.ErrConflict)
	if n := len(storekit.Get[[]model.DistributionTracker](t)(ds.Trackers(ctx, "", ""))); n != 1 {
		t.Fatalf("%d trackers after a failed create, want 1", n)
	}
	_, err = ds.Tracker(ctx, t1.ID+100)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	t2 := storekit.Get[model.DistributionTracker](t)(ds.CreateTracker(ctx, fxTracker("app", "1.0", 2), nil))
	t3 := storekit.Get[model.DistributionTracker](t)(ds.CreateTracker(ctx, fxTracker("app", "2.0", 3),
		[]model.DistributionJob{{PeerInstanceID: "edge-a", Status: model.JobFailed, GeneralError: "unreachable", Priority: model.PriorityLow}}))
	t4 := storekit.Get[model.DistributionTracker](t)(ds.CreateTracker(ctx, fxDeleteTracker("lib", "1", 4), nil))
	if t4.Kind != model.TrackerDelete || t4.OnSuccess != model.OnSuccessDelete {
		t.Fatalf("delete tracker %+v", t4)
	}
	if t2.FriendlyID != 2 || t3.FriendlyID != 1 || t4.FriendlyID != 1 {
		t.Fatalf("friendly ids %d %d %d, want 2 1 1: each version numbers its own", t2.FriendlyID, t3.FriendlyID, t4.FriendlyID)
	}

	// A caller's id is kept, and an id taken is a conflict that writes
	// nothing.
	drawn := fxTracker("app", "1.0", 5)
	drawn.ID = 1<<62 + 12345
	t5 := storekit.Get[model.DistributionTracker](t)(ds.CreateTracker(ctx, drawn,
		[]model.DistributionJob{{PeerInstanceID: "edge-c", Status: model.JobInQueue, Priority: model.PriorityLow}}))
	if t5.ID != drawn.ID || t5.FriendlyID != 3 {
		t.Fatalf("drawn tracker: id %d, friendly %d", t5.ID, t5.FriendlyID)
	}
	_, err = ds.CreateTracker(ctx, drawn, []model.DistributionJob{{PeerInstanceID: "edge-d"}})
	storekit.WantErr(t, err, kernel.ErrConflict)
	if jobs := storekit.Get[[]model.DistributionJob](t)(ds.JobsForPeer(ctx, "edge-d", nil)); len(jobs) != 0 {
		t.Fatalf("a refused create wrote jobs: %+v", jobs)
	}

	ids := func(name, version string) []int64 {
		trackers := storekit.Get[[]model.DistributionTracker](t)(ds.Trackers(ctx, name, version))
		out := make([]int64, 0, len(trackers))
		for _, v := range trackers {
			out = append(out, v.ID)
		}
		return out
	}
	storekit.Same(t, "Trackers(app, 1.0)", []int64{t5.ID, t2.ID, t1.ID}, ids("app", "1.0"))
	storekit.Same(t, "Trackers(app)", []int64{t5.ID, t3.ID, t2.ID, t1.ID}, ids("app", ""))
	storekit.Same(t, "Trackers()", []int64{t5.ID, t4.ID, t3.ID, t2.ID, t1.ID}, ids("", ""))

	t1.Status, t1.Priority, t1.Finished = model.JobCompleted, model.PriorityHigh, storekit.At(6)
	t1.Rules = nil
	update := t1
	update.FriendlyID = 99
	storekit.Must(t, ds.UpdateTracker(ctx, update))
	storekit.Same(t, "Tracker after update", t1, storekit.Get[model.DistributionTracker](t)(ds.Tracker(ctx, t1.ID)))
	missing := t1
	missing.ID = t4.ID + 100
	storekit.WantErr(t, ds.UpdateTracker(ctx, missing), kernel.ErrNotFound)

	jobA.Status, jobA.Finished, jobA.GeneralError = model.JobFailed, storekit.At(4), "Signature verification failed"
	jobA.Stream, jobA.SiteName = "distribution:1:edge-a", "amsterdam"
	jobA.TotalFiles, jobA.TotalBytes, jobA.DistributedFiles, jobA.DistributedBytes = 2, 20, 1, 10
	jobA.FileErrors, jobA.FilesInProgress = []string{"dist/a.bin: checksum mismatch"}, []string{"dist/b.bin"}
	storekit.Must(t, ds.PutJob(ctx, jobA))
	jobC := model.DistributionJob{TrackerID: t1.ID, PeerInstanceID: "edge-c", Status: model.JobNotDistributed, Priority: model.PriorityLow}
	storekit.Must(t, ds.PutJob(ctx, jobC))
	storekit.Same(t, "Jobs after PutJob", []model.DistributionJob{jobA, jobB, jobC},
		storekit.Get[[]model.DistributionJob](t)(ds.Jobs(ctx, t1.ID)))
	storekit.Same(t, "JobByStream after PutJob", jobA, storekit.Get[model.DistributionJob](t)(ds.JobByStream(ctx, jobA.Stream)))
	// PostgreSQL refuses the text as it is, and the record with it (#2898).
	refused := jobA
	refused.GeneralError = storekit.ErrorText
	storekit.Must(t, ds.PutJob(ctx, refused))
	refused.GeneralError = storekit.StoredErrorText
	storekit.Same(t, "JobByStream with the stored error text", refused,
		storekit.Get[model.DistributionJob](t)(ds.JobByStream(ctx, jobA.Stream)))
	storekit.Must(t, ds.PutJob(ctx, jobA))
	storekit.WantErr(t, ds.PutJob(ctx, model.DistributionJob{TrackerID: missing.ID, PeerInstanceID: "x"}), kernel.ErrNotFound)
	_, err = ds.Jobs(ctx, missing.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "Jobs of a tracker without jobs", []model.DistributionJob(nil),
		storekit.Get[[]model.DistributionJob](t)(ds.Jobs(ctx, t2.ID)))

	failed := model.DistributionJob{
		TrackerID: t3.ID, PeerInstanceID: "edge-a", Status: model.JobFailed, GeneralError: "unreachable",
		Priority: model.PriorityLow,
	}
	storekit.Same(t, "JobsForPeer", sortedJobs(jobA, failed),
		storekit.Get[[]model.DistributionJob](t)(ds.JobsForPeer(ctx, "edge-a", nil)))
	storekit.Same(t, "JobsForPeer by status", sortedJobs(jobA, failed),
		storekit.Get[[]model.DistributionJob](t)(ds.JobsForPeer(ctx, "edge-a", []model.JobStatus{model.JobFailed, model.JobAborted})))
	storekit.Same(t, "JobsForPeer unknown", []model.DistributionJob(nil),
		storekit.Get[[]model.DistributionJob](t)(ds.JobsForPeer(ctx, "edge-z", nil)))
}

// sortedJobs orders jobs by tracker id, as JobsForPeer returns them.
func sortedJobs(a, b model.DistributionJob) []model.DistributionJob {
	if b.TrackerID < a.TrackerID {
		return []model.DistributionJob{b, a}
	}
	return []model.DistributionJob{a, b}
}
