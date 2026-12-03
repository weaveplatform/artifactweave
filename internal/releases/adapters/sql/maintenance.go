package sql

import (
	"context"
	"database/sql"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

func (d distributionStore) trackersWhere(ctx context.Context, op, where string, args ...any) ([]model.DistributionTracker, error) {
	var out []model.DistributionTracker
	err := d.s.Rows(ctx, op, trackerSelect+" WHERE "+where+" ORDER BY created_at, id", args,
		func(r *sql.Rows) error {
			v, err := scanTracker(r)
			out = append(out, v)
			return err
		})
	return out, err
}

func (d distributionStore) Unfinished(ctx context.Context) ([]model.DistributionTracker, error) {
	return d.trackersWhere(ctx, "list unfinished distribution trackers", "finished_at IS NULL")
}

func (d distributionStore) CreatedBetween(ctx context.Context, from, to time.Time) ([]model.DistributionTracker, error) {
	return d.trackersWhere(ctx, "list distribution trackers by creation", "created_at >= ? AND created_at < ?",
		dialect.Micros(from), dialect.Micros(to))
}

func (d distributionStore) PutMaintenanceToken(ctx context.Context, t model.MaintenanceToken) error {
	_, err := d.s.Exec(ctx, "put maintenance token",
		dialect.Insert("distribution_maintenance_tokens", []string{"token_hash", "action", "expires_at"}),
		t.Hash, string(t.Action), dialect.Micros(t.Expires))
	return err
}

// TakeMaintenanceToken deletes and reads the row in one statement, so two
// redeems of one token racing in separate transactions cannot both have it.
func (d distributionStore) TakeMaintenanceToken(ctx context.Context, hash string) (model.MaintenanceToken, error) {
	var (
		out     model.MaintenanceToken
		action  string
		expires sql.NullInt64
	)
	err := d.s.Q(ctx).QueryRowContext(ctx, d.s.Dialect().Rebind(
		"DELETE FROM distribution_maintenance_tokens WHERE token_hash = ? RETURNING token_hash, action, expires_at"), hash).
		Scan(&out.Hash, &action, &expires)
	if err != nil {
		// The hash is not named: it is derived from a secret.
		return out, d.s.Wrap("take maintenance token", err)
	}
	out.Action, out.Expires = model.MaintenanceAction(action), dialect.FromMicros(expires)
	return out, nil
}

func (d distributionStore) PruneMaintenanceTokens(ctx context.Context, now time.Time) error {
	_, err := d.s.Exec(ctx, "prune maintenance tokens",
		"DELETE FROM distribution_maintenance_tokens WHERE expires_at < ?", dialect.Micros(now))
	return err
}
