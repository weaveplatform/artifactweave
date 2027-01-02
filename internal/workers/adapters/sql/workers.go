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

const purposeExecutionPayload = "worker_executions.payload"

var workerCols = []string{
	"key", "action", "enabled", "debug", "shared", "project_key", "description", "source",
	"program_hash", "failures", "blocked_until", "created_at", "updated_at", "filter_doc",
	"created_by", "version_number", "version_commit_sha", "version_description",
	"failure_window_start", "backoff_level", "backoff_reset_at",
}

// workerSelect reads workerCols and, last, the Chain the worker belongs to
// (empty for none), which scanWorker reads as ChainKey. A member row's key is
// the worker, so the subquery finds at most one row.
var workerSelect = "SELECT " + strings.Join(workerCols, ", ") +
	", COALESCE((SELECT m.chain_key FROM worker_chain_members m WHERE m.worker_key = workers.key), '')" +
	" FROM workers"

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
		dialect.Micros(w.FailureWindowStart),
		w.BackoffLevel,
		dialect.Micros(w.BackoffResetAt),
	}
}

func scanWorker(r dialect.EntRow) (model.Worker, error) {
	var (
		w                         model.Worker
		action                    string
		blocked, created, updated sql.NullInt64
		window, resetAt           sql.NullInt64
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
		&window,
		&w.BackoffLevel,
		&resetAt,
		&w.ChainKey,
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
	w.FailureWindowStart, w.BackoffResetAt = dialect.FromMicros(window), dialect.FromMicros(resetAt)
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
	err := w.s.ReadTx(ctx, func(ctx context.Context) error {
		var err error
		out, err = scanWorker(w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
			workerSelect+" WHERE key = ?"), key))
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
	q := workerSelect + " WHERE " + cond + " ORDER BY key"
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	var out []model.Worker
	err := w.s.ReadTx(ctx, func(ctx context.Context) error {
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

// backoffSet assigns the columns RecordFailure and ClearFailures write;
// backoffArgs gives its values and the key.
const backoffSet = "failures = ?, failure_window_start = ?, blocked_until = ?, backoff_level = ?, backoff_reset_at = ?"

func backoffArgs(v model.Worker) []any {
	return []any{
		v.Failures, dialect.Micros(v.FailureWindowStart), dialect.Micros(v.BlockedUntil),
		v.BackoffLevel, dialect.Micros(v.BackoffResetAt), v.Key,
	}
}

// lockRow reads the worker's row, without its properties, under its row
// lock: FOR UPDATE on PostgreSQL; SQLite's IMMEDIATE transaction already
// holds the database's write lock.
func (w workerStore) lockRow(ctx context.Context, key string) (model.Worker, error) {
	out, err := scanWorker(w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
		workerSelect+" WHERE key = ?"+w.s.LockClause(ctx)), key))
	if err != nil {
		return model.Worker{}, w.s.Wrap("lock worker "+key, err)
	}
	return out, nil
}

func (w workerStore) Lock(ctx context.Context, key string) (model.Worker, error) {
	if !w.s.InTx(ctx) {
		return model.Worker{}, fmt.Errorf("lock worker %q outside a transaction: %w", key, kernel.ErrInvalid)
	}
	out, err := w.lockRow(ctx, key)
	if err != nil {
		return model.Worker{}, err
	}
	props, err := w.properties(ctx, key)
	if len(props) > 0 {
		out.Properties = props
	}
	return out, err
}

// changeBackoff reads the worker under its row lock, lets change update its
// back-off and writes that back, in one transaction.
func (w workerStore) changeBackoff(ctx context.Context, key string, change func(*model.Worker)) (model.Worker, error) {
	var out model.Worker
	err := w.s.Tx(ctx, func(ctx context.Context) error {
		var err error
		if out, err = w.lockRow(ctx, key); err != nil {
			return err
		}
		change(&out)
		if err := w.s.ExecOne(ctx, "save worker back-off "+key,
			"UPDATE workers SET "+backoffSet+" WHERE key = ?", backoffArgs(out)...); err != nil {
			return err
		}
		props, err := w.properties(ctx, key)
		if len(props) > 0 {
			out.Properties = props
		}
		return err
	})
	if err != nil {
		return model.Worker{}, err
	}
	return out, nil
}

func (w workerStore) RecordFailure(ctx context.Context, key string, now time.Time) (model.Worker, error) {
	return w.changeBackoff(ctx, key, func(v *model.Worker) { v.Fail(now.UTC().Truncate(time.Microsecond)) })
}

func (w workerStore) ClearFailures(ctx context.Context, key string) error {
	_, err := w.changeBackoff(ctx, key, (*model.Worker).ClearFailures)
	return err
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
	err := w.s.ReadTx(ctx, func(ctx context.Context) error {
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
	"payload", "result", "logs", "error", "trace_id", "triggered_by", "test_run",
	"executed_version", "project_key", "ended_at", "error_code", "truncated",
}

func (w workerStore) scanExecution(r dialect.EntRow) (model.WorkerExecution, error) {
	var (
		e                model.WorkerExecution
		action, trigger  string
		started, elapsed int64
		ended            sql.NullInt64
		storedPayload    []byte
	)
	if err := r.Scan(&e.ID, &e.WorkerKey, &action, &trigger, &e.Status, &started, &elapsed,
		&storedPayload, &e.Result, &e.Logs, &e.Error, &e.TraceID, &e.TriggeredBy, &e.TestRun,
		&e.ExecutedVersion, &e.ProjectKey, &ended, &e.ErrorCode, &e.Truncated); err != nil {
		return e, err //nolint:wrapcheck // wrapped by the caller
	}
	if len(storedPayload) != 0 {
		payload, err := w.s.Unseal(purposeExecutionPayload, e.ID, storedPayload)
		if err != nil {
			return model.WorkerExecution{}, err
		}
		e.Payload = []byte(payload)
	}
	e.Action, e.Trigger = model.WorkerAction(action), model.WorkerTrigger(trigger)
	e.Started, e.Duration = time.UnixMicro(started).UTC(), dialect.FromMillis(elapsed)
	e.Ended = dialect.FromMicros(ended)
	return e, nil
}

func (w workerStore) AddExecution(ctx context.Context, e model.WorkerExecution) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.requireWorker(ctx, e.WorkerKey); err != nil {
			return err
		}
		payload, err := w.s.Seal(purposeExecutionPayload, e.ID, string(e.Payload))
		if err != nil {
			return err
		}
		// Started is NOT NULL so the newest-first keyset compares integers
		// only; a zero time stores as its own (very negative) instant.
		_, err = w.s.Exec(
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
			payload,
			dialect.EntBytes(e.Result),
			dialect.EntBytes(e.Logs),
			kernel.StoredErrorText(e.Error),
			e.TraceID,
			e.TriggeredBy,
			e.TestRun,
			e.ExecutedVersion,
			e.ProjectKey,
			dialect.Micros(e.Ended),
			e.ErrorCode,
			e.Truncated,
		)
		return err
	})
}

func (w workerStore) Execution(ctx context.Context, id string) (model.WorkerExecution, error) {
	out, err := w.scanExecution(w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
		"SELECT "+strings.Join(workerExecutionCols, ", ")+" FROM worker_executions WHERE id = ?"), id))
	return out, w.s.Wrap("get worker execution "+id, err)
}

func (w workerStore) ExecutionByTrace(ctx context.Context, traceID string) (model.WorkerExecution, error) {
	// A row that predates trace ids has '', which no lookup may find.
	if traceID == "" {
		return model.WorkerExecution{}, fmt.Errorf("worker execution trace %q: %w", traceID, kernel.ErrNotFound)
	}
	out, err := w.scanExecution(w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
		"SELECT "+strings.Join(workerExecutionCols, ", ")+" FROM worker_executions WHERE trace_id = ?"), traceID))
	return out, w.s.Wrap("get worker execution by trace "+traceID, err)
}

func (w workerStore) Executions(
	ctx context.Context, q port.ExecutionQuery,
) ([]model.WorkerExecution, string, error) {
	p, err := q.Page.Normalize()
	if err != nil {
		return nil, "", err //nolint:wrapcheck // already a store sentinel
	}
	order := []string{"started_at", "id"}
	cond, args, err := dialect.Keyset(p, order, map[string]bool{"started_at": true}, true)
	if err != nil {
		return nil, "", err
	}
	if q.Worker != "" {
		cond += " AND worker_key = ?"
		args = append(args, q.Worker)
	}
	if q.ProjectKey != "" {
		cond += " AND project_key = ?"
		args = append(args, q.ProjectKey)
	}
	if !q.IncludeTests {
		cond += " AND test_run = ?"
		args = append(args, false)
	}
	if !q.From.IsZero() {
		cond += " AND started_at >= ?"
		args = append(args, q.From.UnixMicro())
	}
	if !q.To.IsZero() {
		cond += " AND started_at <= ?"
		args = append(args, q.To.UnixMicro())
	}
	cols := workerExecutionCols
	if q.MetadataOnly {
		// The history listing needs the failure diagnostic even when the key
		// for an old replay input is unavailable. Never fetch its content.
		cols = slices.Clone(cols)
		for i, col := range cols {
			switch col {
			case "payload", "result", "logs":
				cols[i] = "NULL"
			}
		}
	}

	var out []model.WorkerExecution
	err = w.s.Rows(ctx, "list worker executions",
		"SELECT "+strings.Join(cols, ", ")+" FROM worker_executions WHERE "+cond+
			dialect.OrderBy(order, true)+" LIMIT ?",
		append(args, p.Limit+1),
		func(r *sql.Rows) error {
			v, err := w.scanExecution(r)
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

func (w workerStore) PruneExecutions(ctx context.Context, before time.Time, limit int) (int64, error) {
	if limit <= 0 {
		return w.s.Exec(ctx, "prune worker executions",
			"DELETE FROM worker_executions WHERE started_at < ?", before.UnixMicro())
	}
	return w.s.Exec(ctx, "prune worker executions",
		"DELETE FROM worker_executions WHERE id IN (SELECT id FROM worker_executions"+
			" WHERE started_at < ? ORDER BY started_at, id LIMIT ?)", before.UnixMicro(), limit)
}

func (w workerStore) TrimExecutions(ctx context.Context, worker string, keep int) (int64, error) {
	return w.s.Exec(ctx, "trim worker executions",
		"DELETE FROM worker_executions WHERE worker_key = ? AND id NOT IN (SELECT id FROM worker_executions"+
			" WHERE worker_key = ? ORDER BY started_at DESC, id DESC LIMIT ?)", worker, worker, max(keep, 0))
}
