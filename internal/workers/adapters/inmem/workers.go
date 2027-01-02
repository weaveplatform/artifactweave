package inmem

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// workerEntry identifies one state entry or secret of a worker.
type workerEntry struct{ Worker, Name string }

// Workers returns the worker store: definitions, state, secrets and
// executions (decision 0026). Nothing here outlives the process, so
// secrets are kept as given, not sealed as the SQL store seals them.
func (s *Store) Workers() port.WorkerStore { return workerStore{s} }

type workerStore struct{ s *Store }

func (w workerStore) workers() *memtx.Table[string, model.Worker] {
	return memtx.TableOf[string, model.Worker](w.s.Store, "workers")
}

func (w workerStore) state() *memtx.Table[workerEntry, string] {
	return memtx.TableOf[workerEntry, string](w.s.Store, "worker_state")
}

func (w workerStore) secrets() *memtx.Table[workerEntry, string] {
	return memtx.TableOf[workerEntry, string](w.s.Store, "worker_secrets")
}

func (w workerStore) executions() *memtx.Table[string, model.WorkerExecution] {
	return memtx.TableOf[string, model.WorkerExecution](w.s.Store, "worker_executions")
}

func (w workerStore) properties() *memtx.Table[workerEntry, string] {
	return memtx.TableOf[workerEntry, string](w.s.Store, "worker_properties")
}

// exists fails with ErrNotFound when the worker does not exist.
func (w workerStore) exists(key string) error {
	if !w.workers().Has(key) {
		return memtx.NotFound("worker", key) //nolint:wrapcheck // wraps kernel.ErrNotFound
	}
	return nil
}

// stored is v as the table keeps it: without its properties, which have a
// table of their own as they have in SQL, and without its chain, which the
// memberships hold. The table copies what it keeps and returns, so the
// caller's slices and pointers are never shared.
func stored(v model.Worker) model.Worker {
	v.Properties = nil
	v.ChainKey = ""
	return v
}

// read is the stored worker with its properties and chain, as the store
// returns it.
func (w workerStore) read(v model.Worker) model.Worker {
	if props := w.entries(w.properties(), v.Key); len(props) > 0 {
		v.Properties = props
	}
	v.ChainKey, _ = w.members().Get(v.Key)
	return v
}

// putProperties replaces a worker's properties with props.
func (w workerStore) putProperties(worker string, props map[string]string) {
	w.properties().DeleteWhere(func(k workerEntry, _ string) bool { return k.Worker == worker })
	for k, v := range props {
		w.properties().Put(workerEntry{worker, k}, v)
	}
}

func (w workerStore) Create(ctx context.Context, v model.Worker) error {
	return w.s.Do(ctx, func() error {
		if w.workers().Has(v.Key) {
			return memtx.Conflict("worker", v.Key)
		}
		w.workers().Put(v.Key, stored(v))
		w.putProperties(v.Key, v.Properties)
		return nil
	})
}

func (w workerStore) Get(ctx context.Context, key string) (model.Worker, error) {
	var out model.Worker
	err := w.s.Do(ctx, func() error {
		v, ok := w.workers().Get(key)
		if !ok {
			return memtx.NotFound("worker", key)
		}
		out = w.read(v)
		return nil
	})
	return out, err
}

// Lock is Get: memtx runs one transaction at a time, so the transaction
// it requires already excludes every write.
func (w workerStore) Lock(ctx context.Context, key string) (model.Worker, error) {
	if !w.s.InTx(ctx) {
		return model.Worker{}, fmt.Errorf("lock worker %q outside a transaction: %w", key, kernel.ErrInvalid)
	}
	return w.Get(ctx, key)
}

func (w workerStore) Update(ctx context.Context, v model.Worker) error {
	return w.s.Do(ctx, func() error {
		if err := w.exists(v.Key); err != nil {
			return err
		}
		w.workers().Put(v.Key, stored(v))
		w.putProperties(v.Key, v.Properties)
		return nil
	})
}

func (w workerStore) Delete(ctx context.Context, key string) error {
	return w.s.Do(ctx, func() error {
		if w.members().Has(key) {
			// As the SQL membership's reference to the worker refuses it.
			return memtx.Conflict("chain member", key)
		}
		if !w.workers().Del(key) {
			return memtx.NotFound("worker", key)
		}
		owned := func(k workerEntry, _ string) bool { return k.Worker == key }
		w.state().DeleteWhere(owned)
		w.secrets().DeleteWhere(owned)
		w.properties().DeleteWhere(owned)
		w.executions().
			DeleteWhere(func(_ string, v model.WorkerExecution) bool { return v.WorkerKey == key })
		return nil
	})
}

func (w workerStore) List(ctx context.Context, f port.WorkerFilter) ([]model.Worker, error) {
	var out []model.Worker
	err := w.s.Do(ctx, func() error {
		out = w.workers().All(func(_ string, v model.Worker) bool {
			return (f.Action == "" || v.Action == f.Action) &&
				(f.ProjectKey == "" || v.ProjectKey == f.ProjectKey) &&
				(!f.EnabledOnly || v.Enabled)
		}, func(x, y model.Worker) int { return strings.Compare(x.Key, y.Key) })
		if f.Limit > 0 && len(out) > f.Limit {
			out = out[:f.Limit]
		}
		for i, v := range out {
			out[i] = w.read(v)
		}
		return nil
	})
	return out, err
}

// changeBackoff lets change update the worker's back-off in one
// transaction, which memtx serialises, and returns the worker as saved.
func (w workerStore) changeBackoff(ctx context.Context, key string, change func(*model.Worker)) (model.Worker, error) {
	var out model.Worker
	err := w.s.Do(ctx, func() error {
		v, ok := w.workers().Get(key)
		if !ok {
			return memtx.NotFound("worker", key)
		}
		change(&v)
		w.workers().Put(key, v)
		out = w.read(v)
		return nil
	})
	return out, err
}

func (w workerStore) RecordFailure(ctx context.Context, key string, now time.Time) (model.Worker, error) {
	return w.changeBackoff(ctx, key, func(v *model.Worker) { v.Fail(now.UTC().Truncate(time.Microsecond)) })
}

func (w workerStore) ClearFailures(ctx context.Context, key string) error {
	_, err := w.changeBackoff(ctx, key, (*model.Worker).ClearFailures)
	return err
}

func (w workerStore) PutProperty(ctx context.Context, worker, key, value string) error {
	return w.s.Do(ctx, func() error {
		if err := w.exists(worker); err != nil {
			return err
		}
		w.properties().Put(workerEntry{worker, key}, value)
		return nil
	})
}

func (w workerStore) Properties(ctx context.Context, worker string) (map[string]string, error) {
	var out map[string]string
	err := w.s.Do(ctx, func() error {
		if err := w.exists(worker); err != nil {
			return err
		}
		out = w.entries(w.properties(), worker)
		return nil
	})
	return out, err
}

func (w workerStore) DeleteProperty(ctx context.Context, worker, key string) error {
	return w.s.Do(ctx, func() error {
		if !w.properties().Del(workerEntry{worker, key}) {
			return memtx.NotFound("worker property", workerEntry{worker, key})
		}
		return nil
	})
}

// entries collects a worker's rows of an entry table into a map.
func (w workerStore) entries(t *memtx.Table[workerEntry, string], worker string) map[string]string {
	out := map[string]string{}
	for k, v := range t.Rows {
		if k.Worker == worker {
			out[k.Name] = v
		}
	}
	return out
}

func (w workerStore) State(ctx context.Context, worker string) (map[string]string, error) {
	var out map[string]string
	err := w.s.Do(ctx, func() error {
		if err := w.exists(worker); err != nil {
			return err
		}
		out = w.entries(w.state(), worker)
		return nil
	})
	return out, err
}

func (w workerStore) SetState(ctx context.Context, worker, key, value string) error {
	return w.s.Do(ctx, func() error {
		if err := w.exists(worker); err != nil {
			return err
		}
		w.state().Put(workerEntry{worker, key}, value)
		return nil
	})
}

func (w workerStore) DeleteState(ctx context.Context, worker, key string) error {
	return w.s.Do(ctx, func() error {
		w.state().Del(workerEntry{worker, key})
		return nil
	})
}

func (w workerStore) PutSecret(ctx context.Context, worker, name, value string) error {
	return w.s.Do(ctx, func() error {
		if err := w.exists(worker); err != nil {
			return err
		}
		w.secrets().Put(workerEntry{worker, name}, value)
		return nil
	})
}

func (w workerStore) Secrets(ctx context.Context, worker string) (map[string]string, error) {
	var out map[string]string
	err := w.s.Do(ctx, func() error {
		if err := w.exists(worker); err != nil {
			return err
		}
		out = w.entries(w.secrets(), worker)
		return nil
	})
	return out, err
}

func (w workerStore) DeleteSecret(ctx context.Context, worker, name string) error {
	return w.s.Do(ctx, func() error {
		if !w.secrets().Del(workerEntry{worker, name}) {
			return memtx.NotFound("worker secret", workerEntry{worker, name})
		}
		return nil
	})
}

func (w workerStore) AddExecution(ctx context.Context, e model.WorkerExecution) error {
	return w.s.Do(ctx, func() error {
		if w.executions().Has(e.ID) {
			return memtx.Conflict("worker execution", e.ID)
		}
		if e.TraceID != "" && w.byTrace(e.TraceID) != nil {
			return memtx.Conflict("worker execution trace", e.TraceID)
		}
		if err := w.exists(e.WorkerKey); err != nil {
			return err
		}
		e.Error = kernel.StoredErrorText(e.Error)
		w.executions().Put(e.ID, e)
		return nil
	})
}

// byTrace returns the execution with traceID, nil when none has it.
func (w workerStore) byTrace(traceID string) *model.WorkerExecution {
	for _, v := range w.executions().Rows {
		if v.TraceID == traceID {
			return &v
		}
	}
	return nil
}

func (w workerStore) Execution(ctx context.Context, id string) (model.WorkerExecution, error) {
	var out model.WorkerExecution
	err := w.s.Do(ctx, func() error {
		var ok bool
		if out, ok = w.executions().Get(id); !ok {
			return memtx.NotFound("worker execution", id)
		}
		return nil
	})
	return out, err
}

func (w workerStore) ExecutionByTrace(ctx context.Context, traceID string) (model.WorkerExecution, error) {
	var out model.WorkerExecution
	err := w.s.Do(ctx, func() error {
		v := w.byTrace(traceID)
		if traceID == "" || v == nil {
			return memtx.NotFound("worker execution trace", traceID)
		}
		out = *v
		return nil
	})
	return out, err
}

// newestFirst orders executions as every listing does: by Started, then
// ID, both descending.
func newestFirst(x, y model.WorkerExecution) int {
	return cmp.Or(y.Started.Compare(x.Started), strings.Compare(y.ID, x.ID))
}

func (w workerStore) Executions(
	ctx context.Context, q port.ExecutionQuery,
) ([]model.WorkerExecution, string, error) {
	var (
		out  []model.WorkerExecution
		next string
	)
	from, to := q.From.Truncate(time.Microsecond), q.To.Truncate(time.Microsecond)
	err := w.s.Do(ctx, func() error {
		var err error
		out, next, err = w.executions().Page(func(_ string, v model.WorkerExecution) bool {
			return (q.Worker == "" || v.WorkerKey == q.Worker) &&
				(q.ProjectKey == "" || v.ProjectKey == q.ProjectKey) &&
				(q.IncludeTests || !v.TestRun) &&
				(q.From.IsZero() || !v.Started.Before(from)) &&
				(q.To.IsZero() || !v.Started.After(to))
		}, newestFirst, q.Page, true, func(v model.WorkerExecution) []any {
			return []any{v.Started.UnixMicro(), v.ID}
		})
		return err //nolint:wrapcheck // Page's error wraps kernel.ErrInvalidCursor
	})
	if q.MetadataOnly {
		for i := range out {
			out[i].Payload, out[i].Result, out[i].Logs = nil, nil, nil
		}
	}
	return out, next, err
}

func (w workerStore) PruneExecutions(ctx context.Context, before time.Time, limit int) (int64, error) {
	before = before.Truncate(time.Microsecond)
	var n int64
	err := w.s.Do(ctx, func() error {
		old := w.executions().All(func(_ string, v model.WorkerExecution) bool {
			return v.Started.Before(before)
		}, func(x, y model.WorkerExecution) int { return newestFirst(y, x) })
		if limit > 0 && len(old) > limit {
			old = old[:limit]
		}
		for _, v := range old {
			w.executions().Del(v.ID)
		}
		n = int64(len(old))
		return nil
	})
	return n, err
}

func (w workerStore) TrimExecutions(ctx context.Context, worker string, keep int) (int64, error) {
	var n int64
	err := w.s.Do(ctx, func() error {
		mine := w.executions().All(func(_ string, v model.WorkerExecution) bool {
			return v.WorkerKey == worker
		}, newestFirst)
		for _, v := range mine[min(max(keep, 0), len(mine)):] {
			w.executions().Del(v.ID)
			n++
		}
		return nil
	})
	return n, err
}
