package execute

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

func yes() *bool { b := true; return &b }

func ptr(s string) *string { return &s }

// downloadWorker is an enabled BEFORE_DOWNLOAD worker for the jar files of
// libs.
func downloadWorker(key string) model.Worker {
	return model.Worker{
		Key: key, Action: "BEFORE_DOWNLOAD", Enabled: true,
		Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}, IncludePatterns: []string{"**/*.jar"}},
	}
}

// TestUnitEngineFilterPreCheck: Wants lists only the enabled workers of the
// action whose filter selects the artifact, an alias answering for its
// action; a worker whose filter does not select the target returns Proceed
// without the sandbox being called.
func TestUnitEngineFilterPreCheck(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	w := f.save(t, downloadWorker("dl"))
	off := downloadWorker("off")
	off.Enabled = false
	f.save(t, off)
	f.save(t, model.Worker{Key: "any", Action: "BEFORE_DOWNLOAD", Enabled: true})
	f.save(t, model.Worker{
		Key: "saved", Action: "AFTER_SAVE", Enabled: true,
		Filter: model.WorkerFilter{Present: true, AnyLocal: yes()},
	})
	keys := func(ws []model.Worker, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, w := range ws {
			out = append(out, w.Key)
		}
		return strings.Join(out, ",")
	}
	if got := keys(f.engine.Wants(ctx, "BEFORE_DOWNLOAD", "libs", repo.Local, "org/acme/a.jar")); got != "any,dl" {
		t.Errorf("Wants(a.jar) = %s", got)
	}
	if got := keys(f.engine.Wants(ctx, "BEFORE_DOWNLOAD", "libs", repo.Local, "notes.txt")); got != "any" {
		t.Errorf("Wants(notes.txt) = %s", got)
	}
	if got := keys(f.engine.Wants(ctx, "AFTER_CREATE", "libs", repo.Local, "a.txt")); got != "saved" {
		t.Errorf("Wants(AFTER_CREATE) = %s, want the AFTER_SAVE worker", got)
	}
	out, err := f.engine.Run(ctx, w, model.TriggerEvent, json.RawMessage(`{}`),
		RunOptions{Target: &Target{RepoKey: "libs", Class: repo.Local, Path: "notes.txt"}})
	if err != nil || out.Decision != model.Proceed || out.Ran || f.sandbox.count() != 0 {
		t.Fatalf("a non-matching target: %+v %v, %d sandbox calls", out, err, f.sandbox.count())
	}
	out, err = f.engine.Run(ctx, w, model.TriggerEvent, json.RawMessage(`{}`),
		RunOptions{Target: &Target{RepoKey: "libs", Class: repo.Local, Path: "a.jar"}})
	if err != nil || !out.Ran || f.sandbox.count() != 1 {
		t.Fatalf("a matching target: %+v %v, %d sandbox calls", out, err, f.sandbox.count())
	}
}

// TestUnitEngineWantsStoreFailure: a store that cannot list workers fails
// the pre-check.
func TestUnitEngineWantsStoreFailure(t *testing.T) {
	f := newFixture(t, nil)
	f.engine.d.Store = brokenStore{f.store}
	if _, err := f.engine.Wants(t.Context(), "BEFORE_DOWNLOAD", "libs", repo.Local, "a.jar"); !errors.Is(err, errBroken) {
		t.Fatalf("Wants = %v", err)
	}
}

// TestUnitEngineDisabledAndBlocked: a disabled worker runs only in a test
// run; a blocked worker is not run, recorded or counted, except in a test
// run.
func TestUnitEngineDisabledAndBlocked(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	off := downloadWorker("off")
	off.Enabled = false
	off = f.save(t, off)
	if out, err := f.engine.Run(ctx, off, model.TriggerEvent, nil, RunOptions{}); !errors.Is(err, ErrNotRunnable) ||
		out.Decision != model.Proceed {
		t.Fatalf("disabled: %+v %v", out, err)
	}
	if _, err := f.engine.Run(ctx, off, model.TriggerTest, nil, RunOptions{TestRun: true}); err != nil {
		t.Fatalf("a test of a disabled worker: %v", err)
	}
	blocked := downloadWorker("blocked")
	blocked.BlockedUntil = t0.Add(time.Minute)
	blocked = f.save(t, blocked)
	if _, err := f.engine.Run(ctx, blocked, model.TriggerEvent, nil, RunOptions{}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("blocked: %v", err)
	}
	if got := f.get(t, "blocked"); got.Failures != 0 {
		t.Fatalf("a blocked run counted: %+v", got)
	}
	if _, err := f.engine.Run(ctx, blocked, model.TriggerTest, nil, RunOptions{TestRun: true}); err != nil {
		t.Fatalf("a test of a blocked worker: %v", err)
	}
	if n := f.sandbox.count(); n != 2 {
		t.Fatalf("%d sandbox calls, want the two test runs", n)
	}
	if h := f.history(t); len(h) != 0 {
		t.Fatalf("recorded %+v", h)
	}
}

// TestUnitEngineCallChain: a worker already on the call chain is skipped
// at once, so a BEFORE_DOWNLOAD worker that downloads a matching file
// through platformHttp completes instead of waiting for its own slot; with
// max_call_depth 2, of three workers each triggering the next, the third
// is not run, is not recorded, and the outer run succeeds.
func TestUnitEngineCallChain(t *testing.T) {
	f := newFixture(t, func(l *workersapi.Limits) { l.MaxCallDepth = 2; l.QueueTimeout = time.Minute })
	ctx := t.Context()
	self := downloadWorker("self")
	self.Debug = true
	self = f.save(t, self)
	// The worker's own download: platformHttp carries the chain with the
	// worker's key last, as runctx's Services does.
	var nested model.Outcome
	var nestedErr error
	f.sandbox.run = func(ctx context.Context, _ model.Program, in model.RunInput, _ port.ContextServices) (model.RunOutput, error) {
		nested, nestedErr = f.engine.Run(workersapi.WithChain(ctx, workersapi.Chain{"self"}), self, model.TriggerEvent,
			nil, RunOptions{Target: &Target{RepoKey: "libs", Class: repo.Local, Path: "a.jar"}})
		return model.RunOutput{Value: json.RawMessage(`{"status":"DOWNLOAD_PROCEED"}`)}, nil
	}
	out, err := f.engine.Run(ctx, self, model.TriggerEvent, nil, RunOptions{})
	if err != nil || out.Failed() || nestedErr != nil || nested.Ran || nested.Decision != model.Proceed {
		t.Fatalf("self download: outer %+v %v, nested %+v %v", out, err, nested, nestedErr)
	}
	if f.sandbox.count() != 1 || len(f.history(t)) != 1 {
		t.Fatalf("%d sandbox calls, %d records; want one each", f.sandbox.count(), len(f.history(t)))
	}

	// Three workers, each triggering the next through platformHttp.
	g := newFixture(t, func(l *workersapi.Limits) { l.MaxCallDepth = 2 })
	chain := map[string]string{"w1": "w2", "w2": "w3"}
	saved := map[string]model.Worker{}
	for _, k := range []string{"w1", "w2", "w3"} {
		w := model.Worker{Key: k, Action: "GENERIC_EVENT", Enabled: true, Debug: true}
		saved[k] = g.save(t, w)
	}
	var ran []string
	var mu sync.Mutex
	g.sandbox.run = func(ctx context.Context, _ model.Program, in model.RunInput, _ port.ContextServices) (model.RunOutput, error) {
		key := in.Data
		mu.Lock()
		ran = append(ran, string(key))
		mu.Unlock()
		if next, ok := chain[string(key)]; ok {
			c := append(workersapi.ChainFrom(ctx), string(key))
			if _, err := g.engine.Run(workersapi.WithChain(ctx, c), saved[next], model.TriggerHTTP,
				json.RawMessage(next), RunOptions{}); err != nil {
				return model.RunOutput{}, err
			}
		}
		return model.RunOutput{Value: json.RawMessage(`{"ok":true}`)}, nil
	}
	out, err = g.engine.Run(ctx, saved["w1"], model.TriggerHTTP, json.RawMessage("w1"), RunOptions{})
	if err != nil || out.Failed() {
		t.Fatalf("outer run: %+v %v", out, err)
	}
	if strings.Join(ran, ",") != "w1,w2" {
		t.Fatalf("ran %v, want w1 and w2", ran)
	}
	var recorded []string
	for _, e := range g.history(t) {
		recorded = append(recorded, e.WorkerKey)
	}
	if strings.Join(recorded, ",") != "w2,w1" && strings.Join(recorded, ",") != "w1,w2" {
		t.Fatalf("recorded %v, want w1 and w2 only", recorded)
	}
	if !strings.Contains(g.log.String(), "worker call depth reached") || !strings.Contains(g.log.String(), "chain=w1>w2") {
		t.Fatalf("no WARN naming the chain: %s", g.log.String())
	}
}

// TestUnitEngineSingleFlight: two runs of one worker execute one after the
// other; a run that waits past workers.queue_timeout fails with
// WORKER_QUEUE_TIMEOUT, which is recorded, wraps ErrRetry and does not
// count towards the back-off.
func TestUnitEngineSingleFlight(t *testing.T) {
	f := newFixture(t, func(l *workersapi.Limits) { l.QueueTimeout = 10 * time.Second })
	ctx := t.Context()
	w := f.save(t, model.Worker{Key: "g", Action: "GENERIC_EVENT", Enabled: true})
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		started <- struct{}{}
		<-release
		return model.RunOutput{Value: json.RawMessage(`1`)}, nil
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := f.engine.Run(ctx, w, model.TriggerHTTP, nil, RunOptions{}); err != nil {
				t.Error(err)
			}
		})
	}
	<-started
	select {
	case <-started:
		t.Fatal("the second run started while the first ran")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	if f.sandbox.most != 1 || f.sandbox.count() != 2 {
		t.Fatalf("%d calls, %d at once", f.sandbox.count(), f.sandbox.most)
	}
	// Every input carries the queue deadline the slot's wait shortened.
	for _, in := range f.sandbox.inputs {
		if in.QueueDeadline.IsZero() {
			t.Fatal("no queue deadline handed to the sandbox")
		}
	}

	// A wait past the queue timeout.
	q := newFixture(t, func(l *workersapi.Limits) { l.QueueTimeout = 50 * time.Millisecond })
	w = q.save(t, model.Worker{Key: "g", Action: "GENERIC_EVENT", Enabled: true})
	hold := make(chan struct{})
	running := make(chan struct{})
	q.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		close(running)
		<-hold
		return model.RunOutput{Value: json.RawMessage(`1`)}, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = q.engine.Run(ctx, w, model.TriggerHTTP, nil, RunOptions{})
	}()
	<-running
	out, err := q.engine.Run(ctx, w, model.TriggerHTTP, nil, RunOptions{})
	close(hold)
	<-done
	if !errors.Is(err, ErrRetry) || out.ErrorCode != model.CodeQueueTimeout ||
		out.ErrorMessage != "Worker waited for too long in the queue" || out.Decision != model.Proceed {
		t.Fatalf("queue timeout: %+v %v", out, err)
	}
	if got := q.get(t, "g"); got.Failures != 0 {
		t.Fatalf("a queue timeout counted: %+v", got)
	}
	h := q.history(t)
	if len(h) != 1 || h[0].ErrorCode != model.CodeQueueTimeout || h[0].Status != model.StatusFailure {
		t.Fatalf("history %+v", h)
	}

	// A caller whose context ends while it waits gets its error, and
	// nothing is recorded.
	c := newFixture(t, nil)
	w = c.save(t, model.Worker{Key: "g", Action: "GENERIC_EVENT", Enabled: true})
	hold, running = make(chan struct{}), make(chan struct{})
	c.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		close(running)
		<-hold
		return model.RunOutput{Value: json.RawMessage(`1`)}, nil
	}
	done = make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.engine.Run(ctx, w, model.TriggerHTTP, nil, RunOptions{})
	}()
	<-running
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.engine.Run(cctx, w, model.TriggerHTTP, nil, RunOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait: %v", err)
	}
	close(hold)
	<-done
}

// TestUnitEngineBeforeDownloadStatuses: each status form normalises to the
// same decision through the engine, and an invalid one is
// WORKER_SCRIPT_ERROR "invalid status for BEFORE_DOWNLOAD".
func TestUnitEngineBeforeDownloadStatuses(t *testing.T) {
	f := newFixture(t, nil)
	w := f.save(t, downloadWorker("dl"))
	for _, c := range []struct {
		value string
		want  model.Decision
		msg   string
	}{
		{`{"status":1}`, model.Proceed, ""},
		{`{"status":"DOWNLOAD_PROCEED"}`, model.Proceed, ""},
		{`{"status":"PROCEED"}`, model.Proceed, ""},
		{`{"status":2,"message":"no"}`, model.Stop, "no"},
		{`{"status":"DOWNLOAD_STOP","message":"no"}`, model.Stop, "no"},
		{`{"status":3,"message":"careful"}`, model.Warn, "careful"},
		{`{"status":"DOWNLOAD_WARN","message":"careful"}`, model.Warn, "careful"},
	} {
		f.answer(c.value)
		out, err := f.engine.Run(t.Context(), w, model.TriggerEvent, nil, RunOptions{})
		if err != nil || out.Failed() || out.Decision != c.want || out.Message != c.msg {
			t.Errorf("%s: %+v %v", c.value, out, err)
		}
	}
	for _, bad := range []string{`{"status":"UPLOAD_STOP"}`, `{"message":"x"}`, `{"status":4}`, `"PROCEED"`} {
		f.answer(bad)
		out, err := f.engine.Run(t.Context(), w, model.TriggerEvent, nil, RunOptions{})
		if err != nil || out.ErrorCode != model.CodeScriptError ||
			out.ErrorMessage != "invalid status for BEFORE_DOWNLOAD" || out.Decision != model.Proceed {
			t.Errorf("%s: %+v %v", bad, out, err)
		}
	}
}

// TestUnitEngineState: state a successful run writes is read by the next
// run; a failing run's state, one over the limits and a test run's are not
// saved, and the previous state remains.
func TestUnitEngineState(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	w := f.save(t, model.Worker{Key: "g", Action: "GENERIC_EVENT", Enabled: true})
	staged := map[string]string{}
	failCode := ""
	f.sandbox.run = func(_ context.Context, _ model.Program, in model.RunInput, _ port.ContextServices) (model.RunOutput, error) {
		if failCode != "" {
			return model.RunOutput{ErrorCode: failCode, ErrorMessage: "boom", StagedState: staged}, nil
		}
		return model.RunOutput{Value: json.RawMessage(`1`), StagedState: staged}, nil
	}
	state := func() map[string]string {
		t.Helper()
		s, err := f.store.Workers().State(ctx, "g")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	run := func(opts RunOptions) model.Outcome {
		t.Helper()
		out, err := f.engine.Run(ctx, w, model.TriggerHTTP, nil, opts)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	staged = map[string]string{"a": "1", "b": "2"}
	run(RunOptions{})
	staged = map[string]string{"a": "1", "c": "3"}
	run(RunOptions{})
	if got := state(); len(got) != 2 || got["a"] != "1" || got["c"] != "3" {
		t.Fatalf("state %v, want a and c", got)
	}
	if in := f.sandbox.inputs[1].State; in["b"] != "2" {
		t.Fatalf("the second run read %v, want the first run's state", in)
	}
	// The same state again writes nothing and keeps it.
	run(RunOptions{})
	failCode = model.CodeScriptError
	staged = map[string]string{"x": "1"}
	run(RunOptions{})
	failCode = ""
	tooMany := map[string]string{}
	for i := range model.MaxWorkerStateItems + 1 {
		tooMany[fmt.Sprint("k", i)] = "v"
	}
	for _, bad := range []map[string]string{
		tooMany,
		{strings.Repeat("k", model.MaxWorkerStateKey+1): "v"},
		{"k": strings.Repeat("v", model.MaxWorkerStateValue+1)},
	} {
		staged = bad
		if out := run(RunOptions{}); out.ErrorCode != model.CodeScriptError {
			t.Fatalf("state over the limits: %+v", out)
		}
	}
	staged = map[string]string{"t": "1"}
	run(RunOptions{TestRun: true})
	// A run that leaves no state at all empties it.
	if got := state(); len(got) != 2 || got["c"] != "3" {
		t.Fatalf("state %v after refused runs, want a and c", got)
	}
	staged = nil
	run(RunOptions{})
	if got := state(); len(got) != 0 {
		t.Fatalf("state %v, want none", got)
	}
}

// TestUnitEngineRecordRule: the record matrix (debug × outcome × test ×
// force), the confirmed history fields, and nothing at all with the
// history disabled.
func TestUnitEngineRecordRule(t *testing.T) {
	for _, c := range []struct {
		debug, fail, test, force bool
		want                     bool
	}{
		{false, false, false, false, false},
		{true, false, false, false, true},
		{false, true, false, false, true},
		{true, true, false, false, true},
		{false, false, false, true, true},
		{false, false, true, false, false},
		{true, true, true, false, false},
		{false, false, true, true, true},
		{false, true, true, true, true},
	} {
		f := newFixture(t, nil)
		w := model.Worker{
			Key: "w", Action: "AFTER_CREATE", Enabled: true, Debug: c.debug, ProjectKey: "proj",
			Version: &model.WorkerVersion{Number: "1.2.3"},
		}
		w = f.save(t, w)
		if c.fail {
			f.fail(model.CodeMemoryLimit)
		} else {
			f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
				return model.RunOutput{
					Value: json.RawMessage(`{"message":"done"}`),
					Logs:  []model.LogEntry{{Level: "info", Message: "hello", Time: t0}},
				}, nil
			}
		}
		trigger := model.TriggerEvent
		if c.test {
			trigger = model.TriggerTest
		}
		out, err := f.engine.Run(t.Context(), w, trigger, json.RawMessage(`{"repoPath":{"key":"libs"}}`),
			RunOptions{TriggeredBy: "alice", TestRun: c.test, ForceRecord: c.force})
		if err != nil {
			t.Fatal(err)
		}
		h := f.history(t)
		if (len(h) == 1) != c.want || len(h) > 1 {
			t.Errorf("%+v: %d records", c, len(h))
			continue
		}
		if !c.want {
			continue
		}
		e := h[0]
		if e.ID != out.TraceID || e.TraceID != out.TraceID || len(e.TraceID) != 32 || e.WorkerKey != "w" ||
			e.Action != "AFTER_CREATE" || e.Trigger != trigger || e.TriggeredBy != "alice" || e.TestRun != c.test ||
			e.ExecutedVersion != "1.2.3" || e.ProjectKey != "proj" || !e.Started.Equal(t0) || !e.Ended.Equal(t0) ||
			string(e.Payload) != `{"repoPath":{"key":"libs"}}` {
			t.Errorf("%+v: entry %+v", c, e)
		}
		switch {
		case c.fail && (e.Status != model.StatusFailure || e.ErrorCode != model.CodeMemoryLimit ||
			e.Error != "Worker used too much memory"):
			t.Errorf("%+v: failure entry %+v", c, e)
		case !c.fail && (e.Status != model.StatusSuccess || e.ErrorCode != "" ||
			string(e.Result) != `{"message":"done"}` || !strings.Contains(string(e.Logs), `"message":"hello"`)):
			t.Errorf("%+v: success entry %+v", c, e)
		}
	}
	// With the history disabled, nothing is recorded, a failure included.
	f := newFixture(t, func(l *workersapi.Limits) { l.HistoryEnabled = false })
	w := f.save(t, model.Worker{Key: "w", Action: "AFTER_CREATE", Enabled: true, Debug: true})
	f.fail(model.CodeScriptError)
	if _, err := f.engine.Run(t.Context(), w, model.TriggerEvent, nil, RunOptions{ForceRecord: true}); err != nil {
		t.Fatal(err)
	}
	if h := f.history(t); len(h) != 0 {
		t.Fatalf("history disabled recorded %+v", h)
	}
	// Unsaved code (a generic test) has no worker row to record against.
	g := newFixture(t, nil)
	if _, err := g.engine.Run(t.Context(), model.Worker{Action: "GENERIC_EVENT"}, model.TriggerTest, nil,
		RunOptions{TestRun: true, ForceRecord: true, Code: "export default async () => 1;"}); err != nil {
		t.Fatal(err)
	}
	if h := g.history(t); len(h) != 0 {
		t.Fatalf("unsaved code recorded %+v", h)
	}
}

// TestUnitEngineRecordFailureIsLogged: a record that cannot be written is
// logged and leaves the outcome as it was.
func TestUnitEngineRecordFailureIsLogged(t *testing.T) {
	f := newFixture(t, nil)
	w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
	f.answer(`7`)
	f.engine.d.Store = noRecordStore{f.store}
	out, err := f.engine.Run(t.Context(), w, model.TriggerHTTP, nil, RunOptions{})
	if err != nil || out.Failed() || string(out.Data) != "7" {
		t.Fatalf("%+v %v", out, err)
	}
	if !strings.Contains(f.log.String(), "worker execution not recorded") {
		t.Fatalf("not logged: %s", f.log.String())
	}
}

// TestUnitEngineTruncation: an entry over workers.history_max_entry_size
// is stored cut: the logs first, then the result, which stays valid JSON.
func TestUnitEngineTruncation(t *testing.T) {
	f := newFixture(t, func(l *workersapi.Limits) { l.HistoryMaxEntrySize = 400 })
	w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
	var logs []model.LogEntry
	for i := range 50 {
		logs = append(logs, model.LogEntry{Level: "info", Message: fmt.Sprint("line ", i), Time: t0})
	}
	result := `{"text":"` + strings.Repeat("é", 40) + `"}`
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{Value: json.RawMessage(result), Logs: logs}, nil
	}
	if _, err := f.engine.Run(t.Context(), w, model.TriggerHTTP, json.RawMessage(`{}`), RunOptions{}); err != nil {
		t.Fatal(err)
	}
	e := f.history(t)[0]
	var kept []model.LogEntry
	if err := json.Unmarshal(e.Logs, &kept); err != nil {
		t.Fatal(err)
	}
	if !e.Truncated || entrySize(e) > 400 || len(kept) == 0 || len(kept) == len(logs) ||
		string(e.Result) != result || kept[0].Message != "line 0" {
		t.Fatalf("logs first: %d lines kept, size %d, %+v", len(kept), entrySize(e), e)
	}
	// A result too large on its own goes as the start of its text.
	g := newFixture(t, func(l *workersapi.Limits) { l.HistoryMaxEntrySize = 64 })
	w = g.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
	g.sandbox.run = f.sandbox.run
	if _, err := g.engine.Run(t.Context(), w, model.TriggerHTTP, json.RawMessage(`{}`), RunOptions{}); err != nil {
		t.Fatal(err)
	}
	e = g.history(t)[0]
	var text string
	if err := json.Unmarshal(e.Result, &text); err != nil || !e.Truncated || e.Logs != nil ||
		entrySize(e) > 64 || !strings.HasPrefix(result, text) || text == "" {
		t.Fatalf("result cut: %q %v, %+v", text, err, e)
	}
	// Not even the payload fits: it goes too.
	h := newFixture(t, func(l *workersapi.Limits) { l.HistoryMaxEntrySize = 4 })
	w = h.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
	h.sandbox.run = f.sandbox.run
	if _, err := h.engine.Run(t.Context(), w, model.TriggerHTTP, json.RawMessage(`{"a":"bcdef"}`), RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if e = h.history(t)[0]; e.Payload != nil || entrySize(e) > 4 {
		t.Fatalf("payload kept: %+v", e)
	}
}

// TestUnitEngineTruncatesStoredErrorText: an error's text is cut as it is
// stored, after U+FFFD took the place of each invalid byte, which makes it
// longer, and never inside a character.
func TestUnitEngineTruncatesStoredErrorText(t *testing.T) {
	// 60 bytes fit the limit, and the 120 that are stored do not.
	message := strings.Repeat("\xffa", 30)
	f := newFixture(t, func(l *workersapi.Limits) { l.HistoryMaxEntrySize = 66 })
	w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true})
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{ErrorCode: model.CodeScriptError, ErrorMessage: message}, nil
	}
	out, err := f.engine.Run(t.Context(), w, model.TriggerHTTP, nil, RunOptions{})
	if err != nil || out.ErrorMessage != message {
		t.Fatalf("the caller's outcome: %+v %v", out, err)
	}
	e := f.history(t)[0]
	if want := strings.Repeat("\uFFFDa", 16); e.Error != want || !e.Truncated {
		t.Fatalf("stored error %q, truncated %t, want %q", e.Error, e.Truncated, want)
	}
}

// TestUnitEngineRedactsSecrets: no secret value, saved or staged, appears
// in a recorded log, result or error, or in a server log line.
func TestUnitEngineRedactsSecrets(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
	if err := f.store.Workers().PutSecret(ctx, "w", "token", `s3cr3t"value`); err != nil {
		t.Fatal(err)
	}
	const staged = "st4ged-value"
	leak := `s3cr3t"value and ` + staged
	value, _ := json.Marshal(map[string]string{"echo": leak})
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{Value: value, Logs: []model.LogEntry{{Level: "info", Message: leak, Time: t0}}}, nil
	}
	opts := RunOptions{TestRun: true, ForceRecord: true, StagedSecrets: []definitions.Entry{{Key: "other", Value: ptr(staged)}}}
	if _, err := f.engine.Run(ctx, w, model.TriggerTest, nil, opts); err != nil {
		t.Fatal(err)
	}
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{
			ErrorCode: model.CodeScriptError, ErrorMessage: "failed with " + leak,
			Logs: []model.LogEntry{{Level: "error", Message: leak, Time: t0}},
		}, nil
	}
	if _, err := f.engine.Run(ctx, w, model.TriggerTest, nil, opts); err != nil {
		t.Fatal(err)
	}
	h := f.history(t)
	if len(h) != 2 {
		t.Fatalf("%d records", len(h))
	}
	for _, e := range h {
		for what, text := range map[string]string{
			"logs": string(e.Logs), "result": string(e.Result), "error": e.Error,
		} {
			if strings.Contains(text, "s3cr3t") || strings.Contains(text, staged) {
				t.Errorf("%s holds a secret: %s", what, text)
			}
		}
		if !strings.Contains(string(e.Logs)+string(e.Result)+e.Error, redactedValue) {
			t.Errorf("nothing redacted in %+v", e)
		}
	}
	if logs := f.log.String(); strings.Contains(logs, "s3cr3t") || strings.Contains(logs, staged) ||
		!strings.Contains(logs, "worker console") {
		t.Fatalf("server log: %s", logs)
	}
}

// TestUnitEngineSecretsUnreadable: when the saved secrets cannot be read,
// nothing the script wrote is kept or logged.
func TestUnitEngineSecretsUnreadable(t *testing.T) {
	f := newFixture(t, nil)
	w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{Value: json.RawMessage(`"x"`), Logs: []model.LogEntry{{Message: "visible"}}}, nil
	}
	f.engine.d.Store = noSecretsStore{f.store}
	if _, err := f.engine.Run(t.Context(), w, model.TriggerHTTP, nil, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	e := f.history(t)[0]
	if e.Logs != nil || e.Result != nil || strings.Contains(f.log.String(), "visible") {
		t.Fatalf("kept %+v, logged %s", e, f.log.String())
	}
}

// A Chain's unreadable secrets must suppress failure text as well as console
// lines, including those a keyed test would return directly.
func TestUnitEngineChainSecretsUnreadable(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
	if err := f.store.Workers().CreateChain(ctx, model.Chain{Key: "group"}, nil); err != nil {
		t.Fatal(err)
	}
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{
			ErrorCode: model.CodeScriptError, ErrorMessage: "invented message",
			Logs: []model.LogEntry{{Message: "invented line"}},
		}, nil
	}
	f.engine.d.Store = noChainStore{f.store}
	out, err := f.engine.Run(ctx, w, model.TriggerTest, nil,
		RunOptions{TestRun: true, ForceRecord: true, KeepLogs: true, ChainKey: "group"})
	if err != nil || !out.Failed() || len(out.Logs) != 0 {
		t.Fatalf("failed test run: %v", err)
	}
	h := f.history(t)
	if len(h) != 1 || h[0].ErrorCode != model.CodeScriptError || h[0].Error != "" ||
		len(h[0].Logs) != 0 || strings.Contains(f.log.String(), "invented") {
		t.Fatal("incomplete redaction sources must suppress output and preserve the error code")
	}
}

// TestUnitEngineBackoff: ten failures within ten minutes block the worker
// for 2 s, logged at WARN; the next block lasts 4 s; test runs never
// count.
func TestUnitEngineBackoff(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true})
	f.fail(model.CodeScriptError)
	run := func(opts RunOptions) error {
		_, err := f.engine.Run(ctx, f.get(t, "w"), model.TriggerHTTP, nil, opts)
		return err
	}
	for range 20 {
		if err := run(RunOptions{TestRun: true}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.get(t, "w"); got.Failures != 0 {
		t.Fatalf("test runs counted: %+v", got)
	}
	for i := range model.BackoffFailures {
		if err := run(RunOptions{}); err != nil {
			t.Fatalf("failure %d: %v", i, err)
		}
	}
	if err := run(RunOptions{}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("after ten failures: %v", err)
	}
	if got := f.get(t, "w"); !got.BlockedUntil.Equal(t0.Add(2 * time.Second)) {
		t.Fatalf("blocked until %v", got.BlockedUntil)
	}
	if logs := f.log.String(); !strings.Contains(logs, "worker blocked after repeated failures") ||
		!strings.Contains(logs, "backoff_level=1") {
		t.Fatalf("no WARN for the block: %s", logs)
	}
	f.clock.add(2 * time.Second)
	for range model.BackoffFailures {
		if err := run(RunOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.get(t, "w"); got.BackoffLevel != 2 || !got.BlockedUntil.Equal(t0.Add(6*time.Second)) {
		t.Fatalf("second block: %+v", got)
	}
}

// TestUnitEngineRetry: a pool closing (WORKER_KILLED with JFrog's closing
// message) and a store failure wrap ErrRetry and do not count; any other
// killed execution is final and counts.
func TestUnitEngineRetry(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true})
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{ErrorCode: model.CodeKilled, ErrorMessage: model.MsgPoolClosing}, nil
	}
	if out, err := f.engine.Run(ctx, w, model.TriggerEvent, nil, RunOptions{}); !errors.Is(err, ErrRetry) ||
		out.ErrorCode != model.CodeKilled {
		t.Fatalf("pool closing: %+v %v", out, err)
	}
	if got := f.get(t, "w"); got.Failures != 0 {
		t.Fatalf("a closing pool counted: %+v", got)
	}
	f.fail(model.CodeKilled)
	if _, err := f.engine.Run(ctx, w, model.TriggerEvent, nil, RunOptions{}); err != nil {
		t.Fatalf("killed: %v", err)
	}
	if got := f.get(t, "w"); got.Failures != 1 {
		t.Fatalf("a killed execution did not count: %+v", got)
	}
	// The state cannot be read: retry, without running.
	f.engine.d.Store = brokenStore{f.store}
	calls := f.sandbox.count()
	if _, err := f.engine.Run(ctx, w, model.TriggerEvent, nil, RunOptions{}); !errors.Is(err, ErrRetry) ||
		f.sandbox.count() != calls {
		t.Fatalf("state unreadable: %v", err)
	}
	// The state cannot be saved: the outcome stands, and retry.
	f.engine.d.Store = noSaveStore{f.store}
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{Value: json.RawMessage(`5`), StagedState: map[string]string{"k": "v"}}, nil
	}
	if out, err := f.engine.Run(ctx, w, model.TriggerEvent, nil, RunOptions{}); !errors.Is(err, ErrRetry) ||
		string(out.Data) != "5" || out.Failed() {
		t.Fatalf("state unsaved: %+v %v", out, err)
	}
	// The failure count cannot be written: logged.
	f.engine.d.Store = noCountStore{f.store}
	f.fail(model.CodeScriptError)
	if _, err := f.engine.Run(ctx, w, model.TriggerEvent, nil, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.log.String(), "worker failure not counted") {
		t.Fatalf("not logged: %s", f.log.String())
	}
}

// TestUnitEngineChainKeys: a member runs with its Chain's shared
// properties under its own, its own winning, and its services read the
// Chain's secrets; membership is read for the run, not taken from the
// worker passed in; a test's chainKey names the Chain of unsaved code; a
// worker in no Chain gets none; and a membership that cannot be read is
// retried without running.
func TestUnitEngineChainKeys(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	w := f.save(t, model.Worker{
		Key: "w", Action: "GENERIC_EVENT", Enabled: true, Properties: map[string]string{"own": "worker", "a": "1"},
	})
	if err := f.store.Workers().CreateChain(ctx, model.Chain{
		Key: "c", ProjectKey: "p1", Members: []string{"w"},
		Properties: map[string]string{"own": "chain", "shared": "chain"},
	}, map[string]string{"token": "s"}); err != nil {
		t.Fatal(err)
	}
	stale := w // read before it joined: no ChainKey
	if _, err := f.engine.Run(ctx, stale, model.TriggerHTTP, nil, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	in, e := f.sandbox.inputs[0], f.execs[0]
	if in.Properties["own"] != "worker" || in.Properties["a"] != "1" || in.Properties["shared"] != "chain" ||
		e.SharedChain != "c" {
		t.Fatalf("member ran with %v, chain %q", in.Properties, e.SharedChain)
	}
	// A test's staged removal of the worker's own key lets the Chain's in.
	opts := RunOptions{TestRun: true, StagedProperties: []definitions.Entry{{Key: "own", Remove: true}}}
	if _, err := f.engine.Run(ctx, w, model.TriggerTest, nil, opts); err != nil {
		t.Fatal(err)
	}
	if in = f.sandbox.inputs[1]; in.Properties["own"] != "chain" {
		t.Fatalf("a staged removal ran with %v", in.Properties)
	}
	// Unsaved code with a test's chainKey.
	opts = RunOptions{TestRun: true, ChainKey: "c", Code: "export default 1"}
	if _, err := f.engine.Run(ctx, model.Worker{Action: "GENERIC_EVENT"}, model.TriggerTest, nil, opts); err != nil {
		t.Fatal(err)
	}
	if in, e = f.sandbox.inputs[2], f.execs[2]; in.Properties["shared"] != "chain" || e.SharedChain != "c" {
		t.Fatalf("unsaved code ran with %v, chain %q", in.Properties, e.SharedChain)
	}
	// After leaving the Chain, none.
	if err := f.store.Workers().RemoveChainMember(ctx, "c", "w"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Run(ctx, w, model.TriggerHTTP, nil, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if in, e = f.sandbox.inputs[3], f.execs[3]; in.Properties["shared"] != "" || e.SharedChain != "" {
		t.Fatalf("a former member ran with %v, chain %q", in.Properties, e.SharedChain)
	}
	f.engine.d.Store = noChainStore{f.store}
	calls := f.sandbox.count()
	if _, err := f.engine.Run(ctx, w, model.TriggerHTTP, nil, RunOptions{}); !errors.Is(err, ErrRetry) ||
		f.sandbox.count() != calls {
		t.Fatalf("membership unreadable: %v", err)
	}
}

// noChainStore fails every read of a worker's Chain.
type noChainStore struct{ port.Store }

func (s noChainStore) Workers() port.WorkerStore { return noChainWorkers{s.Store.Workers()} }

type noChainWorkers struct{ port.WorkerStore }

func (noChainWorkers) ChainSecrets(context.Context, string) (map[string]string, error) {
	return nil, errBroken
}

func (noChainWorkers) MemberChain(context.Context, string) (model.Chain, error) {
	return model.Chain{}, errBroken
}

// TestUnitEngineSandboxAndCompiler: a test's code runs instead of the saved
// source, base64 included; code that does not compile, or is not valid
// base64, is WORKER_SCRIPT_ERROR; the sandbox's own error is returned; the
// context services are built for the execution and closed.
func TestUnitEngineSandboxAndCompiler(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	w := f.save(t, model.Worker{
		Key: "w", Action: "GENERIC_EVENT", Enabled: true,
		Properties: map[string]string{"a": "1", "b": "2"},
	})
	code := "export default async () => 'test';"
	var program model.Program
	f.sandbox.run = func(_ context.Context, p model.Program, in model.RunInput, _ port.ContextServices) (model.RunOutput, error) {
		program = p
		return model.RunOutput{Value: json.RawMessage(`1`)}, nil
	}
	opts := RunOptions{
		TestRun: true, TriggeredBy: "bob", Code: "base64:" + base64.StdEncoding.EncodeToString([]byte(code)),
		StagedProperties: []definitions.Entry{{Key: "a", Remove: true}, {Key: "c", Value: ptr("3")}},
	}
	if _, err := f.engine.Run(workersapi.WithChain(ctx, workersapi.Chain{"outer"}), w, model.TriggerTest, nil, opts); err != nil {
		t.Fatal(err)
	}
	in := f.sandbox.inputs[0]
	if string(program.JS) != code || in.Properties["a"] != "" || in.Properties["b"] != "2" || in.Properties["c"] != "3" ||
		in.BaseURL != "http://registry.test" || in.Action != "GENERIC_EVENT" || in.ExecutionID == "" {
		t.Fatalf("program %q, input %+v", program.JS, in)
	}
	e := f.execs[0]
	if !e.Test || e.Caller != "bob" || e.Worker.Key != "w" || len(e.Chain) != 1 || e.Deadline.IsZero() || f.closed != 1 {
		t.Fatalf("services built for %+v, %d closed", e, f.closed)
	}
	for _, bad := range []string{"SYNTAX", "base64:%%%"} {
		out, err := f.engine.Run(ctx, w, model.TriggerTest, nil, RunOptions{TestRun: true, Code: bad})
		if err != nil || out.ErrorCode != model.CodeScriptError || out.ErrorMessage == "" {
			t.Errorf("%s: %+v %v", bad, out, err)
		}
	}
	errGone := errors.New("gone")
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{}, errGone
	}
	if _, err := f.engine.Run(ctx, w, model.TriggerHTTP, nil, RunOptions{}); !errors.Is(err, errGone) {
		t.Fatalf("sandbox error: %v", err)
	}
	f.engine.d.Compiler = failingCompiler{}
	if _, err := f.engine.Run(ctx, w, model.TriggerHTTP, nil, RunOptions{}); !errors.Is(err, errBroken) {
		t.Fatalf("compiler error: %v", err)
	}
	// A keyed test of a key never saved has no state, and records nothing.
	f.engine.d.Compiler = fakeCompiler{}
	f.sandbox.run = nil
	if out, err := f.engine.Run(ctx, model.Worker{Key: "never", Action: "GENERIC_EVENT"}, model.TriggerTest, nil,
		RunOptions{TestRun: true, ForceRecord: true, Code: code}); err != nil || out.Failed() {
		t.Fatalf("unsaved key: %+v %v", out, err)
	}
}

// TestUnitEngineDefaults: zero limits take the defaults, and the zero
// history entry size its default.
func TestUnitEngineDefaults(t *testing.T) {
	e := New(Deps{})
	if e.limits.MaxCallDepth != workersapi.DefaultMaxCallDepth || e.limits.HistoryEnabled {
		t.Fatalf("limits %+v", e.limits)
	}
	e = New(Deps{Limits: workersapi.Limits{HistoryEnabled: true}})
	if e.limits.HistoryMaxEntrySize != workersapi.DefaultHistoryEntrySize || e.limits.QueueTimeout <= 0 ||
		e.limits.Timeout <= 0 || e.limits.MaxCallDepth <= 0 {
		t.Fatalf("limits %+v", e.limits)
	}
}

var errBroken = errors.New("store unavailable")

// brokenStore fails every list and state read.
type brokenStore struct{ port.Store }

func (s brokenStore) Workers() port.WorkerStore { return brokenWorkers{s.Store.Workers()} }

type brokenWorkers struct{ port.WorkerStore }

func (brokenWorkers) List(context.Context, port.WorkerFilter) ([]model.Worker, error) {
	return nil, errBroken
}

func (brokenWorkers) State(context.Context, string) (map[string]string, error) { return nil, errBroken }

// noRecordStore fails every AddExecution.
type noRecordStore struct{ port.Store }

func (s noRecordStore) Workers() port.WorkerStore { return noRecordWorkers{s.Store.Workers()} }

type noRecordWorkers struct{ port.WorkerStore }

func (noRecordWorkers) AddExecution(context.Context, model.WorkerExecution) error { return errBroken }

// noSecretsStore fails every Secrets read.
type noSecretsStore struct{ port.Store }

func (s noSecretsStore) Workers() port.WorkerStore { return noSecretsWorkers{s.Store.Workers()} }

type noSecretsWorkers struct{ port.WorkerStore }

func (noSecretsWorkers) Secrets(context.Context, string) (map[string]string, error) {
	return nil, errBroken
}

// noSaveStore fails every SetState.
type noSaveStore struct{ port.Store }

func (s noSaveStore) Workers() port.WorkerStore { return noSaveWorkers{s.Store.Workers()} }

type noSaveWorkers struct{ port.WorkerStore }

func (noSaveWorkers) SetState(context.Context, string, string, string) error { return errBroken }

// noCountStore fails every RecordFailure.
type noCountStore struct{ port.Store }

func (s noCountStore) Workers() port.WorkerStore { return noCountWorkers{s.Store.Workers()} }

type noCountWorkers struct{ port.WorkerStore }

func (noCountWorkers) RecordFailure(context.Context, string, time.Time) (model.Worker, error) {
	return model.Worker{}, errBroken
}

// failingCompiler fails with something other than a compile error.
type failingCompiler struct{}

func (failingCompiler) Compile(context.Context, string) (model.Program, error) {
	return model.Program{}, fmt.Errorf("compiler: %w", errBroken)
}
