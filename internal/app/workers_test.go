package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// The workers module's six operations (API-02, #2247): the probes answer
// anyone, v1/actions platform administrators, and v2/actions, the scaffold
// tsconfig and the options document platform administrators and, with a
// projectKey, that project's administrators (internal/workers/adapters/http
// tests the project case).
const (
	stWrkLive    = "GET /worker/api/v1/system/liveness"
	stWrkReady   = "GET /worker/api/v1/system/readiness"
	stWrkActions = "GET /worker/api/v1/actions"
	stWrkMeta    = "GET /worker/api/v2/actions"
	stWrkTsc     = "GET /worker/api/v1/scaffold/tsconfig"
	stWrkOptions = "GET /worker/api/v1/options"
)

// The seven worker operations (API-03, #2249): platform administrators, or
// project administrators with projectKey (internal/workers/core/definitions
// tests the project cases).
const (
	stWrkList     = "GET /worker/api/v1/workers"
	stWrkCreate   = "POST /worker/api/v1/workers"
	stWrkUpdate   = "PUT /worker/api/v1/workers"
	stWrkGet      = "GET /worker/api/v1/workers/{workerKey}"
	stWrkDelete   = "DELETE /worker/api/v1/workers/{workerKey}"
	stWrkCreateV2 = "POST /worker/api/v2/workers"
	stWrkUpdateV2 = "PUT /worker/api/v2/workers"
)

// The six run operations (EXE-02, #2254): execute and rerun admit platform
// administrators, project administrators with projectKey and, for a shared
// worker, anyone signed in; the tests admit administrators; the history
// platform administrators and project administrators with projectKey
// (internal/workers/core/runs tests the project cases).
const (
	stWrkExecute = "POST /worker/api/v1/execute/{workerKey}"
	stWrkRerun   = "POST /worker/api/v1/rerun/{workerKey}"
	stWrkHistory = "GET /worker/api/v1/execution_history"
	stWrkTest    = "POST /worker/api/v1/test"
	stWrkTestKey = "POST /worker/api/v1/test/{workerKey}"
	stWrkTestV2  = "POST /worker/api/v2/test/{workerKey}"
)

// hookBody is a v1 GENERIC_EVENT definition of key that returns its input,
// shared or not.
func hookBody(key string, shared bool) string {
	s := "false"
	if shared {
		s = "true"
	}
	return `{"key":"` + key + `","action":"GENERIC_EVENT","enabled":true,"shared":` + s + `,` +
		`"sourceCode":"export default async (context, data) => data;"}`
}

// testRunBody is a test request whose GENERIC_EVENT code returns its input.
const testRunBody = `{"action":"GENERIC_EVENT","code":"export default async (context, data) => data;","data":{"n":1}}`

// testRunBodyV2 is testRunBody with the v2 action.
const testRunBodyV2 = `{"action":{"application":"worker","name":"GENERIC_EVENT"},` +
	`"code":"export default async (context, data) => data;","data":{"n":1}}`

// workerBody is a v1 definition of key that saves: AFTER_BUILD_INFO_SAVE
// takes no filter.
func workerBody(key string) string {
	return `{"key":"` + key + `","action":"AFTER_BUILD_INFO_SAVE","enabled":true,` +
		`"sourceCode":"export default async () => ({ message: 'ok' });"}`
}

// workerBodyV2 is workerBody's v2 form.
func workerBodyV2(key string) string {
	return `{"key":"` + key + `","action":{"application":"artifactory","name":"AFTER_BUILD_INFO_SAVE"},` +
		`"enabled":true,"sourceCode":"export default async () => ({ message: 'ok' });","projectKey":""}`
}

// withWorkers builds the workers module over the fixture's store, with
// the transpiler the runtime gives it, the package's shared worker-host
// pool and the history enabled, so that the run operations serve.
func withWorkers(cfg *RouterConfig) {
	limits := workersapi.DefaultLimits()
	limits.HistoryEnabled = true
	m, err := workers.New(workers.Deps{
		Store: cfg.Store.(workers.Store), Compiler: sandbox.NewTranspiler(0), Sandbox: testPool(), Limits: limits,
	})
	if err != nil {
		panic(err)
	}
	cfg.Workers = m
}

// workerSeeded seeds the worker w-{p} for the principal p.
func workerSeeded(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	if err := f.db.Workers().Create(t.Context(), wmodel.Worker{
		Key: "w-" + p, Action: "AFTER_BUILD_INFO_SAVE", SourceCode: "export default 1",
	}); err != nil && !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
}

// hookSeeded seeds the GENERIC_EVENT worker x-{p}, which returns its
// input, and its recorded execution tr-{p} for a rerun.
func hookSeeded(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	seedHook(t, f.db, "x-"+p, "tr-"+p)
}

// seedHook seeds the GENERIC_EVENT worker key and its recorded execution
// trace.
func seedHook(t *testing.T, db *inmem.Store, key, trace string) {
	t.Helper()
	ctx := t.Context()
	err := db.Workers().Create(ctx, wmodel.Worker{
		Key: key, CreatedBy: "admin", Action: "GENERIC_EVENT", Enabled: true, SourceCode: "export default async (context, data) => data;",
	})
	if err != nil && !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
	err = db.Workers().AddExecution(ctx, wmodel.WorkerExecution{
		ID: trace, TraceID: trace, WorkerKey: key, Action: "GENERIC_EVENT", Status: wmodel.StatusSuccess,
		Started: time.Now(), Ended: time.Now(), Payload: []byte(`{"seeded":true}`),
	})
	if err != nil && !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
}

var workersStatusPart = statusPart{
	generated: map[string]bool{
		stWrkLive: true, stWrkReady: true, stWrkActions: true, stWrkMeta: true, stWrkTsc: true, stWrkOptions: true,
		stWrkList: true, stWrkCreate: true, stWrkUpdate: true, stWrkGet: true, stWrkDelete: true,
		stWrkCreateV2: true, stWrkUpdateV2: true,
		stWrkExecute: true, stWrkRerun: true, stWrkHistory: true, stWrkTest: true, stWrkTestKey: true,
		stWrkTestV2: true,
	},
	tune: withWorkers,
	seed: func(t *testing.T, db *inmem.Store, _ blob.Store) { seedHook(t, db, "st-seeded", "st-trace") },
	rows: func() []statusCase {
		var rows []statusCase
		for _, route := range []string{stWrkLive, stWrkReady} {
			_, path, _ := strings.Cut(route, " ")
			rows = append(rows,
				statusCase{route, path, "", "", 200},
				statusCase{route, path, "user", "", 200},
				// Authentication is skipped, so a bad credential is
				// never read.
				statusCase{route, path, "forged", "", 200},
			)
		}
		for _, route := range []string{stWrkActions, stWrkMeta, stWrkTsc, stWrkOptions} {
			_, path, _ := strings.Cut(route, " ")
			rows = append(rows,
				statusCase{route, path, "admin", "", 200},
				statusCase{route, path, "admin-token", "", 200},
				statusCase{route, path, "", "", 401},
				statusCase{route, path, "anonymous", "", 401},
				statusCase{route, path, "user", "", 403},
				// A projectKey admits only that project's administrators.
				statusCase{route, path + "?projectKey=p1", "user", "", 403},
			)
		}
		const (
			v1    = "/worker/api/v1/workers"
			v2    = "/worker/api/v2/workers"
			st    = v1 + "/st-v1"
			st2   = v1 + "/st-v2"
			unset = v1 + "/st-none"
		)
		// In order, over one fixture: each worker is created, changed,
		// read, listed and deleted; then the run operations' rows.
		rows = append(rows,
			statusCase{stWrkCreate, v1, "", workerBody("st-v1"), 401},
			statusCase{stWrkCreate, v1, "anonymous", workerBody("st-v1"), 401},
			statusCase{stWrkCreate, v1, "user", workerBody("st-v1"), 403},
			statusCase{stWrkCreate, v1, "admin", `{"key":"st-v1","action":"BEFORE_LUNCH","enabled":true,` +
				`"sourceCode":"export default 1"}`, 400},
			statusCase{stWrkCreate, v1, "admin", workerBody("st-v1"), 201},
			statusCase{stWrkCreate, v1, "admin", workerBody("st-v1"), 400},
			statusCase{stWrkCreate, v1 + "?projectKey=p1", "admin", workerBody("st-x"), 400},
			statusCase{stWrkCreateV2, v2, "", workerBodyV2("st-v2"), 401},
			statusCase{stWrkCreateV2, v2, "user", workerBodyV2("st-v2"), 403},
			statusCase{stWrkCreateV2, v2, "admin-token", workerBodyV2("st-v2"), 201},
			statusCase{stWrkCreateV2, v2, "admin", workerBodyV2("st-v2"), 400},
			statusCase{stWrkUpdate, v1, "", `{"key":"st-v1","enabled":false}`, 401},
			statusCase{stWrkUpdate, v1, "user", `{"key":"st-v1","enabled":false}`, 403},
			statusCase{stWrkUpdate, v1, "admin", `{"key":"st-none","enabled":false}`, 404},
			statusCase{stWrkUpdate, v1, "admin", `{"key":"st-v1","sourceCode":"export default async (("}`, 400},
			statusCase{stWrkUpdate, v1, "admin", `{"key":"st-v1","enabled":false}`, 200},
			statusCase{stWrkUpdateV2, v2, "", `{"key":"st-v2","enabled":false}`, 401},
			statusCase{stWrkUpdateV2, v2, "user", `{"key":"st-v2","enabled":false}`, 403},
			statusCase{stWrkUpdateV2, v2, "admin", `{"key":"st-none","enabled":false}`, 404},
			statusCase{stWrkUpdateV2, v2, "admin", `{"key":"st-v2","enabled":false}`, 204},
			statusCase{stWrkGet, st, "", "", 401},
			statusCase{stWrkGet, st, "anonymous", "", 401},
			statusCase{stWrkGet, st, "user", "", 403},
			statusCase{stWrkGet, st, "admin", "", 200},
			statusCase{stWrkGet, st2, "admin-token", "", 200},
			statusCase{stWrkGet, unset, "admin", "", 404},
			statusCase{stWrkGet, st + "?projectKey=p1", "admin", "", 404},
			statusCase{stWrkList, v1, "", "", 401},
			statusCase{stWrkList, v1, "user", "", 403},
			statusCase{stWrkList, v1 + "?projectKey=p1", "user", "", 403},
			statusCase{stWrkList, v1, "admin", "", 200},
			statusCase{stWrkList, v1 + "?action=AFTER_BUILD_INFO_SAVE", "admin-token", "", 200},
			statusCase{stWrkDelete, st, "", "", 401},
			statusCase{stWrkDelete, st, "user", "", 403},
			statusCase{stWrkDelete, st, "admin", "", 204},
			statusCase{stWrkDelete, st, "admin", "", 404},
			statusCase{stWrkDelete, st2, "admin-token", "", 204},
		)
		return append(rows, runStatusRows()...)
	},
}

// runStatusRows are the run operations' rows, over workers they create.
func runStatusRows() []statusCase {
	const (
		v1      = "/worker/api/v1/workers"
		execute = "/worker/api/v1/execute/"
		rerun   = "/worker/api/v1/rerun/st-seeded"
		history = "/worker/api/v1/execution_history"
		test    = "/worker/api/v1/test"
		testV2  = "/worker/api/v2/test/"
	)
	throws := `{"key":"st-throws","action":"GENERIC_EVENT","enabled":true,` +
		`"sourceCode":"export default async () => { throw new Error('boom'); };"}`
	return []statusCase{
		{stWrkCreate, v1, "admin", hookBody("st-hook", false), 201},
		{stWrkCreate, v1, "admin", hookBody("st-shared", true), 201},
		{stWrkCreate, v1, "admin", throws, 201},
		{stWrkCreate, v1, "admin", workerBody("st-after"), 201},
		{stWrkExecute, execute + "st-hook", "", `{"a":1}`, 401},
		{stWrkExecute, execute + "st-hook", "anonymous", `{"a":1}`, 401},
		{stWrkExecute, execute + "st-hook", "user", `{"a":1}`, 403},
		{stWrkExecute, execute + "st-none", "user", `{"a":1}`, 403},
		{stWrkExecute, execute + "st-shared", "user", `{"a":1}`, 200},
		{stWrkExecute, execute + "st-hook", "admin", `{"a":1}`, 200},
		{stWrkExecute, execute + "st-hook", "admin-token", "", 200},
		{stWrkExecute, execute + "st-none", "admin", `{"a":1}`, 404},
		{stWrkExecute, execute + "st-after", "admin", `{"a":1}`, 400},
		{stWrkExecute, execute + "st-throws", "admin", `{"a":1}`, 400},
		{stWrkExecute, execute + "st-hook?projectKey=p1", "admin", `{"a":1}`, 404},
		{stWrkRerun, rerun, "", `{"historyEntryId":"st-trace"}`, 401},
		{stWrkRerun, rerun, "user", `{"historyEntryId":"st-trace"}`, 403},
		{stWrkRerun, rerun, "admin", `{"historyEntryId":"st-trace"}`, 200},
		{stWrkRerun, rerun + "?forceRecord=true", "admin-token", `{"historyEntryId":"st-trace"}`, 200},
		{stWrkRerun, rerun, "admin", `{"historyEntryId":"st-unknown"}`, 404},
		{stWrkRerun, rerun, "admin", `{}`, 400},
		{stWrkHistory, history, "", "", 401},
		{stWrkHistory, history, "user", "", 403},
		{stWrkHistory, history + "?projectKey=p1", "user", "", 403},
		{stWrkHistory, history, "admin", "", 200},
		{stWrkHistory, history + "?workerKey=st-throws&showTestRun=true&maxItems=5&start=0&end=" +
			"9999999999999", "admin-token", "", 200},
		{stWrkTest, test, "", testRunBody, 401},
		{stWrkTest, test, "user", testRunBody, 403},
		{stWrkTest, test, "admin", testRunBody, 200},
		{stWrkTest, test, "admin", `{"action":"BEFORE_LUNCH","code":"export default 1","data":{}}`, 400},
		{stWrkTest, test, "admin", `{"action":"GENERIC_EVENT","code":"import x from 'y';","data":{}}`, 400},
		{stWrkTestKey, test + "/st-hook", "", testRunBody, 401},
		{stWrkTestKey, test + "/st-hook", "user", testRunBody, 403},
		{stWrkTestKey, test + "/st-hook?debug=true", "admin", testRunBody, 200},
		{stWrkTestKey, test + "/st-never-deployed", "admin-token", testRunBody, 200},
		{stWrkTestKey, test + "/st-hook?projectKey=p1", "admin", testRunBody, 404},
		{stWrkTestKey, test + "/st-hook", "admin", `{"action":"GENERIC_EVENT","code":"x(","data":{}}`, 400},
		{stWrkTestV2, testV2 + "st-hook", "", testRunBodyV2, 401},
		{stWrkTestV2, testV2 + "st-hook", "user", testRunBodyV2, 403},
		{stWrkTestV2, testV2 + "st-hook", "admin", testRunBodyV2, 200},
		{stWrkTestV2, testV2 + "st-never-deployed", "admin", testRunBodyV2, 200},
		{stWrkTestV2, testV2 + "st-hook?projectKey=p1", "admin", testRunBodyV2, 404},
		{
			stWrkTestV2, testV2 + "st-hook", "admin",
			`{"action":{"application":"artifactory","name":"GENERIC_EVENT"},"code":"export default 1","data":{}}`, 400,
		},
	}
}

// open is r answered whatever credential comes with it.
func open(r matrixRow) matrixRow { r.open = true; return r }

// The seeded hook belongs to admin. Other administrators may invoke it.
func seededWorkerAuthor(p matrixPrincipal) int {
	if p.admin && p.user != "admin" {
		return http.StatusForbidden
	}
	return administrators(p)
}

var workersMatrixPart = matrixPart{
	tune: withWorkers,
	rows: func() []matrixRow {
		return []matrixRow{
			open(at(stWrkLive, "", noCredentials, 200)),
			open(at(stWrkReady, "", noCredentials, 200)),
			at(stWrkActions, "", administrators, 200),
			at(stWrkMeta, "", administrators, 200),
			at(stWrkTsc, "", administrators, 200),
			at(stWrkOptions, "", administrators, 200),
			at(stWrkList, "", administrators, 200),
			at(stWrkCreate, workerBody("c-{p}"), administrators, 201),
			at(stWrkCreateV2, workerBodyV2("c2-{p}"), administrators, 201),
			at(stWrkUpdate, `{"key":"w-{p}","enabled":false}`, administrators, 200).seeding(workerSeeded),
			at(stWrkUpdateV2, `{"key":"w-{p}","enabled":false}`, administrators, 204).seeding(workerSeeded),
			row(stWrkGet, "/worker/api/v1/workers/w-{p}", "", administrators, 200).seeding(workerSeeded),
			row(stWrkDelete, "/worker/api/v1/workers/w-{p}", "", administrators, 204).seeding(workerSeeded).alone(),
			row(stWrkExecute, "/worker/api/v1/execute/x-{p}", `{"a":1}`, administrators, 200).seeding(hookSeeded),
			row(stWrkRerun, "/worker/api/v1/rerun/x-{p}", `{"historyEntryId":"tr-{p}"}`, administrators, 200).
				seeding(hookSeeded),
			at(stWrkHistory, "", administrators, 200),
			at(stWrkTest, testRunBody, administrators, 200),
			row(stWrkTestKey, "/worker/api/v1/test/x-{p}", testRunBody, seededWorkerAuthor, 200).seeding(hookSeeded),
			row(stWrkTestV2, "/worker/api/v2/test/x-{p}", testRunBodyV2, seededWorkerAuthor, 200).seeding(hookSeeded),
		}
	},
}

// TestAccWorkersOverRuntime: the runtime builds the workers module with the
// configured limits. Its probes answer OK without credentials, the
// catalogue lists 43 actions, options' maxCodeChars is
// workers.source_limit, which saves compile with, refusals use the Access
// envelope, and readiness answers 503 once the store is closed.
func TestAccWorkersOverRuntime(t *testing.T) {
	const password = "workers-password"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	cfg.Workers.SourceLimit = 4321
	rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens,
		Access: rt.modules.access.API(), Configuration: rt.modules.configuration.API(),
		Workers: rt.modules.workers, Logging: rt.Logging, BaseURL: cfg.BaseURL,
	}))
	closed := false
	t.Cleanup(func() {
		server.Close()
		if !closed {
			_ = rt.Close(context.Background())
		}
	})
	send := func(method, path, user, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if user != "" {
			req.SetBasicAuth(user, password)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(out)
	}
	call := func(path, user string) (int, string) {
		t.Helper()
		return send(http.MethodGet, path, user, "")
	}
	for _, path := range []string{"/worker/api/v1/system/liveness", "/worker/api/v1/system/readiness"} {
		if status, body := call(path, ""); status != 200 || body != "OK" {
			t.Fatalf("%s: %d %q", path, status, body)
		}
	}
	_, body := call("/worker/api/v1/actions", "admin")
	var names []string
	if err := json.Unmarshal([]byte(body), &names); err != nil || len(names) != 43 {
		t.Fatalf("actions: %d names, %v: %s", len(names), err, body)
	}
	_, body = call("/worker/api/v1/options", "admin")
	if !strings.Contains(body, `"maxCodeChars":4321`) {
		t.Fatalf("options: %s", body)
	}
	status, body := call("/worker/api/v2/actions", "")
	var envelope struct {
		Errors []struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); status != 401 || err != nil || len(envelope.Errors) != 1 {
		t.Fatalf("anonymous v2/actions: %d %s", status, body)
	}

	// Saves compile with workers.source_limit: one character over it is
	// refused, and a source that fits is saved and read back as sent.
	over := `{"key":"big","action":"AFTER_BUILD_INFO_SAVE","enabled":true,"sourceCode":"` +
		strings.Repeat("x", 4322) + `"}`
	if status, body := send(http.MethodPost, "/worker/api/v1/workers", "admin", over); status != 400 ||
		!strings.Contains(body, "source must be 1 to 4321 characters") {
		t.Fatalf("oversized source: %d %s", status, body)
	}
	if status, body := send(http.MethodPost, "/worker/api/v1/workers", "admin", workerBody("rt")); status != 201 {
		t.Fatalf("save: %d %s", status, body)
	}
	status, body = call("/worker/api/v1/workers/rt", "admin")
	var read struct {
		SourceCode string `json:"sourceCode"`
	}
	if err := json.Unmarshal([]byte(body), &read); status != 200 || err != nil ||
		read.SourceCode != "export default async () => ({ message: 'ok' });" {
		t.Fatalf("read: %d %s", status, body)
	}
	// A missing worker answers the Access envelope with no key field,
	// which `jf worker deploy` reads as a worker to create.
	status, body = call("/worker/api/v1/workers/none", "admin")
	if err := json.Unmarshal([]byte(body), &envelope); status != 404 || err != nil || len(envelope.Errors) != 1 ||
		strings.Contains(body, `"key"`) {
		t.Fatalf("missing worker: %d %s", status, body)
	}

	if err := rt.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	closed = true
	if status, body := call("/worker/api/v1/system/readiness", ""); status != http.StatusServiceUnavailable {
		t.Fatalf("readiness over a closed store: %d %s", status, body)
	}
	if status, body := call("/worker/api/v1/system/liveness", ""); status != 200 || body != "OK" {
		t.Fatalf("liveness over a closed store: %d %q", status, body)
	}
}
