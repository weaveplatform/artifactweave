package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

// TestAccWorkersEngineOverStores runs the engine (EXE-01) over the
// application's SQLite and PostgreSQL stores with the real worker-host
// pool: a debug worker's success is recorded with its console line and
// state; a script error is recorded with WORKER_SCRIPT_ERROR and counted;
// a run that waits for the pool's one busy helper past the queue timeout
// fails with WORKER_QUEUE_TIMEOUT, wraps ErrRetry, is recorded and is not
// counted.
func TestAccWorkersEngineOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersEngineOverStores(t, backend) })
	}
}

// signalSession tells started when its execution makes its first context
// call, so the test knows the helper is running it.
type signalSession struct {
	*runctx.Services
	once    *sync.Once
	started chan struct{}
}

func (s signalSession) Call(ctx context.Context, service, method string, args json.RawMessage) (json.RawMessage, error) {
	s.once.Do(func() { close(s.started) })
	return s.Services.Call(ctx, service, method, args) //nolint:wrapcheck // passes the script's answer through
}

func testWorkersEngineOverStores(t *testing.T, backend string) {
	cfg := testConfig(t)
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	ctx := context.Background()
	rt, err := OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const queueTimeout = 500 * time.Millisecond
	opts := sandbox.PoolOptions{
		Hosts: 1, Executable: exe, Args: []string{"-test.run=^$"}, Env: []string{helperEnv + "=1"},
		QueueTimeout: queueTimeout, CPULimit: 30 * time.Second, Timeout: time.Minute,
	}
	if f := flag.Lookup("test.gocoverdir"); f != nil && f.Value.String() != "" {
		opts.Env = append(opts.Env, "GOCOVERDIR="+f.Value.String())
	}
	pool := sandbox.NewPool(opts)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := pool.Close(cctx); err != nil {
			t.Error(err)
		}
	})
	limits := workersapi.DefaultLimits()
	limits.HistoryEnabled, limits.QueueTimeout, limits.Timeout = true, queueTimeout, time.Minute
	started := make(chan struct{})
	var once sync.Once
	contexts := rt.modules.workers.Contexts()
	engine := execute.New(execute.Deps{
		Store: rt.Store, Compiler: sandbox.NewTranspiler(0), Sandbox: pool, BaseURL: contexts.BaseURL(),
		Limits: limits,
		Services: func(e runctx.Execution) execute.Session {
			return signalSession{Services: contexts.Services(e), once: &once, started: started}
		},
	})
	ws := rt.Store.Workers()
	save := func(key, src string) wmodel.Worker {
		t.Helper()
		w := wmodel.Worker{Key: key, Action: "GENERIC_EVENT", Enabled: true, Debug: true, SourceCode: src}
		if err := ws.Create(ctx, w); err != nil {
			t.Fatal(err)
		}
		got, err := ws.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// A helper's cold start counts against the 500 ms queue timeout, and on
	// a loaded runner it can take longer (the first run then times out in
	// the queue). Warm the one helper with an unsaved, unrecorded run until
	// one gets through, so the timed runs below meet a started helper.
	warm := wmodel.Worker{Action: "GENERIC_EVENT", SourceCode: "export default async () => 1;"}
	for deadline := time.Now().Add(2 * time.Minute); ; {
		out, err := engine.Run(ctx, warm, wmodel.TriggerTest, json.RawMessage(`{}`), execute.RunOptions{TestRun: true})
		if err == nil && !out.Failed() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the helper never started: %+v %v", out, err)
		}
	}

	// A debug worker's success, with its console line and state.
	ok := save("ok", `export default async (context, data) => {
		console.log("hello " + data.name);
		context.state.set("seen", "1");
		return { greeting: "hi " + data.name };
	}`)
	out, err := engine.Run(ctx, ok, wmodel.TriggerHTTP, json.RawMessage(`{"name":"ada"}`),
		execute.RunOptions{TriggeredBy: "admin"})
	if err != nil || out.Failed() || string(out.Data) != `{"greeting":"hi ada"}` {
		t.Fatalf("success: %+v %v", out, err)
	}
	e, err := ws.ExecutionByTrace(ctx, out.TraceID)
	if err != nil {
		t.Fatal(err)
	}
	if e.Status != wmodel.StatusSuccess || e.TriggeredBy != "admin" || !strings.Contains(string(e.Logs), "hello ada") ||
		string(e.Result) != `{"greeting":"hi ada"}` || e.Ended.Before(e.Started) {
		t.Fatalf("success entry %+v", e)
	}
	if state, err := ws.State(ctx, "ok"); err != nil || state["seen"] != "1" {
		t.Fatalf("state %v %v", state, err)
	}

	// A script error.
	bad := save("bad", `export default async () => { throw new Error("boom"); }`)
	out, err = engine.Run(ctx, bad, wmodel.TriggerHTTP, json.RawMessage(`{}`), execute.RunOptions{})
	if err != nil || out.ErrorCode != wmodel.CodeScriptError || !strings.Contains(out.ErrorMessage, "boom") {
		t.Fatalf("script error: %+v %v", out, err)
	}
	if e, err = ws.ExecutionByTrace(ctx, out.TraceID); err != nil || e.Status != wmodel.StatusFailure ||
		e.ErrorCode != wmodel.CodeScriptError {
		t.Fatalf("script error entry %+v %v", e, err)
	}
	if got, err := ws.Get(ctx, "bad"); err != nil || got.Failures != 1 {
		t.Fatalf("script error not counted: %+v %v", got, err)
	}

	// The one helper is busy with a worker that holds it; another worker
	// waits for it past the queue timeout.
	busy := save("busy", `export default async (context) => {
		await context.secrets.get("none");
		const end = Date.now() + 3000;
		while (Date.now() < end) {}
		return 1;
	}`)
	done := make(chan error, 1)
	go func() {
		_, err := engine.Run(ctx, busy, wmodel.TriggerHTTP, json.RawMessage(`{}`), execute.RunOptions{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Minute):
		t.Fatal("the busy worker never started")
	}
	waits := save("waits", `export default async () => 1;`)
	out, err = engine.Run(ctx, waits, wmodel.TriggerHTTP, json.RawMessage(`{}`), execute.RunOptions{})
	if !errors.Is(err, execute.ErrRetry) || out.ErrorCode != wmodel.CodeQueueTimeout {
		t.Fatalf("queue timeout: %+v %v", out, err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the busy worker: %v", err)
	}
	if e, err = ws.ExecutionByTrace(ctx, out.TraceID); err != nil || e.ErrorCode != wmodel.CodeQueueTimeout ||
		e.Error != "Worker waited for too long in the queue" {
		t.Fatalf("queue timeout entry %+v %v", e, err)
	}
	if got, err := ws.Get(ctx, "waits"); err != nil || got.Failures != 0 {
		t.Fatalf("a queue timeout counted: %+v %v", got, err)
	}
}
