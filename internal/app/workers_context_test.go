package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox/host"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// helperEnv makes this test binary a worker-host helper when the pool
// starts it: the pool empties a helper's environment of everything else.
// App's own pool starts the binary with the "worker-host" argument
// instead, since a test that saves an enabled worker activates it
// (EXE-01); without the check below the binary would run every test again
// in each helper it starts.
const helperEnv = "ARTIFACTWEAVE_TEST_WORKER_HOST"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" || slices.Contains(os.Args[1:], "worker-host") {
		os.Exit(host.Main(context.Background(), os.Stdin, os.Stdout))
	}
	code := m.Run()
	closeSharedPool()
	os.Exit(code)
}

// helperPoolOptions starts a one-helper pool whose helper is this test
// binary.
func helperPoolOptions() sandbox.PoolOptions {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	opts := sandbox.PoolOptions{Hosts: 1, Executable: exe, Args: []string{"-test.run=^$"}, Env: []string{helperEnv + "=1"}}
	// A -cover test binary writes its counters to GOCOVERDIR when it exits
	// without running its tests, so the helper's coverage reaches the merge.
	if f := flag.Lookup("test.gocoverdir"); f != nil && f.Value.String() != "" {
		opts.Env = append(opts.Env, "GOCOVERDIR="+f.Value.String())
	}
	return opts
}

// sharedPool is the one pool the status table's and the matrix's fixtures
// run workers on (EXE-02), built on first use and closed after the
// package's tests: a pool per fixture would start a helper per fixture.
var sharedPool struct {
	once sync.Once
	pool *sandbox.Pool
}

func testPool() *sandbox.Pool {
	sharedPool.once.Do(func() { sharedPool.pool = sandbox.NewPool(helperPoolOptions()) })
	return sharedPool.pool
}

func closeSharedPool() {
	if sharedPool.pool == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = sharedPool.pool.Close(ctx)
}

// newHelperPool returns a one-helper worker-host pool whose helper is this
// test binary, closed at cleanup.
func newHelperPool(t *testing.T) *sandbox.Pool {
	t.Helper()
	p := sandbox.NewPool(helperPoolOptions())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return p
}

// TestAccWorkerContextPlatformHTTP: a worker's platformHttp reaches this
// instance's real router in-process, as its creator, under real
// permissions. An annotating creator's worker sets a property; a read-only
// creator's is refused with 403 and the property is unchanged, and so is
// the annotating creator's once it loses annotate; a test run
// may read but not write; the platformToken is issued only when used and
// answers 401 once the execution ends. On SQLite and PostgreSQL.
func TestAccWorkerContextPlatformHTTP(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkerContextPlatformHTTP(t, backend) })
	}
}

func workerContextServer(t *testing.T, backend, password string, enableHistory bool) (RouterConfig, func(method, path, auth, body string) (int, string)) {
	t.Helper()
	var router RouterConfig
	origHandler := newHandler
	newHandler = func(c RouterConfig) http.Handler {
		router = c
		return origHandler(c)
	}
	t.Cleanup(func() { newHandler = origHandler })
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	if enableHistory {
		cfg.Workers.HistoryEnabled = true
	}
	cfg.BaseURL = "http://registry.test:8082"
	cfg.Bootstrap.AdminPassword = password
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
	send := func(method, path, auth, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(auth, "Bearer ") {
			req.Header.Set("Authorization", auth)
		} else if auth != "" {
			req.SetBasicAuth(auth, password)
			support.SignInOver(http.DefaultClient, req)
		}
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(b)
	}
	return router, send
}

func testWorkerContextPlatformHTTP(t *testing.T, backend string) {
	const password = "worker-context-admin"
	router, send := workerContextServer(t, backend, password, false)
	must := func(want int, method, path, auth, body string) {
		t.Helper()
		if status, out := send(method, path, auth, body); status != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, status, out, want)
		}
	}
	// A generic repository with one file; annotator may annotate it, reader
	// may only read it.
	must(200, http.MethodPut, "/artifactory/api/repositories/wctx", "admin", `{"rclass":"local","packageType":"generic"}`)
	must(201, http.MethodPut, "/artifactory/wctx/a.txt", "admin", "hello")
	for _, user := range []string{"annotator", "reader"} {
		must(201, http.MethodPut, "/artifactory/api/security/users/"+user, "admin",
			`{"email":"`+user+`@example.com","password":"`+password+`"}`)
	}
	must(200, http.MethodPut, "/artifactory/api/v2/security/permissions/wctx", "admin",
		`{"name":"wctx","repo":{"repositories":["wctx"],"actions":{"users":{"annotator":["read","annotate"],"reader":["read"]}}}}`)

	mod := router.Workers
	if mod == nil {
		t.Fatal("the router was given no workers module")
	}
	properties := func() string {
		t.Helper()
		_, out := send(http.MethodGet, "/artifactory/api/storage/wctx/a.txt?properties", "admin", "")
		return out
	}
	// The production pool and helper, with the services as the engine
	// (EXE-01) will build them.
	pool := newHelperPool(t)
	compiler := sandbox.NewTranspiler(0)
	execute := func(w wmodel.Worker, test bool, src string) (wmodel.RunOutput, *runctx.Services) {
		t.Helper()
		prog, err := compiler.Compile(t.Context(), src)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		s := mod.Contexts().Services(runctx.Execution{Worker: w, Test: test, Deadline: time.Now().Add(2 * time.Minute)})
		res, err := pool.Run(t.Context(), prog, wmodel.RunInput{
			ExecutionID: "acc", Action: string(w.Action), BaseURL: mod.Contexts().BaseURL(),
		}, s)
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return res, s
	}
	setProperty := `export default async (context) => {
		try {
			const res = await context.clients.platformHttp.put("/artifactory/api/storage/wctx/a.txt?properties=stage=done");
			return {status: res.status, baseUrl: context.baseUrl};
		} catch (e) {
			return {status: e.status, message: e.message};
		}
	}`

	// The annotating creator's worker sets the property through the real
	// handler.
	annotator := wmodel.Worker{Key: "annotate", Action: "AFTER_CREATE", CreatedBy: "annotator"}
	res, s := execute(annotator, false, setProperty)
	if res.ErrorCode != "" || string(res.Value) != `{"status":204,"baseUrl":"http://registry.test:8082"}` {
		t.Fatalf("annotator: %s %q %s", res.ErrorCode, res.ErrorMessage, res.Value)
	}
	closeServices(t, s)
	if !strings.Contains(properties(), `"stage":["done"]`) {
		t.Fatalf("properties after the annotator's worker: %s", properties())
	}
	// A read-only creator's worker is refused, and nothing changes.
	reader := wmodel.Worker{Key: "read", Action: "AFTER_CREATE", CreatedBy: "reader"}
	res, s = execute(reader, false, strings.ReplaceAll(setProperty, "stage=done", "stage=bad"))
	if res.ErrorCode != "" || !strings.Contains(string(res.Value), `"status":403`) {
		t.Fatalf("reader: %s %q %s", res.ErrorCode, res.ErrorMessage, res.Value)
	}
	closeServices(t, s)
	if out := properties(); strings.Contains(out, "bad") || !strings.Contains(out, `"stage":["done"]`) {
		t.Fatalf("properties after the reader's worker: %s", out)
	}
	// The creator loses annotate: the next execution's token carries what
	// the creator holds now, so its call is refused (EPIC-RT, #2268).
	must(200, http.MethodPut, "/artifactory/api/v2/security/permissions/wctx", "admin",
		`{"name":"wctx","repo":{"repositories":["wctx"],"actions":{"users":{"annotator":["read"],"reader":["read"]}}}}`)
	res, s = execute(annotator, false, strings.ReplaceAll(setProperty, "stage=done", "stage=revoked"))
	if res.ErrorCode != "" || !strings.Contains(string(res.Value), `"status":403`) {
		t.Fatalf("annotator after losing annotate: %s %q %s", res.ErrorCode, res.ErrorMessage, res.Value)
	}
	closeServices(t, s)
	if out := properties(); strings.Contains(out, "revoked") || !strings.Contains(out, `"stage":["done"]`) {
		t.Fatalf("properties after the demoted annotator's worker: %s", out)
	}
	must(200, http.MethodPut, "/artifactory/api/v2/security/permissions/wctx", "admin",
		`{"name":"wctx","repo":{"repositories":["wctx"],"actions":{"users":{"annotator":["read","annotate"],"reader":["read"]}}}}`)

	// A test run reads, and its writes are refused before the handler.
	res, s = execute(annotator, true, `export default async (context) => {
		const read = await context.clients.platformHttp.get("/artifactory/api/storage/wctx/a.txt?properties");
		let refused;
		try { await context.clients.platformHttp.post("/artifactory/api/storage/wctx/a.txt?properties=stage=test") }
		catch (e) { refused = e.message }
		return [read.status, read.data.properties.stage[0], refused];
	}`)
	if res.ErrorCode != "" || string(res.Value) != `[200,"done","`+runctx.MsgWriteRefused+`"]` {
		t.Fatalf("test run: %s %q %s", res.ErrorCode, res.ErrorMessage, res.Value)
	}
	closeServices(t, s)

	// The platformToken authenticates as the creator until the execution
	// ends, then answers 401.
	tokens := router.Access.Tokens
	description := runctx.TokenDescription("annotate", "AFTER_CREATE")
	res, s = execute(annotator, false, `export default async (context) => context.platformToken`)
	var token string
	if err := json.Unmarshal(res.Value, &token); err != nil || token == "" {
		t.Fatalf("platformToken: %s %q %s", res.ErrorCode, res.ErrorMessage, res.Value)
	}
	if status, out := send(http.MethodGet, "/artifactory/api/storage/wctx/a.txt", "Bearer "+token, ""); status != 200 {
		t.Fatalf("the live token: %d %s", status, out)
	}
	closeServices(t, s)
	if status, out := send(http.MethodGet, "/artifactory/api/storage/wctx/a.txt", "Bearer "+token, ""); status != 401 {
		t.Fatalf("the revoked token: %d %s", status, out)
	}
	// A worker that touches neither platformToken nor platformHttp issues
	// no token.
	listed, err := tokens.List(t.Context(), description)
	if err != nil {
		t.Fatal(err)
	}
	res, s = execute(annotator, false, `export default async (context) => context.baseUrl`)
	closeServices(t, s)
	after, err := tokens.List(t.Context(), description)
	if err != nil || res.ErrorCode != "" || len(after) != len(listed) {
		t.Fatalf("a worker without platform calls: %d tokens before, %d after (%v); %s", len(listed), len(after), err, res.ErrorMessage)
	}
}

// TestAccWorkerEffectiveCodeAuthority checks worker authoring and invocation
// through the public routes and the server-mediated platform HTTP client:
// the creator and any platform administrator may change a worker's code,
// another project administrator and a project-bound token may not.
func TestAccWorkerEffectiveCodeAuthority(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkerEffectiveCodeAuthority(t, backend) })
	}
}

func testWorkerEffectiveCodeAuthority(t *testing.T, backend string) {
	const password = "worker-code-authority"
	router, send := workerContextServer(t, backend, password, true)
	must := func(want int, method, path, auth, body string) string {
		t.Helper()
		code, out := send(method, path, auth, body)
		if code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, code, out, want)
		}
		return strings.TrimSpace(out)
	}
	const (
		defs     = "/worker/api/v1/workers"
		project  = "?projectKey=team"
		operator = "operator"
	)
	must(201, http.MethodPost, "/access/api/v1/projects", "admin", `{"project_key":"team","display_name":"Worker team"}`)
	must(201, http.MethodPut, "/artifactory/api/security/users/operator", "admin",
		`{"email":"`+operator+`@example.test","password":"`+password+`"}`)
	must(200, http.MethodPut, "/access/api/v1/projects/team/users/operator", "admin", `{"roles":["Project Admin"]}`)
	must(200, http.MethodGet, defs, "admin", "")
	must(403, http.MethodGet, defs, operator, "")

	const initial = "export default async () => 1"
	const read = `export default async (context) => {
		try { return (await context.clients.platformHttp.get("/worker/api/v1/workers")).status }
		catch (err) { return err.status }
	}`
	definition := func(key, source string) string {
		return `{"key":"` + key + `","action":"GENERIC_EVENT","projectKey":"team","enabled":true,"debug":true,"shared":true,"sourceCode":` + mustJSON(t, source) + `}`
	}
	must(201, http.MethodPost, defs, "admin", definition("approved", initial))
	must(201, http.MethodPost, defs, operator, definition("project-owned", read))
	ownerToken, err := router.Access.Tokens.Issue(t.Context(), accessapi.TokenRequest{Username: "admin", Scope: kernel.UserScope()})
	if err != nil {
		t.Fatal(err)
	}
	must(200, http.MethodPut, defs, "Bearer "+ownerToken.AccessToken, definition("approved", read))

	// A real project-bound token for the creator passes project administration
	// for metadata. Its ceiling participates in both code-authoring decisions.
	token, err := router.Access.Tokens.Issue(t.Context(), accessapi.TokenRequest{
		Username: "admin", Scope: kernel.Scope{Entries: []kernel.ScopeEntry{
			{Kind: kernel.ScopeRoles, Project: "team", Names: []string{"Project Admin"}},
		}}, ProjectKey: "team", ByAdmin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, editor := range []string{operator, "Bearer " + token.AccessToken} {
		must(200, http.MethodPut, defs, editor, `{"key":"approved","projectKey":"team","description":"reviewed"}`)
		must(403, http.MethodPut, defs, editor, definition("approved", initial))
	}
	// Any platform administrator may change another creator's code, as
	// 7.x's Update Worker asks only for Platform Admin (#2505).
	must(200, http.MethodPut, defs, "admin", definition("project-owned", initial))
	must(200, http.MethodPut, defs, "admin", definition("project-owned", read))
	for _, version := range []string{"v1", "v2"} {
		action := `"GENERIC_EVENT"`
		if version == "v2" {
			action = `{"application":"worker","name":"GENERIC_EVENT"}`
		}
		test := `{"action":` + action + `,"code":` + mustJSON(t, read) + `,"data":{}}`
		path := "/worker/api/" + version + "/test/"
		must(403, http.MethodPost, path+"approved"+project, operator, test)
		must(403, http.MethodPost, path+"approved"+project, "Bearer "+token.AccessToken, test)
		got := must(200, http.MethodPost, path+"approved"+project, "admin", test)
		if got != `{"genericEvent":{"data":200,"executionStatus":"STATUS_SUCCESS"}}` {
			t.Fatalf("%s creator's keyed test: %s", version, got)
		}
		got = must(200, http.MethodPost, path+"project-owned"+project, operator, test)
		if got != `{"genericEvent":{"data":403,"executionStatus":"STATUS_SUCCESS"}}` {
			t.Fatalf("%s project's creator's keyed test: %s", version, got)
		}
	}

	const success = `{"data":200,"executionStatus":"STATUS_SUCCESS"}`
	if got := must(200, http.MethodPost, "/worker/api/v1/execute/approved", operator, "{}"); got != success {
		t.Fatalf("shared invocation: %s", got)
	}
	out := must(200, http.MethodGet, "/worker/api/v1/execution_history?workerKey=approved", "admin", "")
	var history []struct{ TraceID, TriggeredBy string }
	if err := json.Unmarshal([]byte(out), &history); err != nil || len(history) != 1 ||
		history[0].TraceID == "" || history[0].TriggeredBy != operator {
		t.Fatalf("shared invocation history: %s, %v", out, err)
	}
	if got := must(200, http.MethodPost, "/worker/api/v1/rerun/approved", operator,
		`{"historyEntryId":"`+history[0].TraceID+`"}`); got != success {
		t.Fatalf("shared rerun: %s", got)
	}
}

// closeServices ends an execution's services, as the engine does, revoking
// its token.
func closeServices(t *testing.T, s *runctx.Services) {
	t.Helper()
	if err := s.Close(t.Context()); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
