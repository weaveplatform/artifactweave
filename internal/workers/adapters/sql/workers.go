package sql

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// Workers returns the worker store: definitions, state, sealed secrets
// and executions (decision 0026).
func (s *Store) Workers() port.WorkerStore { return workerStore{s} }

type workerStore struct{ s *Store }

// purposeWorkerSecret is the sealing purpose of worker secret values; the
// row id is "<worker>/<name>".
const purposeWorkerSecret = "worker_secrets.value"

var workerCols = []string{
	"key", "action", "enabled", "debug", "shared", "project_key", "description", "source",
	"program_hash", "failures", "blocked_until", "created_at", "updated_at", "filter_doc",
	"created_by", "version_number", "version_commit_sha", "version_description",
}

// filterDoc is filter_doc: filterCriteria as it was sent. The lists carry
// no omitempty, so a list sent empty is stored as [] and one not sent as
// null, and the switches are pointers, so false stays false; the Terraform
// provider plans a change for either difference.
type filterDoc struct {
	Artifact *artifactDoc `json:"artifact,omitempty"`
	Schedule *scheduleDoc `json:"schedule,omitempty"`
}

type artifactDoc struct {
	RepoKeys        []string `json:"repo_keys"`
	IncludePatterns []string `json:"include_patterns"`
	ExcludePatterns []string `json:"exclude_patterns"`
	AnyLocal        *bool    `json:"any_local,omitempty"`
	AnyRemote       *bool    `json:"any_remote,omitempty"`
	AnyFederated    *bool    `json:"any_federated,omitempty"`
}

type scheduleDoc struct {
	Cron     string `json:"cron"`
	Timezone string `json:"timezone"`
}

func toFilterDoc(w model.Worker) filterDoc {
	var d filterDoc
	if f := w.Filter; f.Present {
		d.Artifact = &artifactDoc{
			RepoKeys: f.RepoKeys, IncludePatterns: f.IncludePatterns, ExcludePatterns: f.ExcludePatterns,
			AnyLocal: f.AnyLocal, AnyRemote: f.AnyRemote, AnyFederated: f.AnyFederated,
		}
	}
	if s := w.Schedule; s != nil {
		d.Schedule = &scheduleDoc{Cron: s.Cron, Timezone: s.Timezone}
	}
	return d
}

func (d filterDoc) apply(w *model.Worker) {
	if a := d.Artifact; a != nil {
		w.Filter = model.WorkerFilter{
			Present: true, RepoKeys: a.RepoKeys, IncludePatterns: a.IncludePatterns,
			ExcludePatterns: a.ExcludePatterns, AnyLocal: a.AnyLocal, AnyRemote: a.AnyRemote,
			AnyFederated: a.AnyFederated,
		}
	}
	if s := d.Schedule; s != nil {
		w.Schedule = &model.Schedule{Cron: s.Cron, Timezone: s.Timezone}
	}
}

func workerRow(w model.Worker) []any {
	var version model.WorkerVersion
	if w.Version != nil {
		version = *w.Version
	}
	return []any{
		w.Key,
		string(w.Action),
		w.Enabled,
		w.Debug,
		w.Shared,
		w.ProjectKey,
		w.Description,
		w.SourceCode,
		w.ProgramHash,
		w.Failures,
		dialect.Micros(w.BlockedUntil),
		dialect.Micros(w.Created),
		dialect.Micros(w.Updated),
		dialect.MustJSON(toFilterDoc(w)),
		w.CreatedBy,
		version.Number,
		version.CommitSha,
		version.Description,
	}
}

func scanWorker(r dialect.EntRow) (model.Worker, error) {
	var (
		w                         model.Worker
		action                    string
		blocked, created, updated sql.NullInt64
		filter                    sql.NullString
		version                   model.WorkerVersion
	)
	if err := r.Scan(
		&w.Key,
		&action,
		&w.Enabled,
		&w.Debug,
		&w.Shared,
		&w.ProjectKey,
		&w.Description,
		&w.SourceCode,
		&w.ProgramHash,
		&w.Failures,
		&blocked,
		&created,
		&updated,
		&filter,
		&w.CreatedBy,
		&version.Number,
		&version.CommitSha,
		&version.Description,
	); err != nil {
		return w, err //nolint:wrapcheck // wrapped by the caller
	}
	w.Action = model.WorkerAction(action)
	w.BlockedUntil, w.Created, w.Updated = dialect.FromMicros(
		blocked,
	), dialect.FromMicros(
		created,
	), dialect.FromMicros(
		updated,
	)
	// The columns cannot tell an empty version from none, and a version is
	// only worth reporting when it says something.
	if version != (model.WorkerVersion{}) {
		w.Version = &version
	}
	var doc filterDoc
	if err := dialect.FromJSON(filter, &doc); err != nil {
		return w, err //nolint:wrapcheck // wrapped by the caller
	}
	doc.apply(&w)
	return w, nil
}

func (w workerStore) Create(ctx context.Context, v model.Worker) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if _, err := w.s.Exec(
			ctx,
			"create worker "+v.Key,
			dialect.Insert("workers", workerCols),
			workerRow(v)...); err != nil {
			return err
		}
		return w.insertProperties(ctx, v.Key, v.Properties)
	})
}

// insertProperties adds a worker's properties, which have no rows yet.
func (w workerStore) insertProperties(ctx context.Context, worker string, props map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(props)) {
		if _, err := w.s.Exec(ctx, "put worker property",
			dialect.Insert("worker_properties", []string{"worker_key", "key", "value"}),
			worker, k, props[k]); err != nil {
			return err
		}
	}
	return nil
}

func (w workerStore) Get(ctx context.Context, key string) (model.Worker, error) {
	var out model.Worker
	err := w.s.Tx(ctx, func(ctx context.Context) error {
		var err error
		out, err = scanWorker(w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
			"SELECT "+strings.Join(workerCols, ", ")+" FROM workers WHERE key = ?"), key))
		if err != nil {
			return w.s.Wrap("get worker "+key, err)
		}
		props, err := w.properties(ctx, key)
		if len(props) > 0 {
			out.Properties = props
		}
		return err
	})
	return out, err
}

func (w workerStore) Update(ctx context.Context, v model.Worker) error {
	row := workerRow(v)
	sets := make([]string, 0, len(workerCols)-1)
	for _, c := range workerCols[1:] {
		sets = append(sets, c+" = ?")
	}
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.s.ExecOne(ctx, "update worker "+v.Key,
			"UPDATE workers SET "+strings.Join(sets, ", ")+" WHERE key = ?",
			append(row[1:], v.Key)...); err != nil {
			return err
		}
		if _, err := w.s.Exec(ctx, "replace worker properties",
			"DELETE FROM worker_properties WHERE worker_key = ?", v.Key); err != nil {
			return err
		}
		return w.insertProperties(ctx, v.Key, v.Properties)
	})
}

func (w workerStore) Delete(ctx context.Context, key string) error {
	// State, properties, secrets and executions go with the row (ON DELETE
	// CASCADE).
	return w.s.ExecOne(ctx, "delete worker "+key, "DELETE FROM workers WHERE key = ?", key)
}

func (w workerStore) List(ctx context.Context, f port.WorkerFilter) ([]model.Worker, error) {
	cond := "1 = 1"
	var args []any
	if f.Action != "" {
		cond += " AND action = ?"
		args = append(args, string(f.Action))
	}
	if f.ProjectKey != "" {
		cond += " AND project_key = ?"
		args = append(args, f.ProjectKey)
	}
	if f.EnabledOnly {
		cond += " AND enabled = ?"
		args = append(args, true)
	}
	q := "SELECT " + strings.Join(workerCols, ", ") + " FROM workers WHERE " + cond + " ORDER BY key"
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	var out []model.Worker
	err := w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.s.Rows(ctx, "list workers", q, args, func(r *sql.Rows) error {
			v, err := scanWorker(r)
			out = append(out, v)
			return err
		}); err != nil {
			return err
		}
		if len(out) == 0 {
			return nil
		}
		// One read of the listed workers' properties, by the same query's
		// keys, rather than one per worker.
		at := make(map[string]int, len(out))
		for i, v := range out {
			at[v.Key] = i
		}
		return w.s.Rows(ctx, "list worker properties",
			"SELECT worker_key, key, value FROM worker_properties WHERE worker_key IN (SELECT key FROM ("+
				q+") listed)", args, func(r *sql.Rows) error {
				var worker, k, v string
				if err := r.Scan(&worker, &k, &v); err != nil {
					return err //nolint:wrapcheck // wrapped by Rows
				}
				i := at[worker]
				if out[i].Properties == nil {
					out[i].Properties = map[string]string{}
				}
				out[i].Properties[k] = v
				return nil
			})
	})
	return out, err
}

// properties reads a worker's property rows.
func (w workerStore) properties(ctx context.Context, worker string) (map[string]string, error) {
	out := map[string]string{}
	err := w.s.Rows(
		ctx,
		"list worker properties",
		"SELECT key, value FROM worker_properties WHERE worker_key = ?",
		[]any{worker},
		func(r *sql.Rows) error {
			var k, v string
			if err := r.Scan(&k, &v); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out[k] = v
			return nil
		},
	)
	return out, err
}

func (w workerStore) PutProperty(ctx context.Context, worker, key, value string) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.requireWorker(ctx, worker); err != nil {
			return err
		}
		_, err := w.s.Exec(
			ctx,
			"put worker property",
			dialect.Upsert(
				"worker_properties",
				[]string{"worker_key", "key", "value"},
				[]string{"worker_key", "key"},
			),
			worker,
			key,
			value,
		)
		return err
	})
}

func (w workerStore) Properties(ctx context.Context, worker string) (map[string]string, error) {
	var out map[string]string
	err := w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.requireWorker(ctx, worker); err != nil {
			return err
		}
		var err error
		out, err = w.properties(ctx, worker)
		return err
	})
	return out, err
}

func (w workerStore) DeleteProperty(ctx context.Context, worker, key string) error {
	return w.s.ExecOne(ctx, "delete worker property "+worker+"/"+key,
		"DELETE FROM worker_properties WHERE worker_key = ? AND key = ?", worker, key)
}

// requireWorker fails with ErrNotFound when the worker is absent.
func (w workerStore) requireWorker(ctx context.Context, key string) error {
	ok, err := w.s.Exists(ctx, "find worker", "SELECT 1 FROM workers WHERE key = ?", key)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("worker %s: %w", key, kernel.ErrNotFound)
	}
	return nil
}

func (w workerStore) State(ctx context.Context, worker string) (map[string]string, error) {
	if err := w.requireWorker(ctx, worker); err != nil {
		return nil, err
	}
	out := map[string]string{}
	err := w.s.Rows(
		ctx,
		"list worker state",
		"SELECT key, value FROM worker_state WHERE worker_key = ?",
		[]any{worker},
		func(r *sql.Rows) error {
			var k, v string
			if err := r.Scan(&k, &v); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out[k] = v
			return nil
		},
	)
	return out, err
}

func (w workerStore) SetState(ctx context.Context, worker, key, value string) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.requireWorker(ctx, worker); err != nil {
			return err
		}
		_, err := w.s.Exec(
			ctx,
			"set worker state",
			dialect.Upsert(
				"worker_state",
				[]string{"worker_key", "key", "value"},
				[]string{"worker_key", "key"},
			),
			worker,
			key,
			value,
		)
		return err
	})
}

func (w workerStore) DeleteState(ctx context.Context, worker, key string) error {
	_, err := w.s.Exec(ctx, "delete worker state",
		"DELETE FROM worker_state WHERE worker_key = ? AND key = ?", worker, key)
	return err
}

func (w workerStore) PutSecret(ctx context.Context, worker, name, value string) error {
	sealed, err := w.s.Seal(purposeWorkerSecret, worker+"/"+name, value)
	if err != nil {
		return err
	}
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.requireWorker(ctx, worker); err != nil {
			return err
		}
		_, err := w.s.Exec(
			ctx,
			"put worker secret",
			dialect.Upsert(
				"worker_secrets",
				[]string{"worker_key", "name", "value"},
				[]string{"worker_key", "name"},
			),
			worker,
			name,
			sealed,
		)
		return err
	})
}

func (w workerStore) Secrets(ctx context.Context, worker string) (map[string]string, error) {
	if err := w.requireWorker(ctx, worker); err != nil {
		return nil, err
	}
	out := map[string]string{}
	err := w.s.Rows(
		ctx,
		"list worker secrets",
		"SELECT name, value FROM worker_secrets WHERE worker_key = ?",
		[]any{worker},
		func(r *sql.Rows) error {
			var (
				name   string
				sealed []byte
			)
			if err := r.Scan(&name, &sealed); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			v, err := w.s.Unseal(purposeWorkerSecret, worker+"/"+name, sealed)
			out[name] = v
			return err
		},
	)
	return out, err
}

func (w workerStore) DeleteSecret(ctx context.Context, worker, name string) error {
	return w.s.ExecOne(ctx, "delete worker secret "+worker+"/"+name,
		"DELETE FROM worker_secrets WHERE worker_key = ? AND name = ?", worker, name)
}

var workerExecutionCols = []string{
	"id", "worker_key", "action", "trigger_kind", "status", "started_at", "duration_ms",
	"payload", "result", "logs", "error",
}

func scanWorkerExecution(r dialect.EntRow) (model.WorkerExecution, error) {
	var (
		e                model.WorkerExecution
		action, trigger  string
		started, elapsed int64
	)
	if err := r.Scan(&e.ID, &e.WorkerKey, &action, &trigger, &e.Status, &started, &elapsed,
		&e.Payload, &e.Result, &e.Logs, &e.Error); err != nil {
		return e, err //nolint:wrapcheck // wrapped by the caller
	}
	e.Action, e.Trigger = model.WorkerAction(action), model.WorkerTrigger(trigger)
	e.Started, e.Duration = time.UnixMicro(started).UTC(), dialect.FromMillis(elapsed)
	return e, nil
}

func (w workerStore) AddExecution(ctx context.Context, e model.WorkerExecution) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.requireWorker(ctx, e.WorkerKey); err != nil {
			return err
		}
		// Started is NOT NULL so the newest-first keyset compares integers
		// only; a zero time stores as its own (very negative) instant.
		_, err := w.s.Exec(
			ctx,
			"add worker execution "+e.ID,
			dialect.Insert("worker_executions", workerExecutionCols),
			e.ID,
			e.WorkerKey,
			string(e.Action),
			string(e.Trigger),
			e.Status,
			e.Started.UnixMicro(),
			dialect.Millis(e.Duration),
			dialect.EntBytes(e.Payload),
			dialect.EntBytes(e.Result),
			dialect.EntBytes(e.Logs),
			e.Error,
		)
		return err
	})
}

func (w workerStore) Execution(ctx context.Context, id string) (model.WorkerExecution, error) {
	out, err := scanWorkerExecution(w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
		"SELECT "+strings.Join(
			workerExecutionCols,
			", ",
		)+" FROM worker_executions WHERE id = ?",
	), id))
	return out, w.s.Wrap("get worker execution "+id, err)
}

func (w workerStore) Executions(
	ctx context.Context, worker string, p kernel.Page,
) ([]model.WorkerExecution, string, error) {
	p, err := p.Normalize()
	if err != nil {
		return nil, "", err //nolint:wrapcheck // already a store sentinel
	}
	order := []string{"started_at", "id"}
	cond, args, err := dialect.Keyset(p, order, map[string]bool{"started_at": true}, true)
	if err != nil {
		return nil, "", err
	}
	if worker != "" {
		cond += " AND worker_key = ?"
		args = append(args, worker)
	}
	var out []model.WorkerExecution
	err = w.s.Rows(ctx, "list worker executions",
		"SELECT "+strings.Join(workerExecutionCols, ", ")+" FROM worker_executions WHERE "+cond+
			dialect.OrderBy(order, true)+" LIMIT ?",
		append(args, p.Limit+1),
		func(r *sql.Rows) error {
			v, err := scanWorkerExecution(r)
			out = append(out, v)
			return err
		})
	if err != nil {
		return nil, "", err
	}
	page, next := kernel.Trim(out, p.Limit, func(v model.WorkerExecution) []string {
		return []string{dialect.Itoa(v.Started.UnixMicro()), v.ID}
	})
	return page, next, nil
}

func (w workerStore) PruneExecutions(ctx context.Context, before time.Time) (int64, error) {
	return w.s.Exec(ctx, "prune worker executions",
		"DELETE FROM worker_executions WHERE started_at < ?", before.UnixMicro())
}
