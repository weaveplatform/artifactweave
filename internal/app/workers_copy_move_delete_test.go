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

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	amodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// TestAccWorkersCopyMoveDeleteOverStores runs the copy, move and delete
// workers (HOOK-04) through the real server, engine, event bus, work queue
// and worker-host pool over SQLite and PostgreSQL. Filtered to wcm-libs:
// a dry-run copy runs no worker; BEFORE_COPY refuses each jar of a copy,
// which lands the rest, and with failFast ends it at the first; BEFORE_MOVE
// refuses one file and warns on another; BEFORE_DELETE refuses a folder's
// delete for one file below it, by name or by the number 2, deleting
// nothing, warns, proceeds, and refuses an AQL delete; AFTER_COPY tags each
// copy through platformHttp, and AFTER_MOVE and AFTER_DELETE run once per
// committed item event, but never for an event whose transaction rolled
// back.
func TestAccWorkersCopyMoveDeleteOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersCopyMoveDeleteOverStores(t, backend) })
	}
}

// copyGuardSource refuses jars and warns on *.warn (BEFORE_COPY).
const copyGuardSource = `export default async (context, data) => {
	const p = data.metadata.repoPath.path;
	if (p.endsWith(".jar")) {
		return { status: "STOP", message: "no jar " + p + " to " + data.targetRepoPath.key };
	}
	return { status: "PROCEED" };
};`

// moveGuardSource refuses */stop.* with STOP and warns on */warn.* with 3
// (BEFORE_MOVE).
const moveGuardSource = `export default async (context, data) => {
	const p = data.metadata.repoPath.path;
	if (p.includes("/stop.")) {
		return { status: "STOP", message: "stay " + p };
	}
	if (p.includes("/warn.")) {
		return { status: 3, message: "moving " + p };
	}
	return { status: 1 };
};`

// deleteGuardSource refuses */stop.* by name and */two.* by number, and
// warns on */warn.* (BEFORE_DELETE).
const deleteGuardSource = `export default async (context, data) => {
	const p = data.metadata.repoPath.path;
	if (p.includes("/stop.")) {
		return { status: "BEFORE_DELETE_STOP", message: "keep " + p + " for " + data.userContext.id };
	}
	if (p.includes("/two.")) {
		return { status: 2, message: "keep " + p };
	}
	if (p.includes("/warn.")) {
		return { status: "BEFORE_DELETE_WARN", message: "deleting " + p };
	}
	return { status: "BEFORE_DELETE_PROCEED" };
};`

// afterCopySource tags the copy through platformHttp (AFTER_COPY).
const afterCopySource = `export default async (context, data) => {
	const t = data.targetRepoPath;
	if (!t.isFolder) {
		await context.clients.platformHttp.put("/artifactory/api/storage/" + t.key + "/" + t.path + "?properties=worker.copied=" + data.metadata.repoPath.key);
	}
	return { message: "copied " + data.metadata.repoPath.id + " to " + t.id };
};`

func testWorkersCopyMoveDeleteOverStores(t *testing.T, backend string) {
	const password = "workers-cmd-admin"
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
	send := func(method, path, body, contentType string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", password)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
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
		ct := ""
		if strings.HasPrefix(body, "{") {
			ct = "application/json"
		}
		resp, out := send(method, path, body, ct)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, out, want)
		}
		return resp, out
	}
	exists := func(repoPath string) bool {
		t.Helper()
		resp, out := send(http.MethodGet, "/artifactory/api/storage/"+repoPath, "", "")
		switch resp.StatusCode {
		case http.StatusOK:
			return true
		case http.StatusNotFound:
			return false
		}
		t.Fatalf("storage %s: %d %s", repoPath, resp.StatusCode, out)
		return false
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
	runs := func(key string) []wmodel.WorkerExecution {
		t.Helper()
		list, _, err := store().Workers().Executions(t.Context(), port.ExecutionQuery{Worker: key, Page: kernel.Page{Limit: 1000}})
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	// ran counts key's runs whose input names path, quoted.
	ran := func(key, path string) int {
		t.Helper()
		n := 0
		for _, e := range runs(key) {
			if strings.Contains(string(e.Payload), `"path":"`+path+`"`) {
				n++
			}
		}
		return n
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
	refused := func(method, path, body, contentType, message string) {
		t.Helper()
		resp, out := send(method, path, body, contentType)
		if want := `{"errors":[{"message":"` + message + `","status":403}]}`; resp.StatusCode != 403 || out != want {
			t.Fatalf("%s %s: %d %s, want 403 %s", method, path, resp.StatusCode, out, want)
		}
	}

	for _, key := range []string{"wcm-libs", "wcm-copy"} {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"local","packageType":"generic"}`)
	}
	for _, p := range []string{
		"c/x.jar", "c/y.txt", "c/sub/z.jar", "m/stop.bin", "m/warn.bin",
		"d1/a.txt", "d1/stop.bin", "d2/a.txt", "d2/two.bin", "d3/a.txt", "d3/warn.bin", "d4/a.txt",
		"d5/a.txt", "d5/stop.bin",
	} {
		must(201, http.MethodPut, "/artifactory/wcm-libs/"+p, p)
	}
	for key, def := range map[string]map[string]any{
		"cpguard":     {"action": "BEFORE_COPY", "sourceCode": copyGuardSource},
		"mvguard":     {"action": "BEFORE_MOVE", "sourceCode": moveGuardSource},
		"delguard":    {"action": "BEFORE_DELETE", "sourceCode": deleteGuardSource},
		"aftercopy":   {"action": "AFTER_COPY", "sourceCode": afterCopySource},
		"aftermove":   {"action": "AFTER_MOVE", "sourceCode": `export default async (c, d) => ({ message: "moved " + d.targetRepoPath.id });`},
		"afterdelete": {"action": "AFTER_DELETE", "sourceCode": `export default async (c, d) => ({ message: "deleted " + d.metadata.repoPath.id });`},
	} {
		def["key"], def["enabled"], def["debug"] = key, true, true
		def["filterCriteria"] = map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"wcm-libs"}}}
		must(201, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, def))
	}

	// A dry run runs no worker and reports the plan.
	_, out := must(200, http.MethodPost, "/artifactory/api/copy/wcm-libs/c?to=/wcm-copy/c&dry=1", "")
	if !strings.Contains(out, "Dry run for copying wcm-libs:c to wcm-copy:c completed successfully") {
		t.Fatalf("dry run: %s", out)
	}
	if n := len(runs("cpguard")); n != 0 {
		t.Fatalf("a dry run ran the worker %d times", n)
	}

	// failFast ends the copy at the first refused jar: nothing after it
	// lands.
	_, out = must(200, http.MethodPost, "/artifactory/api/copy/wcm-libs/c?to=/wcm-copy/f&failFast=1", "")
	if !strings.Contains(out, `"message":"wcm-libs:c/x.jar: no jar c/x.jar to wcm-copy"`) || exists("wcm-copy/f/y.txt") {
		t.Fatalf("fail fast: %s", out)
	}

	// The copy lands everything but the refused jars, each reported.
	_, out = must(200, http.MethodPost, "/artifactory/api/copy/wcm-libs/c?to=/wcm-copy/c", "")
	for _, want := range []string{
		`{"level":"ERROR","message":"wcm-libs:c/x.jar: no jar c/x.jar to wcm-copy"}`,
		`{"level":"ERROR","message":"wcm-libs:c/sub/z.jar: no jar c/sub/z.jar to wcm-copy"}`,
		"2 items failed",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("copy: %s lacks %s", out, want)
		}
	}
	if exists("wcm-copy/c/x.jar") || exists("wcm-copy/c/sub/z.jar") || !exists("wcm-copy/c/y.txt") {
		t.Fatal("the copy landed a refused jar, or not the text file")
	}

	// A refused move stays; a warned one moves, with its warning.
	_, out = must(200, http.MethodPost, "/artifactory/api/move/wcm-libs/m/stop.bin?to=/wcm-copy/m/stop.bin", "")
	if !strings.Contains(out, "wcm-libs:m/stop.bin: stay m/stop.bin") || !exists("wcm-libs/m/stop.bin") || exists("wcm-copy/m/stop.bin") {
		t.Fatalf("refused move: %s", out)
	}
	resp, out := must(200, http.MethodPost, "/artifactory/api/move/wcm-libs/m/warn.bin?to=/wcm-copy/m/warn.bin", "")
	if !strings.Contains(out, `{"level":"WARNING","message":"moving m/warn.bin"}`) ||
		resp.Header.Get(artapi.GateWarningHeader) != "moving m/warn.bin" || !exists("wcm-copy/m/warn.bin") {
		t.Fatalf("warned move: %s %v", out, resp.Header)
	}

	// One refused file below a folder refuses its delete, by name or by
	// number; nothing is deleted.
	refused(http.MethodDelete, "/artifactory/wcm-libs/d1", "", "", "keep d1/stop.bin for admin")
	refused(http.MethodDelete, "/artifactory/wcm-libs/d2/", "", "", "keep d2/two.bin")
	for _, p := range []string{"d1/a.txt", "d1/stop.bin", "d2/a.txt", "d2/two.bin"} {
		if !exists("wcm-libs/" + p) {
			t.Fatalf("a refused delete removed %s", p)
		}
	}
	resp, _ = must(204, http.MethodDelete, "/artifactory/wcm-libs/d3", "")
	if got := resp.Header.Get(artapi.GateWarningHeader); got != "deleting d3/warn.bin" {
		t.Fatalf("warning %q", got)
	}
	must(204, http.MethodDelete, "/artifactory/wcm-libs/d4", "")
	if exists("wcm-libs/d3") || exists("wcm-libs/d4") {
		t.Fatal("an allowed delete kept its folder")
	}
	refused(http.MethodPost, "/artifactory/api/search/aql",
		`items.delete({"repo":"wcm-libs","path":"d5"}).dryRun(false)`, "text/plain", "keep d5/stop.bin for admin")
	if !exists("wcm-libs/d5/a.txt") || !exists("wcm-libs/d5/stop.bin") {
		t.Fatal("a refused AQL delete removed a file")
	}

	// A copy event staged in a transaction that rolls back runs nothing.
	errForced := errors.New("forced")
	err := store().Tx(t.Context(), func(ctx context.Context) error {
		src := artapi.EventArtifact{Repository: artapi.EventRepository{Key: "wcm-libs"}, Path: "ghost.txt"}
		if err := artifactevents.EmitArtifact(ctx, router.Store.(artifactevents.Store), artapi.ArtifactCopied,
			amodel.Item{RepoKey: "wcm-copy", Path: ".", Name: "ghost.txt"}, &src, "admin", time.Now()); err != nil {
			return err
		}
		return errForced
	})
	if !errors.Is(err, errForced) {
		t.Fatalf("the rolled-back transaction: %v", err)
	}

	// The after-actions: AFTER_COPY tags the copy, and each runs once per
	// committed item event.
	must(200, http.MethodPost, "/artifactory/api/copy/wcm-libs/d5/a.txt?to=/wcm-copy/last.txt", "")
	eventually("the last copy's run", func() bool { return ran("aftercopy", "last.txt") == 1 })
	eventually("an idle after-action queue", func() bool { return queued() == 0 })
	_, out = must(200, http.MethodGet, "/artifactory/api/storage/wcm-copy/c/y.txt?properties", "")
	if !strings.Contains(out, `"worker.copied":["wcm-libs"]`) {
		t.Fatalf("the copy's properties: %s", out)
	}
	for key, paths := range map[string][]string{
		"aftercopy":   {"c/y.txt", "last.txt"},
		"aftermove":   {"m/warn.bin"},
		"afterdelete": {"d3/a.txt", "d3/warn.bin", "d4/a.txt"},
	} {
		for _, p := range paths {
			if n := ran(key, p); n != 1 {
				t.Errorf("%s ran %d times on %s, want once", key, n, p)
			}
		}
	}
	// Both copies landed the folder c/sub; failFast landed nothing after
	// the refused jar.
	if n := ran("aftercopy", "c/sub"); n != 2 {
		t.Errorf("aftercopy ran %d times on the folder c/sub, want twice", n)
	}
	if n := ran("aftercopy", "f/y.txt"); n != 0 {
		t.Errorf("aftercopy ran on f/y.txt, which failFast did not land")
	}
	if n := ran("aftercopy", "ghost.txt"); n != 0 {
		t.Errorf("aftercopy ran %d times for a rolled-back event", n)
	}
	if n := ran("afterdelete", "d1/a.txt"); n != 0 {
		t.Errorf("afterdelete ran for a refused delete")
	}
	for _, e := range runs("aftercopy") {
		if e.Status != wmodel.StatusSuccess || e.Trigger != wmodel.TriggerEvent || e.TriggeredBy != "admin" {
			t.Fatalf("aftercopy's run %+v", e)
		}
		var in struct {
			Metadata struct {
				RepoPath struct{ Key string } `json:"repoPath"` //nolint:tagliatelle // JFrog's name
			} `json:"metadata"`
		}
		if err := json.Unmarshal(e.Payload, &in); err != nil || in.Metadata.RepoPath.Key != "wcm-libs" {
			t.Fatalf("aftercopy's input %s", e.Payload)
		}
	}
}
