package execute

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

func metricFixture(t *testing.T) (*fixture, *observe.Telemetry) {
	t.Helper()
	tel := observetest.New(t)
	f := newFixture(t, nil)
	d := f.engine.d
	d.Meters = tel.Meters()
	f.engine = New(d)
	return f, tel
}

func executionLabels(key, trigger, outcome string) map[string]string {
	return map[string]string{"worker": key, "action": "BEFORE_DOWNLOAD", "trigger": trigger, "outcome": outcome}
}

func TestUnitExecutionMetrics(t *testing.T) {
	f, tel := metricFixture(t)
	w := f.save(t, downloadWorker("guard"))
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		observetest.Collect(t, tel).CheckValue(t, "jfwks_execution_processing_count", nil, 1)
		return model.RunOutput{
			Value: json.RawMessage(`{"status":1}`), CPU: 125 * time.Millisecond, PeakHeap: 1024, Queued: 250 * time.Millisecond,
			Ran: 500 * time.Millisecond, Logs: []model.LogEntry{{Message: "never recorded"}},
		}, nil
	}
	out, err := f.engine.Run(t.Context(), w, model.TriggerEvent, nil, RunOptions{TriggeredBy: "private"})
	if err != nil || !out.Ran || out.Failed() || len(out.Logs) != 0 || len(f.history(t)) != 0 || f.log.Len() != 0 {
		t.Fatalf("non-debug run = %+v, %v, log %s", out, err, f.log)
	}
	got := observetest.Collect(t, tel)
	got.CheckValue(t, "artifactweave_workers_executions_total", executionLabels(w.Key, "event", "success"), 1)
	labels := map[string]string{"worker": w.Key}
	full := map[string]string{"worker": w.Key, "action": string(w.Action)}
	got.CheckValue(t, "artifactweave_workers_execution_duration_seconds_count", full, 1)
	got.CheckValue(t, "artifactweave_workers_execution_duration_seconds_sum", full, .5)
	got.CheckValue(t, "artifactweave_workers_execution_queued_seconds_sum", labels, .25)
	got.CheckValue(t, "artifactweave_workers_execution_cpu_seconds_total", labels, .125)
	got.CheckValue(t, "artifactweave_workers_execution_peak_heap_bytes", labels, 1024)
	for name, want := range map[string]float64{
		"jfwks_execution_processing_count": 0, "jfwks_execution_count_count": 1, "jfwks_execution_success_count": 1,
		"jfwks_execution_cpu_time_count": 125, "jfwks_execution_time_count": 500,
	} {
		got.CheckValue(t, name, nil, want)
	}
	if got.Type("jfwks_execution_processing_count") != "gauge" {
		t.Error("processing must be a gauge")
	}
}

func TestUnitExecutionOutcomes(t *testing.T) {
	f, tel := metricFixture(t)
	w := f.save(t, downloadWorker("guard"))
	for code, outcome := range map[string]string{
		model.CodeScriptError: "script_error", model.CodeExecutionTimeout: "execution_timeout",
		model.CodeQueueTimeout: "queue_timeout", "WORKER_PRIVATE": "other",
	} {
		f.fail(code)
		out, err := f.engine.Run(t.Context(), w, model.TriggerEvent, nil, RunOptions{})
		if out.ErrorCode != code || (code == model.CodeQueueTimeout) != errors.Is(err, ErrRetry) {
			t.Fatalf("run = %+v, %v", out, err)
		}
		observetest.Collect(t, tel).CheckValue(t, "artifactweave_workers_executions_total", executionLabels(w.Key, "event", outcome), 1)
	}
	got := observetest.Collect(t, tel)
	got.CheckValue(t, "jfwks_execution_count_count", nil, 4)
	got.CheckValue(t, "jfwks_execution_failure_count", nil, 4)
	if _, ok := got.Value("artifactweave_workers_executions_total", executionLabels(w.Key, "event", "internal_error")); ok {
		t.Error("retried queue timeout counted twice")
	}
}

func TestUnitEveryCodeHasAnOutcome(t *testing.T) {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, repopath.Path(t, "internal/workers/core/model/codes.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg := types.Config{}
	pkg, err := cfg.Check("model", fs, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, name := range pkg.Scope().Names() {
		c, ok := pkg.Scope().Lookup(name).(*types.Const)
		if !ok || !strings.HasPrefix(name, "Code") {
			continue
		}
		count++
		code := constant.StringVal(c.Val())
		if got, want := executionOutcome(code), strings.ToLower(strings.TrimPrefix(code, "WORKER_")); got != want {
			t.Errorf("%s maps to %q, want %q", name, got, want)
		}
	}
	if count == 0 {
		t.Fatal("no model codes found")
	}
}

func TestUnitInfrastructureErrorIsCountedOnce(t *testing.T) {
	f, tel := metricFixture(t)
	w := f.save(t, downloadWorker("guard"))
	f.engine.d.Store = brokenStore{f.store}
	if _, err := f.engine.Run(t.Context(), w, model.TriggerEvent, nil, RunOptions{}); !errors.Is(err, ErrRetry) {
		t.Fatal(err)
	}
	got := observetest.Collect(t, tel)
	got.CheckValue(t, "artifactweave_workers_executions_total", executionLabels(w.Key, "event", "internal_error"), 1)
	got.CheckValue(t, "jfwks_execution_processing_count", nil, 0)
	if got.Has("jfwks_execution_count_count") || got.Has("artifactweave_workers_execution_duration_seconds") || f.sandbox.count() != 0 {
		t.Fatalf("state read failure recorded a completed run: %v", got.Names())
	}
}

func TestUnitTestRunsAreLabelled(t *testing.T) {
	f, tel := metricFixture(t)
	saved := f.save(t, downloadWorker("_unsaved"))
	for _, key := range []string{"", "not-saved", "_unsaved"} {
		w := downloadWorker(key)
		out, err := f.engine.Run(t.Context(), w, model.TriggerTest, nil, RunOptions{TestRun: true, Unsaved: key != saved.Key, Code: saved.SourceCode})
		if err != nil || !out.Ran || out.Failed() {
			t.Fatalf("test = %+v, %v", out, err)
		}
	}
	got := observetest.Collect(t, tel)
	got.CheckValue(t, "artifactweave_workers_executions_total", executionLabels("_unsaved", "test", "success"), 2)
	got.CheckValue(t, "artifactweave_workers_executions_total", executionLabels("__unsaved", "test", "success"), 1)
	for _, name := range got.Names() {
		if strings.HasPrefix(name, "jfwks_") {
			t.Errorf("test run added %s", name)
		}
	}
	f.engine.Forget(saved.Key)
	got = observetest.Collect(t, tel)
	got.CheckValue(t, "artifactweave_workers_execution_peak_heap_bytes", map[string]string{"worker": "_unsaved"}, 0)
	if _, ok := got.Value("artifactweave_workers_execution_peak_heap_bytes", map[string]string{"worker": "__unsaved"}); ok {
		t.Error("deleted saved worker still present")
	}
}

func TestUnitDeletedWorkerStopsReporting(t *testing.T) {
	f, tel := metricFixture(t)
	w := f.save(t, downloadWorker("_guard"))
	run := func() {
		t.Helper()
		if _, err := f.engine.Run(t.Context(), w, model.TriggerEvent, nil, RunOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	run()
	observetest.Collect(t, tel).CheckValue(t, "artifactweave_workers_execution_peak_heap_bytes", map[string]string{"worker": "__guard"}, 0)
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		f.engine.Forget(w.Key)
		return model.RunOutput{PeakHeap: 512, Value: json.RawMessage(`{"status":1}`)}, nil
	}
	run()
	got := observetest.Collect(t, tel)
	if got.Has("artifactweave_workers_execution_peak_heap_bytes") {
		t.Error("deleted worker still reported")
	}
	got.CheckValue(t, "artifactweave_workers_executions_total", executionLabels("__guard", "event", "success"), 2)
	got.CheckValue(t, "artifactweave_workers_execution_duration_seconds_count", map[string]string{"worker": "__guard", "action": string(w.Action)}, 2)
}

func TestUnitSkippedRunsAreCounted(t *testing.T) {
	f, tel := metricFixture(t)
	for _, reason := range []string{"chain", "depth", "disabled", "blocked", "project", "filter"} {
		w := downloadWorker("guard")
		ctx := t.Context()
		opts := RunOptions{}
		var wantErr error
		switch reason {
		case "chain":
			ctx = workersapi.WithChain(ctx, workersapi.Chain{w.Key})
		case "depth":
			ctx = workersapi.WithChain(ctx, make(workersapi.Chain, f.engine.limits.MaxCallDepth))
		case "disabled":
			w.Enabled = false
			wantErr = ErrNotRunnable
		case "blocked":
			w.BlockedUntil = t0.Add(time.Hour)
			wantErr = ErrBlocked
		case "project":
			w.ProjectKey = "private"
			opts.Target = &Target{RepoKey: "libs", Path: "a.jar"}
		case "filter":
			opts.Target = &Target{RepoKey: "other"}
		}
		if out, err := f.engine.Run(ctx, w, model.TriggerEvent, nil, opts); out.Ran || !errors.Is(err, wantErr) {
			t.Fatalf("%s: %+v, %v", reason, out, err)
		}
		got := observetest.Collect(t, tel)
		got.CheckValue(t, "artifactweave_workers_skipped_total", map[string]string{"action": string(w.Action), "reason": reason}, 1)
		if len(got.Names()) != 1 || f.sandbox.count() != 0 {
			t.Fatalf("skipped %s: %v", reason, got.Names())
		}
	}
}

// The test service loaded the definition before the delete, but admission
// has not started. A test still runs with empty state in this window.
func TestUnitSavedTestAfterDeleteDoesNotRestorePeak(t *testing.T) {
	f, tel := metricFixture(t)
	w := f.save(t, downloadWorker("removed"))
	if err := f.store.Workers().Delete(t.Context(), w.Key); err != nil {
		t.Fatal(err)
	}
	f.engine.Forget(w.Key)
	out, err := f.engine.Run(t.Context(), w, model.TriggerTest, nil, RunOptions{TestRun: true, Code: w.SourceCode})
	if err != nil || !out.Ran || out.Failed() || f.sandbox.count() != 1 {
		t.Fatalf("test after deletion = %+v, %v", out, err)
	}
	got := observetest.Collect(t, tel)
	got.CheckValue(t, "artifactweave_workers_executions_total", executionLabels(w.Key, "test", "success"), 1)
	if got.Has("artifactweave_workers_execution_peak_heap_bytes") {
		t.Error("a stale saved test restored a deleted gauge")
	}
}
