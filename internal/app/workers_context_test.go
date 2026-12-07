package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox/host"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

// runInHelper runs src once in a worker-host helper served in this process
// over pipes, answering its Call frames with services, and returns the
// Result. It stands in for the pool (RT-03, #2250): the helper, the frames
// and the context services are the production ones; EXE-01 (#2253) runs
// the same execution through the pool.
func runInHelper(t *testing.T, services port.ContextServices, src string, rc sandbox.RunContext) sandbox.Result {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	prog, err := sandbox.NewTranspiler(0).Compile(ctx, src)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	exited := make(chan int, 1)
	go func() {
		exited <- host.Main(ctx, inR, outW)
		_ = outW.Close()
	}()
	defer func() {
		_ = inW.Close()
		cancel()
		<-exited
	}()
	var wmu sync.Mutex
	write := func(m sandbox.Message) {
		wmu.Lock()
		defer wmu.Unlock()
		if err := sandbox.WriteFrame(inW, m); err != nil {
			t.Errorf("write %s: %v", m.FrameType(), err)
		}
	}
	if m, err := sandbox.ReadFrame(outR); err != nil || m.FrameType() != sandbox.TypeReady {
		t.Fatalf("first frame %v, %v", m, err)
	}
	write(sandbox.Load{Hash: prog.Hash, JS: string(prog.JS)})
	// Limits no test reaches: the helper shares this process's CPU time and
	// heap with the server.
	write(sandbox.Run{ExecutionID: "acc", Hash: prog.Hash, Context: rc, Limits: sandbox.Limits{
		CallTimeout: time.Minute, Deadline: time.Now().Add(2 * time.Minute), MemoryLimit: 1 << 30, CPULimit: time.Hour,
	}})
	var calls sync.WaitGroup
	defer calls.Wait()
	for {
		m, err := sandbox.ReadFrame(outR)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		switch m := m.(type) {
		case *sandbox.Call:
			calls.Add(1)
			go func() {
				defer calls.Done()
				v, err := services.Call(ctx, m.Service, m.Method, m.Args)
				r := sandbox.Reply{ExecutionID: m.ExecutionID, CallID: m.CallID, Value: v}
				if err != nil {
					r.Value, r.Error = nil, err.Error()
				}
				write(r)
			}()
		case *sandbox.Result:
			return *m
		case *sandbox.Breach:
		default:
			t.Fatalf("unexpected %s frame", m.FrameType())
		}
	}
}

// TestAccWorkerContextPlatformHTTP: a worker's platformHttp reaches this
// instance's real router in-process, as its creator, under real
// permissions. An annotating creator's worker sets a property; a read-only
// creator's is refused with 403 and the property is unchanged; a test run
// may read but not write; the platformToken is issued only when used and
// answers 401 once the execution ends. On SQLite and PostgreSQL.
func TestAccWorkerContextPlatformHTTP(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkerContextPlatformHTTP(t, backend) })
	}
}

func testWorkerContextPlatformHTTP(t *testing.T, backend string) {
	const password = "worker-context-admin"
	var router RouterConfig
	origHandler := newHandler
	newHandler = func(c RouterConfig) http.Handler {
		router = c
		return origHandler(c)
	}
	t.Cleanup(func() { newHandler = origHandler })
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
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
		}
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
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
	execute := func(w wmodel.Worker, test bool, src string) (sandbox.Result, *runctx.Services) {
		t.Helper()
		s := mod.Contexts().Services(runctx.Execution{Worker: w, Test: test, Deadline: time.Now().Add(2 * time.Minute)})
		res := runInHelper(t, s, src, sandbox.RunContext{BaseURL: mod.Contexts().BaseURL()})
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

// closeServices ends an execution's services, as the engine does, revoking
// its token.
func closeServices(t *testing.T, s *runctx.Services) {
	t.Helper()
	if err := s.Close(t.Context()); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
