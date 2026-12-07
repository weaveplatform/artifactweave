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
)

// TestAccWorkersBeforeDownloadOverStores runs a BEFORE_DOWNLOAD worker
// (HOOK-01) through the real server, engine and worker-host pool over
// SQLite and PostgreSQL. The worker, filtered to wdl-local, refuses
// *.secret with 403 and its message in the Artifactory envelope, warns on
// *.tmp with X-JFrog-Worker-Warning, lets a script error through and
// records it, and downloads its own file through platformHttp, which skips
// it. The same file in another repository downloads, and a HEAD is refused
// without a body.
func TestAccWorkersBeforeDownloadOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersBeforeDownloadOverStores(t, backend) })
	}
}

// guardSource is the BEFORE_DOWNLOAD worker the test saves.
const guardSource = `export default async (context, data) => {
	const p = data.metadata.repoPath.path;
	if (p.endsWith(".secret")) {
		return { status: "DOWNLOAD_STOP", message: "secret " + p + " stays" + (data.metadata.headOnly ? " (HEAD)" : "") };
	}
	if (p.endsWith(".tmp")) {
		return { status: "DOWNLOAD_WARN", message: "temporary file" };
	}
	if (p.endsWith(".boom")) {
		throw new Error("boom");
	}
	if (p.endsWith(".self")) {
		const res = await context.clients.platformHttp.get("/artifactory/" + data.metadata.repoPath.key + "/" + p);
		return { status: res.status === 200 ? "DOWNLOAD_PROCEED" : "DOWNLOAD_STOP", message: "inner " + res.status };
	}
	return { status: 1 };
};`

func testWorkersBeforeDownloadOverStores(t *testing.T, backend string) {
	const password = "workers-download-admin"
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
	must := func(want int, method, path, body string) (*http.Response, string) {
		t.Helper()
		resp, out := send(method, path, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, out, want)
		}
		return resp, out
	}

	for _, key := range []string{"wdl-local", "wdl-other"} {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"local","packageType":"generic"}`)
		for _, name := range []string{"a.secret", "b.tmp", "c.boom", "d.self", "e.txt"} {
			must(201, http.MethodPut, "/artifactory/"+key+"/dir/"+name, name)
		}
	}
	def, _ := json.Marshal(map[string]any{
		"key": "guard", "action": "BEFORE_DOWNLOAD", "enabled": true, "sourceCode": guardSource,
		"filterCriteria": map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"wdl-local"}}},
	})
	must(201, http.MethodPost, "/worker/api/v1/workers", string(def))

	// Refused, in the Artifactory envelope; a HEAD without a body.
	_, out := must(403, http.MethodGet, "/artifactory/wdl-local/dir/a.secret", "")
	if out != `{"errors":[{"message":"secret dir/a.secret stays","status":403}]}` {
		t.Fatalf("refusal body: %s", out)
	}
	if _, out = must(403, http.MethodHead, "/artifactory/wdl-local/dir/a.secret", ""); out != "" {
		t.Fatalf("HEAD refusal body: %q", out)
	}
	// The same file elsewhere, outside the filter, downloads.
	if _, out = must(200, http.MethodGet, "/artifactory/wdl-other/dir/a.secret", ""); out != "a.secret" {
		t.Fatalf("other repository: %q", out)
	}
	// A warning proceeds with the header; a proceed is unchanged.
	resp, out := must(200, http.MethodGet, "/artifactory/wdl-local/dir/b.tmp", "")
	if out != "b.tmp" || resp.Header.Get("X-JFrog-Worker-Warning") != "temporary file" {
		t.Fatalf("warning: %q %v", out, resp.Header)
	}
	if resp, _ = must(200, http.MethodGet, "/artifactory/wdl-local/dir/e.txt", ""); resp.Header.Get("X-JFrog-Worker-Warning") != "" {
		t.Fatalf("proceed warned: %v", resp.Header)
	}
	// A worker that throws lets the download through, and is recorded.
	if _, out = must(200, http.MethodGet, "/artifactory/wdl-local/dir/c.boom", ""); out != "c.boom" {
		t.Fatalf("failed worker: %q", out)
	}
	_, out = must(200, http.MethodGet, "/worker/api/v1/execution_history?workerKey=guard", "")
	var history []struct{ ExecutionStatus, ErrorCode string }
	if err := json.Unmarshal([]byte(out), &history); err != nil || len(history) != 1 ||
		history[0].ExecutionStatus != "STATUS_FAIL" || history[0].ErrorCode != "WORKER_SCRIPT_ERROR" {
		t.Fatalf("history: %s", out)
	}
	// Its own download through platformHttp skips it, and the outer one
	// answers by its decision.
	if _, out = must(200, http.MethodGet, "/artifactory/wdl-local/dir/d.self", ""); out != "d.self" {
		t.Fatalf("self download: %q", out)
	}
}
