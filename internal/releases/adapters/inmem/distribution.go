package inmem

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

type distributionStore struct{ s *Store }

func (d distributionStore) trackers() *memtx.Table[int64, model.DistributionTracker] {
	return memtx.TableOf[int64, model.DistributionTracker](d.s.Store, "distribution_trackers")
}

func (d distributionStore) jobs() *memtx.Table[jobKey, model.DistributionJob] {
	return memtx.TableOf[jobKey, model.DistributionJob](d.s.Store, "distribution_jobs")
}

func (d distributionStore) CreateTracker(
	ctx context.Context, t model.DistributionTracker, jobs []model.DistributionJob,
) (model.DistributionTracker, error) {
	var out model.DistributionTracker
	err := d.s.Do(ctx, func() error {
		seen := map[string]bool{}
		for _, j := range jobs {
			if seen[j.PeerInstanceID] {
				return memtx.Conflict("distribution job peer", j.PeerInstanceID)
			}
			seen[j.PeerInstanceID] = true
		}
		if t.ID == 0 {
			// Skip any id a caller drew, as the SQL identity would not
			// (it would collide); a drawn id is far above the counter.
			for t.ID = d.s.NextID("distribution_trackers"); d.trackers().Has(t.ID); {
				t.ID = d.s.NextID("distribution_trackers")
			}
		} else if d.trackers().Has(t.ID) {
			return memtx.Conflict("distribution tracker", t.ID)
		}
		t.FriendlyID = 1
		for _, v := range d.trackers().Sorted(func(_ int64, v model.DistributionTracker) bool {
			return v.BundleName == t.BundleName && v.BundleVersion == t.BundleVersion
		}, nil) {
			t.FriendlyID = max(t.FriendlyID, v.FriendlyID+1)
		}
		d.trackers().Put(t.ID, t)
		for _, j := range jobs {
			j.TrackerID = t.ID
			j.GeneralError = kernel.StoredErrorText(j.GeneralError)
			d.jobs().Put(jobKey{t.ID, j.PeerInstanceID}, j)
		}
		out, _ = d.trackers().Get(t.ID)
		return nil
	})
	return out, err
}

func (d distributionStore) Tracker(ctx context.Context, id int64) (model.DistributionTracker, error) {
	var out model.DistributionTracker
	err := d.s.Do(ctx, func() error {
		var ok bool
		if out, ok = d.trackers().Get(id); !ok {
			return memtx.NotFound("distribution tracker", id)
		}
		return nil
	})
	return out, err
}

func (d distributionStore) UpdateTracker(ctx context.Context, t model.DistributionTracker) error {
	return d.s.Do(ctx, func() error {
		cur, ok := d.trackers().Get(t.ID)
		if !ok {
			return memtx.NotFound("distribution tracker", t.ID)
		}
		t.FriendlyID = cur.FriendlyID
		d.trackers().Put(t.ID, t)
		return nil
	})
}

func (d distributionStore) Trackers(ctx context.Context, name, version string) ([]model.DistributionTracker, error) {
	var out []model.DistributionTracker
	err := d.s.Do(ctx, func() error {
		out = d.trackers().All(func(_ int64, v model.DistributionTracker) bool {
			return (name == "" || v.BundleName == name) && (version == "" || v.BundleVersion == version)
		}, func(x, y model.DistributionTracker) int {
			return cmp.Or(y.Created.Compare(x.Created), cmp.Compare(y.FriendlyID, x.FriendlyID), cmp.Compare(y.ID, x.ID))
		})
		return nil
	})
	return out, err
}

func (d distributionStore) PutJob(ctx context.Context, j model.DistributionJob) error {
	return d.s.Do(ctx, func() error {
		if !d.trackers().Has(j.TrackerID) {
			return memtx.NotFound("distribution tracker", j.TrackerID)
		}
		j.GeneralError = kernel.StoredErrorText(j.GeneralError)
		d.jobs().Put(jobKey{j.TrackerID, j.PeerInstanceID}, j)
		return nil
	})
}

func compareJobs(x, y model.DistributionJob) int {
	return cmp.Or(cmp.Compare(x.TrackerID, y.TrackerID), strings.Compare(x.PeerInstanceID, y.PeerInstanceID))
}

func (d distributionStore) Jobs(ctx context.Context, trackerID int64) ([]model.DistributionJob, error) {
	var out []model.DistributionJob
	err := d.s.Do(ctx, func() error {
		if !d.trackers().Has(trackerID) {
			return memtx.NotFound("distribution tracker", trackerID)
		}
		out = d.jobs().All(func(k jobKey, _ model.DistributionJob) bool { return k.Tracker == trackerID }, compareJobs)
		return nil
	})
	return out, err
}

func (d distributionStore) JobsForPeer(
	ctx context.Context, peer string, statuses []model.JobStatus,
) ([]model.DistributionJob, error) {
	var out []model.DistributionJob
	err := d.s.Do(ctx, func() error {
		out = d.jobs().All(func(k jobKey, v model.DistributionJob) bool {
			return k.Peer == peer && (len(statuses) == 0 || slices.Contains(statuses, v.Status))
		}, compareJobs)
		return nil
	})
	return out, err
}

func (d distributionStore) JobByStream(ctx context.Context, stream string) (model.DistributionJob, error) {
	var out model.DistributionJob
	err := d.s.Do(ctx, func() error {
		found := d.jobs().All(func(_ jobKey, v model.DistributionJob) bool {
			return stream != "" && v.Stream == stream
		}, compareJobs)
		if len(found) == 0 {
			return memtx.NotFound("distribution job of stream", stream)
		}
		out = found[0]
		return nil
	})
	return out, err
}
