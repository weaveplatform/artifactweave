package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

// TestAccWorkersExecutionOverStores serves the run operations (EXE-02)
// from the real server over SQLite and PostgreSQL, with the runtime's own
// worker-host pool and the history enabled: an execute that succeeds,
// writing a property through platformHttp and its state; a recorded
// failure, counted; a rerun of that failure by its traceId through the
// worker's corrected source, recorded with forceRecord; keyed test runs
// that see the saved secret under a staged override and a removal, whose
// platformHttp write is refused and leaves the property, the state and the
// failure count as they were, and which the history lists only with
// showTestRun and only when sent with debug=true; and an unsaved test.
func TestAccWorkersExecutionOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersExecutionOverStores(t, backend) })
	}
}

// hookSource is the worker the test saves. It reads its secrets, sets the
// stage property and its state from its input, and throws when asked to.
const hookSource = `export default async (context, data) => {
	const token = await context.secrets.get("token");
	const gone = await context.secrets.get("gone");
	let write;
	try {
		const res = await context.clients.platformHttp.put("/artifactory/api/storage/wexe/a.txt?properties=stage=" + data.stage);
		write = res.status;
	} catch (e) {
		write = e.message;
	}
	context.state.set("last", data.stage);
	if (data.fail && !FIXED) {
		throw new Error("asked to fail");
	}
	return { stage: data.stage, token: token, gone: gone === undefined || gone === null, write: write };
};`

func hookDefinition(fixed bool) string {
	src := strings.ReplaceAll(hookSource, "FIXED", map[bool]string{true: "true", false: "false"}[fixed])
	b, _ := json.Marshal(map[string]any{
		"key": "hook", "action": "GENERIC_EVENT", "enabled": true, "sourceCode": src,
		"secrets": []map[string]string{{"key": "token", "value": "saved"}, {"key": "gone", "value": "here"}},
	})
	return string(b)
}

func testWorkersExecutionOverStores(t *testing.T, backend string) {
	const password = "workers-execution-admin"
	var router RouterConfig
	origHandler := newHandler
	newHandler = func(c RouterConfig) http.Handler {
		router = c
		return origHandler(c)
	}
	t.Cleanup(func() { newHandler = origHandler })
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
	cfg.BaseURL = "http://registry.test:8082"
	cfg.Workers.HistoryEnabled = true
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.DiscardHandler), ready) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	addr := "http://" + <-ready
	send := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", password)
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	must := func(want int, method, path, body string) string {
		t.Helper()
		status, out := send(method, path, body)
		if status != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, status, out, want)
		}
		return out
	}
	stage := func() string {
		t.Helper()
		var doc struct {
			Properties map[string][]string `json:"properties"`
		}
		_ = json.Unmarshal([]byte(must(200, http.MethodGet, "/artifactory/api/storage/wexe/a.txt?properties", "")), &doc)
		return strings.Join(doc.Properties["stage"], ",")
	}
	type entry struct {
		WorkerKey, ExecutionStatus, ErrorCode, TraceID, TriggeredBy string
		TestRun                                                     bool
	}
	history := func(query string) []entry {
		t.Helper()
		var list []entry
		if err := json.Unmarshal([]byte(must(200, http.MethodGet, "/worker/api/v1/execution_history?workerKey=hook"+query, "")), &list); err != nil {
			t.Fatal(err)
		}
		return list
	}
	store, ok := router.Store.(workers.Store)
	if !ok {
		t.Fatal("the router's store holds no workers")
	}
	saved := func() (failures int, last string) {
		t.Helper()
		w, err := store.Workers().Get(t.Context(), "hook")
		if err != nil {
			t.Fatal(err)
		}
		st, err := store.Workers().State(t.Context(), "hook")
		if err != nil {
			t.Fatal(err)
		}
		return w.Failures, st["last"]
	}

	must(200, http.MethodPut, "/artifactory/api/repositories/wexe", `{"rclass":"local","packageType":"generic"}`)
	must(201, http.MethodPut, "/artifactory/wexe/a.txt", "hello")
	must(201, http.MethodPost, "/worker/api/v1/workers", hookDefinition(false))

	// A real execution: the script's value unchanged, its write and its
	// state kept. A success of a worker without debug is not recorded.
	out := must(200, http.MethodPost, "/worker/api/v1/execute/hook", `{"stage":"real"}`)
	if out != `{"data":{"stage":"real","token":"saved","gone":false,"write":204},"executionStatus":"STATUS_SUCCESS"}` {
		t.Fatalf("execute: %s", out)
	}
	if got := stage(); got != "real" {
		t.Fatalf("stage after execute: %q", got)
	}
	if list := history(""); len(list) != 0 {
		t.Fatalf("a success without debug was recorded: %+v", list)
	}

	// A failure is answered 400, recorded and counted.
	status, out := send(http.MethodPost, "/worker/api/v1/execute/hook", `{"stage":"failing","fail":true}`)
	if status != 400 || !strings.Contains(out, "WORKER_SCRIPT_ERROR") || !strings.Contains(out, "asked to fail") {
		t.Fatalf("failure: %d %s", status, out)
	}
	list := history("")
	if len(list) != 1 || list[0].ExecutionStatus != "STATUS_FAIL" || list[0].ErrorCode != "WORKER_SCRIPT_ERROR" ||
		list[0].TriggeredBy != "admin" || list[0].TraceID == "" {
		t.Fatalf("history after the failure: %+v", list)
	}
	failedTrace := list[0].TraceID
	failures, last := saved()
	if failures != 1 || last != "real" {
		t.Fatalf("after the failure: %d failures, state %q", failures, last)
	}

	// A rerun replays the failure's payload through the corrected source,
	// recorded with forceRecord.
	must(200, http.MethodPut, "/worker/api/v1/workers", hookDefinition(true))
	out = must(200, http.MethodPost, "/worker/api/v1/rerun/hook?forceRecord=true", `{"historyEntryId":"`+failedTrace+`"}`)
	if !strings.Contains(out, `"stage":"failing"`) || !strings.Contains(out, "STATUS_SUCCESS") {
		t.Fatalf("rerun: %s", out)
	}
	if list = history(""); len(list) != 2 || list[0].ExecutionStatus != "STATUS_SUCCESS" {
		t.Fatalf("history after the rerun: %+v", list)
	}
	must(404, http.MethodPost, "/worker/api/v1/rerun/hook", `{"historyEntryId":"unknown"}`)
	failures, last = saved()

	// A keyed test with debug: the staged secret overrides the saved one and
	// the removed one is gone; the write is refused, and nothing moves.
	test := `{"action":"GENERIC_EVENT","code":` + mustJSON(t, strings.ReplaceAll(hookSource, "FIXED", "false")) +
		`,"data":{"stage":"test"},"stagedSecrets":[{"key":"token","value":"staged"},{"key":"gone","markedForRemoval":true}]}`
	out = must(200, http.MethodPost, "/worker/api/v1/test/hook?debug=true", test)
	want := `{"genericEvent":{"data":{"stage":"test","token":"staged","gone":true,"write":"` + runctx.MsgWriteRefused +
		`"},"executionStatus":"STATUS_SUCCESS","logs":[]}}`
	if out != want {
		t.Fatalf("keyed test:\n%s\nwant\n%s", out, want)
	}
	if got := stage(); got != "failing" {
		t.Fatalf("a test run changed the property: %q", got)
	}
	if f, l := saved(); f != failures || l != last {
		t.Fatalf("a test run changed the worker: %d failures (was %d), state %q (was %q)", f, failures, l, last)
	}
	if list = history(""); len(list) != 2 {
		t.Fatalf("a test run listed without showTestRun: %+v", list)
	}
	if list = history("&showTestRun=true"); len(list) != 3 || !list[0].TestRun {
		t.Fatalf("the test run with showTestRun: %+v", list)
	}
	// Without debug a test is not recorded; a failing one changes nothing.
	must(200, http.MethodPost, "/worker/api/v1/test/hook", strings.Replace(test, `"stage":"test"`, `"stage":"test","fail":true`, 1))
	if list = history("&showTestRun=true"); len(list) != 3 {
		t.Fatalf("a test without debug was recorded: %+v", list)
	}
	if f, _ := saved(); f != failures {
		t.Fatalf("a failing test run counted: %d failures, was %d", f, failures)
	}

	// The saved secrets are unchanged.
	out = must(200, http.MethodPost, "/worker/api/v1/execute/hook", `{"stage":"after"}`)
	if !strings.Contains(out, `"token":"saved","gone":false`) {
		t.Fatalf("the saved secrets after the tests: %s", out)
	}
	// An unsaved test runs alone.
	out = must(200, http.MethodPost, "/worker/api/v1/test",
		`{"action":"BEFORE_DOWNLOAD","code":"export default async () => ({ status: 1, message: 'ok' })","data":{}}`)
	if out != `{"beforeDownload":{"data":{"status":1,"message":"ok"},"executionStatus":"STATUS_SUCCESS"}}` {
		t.Fatalf("unsaved test: %s", out)
	}
	if list = history("&showTestRun=true"); len(list) != 3 {
		t.Fatalf("an unsaved test was recorded: %+v", list)
	}
	// A chainKey that names no Chain: both v1 tests answer 400 with the
	// envelope, and nothing runs (workers_chains_test.go has the rest).
	for _, path := range []string{"/worker/api/v1/test", "/worker/api/v1/test/hook"} {
		status, out = send(http.MethodPost, path, strings.Replace(test, `{"action"`, `{"chainKey":"shared","action"`, 1))
		if status != 400 || !strings.Contains(out, "chain shared does not exist") {
			t.Fatalf("%s with a chainKey: %d %s", path, status, out)
		}
	}
	if got := stage(); got != "after" {
		t.Fatalf("a refused test changed the property: %q", got)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
