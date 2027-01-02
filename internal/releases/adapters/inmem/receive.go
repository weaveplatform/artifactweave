package inmem

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// jobStream identifies one source's job on one distribution stream.
type jobStream struct{ Origin, Stream string }

// stagedKey identifies one staged artifact of a job.
type stagedKey struct{ Origin, Stream, Repository, Path string }

// Received returns the store of what an edge receives: staged jobs, their
// artifacts and receipts (DIST-03).
func (s *Store) Received() port.ReceiveStore { return receiveStore{s} }

type receiveStore struct{ s *Store }

func (r receiveStore) staged() *memtx.Table[jobStream, model.StagedBundle] {
	return memtx.TableOf[jobStream, model.StagedBundle](r.s.Store, "bundle_staged_manifests")
}

func (r receiveStore) artifacts() *memtx.Table[stagedKey, model.StagedArtifact] {
	return memtx.TableOf[stagedKey, model.StagedArtifact](r.s.Store, "bundle_staged_artifacts")
}

func (r receiveStore) receipts() *memtx.Table[jobStream, model.BundleReceipt] {
	return memtx.TableOf[jobStream, model.BundleReceipt](r.s.Store, "bundle_receipts")
}

func (r receiveStore) Staged(ctx context.Context, origin, stream string) (model.StagedBundle, error) {
	var out model.StagedBundle
	err := r.s.Do(ctx, func() error {
		var ok bool
		if out, ok = r.staged().Get(jobStream{origin, stream}); !ok {
			return memtx.NotFound("staged release bundle", jobStream{origin, stream})
		}
		return nil
	})
	return out, err
}

func (r receiveStore) PutStaged(ctx context.Context, b model.StagedBundle) error {
	return r.s.Do(ctx, func() error {
		r.staged().Put(jobStream{b.Origin, b.Stream}, b)
		return nil
	})
}

func (r receiveStore) StageArtifact(ctx context.Context, a model.StagedArtifact) error {
	return r.s.Do(ctx, func() error {
		if !r.staged().Has(jobStream{a.Origin, a.Stream}) {
			return memtx.NotFound("staged release bundle", jobStream{a.Origin, a.Stream})
		}
		r.artifacts().Put(stagedKey{a.Origin, a.Stream, a.Repository, a.Path}, a)
		return nil
	})
}

// byOriginPath orders staged artifacts by origin, repository and path.
func byOriginPath(x, y model.StagedArtifact) int {
	return cmp.Or(cmp.Compare(x.Origin, y.Origin), cmp.Compare(x.Repository, y.Repository), cmp.Compare(x.Path, y.Path))
}

func (r receiveStore) StagedArtifacts(ctx context.Context, origin, stream string) ([]model.StagedArtifact, error) {
	var out []model.StagedArtifact
	err := r.s.Do(ctx, func() error {
		out = r.artifacts().Sorted(func(k stagedKey, _ model.StagedArtifact) bool {
			return k.Origin == origin && k.Stream == stream
		}, byOriginPath)
		return nil
	})
	return out, err
}

func (r receiveStore) WaitingOn(ctx context.Context, stream, sha256 string) ([]model.StagedArtifact, error) {
	var out []model.StagedArtifact
	err := r.s.Do(ctx, func() error {
		out = r.artifacts().Sorted(func(k stagedKey, a model.StagedArtifact) bool {
			return k.Stream == stream && !a.Held && a.Checksums.SHA256 == sha256
		}, byOriginPath)
		return nil
	})
	return out, err
}

func (r receiveStore) ClearStaging(ctx context.Context, origin, stream string) error {
	return r.s.Do(ctx, func() error {
		r.artifacts().DeleteWhere(func(k stagedKey, _ model.StagedArtifact) bool {
			return k.Origin == origin && k.Stream == stream
		})
		r.staged().Del(jobStream{origin, stream})
		return nil
	})
}

func (r receiveStore) Receipt(ctx context.Context, origin, stream string) (model.BundleReceipt, error) {
	var out model.BundleReceipt
	err := r.s.Do(ctx, func() error {
		var ok bool
		if out, ok = r.receipts().Get(jobStream{origin, stream}); !ok {
			return memtx.NotFound("release bundle receipt", jobStream{origin, stream})
		}
		return nil
	})
	return out, err
}

func (r receiveStore) PutReceipt(ctx context.Context, rc model.BundleReceipt) error {
	if !rc.Status.Valid() {
		return fmt.Errorf("release bundle receipt status %q: %w", rc.Status, kernel.ErrInvalid)
	}
	return r.s.Do(ctx, func() error {
		rc.GeneralError = kernel.StoredErrorText(rc.GeneralError)
		r.receipts().Put(jobStream{rc.Origin, rc.Stream}, rc)
		return nil
	})
}

func (r receiveStore) Jobs(ctx context.Context) ([]model.ReceivedJob, error) {
	var out []model.ReceivedJob
	err := r.s.Do(ctx, func() error {
		for _, b := range r.staged().All(nil, nil) {
			out = append(out, model.ReceivedJob{Origin: b.Origin, Stream: b.Stream})
		}
		for _, rc := range r.receipts().All(nil, nil) {
			out = append(out, model.ReceivedJob{Origin: rc.Origin, Stream: rc.Stream})
		}
		slices.SortFunc(out, model.CompareReceivedJobs)
		out = slices.Compact(out)
		return nil
	})
	return out, err
}

func (r receiveStore) DeleteReceipt(ctx context.Context, origin, stream string) error {
	return r.s.Do(ctx, func() error {
		r.receipts().Del(jobStream{origin, stream})
		return nil
	})
}
