package storetest

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

func runMaintenance(t *testing.T, newStore Factory) {
	t.Run("DistributionWindows", func(t *testing.T) { testDistributionWindows(t, newStore(t)) })
	t.Run("MaintenanceTokens", func(t *testing.T) { testMaintenanceTokens(t, newStore(t)) })
}

// testDistributionWindows: Unfinished lists the trackers without a finish
// time and CreatedBetween those created in [from, to), both oldest first.
func testDistributionWindows(t *testing.T, s port.Store) {
	ctx := context.Background()
	ds := s.Distribution()
	create := func(name string, i int, finished bool) int64 {
		t.Helper()
		tr := fxTracker(name, "1", i)
		if finished {
			tr.Finished = storekit.At(i + 1)
		}
		return storekit.Get[model.DistributionTracker](t)(ds.CreateTracker(ctx, tr, nil)).ID
	}
	late := create("late", 5, false)
	done := create("done", 2, true)
	early := create("early", 1, false)
	mid := create("mid", 3, false)
	ids := func(trackers []model.DistributionTracker, err error) []int64 {
		t.Helper()
		storekit.Must(t, err)
		out := make([]int64, 0, len(trackers))
		for _, v := range trackers {
			out = append(out, v.ID)
		}
		return out
	}
	storekit.Same(t, "Unfinished", []int64{early, mid, late}, ids(ds.Unfinished(ctx)))
	storekit.Same(t, "CreatedBetween", []int64{done, mid}, ids(ds.CreatedBetween(ctx, storekit.At(2), storekit.At(5))))
	storekit.Same(t, "CreatedBetween nothing", []int64{}, ids(ds.CreatedBetween(ctx, storekit.At(6), storekit.At(9))))

	tr := storekit.Get[model.DistributionTracker](t)(ds.Tracker(ctx, mid))
	tr.Finished = storekit.At(7)
	storekit.Must(t, ds.UpdateTracker(ctx, tr))
	storekit.Same(t, "Unfinished after a finish", []int64{early, late}, ids(ds.Unfinished(ctx)))
}

// testMaintenanceTokens: a stored token is taken once, a second take and
// an unknown hash are kernel.ErrNotFound, a hash stored twice conflicts,
// and pruning removes only the tokens expired before the time given.
func testMaintenanceTokens(t *testing.T, s port.Store) {
	ctx := context.Background()
	ds := s.Distribution()
	unlock := model.MaintenanceToken{Hash: "aa", Action: model.UnlockStuck, Expires: storekit.At(3)}
	stop := model.MaintenanceToken{Hash: "bb", Action: model.StopAll, Expires: storekit.At(5)}
	storekit.Must(t, ds.PutMaintenanceToken(ctx, unlock))
	storekit.Must(t, ds.PutMaintenanceToken(ctx, stop))
	storekit.WantErr(t, ds.PutMaintenanceToken(ctx, unlock), kernel.ErrConflict)

	storekit.Same(t, "TakeMaintenanceToken", unlock, storekit.Get[model.MaintenanceToken](t)(ds.TakeMaintenanceToken(ctx, "aa")))
	_, err := ds.TakeMaintenanceToken(ctx, "aa")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = ds.TakeMaintenanceToken(ctx, "cc")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	storekit.Must(t, ds.PutMaintenanceToken(ctx, unlock))
	storekit.Must(t, ds.PruneMaintenanceTokens(ctx, storekit.At(5)))
	_, err = ds.TakeMaintenanceToken(ctx, "aa")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "a token expiring at the prune time", stop,
		storekit.Get[model.MaintenanceToken](t)(ds.TakeMaintenanceToken(ctx, "bb")))
}
