package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// TestAccWorkersAfterCreateOverStores runs AFTER_CREATE workers (HOOK-02)
// in the real server over SQLite and PostgreSQL, with the real event bus,
// work queue and worker-host pool: a deploy to the filtered repository
// runs the worker once, outside the deploy (the upload is answered while
// the worker waits on an upstream the test holds), and the worker sets a
// property through platformHttp; the remote cache fill that wait causes
// runs an AFTER_SAVE worker filtered to anyRemote; a folder, a repository
// outside every filter and a deploy with no matching worker run nothing;
// a throwing worker is recorded once and not retried; and a deploy whose
// server stops before its worker runs runs it exactly once after the
// restart.
func TestAccWorkersAfterCreateOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersAfterCreateOverStores(t, backend) })
	}
}

// afterCreateSource tags the created file through platformHttp; a file
// under gated/ first reads gate.txt through the remote, so the worker
// waits for the upstream.
const afterCreateSource = `export default async (context, data) => {
	const p = data.metadata.repoPath;
	if (p.path.startsWith("gated/")) {
		await context.clients.platformHttp.get("/artifactory/wremote/gate.txt");
	}
	await context.clients.platformHttp.put("/artifactory/api/storage/" + p.key + "/" + p.path + "?properties=worker.seen=true");
	return { message: "tagged " + p.id + " for " + data.userContext.id };
};`

// afterCreateServer is one run of the real server, stopped once.
type afterCreateServer struct {
	addr string
	stop func()
}

func testWorkersAfterCreateOverStores(t *testing.T, backend string) {
	const password = "workers-after-create-admin"
	var (
		mu     sync.Mutex
		router RouterConfig
	)
	origHandler := newHandler
	newHandler = func(c RouterConfig) http.Handler {
		mu.Lock()
		router = c
		mu.Unlock()
		return origHandler(c)
	}
	t.Cleanup(func() { newHandler = origHandler })

	// The upstream holds gate.txt until released.
	gate, arrived := make(chan struct{}), make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			select {
			case arrived <- struct{}{}:
			default:
			}
			<-gate
		}
		_, _ = io.WriteString(w, "gate")
	}))
	t.Cleanup(upstream.Close)
	released := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(released)

	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
	cfg.BaseURL = "http://registry.test:8082"
	cfg.Workers.HistoryEnabled = true
	cfg.Remote.AllowedPrivateOrigins = []string{upstream.URL}
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	start := func() *afterCreateServer {
		ctx, cancel := context.WithCancel(context.Background())
		ready := make(chan string, 1)
		done := make(chan error, 1)
		go func() { done <- run(ctx, cfg, slog.New(slog.DiscardHandler), ready) }()
		var addr string
		select {
		case addr = <-ready:
		case err := <-done:
			cancel()
			t.Fatalf("the server did not start: %v", err)
		}
		s := &afterCreateServer{addr: "http://" + addr}
		s.stop = sync.OnceFunc(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(s.stop)
		return s
	}
	srv := start()
	send := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.addr+path, strings.NewReader(body))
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
	seen := func(path string) bool {
		t.Helper()
		var doc struct {
			Properties map[string][]string `json:"properties"`
		}
		status, out := send(http.MethodGet, "/artifactory/api/storage/"+path+"?properties", "")
		if status == http.StatusNotFound {
			return false
		}
		if status != http.StatusOK || json.Unmarshal([]byte(out), &doc) != nil {
			t.Fatalf("properties of %s: %d %s", path, status, out)
		}
		return strings.Join(doc.Properties["worker.seen"], ",") == "true"
	}
	store := func() workers.Store {
		mu.Lock()
		defer mu.Unlock()
		s, ok := router.Store.(workers.Store)
		if !ok {
			t.Fatal("the router's store holds no workers")
		}
		return s
	}
	// eventually polls cond, which must hold within the bound: the bus
	// polls each second and a run waits for a helper to start.
	eventually := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Minute)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not happen", what)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	runs := func(key string) (ok, failed []wmodel.WorkerExecution) {
		t.Helper()
		list, _, err := store().Workers().Executions(t.Context(), port.ExecutionQuery{Worker: key, Page: kernel.Page{Limit: 1000}})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			if e.Status == wmodel.StatusSuccess {
				ok = append(ok, e)
			} else {
				failed = append(failed, e)
			}
		}
		return ok, failed
	}
	// ran counts the worker's successful runs on path.
	ran := func(key, path string) int {
		t.Helper()
		ok, _ := runs(key)
		n := 0
		for _, e := range ok {
			if strings.Contains(string(e.Payload), `"path":"`+path+`"`) {
				n++
			}
		}
		return n
	}
	// queued is how many after-action items are pending, running or parked.
	queued := func() int64 {
		t.Helper()
		stats, err := store().WorkQueue().Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range stats {
			if s.Kind == afteraction.Kind {
				return s.Pending + s.Leased + s.Parked
			}
		}
		return 0
	}
	worker := func(key, action, source string, filter map[string]any) {
		t.Helper()
		must(201, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, map[string]any{
			"key": key, "action": action, "enabled": true, "debug": true, "sourceCode": source,
			"filterCriteria": map[string]any{"artifactFilterCriteria": filter},
		}))
	}

	for _, key := range []string{"wlocal", "wother", "wnone"} {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"local","packageType":"generic"}`)
	}
	must(200, http.MethodPut, "/artifactory/api/repositories/wremote",
		`{"rclass":"remote","packageType":"generic","url":"`+upstream.URL+`"}`)
	worker("tag", "AFTER_CREATE", afterCreateSource, map[string]any{"repoKeys": []string{"wlocal"}})
	worker("cache", "AFTER_SAVE", `export default async (context, data) => {
		context.state.set("seen", data.metadata.repoPath.id + " " + data.metadata.repoType);
		return { message: "cached" };
	};`, map[string]any{"anyRemote": true})
	worker("boom", "AFTER_CREATE", `export default async () => { throw new Error("boom"); };`,
		map[string]any{"repoKeys": []string{"wother"}})

	// The upload is answered while its worker waits on the held upstream:
	// the worker runs after the deploy's transaction, never inside it.
	must(201, http.MethodPut, "/artifactory/wlocal/gated/a.txt", "a")
	select {
	case <-arrived:
	case <-time.After(2 * time.Minute):
		t.Fatal("the AFTER_CREATE worker never ran")
	}
	if seen("wlocal/gated/a.txt") {
		t.Fatal("the property was set before the worker went on")
	}
	released()
	eventually("the AFTER_CREATE worker's property", func() bool { return seen("wlocal/gated/a.txt") })
	// The record is written once the script has returned, after its
	// property: wait for the item to complete.
	eventually("the AFTER_CREATE worker's record", func() bool { ok, _ := runs("tag"); return len(ok) > 0 })
	ok, _ := runs("tag")
	if len(ok) != 1 || ok[0].Trigger != wmodel.TriggerEvent || ok[0].TriggeredBy != "admin" ||
		!strings.Contains(string(ok[0].Payload), `"servletContextUrl":"http://registry.test:8082/artifactory"`) {
		t.Fatalf("tag's runs: %+v", ok)
	}

	// The remote cache fill the worker caused runs the AFTER_SAVE worker.
	eventually("the cache fill's worker", func() bool {
		st, err := store().Workers().State(t.Context(), "cache")
		if err != nil {
			t.Fatal(err)
		}
		if st["seen"] != "" && st["seen"] != "wremote:gate.txt 2" {
			t.Fatalf("the cache fill's worker saw %q", st["seen"])
		}
		return st["seen"] != ""
	})

	// A folder, a repository outside every filter, and a throwing worker:
	// the next deploy's run shows the stream has passed them.
	must(201, http.MethodPut, "/artifactory/wlocal/dir/", "")
	must(201, http.MethodPut, "/artifactory/wnone/n.txt", "n")
	must(201, http.MethodPut, "/artifactory/wother/b.txt", "b")
	must(201, http.MethodPut, "/artifactory/wlocal/c.txt", "c")
	eventually("c.txt's run", func() bool { return seen("wlocal/c.txt") })
	eventually("the throwing worker's record", func() bool { _, failed := runs("boom"); return len(failed) == 1 })
	eventually("an idle after-action queue", func() bool { return queued() == 0 })
	if ok, _ := runs("tag"); len(ok) != 2 {
		t.Fatalf("tag ran %d times, want 2 (a.txt, c.txt): %+v", len(ok), ok)
	}
	if _, failed := runs("boom"); len(failed) != 1 || failed[0].ErrorCode != wmodel.CodeScriptError {
		t.Fatalf("boom's failures: %+v", failed)
	}
	if w, err := store().Workers().Get(t.Context(), "boom"); err != nil || w.Failures != 1 {
		t.Fatalf("boom: %d failures, %v", w.Failures, err)
	}

	// The server stops right after a deploy commits, before the bus's next
	// poll; after the restart the worker runs exactly once.
	must(201, http.MethodPut, "/artifactory/wlocal/d.txt", "d")
	srv.stop()
	srv = start()
	eventually("d.txt's run after the restart", func() bool { return seen("wlocal/d.txt") })
	eventually("an idle after-action queue after the restart", func() bool { return queued() == 0 })
	if n := ran("tag", "d.txt"); n != 1 {
		t.Fatalf("tag ran %d times on d.txt, want once", n)
	}
	if n := ran("tag", "gated/a.txt"); n != 1 {
		t.Fatalf("tag ran %d times on gated/a.txt after the restart, want once", n)
	}
}
