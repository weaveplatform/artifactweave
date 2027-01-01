package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestAccWorkersProjectReachOverStores runs project workers (#2331) through
// the real server, engine, event bus, work queue and worker-host pool over
// SQLite and PostgreSQL. A project worker with anyLocal: true, a
// BEFORE_DOWNLOAD and an AFTER_CREATE, runs for its project's repository
// and for another project's repository shared with it, and never for a
// platform repository or another project's unshared one. A save whose
// repoKeys names a repository outside the project answers 400.
func TestAccWorkersProjectReachOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersProjectReachOverStores(t, backend) })
	}
}

func testWorkersProjectReachOverStores(t *testing.T, backend string) {
	const password = "workers-reach-admin"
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

	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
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
	send := func(method, path, body string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", password)
		support.SignInOver(http.DefaultClient, req)
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, strings.TrimSpace(string(b))
	}
	must := func(want int, method, path, body string) string {
		t.Helper()
		resp, out := send(method, path, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, out, want)
		}
		return out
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
	// ran counts key's runs for dir/b.txt in repoKey: the events of the
	// files deployed before the workers were saved may still be consumed
	// after, so the deploys the test counts are b.txt's.
	ran := func(key, repoKey string) int {
		t.Helper()
		list, _, err := store().Workers().Executions(t.Context(), port.ExecutionQuery{Worker: key, Page: kernel.Page{Limit: 1000}})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range list {
			if strings.Contains(string(e.Payload), `"key":"`+repoKey+`","path":"dir/b.txt"`) {
				n++
			}
		}
		return n
	}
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

	// wra owns wra-libs; wrb owns wrb-libs and wrb-shared, which it shares
	// with wra; plat-libs belongs to no project.
	for _, p := range []string{"wra", "wrb"} {
		must(201, http.MethodPost, "/access/api/v1/projects", `{"project_key":"`+p+`","display_name":"Reach `+p+`"}`)
	}
	repos := map[string]string{"wra-libs": "wra", "wrb-libs": "wrb", "wrb-shared": "wrb", "plat-libs": ""}
	for key, project := range repos {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+key,
			`{"rclass":"local","packageType":"generic","projectKey":"`+project+`"}`)
		must(201, http.MethodPut, "/artifactory/"+key+"/dir/a.txt", "a")
	}
	must(204, http.MethodPut, "/access/api/v1/projects/_/share/repositories/wrb-shared/wra", "")

	anyLocal := map[string]any{"artifactFilterCriteria": map[string]any{"anyLocal": true}}
	save := func(key, action, src string, filter map[string]any) (*http.Response, string) {
		t.Helper()
		def, _ := json.Marshal(map[string]any{
			"key": key, "action": action, "enabled": true, "debug": true, "projectKey": "wra",
			"sourceCode": src, "filterCriteria": filter,
		})
		return send(http.MethodPost, "/worker/api/v1/workers", string(def))
	}

	// A save naming a repository outside the project is refused, whether
	// it belongs to another project or to none; one shared with the
	// project is accepted.
	for _, key := range []string{"wrb-libs", "plat-libs"} {
		resp, out := save("wra-outside", "BEFORE_DOWNLOAD", `export default async () => ({ status: 1 });`,
			map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"wra-libs", key}}})
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(out, key) {
			t.Fatalf("a save naming %s: %d %s", key, resp.StatusCode, out)
		}
	}
	if resp, out := save("wra-named", "BEFORE_DOWNLOAD", `export default async () => ({ status: 1 });`,
		map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"wra-libs", "wrb-shared"}}}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("a save naming the project's and a shared repository: %d %s", resp.StatusCode, out)
	}

	if resp, out := save("wra-guard", "BEFORE_DOWNLOAD",
		`export default async (c, d) => ({ status: "DOWNLOAD_STOP", message: "wra guards " + d.metadata.repoPath.key });`,
		anyLocal); resp.StatusCode != http.StatusCreated {
		t.Fatalf("save wra-guard: %d %s", resp.StatusCode, out)
	}
	if resp, out := save("wra-after", "AFTER_CREATE",
		`export default async (c, d) => ({ message: "created in " + d.metadata.repoPath.key });`,
		anyLocal); resp.StatusCode != http.StatusCreated {
		t.Fatalf("save wra-after: %d %s", resp.StatusCode, out)
	}

	// The before-action: the project's and the shared repository are
	// refused, the others download.
	for key, guarded := range map[string]bool{"wra-libs": true, "wrb-shared": true, "wrb-libs": false, "plat-libs": false} {
		resp, out := send(http.MethodGet, "/artifactory/"+key+"/dir/a.txt", "")
		switch {
		case guarded && (resp.StatusCode != http.StatusConflict || !strings.Contains(out, "wra guards "+key)):
			t.Errorf("download from %s: %d %s, want the project worker's refusal", key, resp.StatusCode, out)
		case !guarded && (resp.StatusCode != http.StatusOK || out != "a"):
			t.Errorf("download from %s: %d %s, want the file", key, resp.StatusCode, out)
		}
	}

	// The after-action: a deploy to each repository runs the worker for
	// the project's and the shared repository only.
	for key := range repos {
		must(201, http.MethodPut, "/artifactory/"+key+"/dir/b.txt", "b")
	}
	deadline := time.Now().Add(2 * time.Minute)
	for ran("wra-after", "wra-libs") < 1 || ran("wra-after", "wrb-shared") < 1 || queued() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the after-actions did not finish: wra-libs %d, wrb-shared %d, queued %d",
				ran("wra-after", "wra-libs"), ran("wra-after", "wrb-shared"), queued())
		}
		time.Sleep(100 * time.Millisecond)
	}
	for key, want := range map[string]int{"wra-libs": 1, "wrb-shared": 1, "wrb-libs": 0, "plat-libs": 0} {
		if n := ran("wra-after", key); n != want {
			t.Errorf("wra-after ran %d times for %s, want %d", n, key, want)
		}
	}
}
