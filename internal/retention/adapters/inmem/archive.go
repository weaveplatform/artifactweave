package inmem

import (
	"cmp"
	"context"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// Archive returns the archive policy and execution store (decision
// 0024).
func (s *Store) Archive() port.ArchiveStore { return archiveStore{s} }

type archiveStore struct{ s *Store }

type archivePolicyKey struct {
	family model.ArchiveFamily
	key    string
}

func (a archiveStore) policies() *memtx.Table[archivePolicyKey, model.ArchivePolicy] {
	return memtx.TableOf[archivePolicyKey, model.ArchivePolicy](a.s.Store, "archive_policies")
}

func (a archiveStore) executions() *memtx.Table[int64, model.ArchiveExecution] {
	return memtx.TableOf[int64, model.ArchiveExecution](a.s.Store, "archive_executions")
}

func (a archiveStore) CreatePolicy(ctx context.Context, p model.ArchivePolicy) error {
	return a.s.Do(ctx, func() error {
		if a.policies().Has(archivePolicyKey{p.Family, p.Key}) {
			return memtx.Conflict("archive policy", p.Key)
		}
		a.policies().Put(archivePolicyKey{p.Family, p.Key}, p)
		return nil
	})
}

func (a archiveStore) Policy(ctx context.Context, family model.ArchiveFamily, key string) (model.ArchivePolicy, error) {
	var out model.ArchivePolicy
	err := a.s.Do(ctx, func() error {
		var ok bool
		if out, ok = a.policies().Get(archivePolicyKey{family, key}); !ok {
			return memtx.NotFound("archive policy", key)
		}
		return nil
	})
	return out, err
}

func (a archiveStore) UpdatePolicy(ctx context.Context, p model.ArchivePolicy) error {
	return a.s.Do(ctx, func() error {
		if !a.policies().Has(archivePolicyKey{p.Family, p.Key}) {
			return memtx.NotFound("archive policy", p.Key)
		}
		a.policies().Put(archivePolicyKey{p.Family, p.Key}, p)
		return nil
	})
}

func (a archiveStore) DeletePolicy(ctx context.Context, family model.ArchiveFamily, key string) error {
	return a.s.Do(ctx, func() error {
		ref := archivePolicyKey{family, key}
		if !a.policies().Del(ref) {
			return memtx.NotFound("archive policy", key)
		}
		(archiveRuns{a.s}).scheduleOwners().Del(ref)
		return nil
	})
}

func (a archiveStore) Policies(
	ctx context.Context,
	family model.ArchiveFamily,
) ([]model.ArchivePolicy, error) {
	var out []model.ArchivePolicy
	err := a.s.Do(ctx, func() error {
		out = a.policies().All(func(_ archivePolicyKey, v model.ArchivePolicy) bool {
			return family == "" || v.Family == family
		}, func(x, y model.ArchivePolicy) int {
			return cmp.Or(strings.Compare(x.Key, y.Key), cmp.Compare(x.Family, y.Family))
		})
		return nil
	})
	return out, err
}

func (a archiveStore) CreateExecution(
	ctx context.Context,
	e model.ArchiveExecution,
) (model.ArchiveExecution, error) {
	var out model.ArchiveExecution
	err := a.s.Do(ctx, func() error {
		e.ID = a.s.NextID("archive_executions")
		a.executions().Put(e.ID, e)
		out, _ = a.executions().Get(e.ID)
		return nil
	})
	return out, err
}

func (a archiveStore) Execution(ctx context.Context, id int64) (model.ArchiveExecution, error) {
	var out model.ArchiveExecution
	err := a.s.Do(ctx, func() error {
		var ok bool
		if out, ok = a.executions().Get(id); !ok {
			return memtx.NotFound("archive execution", id)
		}
		return nil
	})
	return out, err
}

func (a archiveStore) UpdateExecution(ctx context.Context, e model.ArchiveExecution) error {
	return a.s.Do(ctx, func() error {
		if !a.executions().Has(e.ID) {
			return memtx.NotFound("archive execution", e.ID)
		}
		a.executions().Put(e.ID, e)
		return nil
	})
}

func (a archiveStore) Executions(
	ctx context.Context, f port.ExecutionFilter, p kernel.Page,
) ([]model.ArchiveExecution, string, error) {
	// Match the persisted time precision used by the SQL execution filters.
	from, to := kernel.Normalise(f.StartedFrom), kernel.Normalise(f.StartedTo)
	var (
		out  []model.ArchiveExecution
		next string
	)
	err := a.s.Do(ctx, func() error {
		var err error
		out, next, err = a.executions().Page(func(_ int64, v model.ArchiveExecution) bool {
			return (f.PolicyKey == "" || v.PolicyKey == f.PolicyKey) &&
				strings.Contains(v.PolicyKey, f.PolicyKeyContains) &&
				(f.PolicyFamily == "" || v.PolicyFamily == f.PolicyFamily) &&
				(f.ProjectKey == nil || v.ProjectKey == *f.ProjectKey) &&
				(f.PolicyGeneration == nil || v.PolicyGeneration == *f.PolicyGeneration) &&
				(f.Kind == "" || v.Kind == f.Kind) && (!f.ActiveOnly || v.State.Active()) &&
				(from.IsZero() || !v.Started.IsZero() && !v.Started.Before(from)) &&
				(to.IsZero() || !v.Started.IsZero() && !v.Started.After(to))
		}, func(x, y model.ArchiveExecution) int { return cmp.Compare(y.ID, x.ID) },
			p,
			true,
			func(v model.ArchiveExecution) []any { return []any{v.ID} },
		)
		return err //nolint:wrapcheck // Page's error wraps kernel.ErrInvalidCursor
	})
	return out, next, err
}
