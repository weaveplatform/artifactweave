package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// TestAccWorkersRemoteDownloadOverStores runs the remote Workers (HOOK-10)
// in the real server over SQLite and PostgreSQL, with the real work queue
// and worker-host pool, against an upstream that records each request. A
// BEFORE_REMOTE_INFO_REQUEST worker's header reaches the HEAD preflight
// and a BEFORE_REMOTE_DOWNLOAD worker's the GET; the download worker
// refuses blocked.tgz with 409 and its message after the HEAD, sending no
// GET and caching nothing; a BEFORE_DOWNLOAD worker refuses late.tgz with
// 409 once the fill has fetched and cached it, as 7.161.26's
// DownloadServiceImpl runs BEFORE_DOWNLOAD after the remote download is
// saved, so the cache keeps it; a committed fill queues one AFTER_REMOTE_DOWNLOAD run, recorded in
// history with the upstream's response headers; and a read the cache
// answers runs none of them.
func TestAccWorkersRemoteDownloadOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersRemoteDownloadOverStores(t, backend) })
	}
}

const (
	remoteInfoSource = `export default async () => ({ status: 1, message: "", headers: { "X-Info": { value: ["i1"] } } });`
	// remoteGuardSource refuses blocked.tgz and adds X-Trace to every other
	// download.
	remoteGuardSource = `export default async (context, data) => {
	if (data.metadata.repoPath.path === "blocked.tgz") {
		return { status: 2, message: "blocked.tgz is not allowed" };
	}
	return { status: 1, message: "", headers: { "X-Trace": { value: ["w1"] } } };
};`
	// remoteAfterSource records the upstream's X-Upstream header and the
	// reader, by path.
	remoteAfterSource = `export default async (context, data) => {
	const h = data.responseHeaders["X-Upstream"];
	context.state.set(data.metadata.repoPath.path, (h ? h.value[0] : "none") + " " + data.userContext.id);
	return { message: "cached " + data.metadata.repoPath.id };
};`
)

// upstreamRecord is one request the test upstream saw.
type upstreamRecord struct{ method, path, info, trace string }

//nolint:gocyclo // one scenario, step by step
func testWorkersRemoteDownloadOverStores(t *testing.T, backend string) {
	const password = "workers-remote-download-admin"
	var (
		mu     sync.Mutex
		router RouterConfig
		seen   []upstreamRecord
	)
	origHandler := newHandler
	newHandler = func(c RouterConfig) http.Handler {
		mu.Lock()
		router = c
		mu.Unlock()
		return origHandler(c)
	}
	t.Cleanup(func() { newHandler = origHandler })

	up := chi.NewRouter()
	serve := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, upstreamRecord{r.Method, r.URL.Path, r.Header.Get("X-Info"), r.Header.Get("X-Trace")})
		mu.Unlock()
		w.Header().Set("X-Upstream", "u1")
		w.Header().Set("Last-Modified", "Thu, 01 Jan 2026 00:00:00 GMT")
		_, _ = io.WriteString(w, "tarball of "+r.URL.Path)
	}
	up.Get("/*", serve)
	up.Head("/*", serve)
	upstream := httptest.NewServer(up)
	t.Cleanup(upstream.Close)
	exchanges := func() []upstreamRecord {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}

	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
	cfg.Workers.HistoryEnabled = true
	cfg.Remote.AllowedPrivateOrigins = []string{upstream.URL}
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
	var addr string
	select {
	case addr = <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("the server did not start: %v", err)
	}
	addr = "http://" + addr

	type answer struct {
		status int
		body   string
	}
	send := func(method, path, body string) answer {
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
		return answer{status: resp.StatusCode, body: string(b)}
	}
	must := func(want int, method, path, body string) answer {
		t.Helper()
		a := send(method, path, body)
		if a.status != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, a.status, a.body, want)
		}
		return a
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
	queued := func() (n int64, ever bool) {
		t.Helper()
		stats, err := store().WorkQueue().Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range stats {
			if s.Kind == afteraction.Kind {
				return s.Pending + s.Leased + s.Parked, true
			}
		}
		return 0, false
	}
	executions := func(key string) []wmodel.WorkerExecution {
		t.Helper()
		list, _, err := store().Workers().Executions(t.Context(), port.ExecutionQuery{Worker: key, Page: kernel.Page{Limit: 1000}})
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	worker := func(key, action, source string) {
		t.Helper()
		must(201, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, map[string]any{
			"key": key, "action": action, "enabled": true, "debug": true, "sourceCode": source,
			"filterCriteria": map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"wrd-remote"}}},
		}))
	}

	must(200, http.MethodPut, "/artifactory/api/repositories/wrd-remote",
		`{"rclass":"remote","packageType":"generic","url":"`+upstream.URL+`"}`)

	// Without a worker a fill sends no worker header and queues nothing.
	must(200, http.MethodGet, "/artifactory/wrd-remote/plain.tgz", "")
	if n, ever := queued(); n != 0 || ever {
		t.Fatalf("a fill without workers queued %d (seen %v)", n, ever)
	}
	for _, r := range exchanges() {
		if r.info != "" || r.trace != "" {
			t.Fatalf("a worker header without workers: %+v", r)
		}
	}

	worker("rinfo", "BEFORE_REMOTE_INFO_REQUEST", remoteInfoSource)
	worker("rguard", "BEFORE_REMOTE_DOWNLOAD", remoteGuardSource)
	worker("rafter", "AFTER_REMOTE_DOWNLOAD", remoteAfterSource)
	start := len(exchanges())

	if a := must(200, http.MethodGet, "/artifactory/wrd-remote/a.tgz", ""); a.body != "tarball of /a.tgz" {
		t.Fatalf("a.tgz: %q", a.body)
	}
	got := exchanges()[start:]
	if len(got) != 2 || got[0] != (upstreamRecord{"HEAD", "/a.tgz", "i1", ""}) ||
		got[1] != (upstreamRecord{"GET", "/a.tgz", "", "w1"}) {
		t.Fatalf("a.tgz's exchanges %+v", got)
	}

	refused := must(http.StatusConflict, http.MethodGet, "/artifactory/wrd-remote/blocked.tgz", "")
	var envelope struct {
		Errors []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal([]byte(refused.body), &envelope) != nil || len(envelope.Errors) != 1 ||
		envelope.Errors[0].Message != "blocked.tgz is not allowed" {
		t.Fatalf("the refusal: %s", refused.body)
	}
	got = exchanges()[start+2:]
	if len(got) != 1 || got[0].method != http.MethodHead || got[0].path != "/blocked.tgz" {
		t.Fatalf("blocked.tgz's exchanges %+v", got)
	}
	must(http.StatusNotFound, http.MethodGet, "/artifactory/api/storage/wrd-remote-cache/blocked.tgz", "")

	worker("dguard", "BEFORE_DOWNLOAD", `export default async (context, data) =>
	data.repoPath.path === "late.tgz" ? { status: 2, message: "late.tgz is not served" } : { status: 1, message: "" };`)
	late := must(http.StatusConflict, http.MethodGet, "/artifactory/wrd-remote/late.tgz", "")
	if !strings.Contains(late.body, `"message":"late.tgz is not served"`) {
		t.Fatalf("the BEFORE_DOWNLOAD refusal: %s", late.body)
	}
	if got := exchanges()[start+3:]; len(got) != 2 || got[1] != (upstreamRecord{"GET", "/late.tgz", "", "w1"}) {
		t.Fatalf("late.tgz's exchanges %+v", got)
	}
	must(http.StatusOK, http.MethodGet, "/artifactory/api/storage/wrd-remote-cache/late.tgz", "")

	eventually("rafter's runs", func() bool { return len(executions("rafter")) >= 2 })
	eventually("an idle after-action queue", func() bool { n, _ := queued(); return n == 0 })
	st, err := store().Workers().State(t.Context(), "rafter")
	if err != nil {
		t.Fatal(err)
	}
	if st["a.tgz"] != "u1 admin" || st["late.tgz"] != "u1 admin" || len(st) != 2 {
		t.Fatalf("rafter saw %v", st)
	}
	if runs := executions("rafter"); len(runs) != 2 || runs[0].Status != wmodel.StatusSuccess ||
		runs[0].TriggeredBy != "admin" || !strings.Contains(string(runs[0].Payload), `"responseHeaders"`) {
		t.Fatalf("rafter's runs %+v", runs)
	}

	// The cache answers a.tgz now: no exchange and no worker runs.
	guards, infos := len(executions("rguard")), len(executions("rinfo"))
	asked := len(exchanges())
	must(200, http.MethodGet, "/artifactory/wrd-remote/a.tgz", "")
	if len(exchanges()) != asked || len(executions("rguard")) != guards || len(executions("rinfo")) != infos {
		t.Fatal("a cached read ran the remote workers")
	}
}
