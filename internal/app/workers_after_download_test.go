package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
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

// TestAccWorkersAfterDownloadOverStores runs AFTER_DOWNLOAD and
// AFTER_DOWNLOAD_ERROR workers (HOOK-09) in the real server over SQLite and
// PostgreSQL, with the real work queue and worker-host pool. A download
// with no worker queues nothing; with one, the download's status, headers
// and bytes are unchanged, a workers.run-after item runs the worker once,
// recorded in history, and the worker sets a property through
// platformHttp. Through a virtual repository repoPath is the member's and
// originalRepoPath the virtual path; a HEAD runs it with headOnly and a
// checksum with checksum; a 404 for a readable file and an upstream failure
// through a remote repository run the error worker with requestHeaders; an
// anonymous caller's refused download runs nothing; and a repository
// outside both filters runs nothing.
func TestAccWorkersAfterDownloadOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersAfterDownloadOverStores(t, backend) })
	}
}

// afterDownloadSource records what each download showed it, by path, and
// tags a.txt through platformHttp.
const afterDownloadSource = `export default async (context, data) => {
	const m = data.metadata;
	context.state.set(m.repoPath.path, [m.originalRepoPath.key, m.headOnly, m.checksum,
		data.headers ? "headers" : "none", data.userContext.id].join(" "));
	if (m.repoPath.path === "a.txt" && !m.headOnly) {
		await context.clients.platformHttp.put("/artifactory/api/storage/" + m.repoPath.key + "/" +
			m.repoPath.path + "?properties=worker.seen=true");
	}
	return { message: "seen " + m.repoPath.id };
};`

// afterDownloadErrorSource records each failed download, by repository
// path, with the member its headers came in.
const afterDownloadErrorSource = `export default async (context, data) => {
	const p = data.metadata.repoPath;
	context.state.set(p.key + "/" + p.path, data.requestHeaders && !data.headers ? "requestHeaders" : "headers");
	return { message: "noted" };
};`

//nolint:gocyclo // one scenario, step by step
func testWorkersAfterDownloadOverStores(t *testing.T, backend string) {
	const password = "workers-after-download-admin"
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

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/fail.bin") {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)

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
		header http.Header
		body   string
	}
	send := func(method, path, body string, anonymous bool) answer {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if !anonymous {
			req.SetBasicAuth("admin", password)
		}
		req.Header.Set("X-Download-Trace", "hook-09")
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return answer{status: resp.StatusCode, header: resp.Header, body: string(b)}
	}
	must := func(want int, method, path, body string) answer {
		t.Helper()
		a := send(method, path, body, false)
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
	state := func(key string) map[string]string {
		t.Helper()
		st, err := store().Workers().State(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		return st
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
	// queued is how many after-action items are pending, running or
	// parked; ever is whether the queue has seen the kind at all.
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
	worker := func(key, action, source string, repos ...string) {
		t.Helper()
		must(201, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, map[string]any{
			"key": key, "action": action, "enabled": true, "debug": true, "sourceCode": source,
			"filterCriteria": map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": repos}},
		}))
	}
	seen := func(path string) bool {
		t.Helper()
		var doc struct {
			Properties map[string][]string `json:"properties"`
		}
		a := send(http.MethodGet, "/artifactory/api/storage/"+path+"?properties", "", false)
		if a.status == http.StatusNotFound {
			return false
		}
		if a.status != http.StatusOK || json.Unmarshal([]byte(a.body), &doc) != nil {
			t.Fatalf("properties of %s: %d %s", path, a.status, a.body)
		}
		return strings.Join(doc.Properties["worker.seen"], ",") == "true"
	}

	for _, key := range []string{"wdl-local", "wdl-other"} {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"local","packageType":"generic"}`)
	}
	must(200, http.MethodPut, "/artifactory/api/repositories/wdl-remote",
		`{"rclass":"remote","packageType":"generic","url":"`+upstream.URL+`"}`)
	must(200, http.MethodPut, "/artifactory/api/repositories/wdl-virtual",
		`{"rclass":"virtual","packageType":"generic","repositories":["wdl-local"]}`)
	must(201, http.MethodPut, "/artifactory/wdl-local/a.txt", "content of a")
	must(201, http.MethodPut, "/artifactory/wdl-local/v.txt", "v")
	must(201, http.MethodPut, "/artifactory/wdl-local/h.txt", "h")
	must(201, http.MethodPut, "/artifactory/wdl-other/o.txt", "o")

	// Without a worker a download and a miss queue nothing.
	before := must(200, http.MethodGet, "/artifactory/wdl-local/a.txt", "")
	must(404, http.MethodGet, "/artifactory/wdl-local/nothing.txt", "")
	if n, ever := queued(); n != 0 || ever {
		t.Fatalf("a download without workers queued %d (seen %v)", n, ever)
	}

	worker("tagdl", "AFTER_DOWNLOAD", afterDownloadSource, "wdl-local")
	worker("errdl", "AFTER_DOWNLOAD_ERROR", afterDownloadErrorSource, "wdl-local", "wdl-remote")

	// The download answers as it did without the worker.
	after := must(200, http.MethodGet, "/artifactory/wdl-local/a.txt", "")
	strip := func(h http.Header) http.Header {
		h = maps.Clone(h)
		// Per request whatever the workers: the clock, the request's id and
		// the rate limit's remaining count.
		h.Del("Date")
		h.Del("X-Request-Id")
		h.Del("Ratelimit")
		return h
	}
	if after.body != before.body || !maps.EqualFunc(strip(after.header), strip(before.header), func(a, b []string) bool {
		return strings.Join(a, "\n") == strings.Join(b, "\n")
	}) {
		t.Fatalf("the download changed:\nbefore %v %q\nafter  %v %q", before.header, before.body, after.header, after.body)
	}
	eventually("the AFTER_DOWNLOAD worker's property", func() bool { return seen("wdl-local/a.txt") })
	// The state is saved once the script has returned, after its property.
	eventually("tagdl's state", func() bool { return state("tagdl")["a.txt"] != "" })
	if got := state("tagdl")["a.txt"]; got != "wdl-local false false headers admin" {
		t.Fatalf("a.txt's run saw %q", got)
	}
	eventually("tagdl's history", func() bool { return len(executions("tagdl")) > 0 })
	if runs := executions("tagdl"); len(runs) != 1 || runs[0].Trigger != wmodel.TriggerEvent ||
		runs[0].TriggeredBy != "admin" || runs[0].Status != wmodel.StatusSuccess ||
		!strings.Contains(string(runs[0].Payload), `"X-Download-Trace":{"value":["hook-09"]}`) {
		t.Fatalf("tagdl's runs: %+v", runs)
	}

	must(200, http.MethodGet, "/artifactory/wdl-virtual/v.txt", "")
	must(200, http.MethodHead, "/artifactory/wdl-local/h.txt", "")
	must(200, http.MethodGet, "/artifactory/wdl-local/a.txt.sha256", "")
	must(200, http.MethodGet, "/artifactory/wdl-other/o.txt", "")
	must(404, http.MethodGet, "/artifactory/wdl-local/missing.txt", "")
	if a := send(http.MethodGet, "/artifactory/wdl-remote/fail.bin", "", false); a.status < 400 {
		t.Fatalf("the upstream failure answered %d", a.status)
	}
	if a := send(http.MethodGet, "/artifactory/wdl-local/hidden.txt", "", true); a.status != http.StatusUnauthorized &&
		a.status != http.StatusForbidden && a.status != http.StatusNotFound {
		t.Fatalf("the anonymous download answered %d", a.status)
	}
	eventually("the downloads' runs", func() bool {
		st, errs := state("tagdl"), state("errdl")
		return st["v.txt"] != "" && st["h.txt"] != "" && st["a.txt.sha256"] != "" &&
			errs["wdl-local/missing.txt"] != "" && errs["wdl-remote/fail.bin"] != ""
	})
	eventually("an idle after-action queue", func() bool { n, _ := queued(); return n == 0 })
	st, errs := state("tagdl"), state("errdl")
	if st["v.txt"] != "wdl-virtual false false headers admin" || st["h.txt"] != "wdl-local true false headers admin" ||
		st["a.txt.sha256"] != "wdl-local false true headers admin" {
		t.Fatalf("tagdl saw %v", st)
	}
	if errs["wdl-local/missing.txt"] != "requestHeaders" || errs["wdl-remote/fail.bin"] != "requestHeaders" {
		t.Fatalf("errdl saw %v", errs)
	}
	if _, ok := errs["wdl-local/hidden.txt"]; ok {
		t.Fatal("a refused anonymous download ran the error worker")
	}
	if _, ok := st["o.txt"]; ok {
		t.Fatal("a repository outside the filter ran the worker")
	}
	if n := len(executions("errdl")); n != 2 {
		t.Fatalf("errdl ran %d times, want 2", n)
	}
}
