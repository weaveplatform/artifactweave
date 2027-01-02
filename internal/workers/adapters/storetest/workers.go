package storetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// runWorkers covers Workers (decision 0026).
func runWorkers(t *testing.T, newStore Factory) {
	t.Run("Workers", func(t *testing.T) { testWorkers(t, newStore(t)) })
	t.Run("WorkerState", func(t *testing.T) { testWorkerState(t, newStore(t)) })
	t.Run("WorkerSecrets", func(t *testing.T) { testWorkerSecrets(t, newStore(t)) })
	t.Run("WorkerExecutions", func(t *testing.T) { testWorkerExecutions(t, newStore(t)) })
	t.Run("WorkerExecutionErrorText", func(t *testing.T) { testWorkerExecutionErrorText(t, newStore(t)) })
	t.Run("WorkerExecutionQueries", func(t *testing.T) { testWorkerExecutionQueries(t, newStore(t)) })
	t.Run("WorkerBackoff", func(t *testing.T) { testWorkerBackoff(t, newStore(t)) })
	t.Run("WorkerLock", func(t *testing.T) { testWorkerLock(t, newStore(t)) })
	t.Run("WorkerProperties", func(t *testing.T) { testWorkerProperties(t, newStore(t)) })
	t.Run("WorkerDefinitionRoundTrip", func(t *testing.T) { testWorkerDefinitionRoundTrip(t, newStore(t)) })
	t.Run("WorkerChains", func(t *testing.T) { testWorkerChains(t, newStore(t)) })
}

func ptr[T any](v T) *T { return &v }

// fxWorker builds a worker.
func fxWorker(key string, action model.WorkerAction) model.Worker {
	return model.Worker{
		Key:         key,
		Action:      action,
		SourceCode:  "export default async (ctx, data) => ({ status: 'DOWNLOAD_PROCEED' });",
		Enabled:     true,
		Description: "worker " + key,
		Filter: model.WorkerFilter{
			Present: true, RepoKeys: []string{"libs"}, IncludePatterns: []string{"**/*.jar"},
			AnyLocal: ptr(true),
		},
		ProgramHash: "sha256:abc",
		Created:     storekit.At(1),
		Updated:     storekit.At(2),
	}
}

func testWorkerProperties(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	storekit.Must(t, ws.Create(ctx, fxWorker("w", "AFTER_CREATE")))
	x := fxWorker("x", "AFTER_CREATE")
	x.Properties = map[string]string{"team": "build"}
	storekit.Must(t, ws.Create(ctx, x))
	storekit.Same(
		t,
		"Properties of a new worker",
		map[string]string{},
		storekit.Get[map[string]string](t)(ws.Properties(ctx, "w")),
	)
	storekit.Must(t, ws.PutProperty(ctx, "w", "env", "dev"))
	storekit.Must(t, ws.PutProperty(ctx, "w", "env", "prod"))
	storekit.Must(t, ws.PutProperty(ctx, "w", "owner", "ops"))
	storekit.Same(t, "Properties", map[string]string{"env": "prod", "owner": "ops"},
		storekit.Get[map[string]string](t)(ws.Properties(ctx, "w")))
	storekit.Same(t, "Properties of another worker", map[string]string{"team": "build"},
		storekit.Get[map[string]string](t)(ws.Properties(ctx, "x")))
	// Get and List read the properties back with the worker.
	storekit.Same(t, "Get's properties", map[string]string{"env": "prod", "owner": "ops"},
		storekit.Get[model.Worker](t)(ws.Get(ctx, "w")).Properties)
	listed := storekit.Get[[]model.Worker](t)(ws.List(ctx, port.WorkerFilter{}))
	if len(listed) != 2 || listed[0].Properties["owner"] != "ops" || listed[1].Properties["team"] != "build" {
		t.Fatalf("List's properties: %+v", listed)
	}
	if got := storekit.Get[[]model.Worker](t)(ws.List(ctx, port.WorkerFilter{Limit: 1})); len(got) != 1 ||
		got[0].Properties["env"] != "prod" {
		t.Fatalf("List(limit)'s properties: %+v", got)
	}
	storekit.Must(t, ws.DeleteProperty(ctx, "w", "owner"))
	storekit.WantErr(t, ws.DeleteProperty(ctx, "w", "owner"), kernel.ErrNotFound)
	storekit.Same(t, "Properties after delete", map[string]string{"env": "prod"},
		storekit.Get[map[string]string](t)(ws.Properties(ctx, "w")))
	storekit.WantErr(t, ws.PutProperty(ctx, "nope", "k", "v"), kernel.ErrNotFound)
	_, err := ws.Properties(ctx, "nope")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// Update replaces the set; nil clears it.
	w := storekit.Get[model.Worker](t)(ws.Get(ctx, "w"))
	w.Properties = map[string]string{"stage": "qa"}
	storekit.Must(t, ws.Update(ctx, w))
	storekit.Same(t, "Properties after update", map[string]string{"stage": "qa"},
		storekit.Get[map[string]string](t)(ws.Properties(ctx, "w")))
	w.Properties = nil
	storekit.Must(t, ws.Update(ctx, w))
	if got := storekit.Get[model.Worker](t)(ws.Get(ctx, "w")); got.Properties != nil {
		t.Fatalf("Properties after clearing: %v", got.Properties)
	}

	// Properties go with the worker.
	storekit.Must(t, ws.Delete(ctx, "x"))
	storekit.Must(t, ws.Create(ctx, fxWorker("x", "AFTER_CREATE")))
	storekit.Same(
		t,
		"Properties of a recreated worker",
		map[string]string{},
		storekit.Get[map[string]string](t)(ws.Properties(ctx, "x")),
	)
}

// testWorkerDefinitionRoundTrip: a definition reads back exactly as it was
// stored, as the Terraform provider needs: a switch stored false stays false
// and one never sent stays absent, an empty list stays empty and an absent
// one absent, an absent filter stays absent, and the schedule, version and
// creator are kept.
func testWorkerDefinitionRoundTrip(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	full := fxWorker("full", "BEFORE_DOWNLOAD")
	full.Filter = model.WorkerFilter{
		Present: true, RepoKeys: []string{}, IncludePatterns: nil, ExcludePatterns: []string{"*.tmp"},
		AnyLocal: ptr(false), AnyRemote: ptr(true),
	}
	full.CreatedBy, full.ProjectKey, full.Shared, full.Debug = "deployer", "p1", true, true
	full.Version = &model.WorkerVersion{Number: "1.2.0", CommitSha: "abc123", Description: "first"}
	full.Properties = map[string]string{"env": "prod"}
	cron := fxWorker("cron", "SCHEDULED_EVENT")
	cron.Filter = model.WorkerFilter{}
	cron.Schedule = &model.Schedule{Cron: "*/5 * * * *", Timezone: "Europe/Paris"}
	bare := fxWorker("bare", "GENERIC_EVENT")
	bare.Filter = model.WorkerFilter{}
	for _, w := range []model.Worker{full, cron, bare} {
		storekit.Must(t, ws.Create(ctx, w))
		storekit.Same(t, "Get "+w.Key, w, storekit.Get[model.Worker](t)(ws.Get(ctx, w.Key)))
	}
	// storekit.Same equates nil with empty, which is the difference this
	// subtest is about.
	f := storekit.Get[model.Worker](t)(ws.Get(ctx, full.Key)).Filter
	if !f.Present || f.RepoKeys == nil || len(f.RepoKeys) != 0 || f.IncludePatterns != nil ||
		f.AnyLocal == nil || *f.AnyLocal || f.AnyFederated != nil {
		t.Fatalf("tri-state filter read back as %+v", f)
	}
	if got := storekit.Get[model.Worker](t)(ws.Get(ctx, bare.Key)); got.Filter.Present ||
		got.Schedule != nil || got.Version != nil {
		t.Fatalf("absent filter, schedule and version read back as %+v", got)
	}
	storekit.Same(t, "List", []model.Worker{bare, cron, full},
		storekit.Get[[]model.Worker](t)(ws.List(ctx, port.WorkerFilter{})))

	// An update replaces every field, the version and the filter included.
	full.Version, full.Filter, full.Schedule = nil, model.WorkerFilter{Present: true}, nil
	full.Properties = nil
	storekit.Must(t, ws.Update(ctx, full))
	storekit.Same(t, "Get after update", full, storekit.Get[model.Worker](t)(ws.Get(ctx, full.Key)))
}

func testWorkers(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	w := fxWorker("block-snapshots", "BEFORE_DOWNLOAD")
	storekit.Must(t, ws.Create(ctx, w))
	storekit.Same(t, "Get", w, storekit.Get[model.Worker](t)(ws.Get(ctx, w.Key)))
	storekit.WantErr(t, ws.Create(ctx, w), kernel.ErrConflict)
	_, err := ws.Get(ctx, "nope")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	w.Enabled, w.Failures, w.BlockedUntil, w.Debug, w.Shared = false, 3, storekit.At(10), true, true
	w.Filter = model.WorkerFilter{}
	storekit.Must(t, ws.Update(ctx, w))
	storekit.Same(t, "Get after update", w, storekit.Get[model.Worker](t)(ws.Get(ctx, w.Key)))
	storekit.WantErr(t, ws.Update(ctx, fxWorker("nope", "AFTER_CREATE")), kernel.ErrNotFound)

	tag := fxWorker("Tagger", "AFTER_CREATE")
	tag.ProjectKey = "p1"
	storekit.Must(t, ws.Create(ctx, tag))
	storekit.Must(t, ws.Create(ctx, fxWorker("audit", "AFTER_CREATE")))
	keys := func(f port.WorkerFilter) []string {
		workers := storekit.Get[[]model.Worker](t)(ws.List(ctx, f))
		out := make([]string, 0, len(workers))
		for _, v := range workers {
			out = append(out, v.Key)
		}
		return out
	}
	storekit.Same(
		t,
		"List",
		[]string{"Tagger", "audit", "block-snapshots"},
		keys(port.WorkerFilter{}),
	)
	storekit.Same(
		t,
		"List(action)",
		[]string{"Tagger", "audit"},
		keys(port.WorkerFilter{Action: "AFTER_CREATE"}),
	)
	storekit.Same(
		t,
		"List(project)",
		[]string{"Tagger"},
		keys(port.WorkerFilter{ProjectKey: "p1"}),
	)
	storekit.Same(
		t,
		"List(enabled)",
		[]string{"Tagger", "audit"},
		keys(port.WorkerFilter{EnabledOnly: true}),
	)
	storekit.Same(t, "List(limit)", []string{"Tagger"}, keys(port.WorkerFilter{Limit: 1}))
	storekit.Same(
		t,
		"List(action, limit)",
		[]string{"Tagger", "audit"},
		keys(port.WorkerFilter{Action: "AFTER_CREATE", Limit: 5}),
	)

	storekit.Must(t, ws.Delete(ctx, "audit"))
	_, err = ws.Get(ctx, "audit")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ws.Delete(ctx, "audit"), kernel.ErrNotFound)
}

func testWorkerState(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	storekit.Must(t, ws.Create(ctx, fxWorker("w", "AFTER_CREATE")))
	storekit.Same(
		t,
		"State of a new worker",
		map[string]string{},
		storekit.Get[map[string]string](t)(ws.State(ctx, "w")),
	)
	storekit.Must(t, ws.SetState(ctx, "w", "count", "1"))
	storekit.Must(t, ws.SetState(ctx, "w", "count", "2"))
	storekit.Must(t, ws.SetState(ctx, "w", "last", "lib.jar"))
	storekit.Same(
		t,
		"State",
		map[string]string{"count": "2", "last": "lib.jar"},
		storekit.Get[map[string]string](t)(ws.State(ctx, "w")),
	)
	storekit.Must(t, ws.DeleteState(ctx, "w", "last"))
	storekit.Must(t, ws.DeleteState(ctx, "w", "last"))
	storekit.Same(
		t,
		"State after delete",
		map[string]string{"count": "2"},
		storekit.Get[map[string]string](t)(ws.State(ctx, "w")),
	)
	storekit.WantErr(t, ws.SetState(ctx, "nope", "k", "v"), kernel.ErrNotFound)
	_, err := ws.State(ctx, "nope")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// State goes with the worker.
	storekit.Must(t, ws.Delete(ctx, "w"))
	storekit.Must(t, ws.Create(ctx, fxWorker("w", "AFTER_CREATE")))
	storekit.Same(
		t,
		"State of a recreated worker",
		map[string]string{},
		storekit.Get[map[string]string](t)(ws.State(ctx, "w")),
	)
}

func testWorkerSecrets(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	storekit.Must(t, ws.Create(ctx, fxWorker("w", "AFTER_CREATE")))
	storekit.Must(t, ws.Create(ctx, fxWorker("x", "AFTER_CREATE")))
	storekit.Same(
		t,
		"Secrets of a new worker",
		map[string]string{},
		storekit.Get[map[string]string](t)(ws.Secrets(ctx, "w")),
	)
	storekit.Must(t, ws.PutSecret(ctx, "w", "token", "s3cret"))
	storekit.Must(t, ws.PutSecret(ctx, "w", "token", "rotated"))
	storekit.Must(t, ws.PutSecret(ctx, "w", "slack", "xoxb-1"))
	storekit.Must(t, ws.PutSecret(ctx, "x", "token", "other"))
	storekit.Same(t, "Secrets", map[string]string{"token": "rotated", "slack": "xoxb-1"},
		storekit.Get[map[string]string](t)(ws.Secrets(ctx, "w")))
	storekit.Same(t, "Secrets of another worker", map[string]string{"token": "other"},
		storekit.Get[map[string]string](t)(ws.Secrets(ctx, "x")))
	storekit.Must(t, ws.DeleteSecret(ctx, "w", "slack"))
	storekit.WantErr(t, ws.DeleteSecret(ctx, "w", "slack"), kernel.ErrNotFound)
	storekit.Same(t, "Secrets after delete", map[string]string{"token": "rotated"},
		storekit.Get[map[string]string](t)(ws.Secrets(ctx, "w")))
	storekit.WantErr(t, ws.PutSecret(ctx, "nope", "k", "v"), kernel.ErrNotFound)
	_, err := ws.Secrets(ctx, "nope")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// Secrets go with the worker.
	storekit.Must(t, ws.Delete(ctx, "w"))
	storekit.Must(t, ws.Create(ctx, fxWorker("w", "AFTER_CREATE")))
	storekit.Same(
		t,
		"Secrets of a recreated worker",
		map[string]string{},
		storekit.Get[map[string]string](t)(ws.Secrets(ctx, "w")),
	)
}

// testWorkerExecutionErrorText: a failed execution is recorded whatever its
// error's text holds; PostgreSQL refuses a NUL and invalid UTF-8 (#2898).
func testWorkerExecutionErrorText(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	storekit.Must(t, ws.Create(ctx, fxWorker("w", "AFTER_CREATE")))
	e := model.WorkerExecution{
		ID: "e", TraceID: "e", WorkerKey: "w", Action: "AFTER_CREATE", Trigger: model.TriggerEvent,
		Status: model.StatusFailure, Started: storekit.At(1), Ended: storekit.At(2),
		Error: storekit.ErrorText, ErrorCode: model.CodeScriptError,
	}
	storekit.Must(t, ws.AddExecution(ctx, e))
	e.Error = storekit.StoredErrorText
	storekit.Same(t, "Execution", e, storekit.Get[model.WorkerExecution](t)(ws.Execution(ctx, "e")))
}

func testWorkerExecutions(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	storekit.Must(t, ws.Create(ctx, fxWorker("a", "BEFORE_DOWNLOAD")))
	storekit.Must(t, ws.Create(ctx, fxWorker("b", "AFTER_CREATE")))
	exec := func(id, worker string, started time.Time) model.WorkerExecution {
		return model.WorkerExecution{
			ID: id, WorkerKey: worker, Action: "BEFORE_DOWNLOAD", Trigger: model.TriggerEvent,
			Status: model.StatusSuccess, Started: started, Ended: started.Add(2 * time.Second),
			Duration: 1234567890 * time.Nanosecond, // 1234.56789 ms: stored as 1234 ms
			Payload:  []byte(`{"repoKey":"libs"}`), Result: []byte(`{"status":"DOWNLOAD_PROCEED"}`),
			Logs: []byte(`[{"level":"info","message":"line 1"}]`), TraceID: "trace-" + id,
			TriggeredBy: "admin", ExecutedVersion: "1.0.0",
		}
	}
	e1, e2, e3 := exec("e1", "a", storekit.At(1)), exec("e2", "a", storekit.At(3)), exec("e3", "b", storekit.At(2))
	// e2 and e4 start in the same microsecond; the higher ID lists first.
	e4, e5 := exec("e4", "a", storekit.At(3)), exec("e5", "b", storekit.At(4))
	e5.Status, e5.Error, e5.ErrorCode = model.StatusFailure, "Worker execution timeout", model.CodeExecutionTimeout
	e5.Payload, e5.Result, e5.Logs, e5.Ended, e5.TraceID = nil, nil, nil, time.Time{}, ""
	e5.Trigger, e5.ProjectKey, e5.Truncated = model.TriggerScheduled, "proj", true
	for _, e := range []model.WorkerExecution{e3, e1, e4, e2, e5} {
		storekit.Must(t, ws.AddExecution(ctx, e))
	}
	storekit.Same(t, "Execution", e1, storekit.Get[model.WorkerExecution](t)(ws.Execution(ctx, "e1")))
	storekit.Same(t, "Execution without a trace", e5, storekit.Get[model.WorkerExecution](t)(ws.Execution(ctx, "e5")))
	if got := storekit.Get[model.WorkerExecution](t)(ws.Execution(ctx, "e1")); got.Duration != 1234*time.Millisecond {
		t.Fatalf("Duration = %v, want 1.234s", got.Duration)
	}
	storekit.WantErr(t, ws.AddExecution(ctx, e1), kernel.ErrConflict)
	// Another execution with e1's trace id conflicts too; two without one
	// (e5 and e6) never do.
	dup := exec("e9", "a", storekit.At(1))
	dup.TraceID = e1.TraceID
	storekit.WantErr(t, ws.AddExecution(ctx, dup), kernel.ErrConflict)
	e6 := exec("e6", "b", storekit.At(0))
	e6.TraceID = ""
	storekit.Must(t, ws.AddExecution(ctx, e6))
	storekit.WantErr(t, ws.AddExecution(ctx, exec("e9", "nope", storekit.At(1))), kernel.ErrNotFound)
	_, err := ws.Execution(ctx, "nope")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	storekit.Same(t, "ExecutionByTrace", e2,
		storekit.Get[model.WorkerExecution](t)(ws.ExecutionByTrace(ctx, "trace-e2")))
	_, err = ws.ExecutionByTrace(ctx, "trace-nope")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = ws.ExecutionByTrace(ctx, "")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	ids := func(q port.ExecutionQuery) []string {
		executions := storekit.Pages(t, 2, func(p kernel.Page) ([]model.WorkerExecution, string, error) {
			q.Page = p
			return ws.Executions(ctx, q)
		})
		out := make([]string, 0, len(executions))
		for _, v := range executions {
			out = append(out, v.ID)
		}
		return out
	}
	all := port.ExecutionQuery{IncludeTests: true}
	storekit.Same(t, "Executions", []string{"e5", "e4", "e2", "e3", "e1", "e6"}, ids(all))
	storekit.Same(t, "Executions(a)", []string{"e4", "e2", "e1"}, ids(port.ExecutionQuery{Worker: "a", IncludeTests: true}))
	storekit.Same(t, "Executions(b) full records", []model.WorkerExecution{e5, e3},
		storekit.Pages(t, 1, func(p kernel.Page) ([]model.WorkerExecution, string, error) {
			return ws.Executions(ctx, port.ExecutionQuery{Worker: "b", From: storekit.At(1), Page: p})
		}))
	_, _, err = ws.Executions(ctx, port.ExecutionQuery{Page: kernel.Page{After: kernel.Cursor("x", "e1")}})
	storekit.WantErr(t, err, kernel.ErrInvalidCursor)
	_, _, err = ws.Executions(ctx, port.ExecutionQuery{Page: kernel.Page{After: "%%%"}})
	storekit.WantErr(t, err, kernel.ErrInvalidCursor)

	n, err := ws.PruneExecutions(ctx, storekit.At(3), 0)
	storekit.Must(t, err)
	if n != 3 {
		t.Fatalf("PruneExecutions removed %d, want 3", n)
	}
	storekit.Same(t, "Executions after prune", []string{"e5", "e4", "e2"}, ids(all))

	// Executions go with the worker.
	storekit.Must(t, ws.Delete(ctx, "a"))
	storekit.Same(t, "Executions after deleting a worker", []string{"e5"}, ids(all))
	_, err = ws.Execution(ctx, "e4")
	storekit.WantErr(t, err, kernel.ErrNotFound)
}

// testWorkerExecutionQueries covers the history filters EXE-02's
// execution_history applies, the batched prune and the per-worker trim.
func testWorkerExecutionQueries(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	a, b := fxWorker("a", "BEFORE_DOWNLOAD"), fxWorker("b", "AFTER_CREATE")
	b.ProjectKey = "proj"
	storekit.Must(t, ws.Create(ctx, a))
	storekit.Must(t, ws.Create(ctx, b))
	add := func(id, worker string, minute int, test bool) {
		t.Helper()
		project := ""
		if worker == "b" {
			project = "proj"
		}
		storekit.Must(t, ws.AddExecution(ctx, model.WorkerExecution{
			ID: id, TraceID: id, WorkerKey: worker, Status: model.StatusSuccess,
			Started: storekit.At(minute), TestRun: test, ProjectKey: project,
		}))
	}
	add("a1", "a", 1, false)
	add("a2", "a", 2, true)
	add("a3", "a", 3, false)
	add("a4", "a", 4, false)
	add("b1", "b", 1, false)
	add("b2", "b", 5, true)
	ids := func(q port.ExecutionQuery) []string {
		executions := storekit.Pages(t, 2, func(p kernel.Page) ([]model.WorkerExecution, string, error) {
			q.Page = p
			return ws.Executions(ctx, q)
		})
		out := make([]string, 0, len(executions))
		for _, v := range executions {
			out = append(out, v.ID)
		}
		return out
	}
	storekit.Same(t, "test runs left out", []string{"a4", "a3", "b1", "a1"}, ids(port.ExecutionQuery{}))
	storekit.Same(t, "test runs included", []string{"b2", "a4", "a3", "a2", "b1", "a1"},
		ids(port.ExecutionQuery{IncludeTests: true}))
	storekit.Same(t, "one project", []string{"b2", "b1"}, ids(port.ExecutionQuery{ProjectKey: "proj", IncludeTests: true}))
	storekit.Same(t, "a window, both ends inclusive", []string{"a3", "a2"},
		ids(port.ExecutionQuery{Worker: "a", IncludeTests: true, From: storekit.At(2), To: storekit.At(3)}))

	// A batch removes the oldest first and no more than its limit.
	n, err := ws.PruneExecutions(ctx, storekit.At(4), 2)
	storekit.Must(t, err)
	if n != 2 {
		t.Fatalf("PruneExecutions(limit 2) removed %d", n)
	}
	storekit.Same(t, "after one batch", []string{"b2", "a4", "a3", "a2"}, ids(port.ExecutionQuery{IncludeTests: true}))

	// A trim keeps a worker's newest, test runs included, and leaves the
	// other workers alone.
	n, err = ws.TrimExecutions(ctx, "a", 1)
	storekit.Must(t, err)
	if n != 2 {
		t.Fatalf("TrimExecutions removed %d, want 2", n)
	}
	n, err = ws.TrimExecutions(ctx, "a", 5)
	storekit.Must(t, err)
	if n != 0 {
		t.Fatalf("TrimExecutions under the cap removed %d", n)
	}
	storekit.Same(t, "after trim", []string{"b2", "a4"}, ids(port.ExecutionQuery{IncludeTests: true}))
	n, err = ws.TrimExecutions(ctx, "b", 0)
	storekit.Must(t, err)
	if n != 1 {
		t.Fatalf("TrimExecutions(keep 0) removed %d, want 1", n)
	}
}

// testWorkerLock covers Lock: it needs a transaction, reads the worker with
// its properties, and holds off a write to that worker until the
// transaction ends, so the schedule observer configures from a row no edit
// can overtake.
func testWorkerLock(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	w := fxWorker("a", "SCHEDULED_EVENT")
	w.Properties = map[string]string{"team": "ops"}
	storekit.Must(t, ws.Create(ctx, w))
	_, err := ws.Lock(ctx, "a")
	storekit.WantErr(t, err, kernel.ErrInvalid)
	storekit.WantErr(t, s.Tx(ctx, func(ctx context.Context) error {
		_, err := ws.Lock(ctx, "missing")
		return err //nolint:wrapcheck // the test checks the store's own error
	}), kernel.ErrNotFound)
	written := make(chan error, 1)
	storekit.Must(t, s.Tx(ctx, func(tctx context.Context) error {
		got, err := ws.Lock(tctx, "a")
		if err != nil {
			return err //nolint:wrapcheck // the test checks the store's own error
		}
		if got.Description != w.Description || got.Properties["team"] != "ops" {
			t.Errorf("Lock read %+v", got)
		}
		go func() {
			changed := got
			changed.Description = "changed"
			written <- ws.Update(ctx, changed)
		}()
		// A write that finished while the lock is held would let an older
		// configuration overtake a newer one. Waiting can only miss a
		// broken lock, never fail a working one.
		select {
		case err := <-written:
			t.Errorf("an update finished under the lock: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		return nil
	}))
	storekit.Must(t, <-written)
	storekit.Same(t, "the description after the lock", "changed",
		storekit.Get[model.Worker](t)(ws.Get(ctx, "a")).Description)
}

// testWorkerBackoff covers RecordFailure and ClearFailures: the rule is
// model.Worker.Fail's, and concurrent failures all count under the row
// lock.
func testWorkerBackoff(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	storekit.Must(t, ws.Create(ctx, fxWorker("a", "BEFORE_DOWNLOAD")))
	now := storekit.At(10).UTC().Truncate(time.Microsecond)
	const n = model.BackoffFailures - 1
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			_, err := ws.RecordFailure(ctx, "a", now)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		storekit.Must(t, err)
	}
	got := storekit.Get[model.Worker](t)(ws.Get(ctx, "a"))
	if got.Failures != n || !got.FailureWindowStart.Equal(now) || !got.BackoffResetAt.Equal(now) || got.Blocked(now) {
		t.Fatalf("after %d concurrent failures: %+v", n, got)
	}
	blocked := storekit.Get[model.Worker](t)(ws.RecordFailure(ctx, "a", now))
	if blocked.BackoffLevel != 1 || !blocked.BlockedUntil.Equal(now.Add(2*time.Second)) || blocked.Failures != 0 {
		t.Fatalf("the tenth failure: %+v", blocked)
	}
	storekit.Same(t, "the saved worker", blocked, storekit.Get[model.Worker](t)(ws.Get(ctx, "a")))
	storekit.Must(t, ws.ClearFailures(ctx, "a"))
	cleared := storekit.Get[model.Worker](t)(ws.Get(ctx, "a"))
	if cleared.Failures != 0 || cleared.BackoffLevel != 0 || !cleared.BlockedUntil.IsZero() ||
		!cleared.FailureWindowStart.IsZero() || !cleared.BackoffResetAt.IsZero() {
		t.Fatalf("after ClearFailures: %+v", cleared)
	}
	_, err := ws.RecordFailure(ctx, "nope", now)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ws.ClearFailures(ctx, "nope"), kernel.ErrNotFound)
}
