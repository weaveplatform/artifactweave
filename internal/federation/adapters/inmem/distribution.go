package inmem

import (
	"context"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

const tDistributionStreams = "distribution_streams"

// DistributionStreams returns the registry of distribution streams
// (DIST-04).
func (s *Store) DistributionStreams() port.DistributionStreamStore { return distributionStore{s} }

type distributionStore struct{ s *Store }

func (d distributionStore) t() *memtx.Table[string, model.DistributionJob] {
	return memtx.TableOf[string, model.DistributionJob](d.s.Store, tDistributionStreams)
}

func (d distributionStore) Register(ctx context.Context, j model.DistributionJob) error {
	return d.s.Do(ctx, func() error {
		if d.t().Has(j.Stream) {
			return memtx.Conflict("distribution stream", j.Stream)
		}
		d.t().Put(j.Stream, j)
		return nil
	})
}

func (d distributionStore) Get(ctx context.Context, stream string) (model.DistributionJob, error) {
	var out model.DistributionJob
	err := d.s.Do(ctx, func() error {
		var ok bool
		if out, ok = d.t().Get(stream); !ok {
			return memtx.NotFound("distribution stream", stream)
		}
		return nil
	})
	return out, err
}

// The in-memory transaction already serialises all writers.
func (d distributionStore) Lock(ctx context.Context, stream string) (model.DistributionJob, error) {
	return d.Get(ctx, stream)
}

func (d distributionStore) List(ctx context.Context) ([]model.DistributionJob, error) {
	var out []model.DistributionJob
	err := d.s.Do(ctx, func() error {
		out = d.t().All(nil, func(a, b model.DistributionJob) int { return strings.Compare(a.Stream, b.Stream) })
		return nil
	})
	return out, err
}

func (d distributionStore) Close(ctx context.Context, stream string) error {
	return d.s.Do(ctx, func() error {
		j, ok := d.t().Get(stream)
		if !ok {
			return memtx.NotFound("distribution stream", stream)
		}
		j.State = model.DistributionClosed
		d.t().Put(stream, j)
		return nil
	})
}

func (d distributionStore) Touch(ctx context.Context, stream string, at time.Time) error {
	return d.s.Do(ctx, func() error {
		if j, ok := d.t().Get(stream); ok {
			j.Touched = at
			d.t().Put(stream, j)
		}
		return nil
	})
}

func (d distributionStore) Delete(ctx context.Context, stream string) error {
	return d.s.Do(ctx, func() error {
		d.t().Del(stream)
		return nil
	})
}
