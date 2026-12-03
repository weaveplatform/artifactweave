package inmem

import (
	"cmp"
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

func (d distributionStore) tokens() *memtx.Table[string, model.MaintenanceToken] {
	return memtx.TableOf[string, model.MaintenanceToken](d.s.Store, "distribution_maintenance_tokens")
}

func oldestFirst(x, y model.DistributionTracker) int {
	return cmp.Or(x.Created.Compare(y.Created), cmp.Compare(x.ID, y.ID))
}

func (d distributionStore) Unfinished(ctx context.Context) ([]model.DistributionTracker, error) {
	var out []model.DistributionTracker
	err := d.s.Do(ctx, func() error {
		out = d.trackers().All(func(_ int64, v model.DistributionTracker) bool { return v.Finished.IsZero() }, oldestFirst)
		return nil
	})
	return out, err
}

func (d distributionStore) CreatedBetween(ctx context.Context, from, to time.Time) ([]model.DistributionTracker, error) {
	// Stored times are kept to the microsecond, as SQL keeps them.
	from, to = kernel.Normalise(from), kernel.Normalise(to)
	var out []model.DistributionTracker
	err := d.s.Do(ctx, func() error {
		out = d.trackers().All(func(_ int64, v model.DistributionTracker) bool {
			return !v.Created.Before(from) && v.Created.Before(to)
		}, oldestFirst)
		return nil
	})
	return out, err
}

func (d distributionStore) PutMaintenanceToken(ctx context.Context, t model.MaintenanceToken) error {
	return d.s.Do(ctx, func() error {
		if d.tokens().Has(t.Hash) {
			return memtx.Conflict("maintenance token", "")
		}
		d.tokens().Put(t.Hash, t)
		return nil
	})
}

func (d distributionStore) TakeMaintenanceToken(ctx context.Context, hash string) (model.MaintenanceToken, error) {
	var out model.MaintenanceToken
	err := d.s.Do(ctx, func() error {
		var ok bool
		if out, ok = d.tokens().Get(hash); !ok {
			// The hash is not named: it is derived from a secret.
			return memtx.NotFound("maintenance token", "")
		}
		d.tokens().Del(hash)
		return nil
	})
	return out, err
}

func (d distributionStore) PruneMaintenanceTokens(ctx context.Context, now time.Time) error {
	now = kernel.Normalise(now)
	return d.s.Do(ctx, func() error {
		d.tokens().DeleteWhere(func(_ string, v model.MaintenanceToken) bool { return v.Expires.Before(now) })
		return nil
	})
}
