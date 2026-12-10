package workershttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runs"
)

// fakeEngine answers every run with out and err, and keeps the last run's
// worker and options.
type fakeEngine struct {
	out  model.Outcome
	err  error
	w    model.Worker
	opts execute.RunOptions
	data string
}

func (f *fakeEngine) Run(
	_ context.Context, w model.Worker, _ model.WorkerTrigger, payload json.RawMessage, opts execute.RunOptions,
) (model.Outcome, error) {
	f.w, f.opts, f.data = w, opts, string(payload)
	return f.out, f.err
}

// withRuns serves the run operations over an in-memory store holding the
// GENERIC_EVENT worker "hook", shared, and the BEFORE_DOWNLOAD worker
// "gate" in project p1.
func withRuns(t *testing.T) (WorkersAPI, *fakeEngine, port.Store) {
	t.Helper()
	store := wrkinmem.New(memtx.New())
	for _, w := range []model.Worker{
		{Key: "hook", CreatedBy: "admin", Action: "GENERIC_EVENT", Enabled: true, Shared: true},
		{Key: "gate", Action: "BEFORE_DOWNLOAD", Enabled: true, ProjectKey: "p1"},
	} {
		if err := store.Workers().Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	engine := &fakeEngine{out: model.Outcome{Ran: true, Value: json.RawMessage(`{"a":[1,"x"]}`)}}
	s := served()
	s.Runs = runs.New(runs.Deps{Store: store, Compiler: passCompiler{}, Engine: engine, HistoryEnabled: true})
	return s, engine, store
}

// visit writes res as the generated server would, and returns the body.
func visit(t *testing.T, res any) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	var err error
	switch r := res.(type) {
	case workergen.ExecuteHttpTriggeredWorkerResponseObject:
		err = r.VisitExecuteHttpTriggeredWorkerResponse(w)
	case workergen.RerunWorkerResponseObject:
		err = r.VisitRerunWorkerResponse(w)
	case workergen.ExecuteWorkerTestGenericResponseObject:
		err = r.VisitExecuteWorkerTestGenericResponse(w)
	case workergen.ExecuteWorkerTestResponseObject:
		err = r.VisitExecuteWorkerTestResponse(w)
	case workergen.ExecuteWorkerTestV2ResponseObject:
		err = r.VisitExecuteWorkerTestV2Response(w)
	case workergen.GetWorkerExecutionHistoryResponseObject:
		err = r.VisitGetWorkerExecutionHistoryResponse(w)
	default:
		t.Fatalf("unexpected response %T", res)
	}
	if err != nil {
		t.Fatal(err)
	}
	return w.Code, strings.TrimSpace(w.Body.String())
}

// TestUnitRunsWithoutService: without the runs service, as in a router
// built without a sandbox, the six operations answer 501.
func TestUnitRunsWithoutService(t *testing.T) {
	for name, s := range map[string]WorkersAPI{"zero": {}, "no runs": served()} {
		ctx := admin(t.Context())
		errs := map[string]error{}
		_, errs["execute"] = s.ExecuteHttpTriggeredWorker(ctx, workergen.ExecuteHttpTriggeredWorkerRequestObject{})
		_, errs["rerun"] = s.RerunWorker(ctx, workergen.RerunWorkerRequestObject{})
		_, errs["history"] = s.GetWorkerExecutionHistory(ctx, workergen.GetWorkerExecutionHistoryRequestObject{})
		_, errs["test"] = s.ExecuteWorkerTestGeneric(ctx, workergen.ExecuteWorkerTestGenericRequestObject{})
		_, errs["test key"] = s.ExecuteWorkerTest(ctx, workergen.ExecuteWorkerTestRequestObject{})
		_, errs["test v2"] = s.ExecuteWorkerTestV2(ctx, workergen.ExecuteWorkerTestV2RequestObject{})
		for op, err := range errs {
			t.Run(name+"/"+op, func(t *testing.T) { wantStatus(t, err, http.StatusNotImplemented) })
		}
	}
}

// TestUnitExecuteWire: execute answers {data, executionStatus} with the
// script's value unchanged, sends {} for no body, and maps each refusal to
// its status in the Access envelope.
func TestUnitExecuteWire(t *testing.T) {
	s, engine, _ := withRuns(t)
	res, err := s.ExecuteHttpTriggeredWorker(user(t.Context()), workergen.ExecuteHttpTriggeredWorkerRequestObject{
		WorkerKey: "hook", Body: &workergen.WorkerExecutionPayload{"n": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := visit(t, res); code != 200 || body != `{"data":{"a":[1,"x"]},"executionStatus":"STATUS_SUCCESS"}` {
		t.Fatalf("execute: %d %s", code, body)
	}
	if engine.data != `{"n":1}` || engine.opts.TriggeredBy != "user" {
		t.Fatalf("ran %q as %q", engine.data, engine.opts.TriggeredBy)
	}
	// No body runs with {}; a script that returned nothing leaves data out;
	// a free value is returned as it is.
	engine.out.Value = nil
	res, err = s.ExecuteHttpTriggeredWorker(admin(t.Context()), workergen.ExecuteHttpTriggeredWorkerRequestObject{WorkerKey: "hook"})
	if err != nil || engine.data != `{}` {
		t.Fatalf("no body: %q %v", engine.data, err)
	}
	if _, body := visit(t, res); body != `{"executionStatus":"STATUS_SUCCESS"}` {
		t.Fatalf("no value: %s", body)
	}
	engine.out.Value = json.RawMessage(`"plain"`)
	res, _ = s.ExecuteHttpTriggeredWorker(admin(t.Context()), workergen.ExecuteHttpTriggeredWorkerRequestObject{WorkerKey: "hook"})
	if _, body := visit(t, res); body != `{"data":"plain","executionStatus":"STATUS_SUCCESS"}` {
		t.Fatalf("free value: %s", body)
	}

	for _, c := range []struct {
		name string
		as   func(context.Context) context.Context
		key  string
		out  model.Outcome
		err  error
		want int
		msg  string
	}{
		{"missing", admin, "none", model.Outcome{}, nil, 404, "worker none not found"},
		{"another action", admin, "gate", model.Outcome{}, nil, 400, "worker gate is not an HTTP-triggered worker"},
		{"anonymous", anonymous, "hook", model.Outcome{}, nil, 401, ""},
		{
			"script error", admin, "hook",
			model.Outcome{Ran: true, ErrorCode: model.CodeScriptError, ErrorMessage: "boom"},
			nil,
			400, "WORKER_SCRIPT_ERROR: boom",
		},
		{"fault", admin, "hook", model.Outcome{}, errors.New("store down"), 500, "internal error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			engine.out, engine.err = c.out, c.err
			_, err := s.ExecuteHttpTriggeredWorker(c.as(t.Context()), workergen.ExecuteHttpTriggeredWorkerRequestObject{WorkerKey: c.key})
			wantStatus(t, err, c.want)
			if c.msg != "" && !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("message %v, want %q", err, c.msg)
			}
		})
	}
}

// TestUnitRerunWire: rerun answers as execute does, for any action, and
// 404 for an entry that is not there.
func TestUnitRerunWire(t *testing.T) {
	s, engine, store := withRuns(t)
	if err := store.Workers().AddExecution(t.Context(), model.WorkerExecution{
		ID: "tr", TraceID: "tr", WorkerKey: "gate", Payload: []byte(`{"p":1}`), Started: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	engine.out.Value = json.RawMessage(`{"status":"DOWNLOAD_PROCEED"}`)
	res, err := s.RerunWorker(p1Admin(t.Context()), workergen.RerunWorkerRequestObject{
		WorkerKey: "gate", Params: workergen.RerunWorkerParams{ProjectKey: ptr("p1"), ForceRecord: httpkit.PtrTo(true)},
		Body: &workergen.RerunWorkerJSONRequestBody{HistoryEntryId: "tr"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := visit(t, res); code != 200 ||
		body != `{"data":{"status":"DOWNLOAD_PROCEED"},"executionStatus":"STATUS_SUCCESS"}` {
		t.Fatalf("rerun: %d %s", code, body)
	}
	if engine.data != `{"p":1}` || !engine.opts.ForceRecord {
		t.Fatalf("rerun ran %q %+v", engine.data, engine.opts)
	}
	_, err = s.RerunWorker(admin(t.Context()), workergen.RerunWorkerRequestObject{
		WorkerKey: "gate", Body: &workergen.RerunWorkerJSONRequestBody{HistoryEntryId: "none"},
	})
	wantStatus(t, err, 404)
	_, err = s.RerunWorker(admin(t.Context()), workergen.RerunWorkerRequestObject{WorkerKey: "gate"})
	wantStatus(t, err, 400)
	_, err = s.RerunWorker(user(t.Context()), workergen.RerunWorkerRequestObject{
		WorkerKey: "gate", Body: &workergen.RerunWorkerJSONRequestBody{HistoryEntryId: "tr"},
	})
	wantStatus(t, err, 403)
}

func testBody(action string) *workergen.WorkerTestRequest {
	return &workergen.WorkerTestRequest{Action: action, Code: "export default 1", Data: map[string]any{"k": "v"}}
}

// TestUnitTestResultKeys: each of the 43 canonical actions answers under
// its name in lower camel case, and each alias under its canonical
// name's.
func TestUnitTestResultKeys(t *testing.T) {
	s, _, _ := withRuns(t)
	keys := map[string]string{}
	for _, a := range catalogue.All() {
		keys[a.Name] = resultKey(a.Name)
	}
	for _, alias := range []string{"AFTER_SAVE", "BEFORE_UPLOAD_REQUEST", "BEFORE_REMOTE_INFO_REQUEST", "AFTER_WORKLOAD_STATE_CHANGE_REQUEST"} {
		name, ok := catalogue.Canonical(alias)
		if !ok || name == alias {
			t.Fatalf("%s is not an alias", alias)
		}
		keys[alias] = resultKey(name)
	}
	if len(keys) != 47 || keys["BEFORE_DOWNLOAD"] != "beforeDownload" || keys["GENERIC_EVENT"] != "genericEvent" ||
		keys["AFTER_BUILD_INFO_SAVE"] != "afterBuildInfoSave" || keys["AFTER_SAVE"] != "afterCreate" {
		t.Fatalf("keys %v", keys)
	}
	for action, key := range keys {
		res, err := s.ExecuteWorkerTestGeneric(admin(t.Context()), workergen.ExecuteWorkerTestGenericRequestObject{Body: testBody(action)})
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		got := map[string]json.RawMessage(nil)
		_, body := visit(t, res)
		if err := json.Unmarshal([]byte(body), &got); err != nil || len(got) != 1 || got[key] == nil {
			t.Fatalf("%s answered %s, want the key %s", action, body, key)
		}
	}
}

// TestUnitTestWire: a test's result carries the value, a script error as
// STATUS_FAIL with its code and message, and with debug the console lines;
// v1 and v2 keyed tests answer alike; refusals keep their status.
func TestUnitTestWire(t *testing.T) {
	s, engine, _ := withRuns(t)
	when := time.Date(2026, 12, 7, 1, 2, 3, 0, time.UTC)
	engine.out.Logs = []model.LogEntry{{Level: "info", Message: "hi", Time: when}}
	res, err := s.ExecuteWorkerTest(admin(t.Context()), workergen.ExecuteWorkerTestRequestObject{
		WorkerKey: "hook", Params: workergen.ExecuteWorkerTestParams{Debug: httpkit.PtrTo(true)},
		Body: &workergen.WorkerTestRequest{
			Action: "GENERIC_EVENT", Code: "export default 1", Data: map[string]any{},
			StagedSecrets:    &[]workergen.WorkerSecret{{Key: "s", Value: ptr("v")}, {Key: "t", MarkedForRemoval: httpkit.PtrTo(true)}},
			StagedProperties: &[]workergen.WorkerProperty{{Key: "p", Value: ptr("q")}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"genericEvent":{"data":{"a":[1,"x"]},"executionStatus":"STATUS_SUCCESS",` +
		`"logs":[{"level":"info","message":"hi","time":"2026-12-07T01:02:03Z"}]}}`
	if code, body := visit(t, res); code != 200 || body != want {
		t.Fatalf("keyed test: %d\n%s\nwant\n%s", code, body, want)
	}
	if !engine.opts.ForceRecord || !engine.opts.KeepLogs || len(engine.opts.StagedSecrets) != 2 ||
		!engine.opts.StagedSecrets[1].Remove || len(engine.opts.StagedProperties) != 1 || engine.data != `{}` {
		t.Fatalf("keyed test ran %+v %q", engine.opts, engine.data)
	}

	// v2, with the action as {application, name}, for a script error.
	engine.out = model.Outcome{Ran: true, ErrorCode: model.CodeScriptError, ErrorMessage: "boom"}
	resV2, err := s.ExecuteWorkerTestV2(admin(t.Context()), workergen.ExecuteWorkerTestV2RequestObject{
		WorkerKey: "never-deployed",
		Body: &workergen.WorkerTestRequestV2{
			Action: workergen.WorkerActionRef{Application: "worker", Name: "GENERIC_EVENT"},
			Code:   "export default 1", Data: map[string]any{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want = `{"genericEvent":{"data":null,"errorCode":"WORKER_SCRIPT_ERROR","errorMessage":"boom","executionStatus":"STATUS_FAIL"}}`
	if code, body := visit(t, resV2); code != 200 || body != want {
		t.Fatalf("v2 test: %d\n%s\nwant\n%s", code, body, want)
	}
	if engine.opts.ForceRecord || engine.w.Key != "never-deployed" {
		t.Fatalf("an unsaved key's test is recorded: %+v", engine.opts)
	}
	_, err = s.ExecuteWorkerTestV2(admin(t.Context()), workergen.ExecuteWorkerTestV2RequestObject{
		WorkerKey: "hook",
		Body: &workergen.WorkerTestRequestV2{
			Action: workergen.WorkerActionRef{Application: "artifactory", Name: "GENERIC_EVENT"},
			Code:   "export default 1", Data: map[string]any{},
		},
	})
	wantStatus(t, err, 400)

	for _, c := range []struct {
		name string
		call func() error
		want int
	}{
		{"compile error", func() error {
			_, err := s.ExecuteWorkerTestGeneric(admin(t.Context()), workergen.ExecuteWorkerTestGenericRequestObject{
				Body: &workergen.WorkerTestRequest{Action: "GENERIC_EVENT", Code: "SYNTAX", Data: map[string]any{}},
			})
			return err
		}, 400},
		{"no data", func() error {
			_, err := s.ExecuteWorkerTestGeneric(admin(t.Context()), workergen.ExecuteWorkerTestGenericRequestObject{
				Body: &workergen.WorkerTestRequest{Action: "GENERIC_EVENT", Code: "export default 1"},
			})
			return err
		}, 400},
		{"no body", func() error {
			_, err := s.ExecuteWorkerTestGeneric(admin(t.Context()), workergen.ExecuteWorkerTestGenericRequestObject{})
			return err
		}, 400},
		{"project administrator, unsaved", func() error {
			_, err := s.ExecuteWorkerTestGeneric(p1Admin(t.Context()), workergen.ExecuteWorkerTestGenericRequestObject{Body: testBody("GENERIC_EVENT")})
			return err
		}, 403},
		{"outside the project", func() error {
			_, err := s.ExecuteWorkerTest(p1Admin(t.Context()), workergen.ExecuteWorkerTestRequestObject{
				WorkerKey: "hook", Params: workergen.ExecuteWorkerTestParams{ProjectKey: ptr("p1")}, Body: testBody("GENERIC_EVENT"),
			})
			return err
		}, 404},
		{"v2 without body", func() error {
			_, err := s.ExecuteWorkerTestV2(admin(t.Context()), workergen.ExecuteWorkerTestV2RequestObject{WorkerKey: "hook"})
			return err
		}, 400},
		{"a limit", func() error {
			engine.out = model.Outcome{Ran: true, ErrorCode: model.CodeExecutionTimeout, ErrorMessage: "Worker execution timeout"}
			_, err := s.ExecuteWorkerTest(admin(t.Context()), workergen.ExecuteWorkerTestRequestObject{
				WorkerKey: "hook", Body: testBody("GENERIC_EVENT"),
			})
			return err
		}, 400},
	} {
		t.Run(c.name, func(t *testing.T) { wantStatus(t, c.call(), c.want) })
	}
}

// TestUnitHistoryWire: the history is a bare array, newest first, of the
// fields the pinned client reads, errorCode and errorMessage only for a
// failure, and no payload, result or logs; the filters reach the store.
func TestUnitHistoryWire(t *testing.T) {
	s, _, store := withRuns(t)
	start := time.UnixMilli(1_700_000_000_123)
	for _, e := range []model.WorkerExecution{
		{
			ID: "ok", TraceID: "ok", WorkerKey: "hook", Action: "GENERIC_EVENT", Status: model.StatusSuccess,
			Started: start, Ended: start.Add(5 * time.Millisecond), TriggeredBy: "admin", Payload: []byte(`{"secret":1}`),
			Result: []byte(`"r"`), Logs: []byte(`[]`), ExecutedVersion: "1.0",
		},
		{
			ID: "bad", TraceID: "bad", WorkerKey: "gate", Action: "BEFORE_DOWNLOAD", ProjectKey: "p1",
			Status: model.StatusFailure, Started: start.Add(time.Second), Ended: start.Add(2 * time.Second),
			ErrorCode: model.CodeScriptError, Error: "boom", TestRun: true,
		},
	} {
		if err := store.Workers().AddExecution(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.GetWorkerExecutionHistory(admin(t.Context()), workergen.GetWorkerExecutionHistoryRequestObject{
		Params: workergen.GetWorkerExecutionHistoryParams{ShowTestRun: httpkit.PtrTo(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"endTimeMillis":1700000002123,"errorCode":"WORKER_SCRIPT_ERROR","errorMessage":"boom",` +
		`"executedVersion":"","executionStatus":"STATUS_FAIL","startTimeMillis":1700000001123,"testRun":true,` +
		`"traceId":"bad","triggeredBy":"","workerKey":"gate","workerProjectKey":"p1","workerType":"BEFORE_DOWNLOAD"},` +
		`{"endTimeMillis":1700000000128,"executedVersion":"1.0","executionStatus":"STATUS_SUCCESS",` +
		`"startTimeMillis":1700000000123,"testRun":false,"traceId":"ok","triggeredBy":"admin","workerKey":"hook",` +
		`"workerProjectKey":"","workerType":"GENERIC_EVENT"}]`
	if code, body := visit(t, res); code != 200 || body != want {
		t.Fatalf("history: %d\n%s\nwant\n%s", code, body, want)
	}
	// The filters reach the store: without showTestRun, and bounded.
	res, err = s.GetWorkerExecutionHistory(admin(t.Context()), workergen.GetWorkerExecutionHistoryRequestObject{
		Params: workergen.GetWorkerExecutionHistoryParams{
			WorkerKey: ptr("gate"), Start: httpkit.PtrTo(start.UnixMilli()), End: httpkit.PtrTo(start.UnixMilli() + 1000),
			MaxItems: httpkit.PtrTo(5),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, body := visit(t, res); body != `[]` {
		t.Fatalf("filtered: %s", body)
	}
	_, err = s.GetWorkerExecutionHistory(user(t.Context()), workergen.GetWorkerExecutionHistoryRequestObject{})
	wantStatus(t, err, 403)
	_, err = s.GetWorkerExecutionHistory(anonymous(t.Context()), workergen.GetWorkerExecutionHistoryRequestObject{})
	wantStatus(t, err, http.StatusUnauthorized)
}
