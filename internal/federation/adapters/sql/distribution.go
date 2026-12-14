package sql

import (
	"context"
	"database/sql"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// DistributionStreams returns the registry of distribution streams
// (DIST-04).
func (s *Store) DistributionStreams() port.DistributionStreamStore { return distributionStore{s} }

type distributionStore struct{ s *Store }

const distributionCols = "stream, peer, role, priority, state, created_at, touched_at"

func scanDistribution(r dialect.PeersScanner) (model.DistributionJob, error) {
	var (
		j       model.DistributionJob
		created sql.NullInt64
		touched sql.NullInt64
	)
	err := r.Scan(&j.Stream, &j.Peer, &j.Role, &j.Priority, &j.State, &created, &touched)
	j.Created, j.Touched = dialect.FromMicros(created), dialect.FromMicros(touched)
	return j, err //nolint:wrapcheck // wrapped by the caller
}

func (d distributionStore) Register(ctx context.Context, j model.DistributionJob) error {
	_, err := d.s.Exec(ctx, "register distribution stream "+j.Stream,
		"INSERT INTO distribution_streams ("+distributionCols+") VALUES (?, ?, ?, ?, ?, ?, ?)",
		j.Stream, j.Peer, string(j.Role), j.Priority, string(j.State), dialect.Micros(j.Created),
		dialect.Micros(j.Touched))
	return err
}

func (d distributionStore) Get(ctx context.Context, stream string) (model.DistributionJob, error) {
	return d.get(ctx, stream, "")
}

func (d distributionStore) Lock(ctx context.Context, stream string) (model.DistributionJob, error) {
	return d.get(ctx, stream, d.s.LockClause(ctx))
}

func (d distributionStore) get(ctx context.Context, stream, lock string) (model.DistributionJob, error) {
	j, err := scanDistribution(d.s.Q(ctx).QueryRowContext(ctx, d.s.Dialect().Rebind(
		"SELECT "+distributionCols+" FROM distribution_streams WHERE stream = ?"+lock), stream))
	if err != nil {
		return model.DistributionJob{}, d.s.Wrap("get distribution stream "+stream, err)
	}
	return j, nil
}

func (d distributionStore) List(ctx context.Context) ([]model.DistributionJob, error) {
	var out []model.DistributionJob
	err := d.s.Rows(ctx, "list distribution streams",
		"SELECT "+distributionCols+" FROM distribution_streams ORDER BY stream", nil,
		func(r *sql.Rows) error {
			j, err := scanDistribution(r)
			out = append(out, j)
			return err
		})
	return out, err
}

func (d distributionStore) Close(ctx context.Context, stream string) error {
	return d.s.ExecOne(ctx, "close distribution stream "+stream,
		"UPDATE distribution_streams SET state = ? WHERE stream = ?", string(model.DistributionClosed), stream)
}

func (d distributionStore) Touch(ctx context.Context, stream string, at time.Time) error {
	_, err := d.s.Exec(ctx, "touch distribution stream "+stream,
		"UPDATE distribution_streams SET touched_at = ? WHERE stream = ?", dialect.Micros(at), stream)
	return err
}

func (d distributionStore) Delete(ctx context.Context, stream string) error {
	_, err := d.s.Exec(ctx, "delete distribution stream "+stream,
		"DELETE FROM distribution_streams WHERE stream = ?", stream)
	return err
}
