package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/build"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestAccWorkersBuildInfoOverStores runs the build-info workers (HOOK-07)
// through the real server, engine, event bus, work queue and worker-host
// pool over SQLite and PostgreSQL:
//   - BEFORE_BUILD_INFO_SAVE refuses a build without a CI url, by name and
//     by the number 2, with 409 and the worker's message, and stores no run
//     and no document item; a refused re-publish leaves the earlier run;
//     WARN publishes with the warning header;
//   - an unauthorised or invalid publish keeps its answer and runs no
//     worker;
//   - the document item's write runs no BEFORE_UPLOAD or BEFORE_CREATE
//     bound to the build-info repository;
//   - a payload over 100 KiB records WORKER_PAYLOAD_TOO_LARGE and publishes;
//   - AFTER_BUILD_INFO_SAVE runs once per committed publish with the stored
//     run, never for a rolled-back one, and append, promote, rename and
//     delete run neither action;
//   - AFTER_BUILD_INFO_SAVE refuses a filter at save.
func TestAccWorkersBuildInfoOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersBuildInfoOverStores(t, backend) })
	}
}

// buildGuardSource requires a CI url: a url naming num is refused with the
// number 2, and one naming warn warns.
const buildGuardSource = `export default async (context, data) => {
	const b = data.build;
	if (!b.url) {
		return { status: "STOP", message: "build " + b.name + "/" + b.number + " needs its CI url" };
	}
	if (b.url.includes("num")) {
		return { status: 2, message: "numbered " + b.number };
	}
	if (b.url.includes("warn")) {
		return { status: "WARN", message: "check " + b.number };
	}
	return { status: "PROCEED", message: "" };
};`

func testWorkersBuildInfoOverStores(t *testing.T, backend string) {
	const password = "workers-build-admin"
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
	sendAs := func(user, pass, method, path, body string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth(user, pass)
		support.SignInOver(http.DefaultClient, req)
		if body != "" {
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
	send := func(method, path, body string) (*http.Response, string) {
		t.Helper()
		return sendAs("admin", password, method, path, body)
	}
	must := func(want int, method, path, body string) (*http.Response, string) {
		t.Helper()
		resp, out := send(method, path, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, out, want)
		}
		return resp, out
	}
	refused := func(body, message string) {
		t.Helper()
		resp, out := send(http.MethodPut, "/artifactory/api/build", body)
		if want := `{"errors":[{"message":"` + message + `","status":409}]}`; resp.StatusCode != 409 || out != want {
			t.Fatalf("publish: %d %s, want 409 %s", resp.StatusCode, out, want)
		}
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
	ran := func(key, number string) int {
		t.Helper()
		n := 0
		for _, e := range runs(key) {
			if strings.Contains(string(e.Payload), `"number":"`+number+`"`) {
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
	started := func(n int) string {
		return build.FormatStarted(time.Date(2026, 12, 1, 9, 0, n, 0, time.UTC))
	}
	doc := func(number, url string, n int) string {
		u := ""
		if url != "" {
			u = fmt.Sprintf(`"url":%q,`, url)
		}
		return fmt.Sprintf(`{"version":"1.0.1","name":"wb","number":%q,"started":%q,%s`+
			`"agent":{"name":"jfrog-cli-go","version":"2.131.0"},"modules":[{"id":"m","artifacts":`+
			`[{"name":"a.txt","path":"a.txt","originalDeploymentRepo":"generic-local","sha1":"0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33"}]}]}`,
			number, started(n), u)
	}
	stored := func(number string) (int, string) {
		t.Helper()
		resp, out := send(http.MethodGet, "/artifactory/api/build/wb/"+number, "")
		return resp.StatusCode, out
	}
	documentItem := func() int {
		t.Helper()
		resp, _ := send(http.MethodGet, "/artifactory/api/storage/artifactory-build-info/wb", "")
		return resp.StatusCode
	}

	toBuildInfo := map[string]any{"repoKeys": []string{"artifactory-build-info"}}
	for key, def := range map[string]map[string]any{
		"guard": {"action": "BEFORE_BUILD_INFO_SAVE", "sourceCode": buildGuardSource},
		"saved": {
			"action":     "AFTER_BUILD_INFO_SAVE",
			"sourceCode": `export default async (c, d) => ({ message: "saved " + (d.build ? d.build.number + " " + d.build.modules[0].artifacts[0].remotePath : "gone") });`,
		},
		"uploadguard": {
			"action": "BEFORE_UPLOAD", "sourceCode": `export default async () => ({ status: "UPLOAD_STOP", message: "no uploads" });`,
			"filter": toBuildInfo,
		},
		"createguard": {
			"action": "BEFORE_CREATE", "sourceCode": `export default async () => ({ status: "STOP", message: "no creates" });`,
			"filter": toBuildInfo,
		},
	} {
		if filter, ok := def["filter"]; ok {
			delete(def, "filter")
			def["filterCriteria"] = map[string]any{"artifactFilterCriteria": filter}
		}
		def["key"], def["enabled"], def["debug"] = key, true, true
		must(201, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, def))
	}
	// AFTER_BUILD_INFO_SAVE refuses a filter (API-03).
	must(400, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, map[string]any{
		"key": "filtered", "action": "AFTER_BUILD_INFO_SAVE", "enabled": true,
		"sourceCode":     `export default async () => ({ message: "x" });`,
		"filterCriteria": map[string]any{"artifactFilterCriteria": toBuildInfo},
	}))

	// An unauthorised publish and an invalid document keep their answers
	// and run no worker.
	must(201, http.MethodPost, "/access/api/v2/users",
		`{"username":"reader","email":"reader@example.com","password":"Reader-pass-1"}`)
	if resp, out := sendAs("reader", "Reader-pass-1", http.MethodPut, "/artifactory/api/build", doc("0", "", 0)); resp.StatusCode != 403 {
		t.Fatalf("an unauthorised publish: %d %s", resp.StatusCode, out)
	}
	must(400, http.MethodPut, "/artifactory/api/build", `{"name":"wb"}`)
	if n := len(runs("guard")); n != 0 {
		t.Fatalf("the guard ran %d times before any valid publish", n)
	}

	// STOP: by name and by the number 2; nothing is stored.
	refused(doc("1", "", 1), "build wb/1 needs its CI url")
	refused(doc("1", "https://ci.example/num", 1), "numbered 1")
	if code, out := stored("1"); code != 404 || documentItem() != 404 {
		t.Fatalf("a refused publish stored its run: %d %s", code, out)
	}

	// PROCEED stores the run, and the document item's write asks no item
	// gate; WARN publishes with the header.
	must(204, http.MethodPut, "/artifactory/api/build", doc("1", "https://ci.example/1", 1))
	resp, _ := must(204, http.MethodPut, "/artifactory/api/build", doc("2", "https://ci.example/warn", 2))
	if got := resp.Header.Get(artapi.GateWarningHeader); got != "check 2" {
		t.Fatalf("publish warning %q", got)
	}
	for _, n := range []string{"1", "2"} {
		if code, out := stored(n); code != 200 {
			t.Fatalf("run %s: %d %s", n, code, out)
		}
	}
	if n := len(runs("uploadguard")) + len(runs("createguard")); n != 0 {
		t.Fatalf("the document item's write ran %d item workers", n)
	}

	// A refused re-publish of run 1 leaves it as it was.
	refused(doc("1", "", 1), "build wb/1 needs its CI url")
	if _, out := stored("1"); !strings.Contains(out, "https://ci.example/1") {
		t.Fatalf("a refused re-publish changed the run: %s", out)
	}

	// A payload over 100 KiB records WORKER_PAYLOAD_TOO_LARGE, and the
	// publish proceeds as for any failed worker.
	var artifacts []string
	for i := range 800 {
		artifacts = append(artifacts, fmt.Sprintf(`{"name":"artifact-%04d-%s.bin","path":"big/artifact-%04d.bin","originalDeploymentRepo":"generic-local"}`,
			i, strings.Repeat("x", 80), i))
	}
	large := fmt.Sprintf(`{"name":"wb","number":"3","started":%q,"modules":[{"id":"big","artifacts":[%s]}]}`,
		started(3), strings.Join(artifacts, ","))
	must(204, http.MethodPut, "/artifactory/api/build", large)
	tooLarge := 0
	for _, e := range runs("guard") {
		if e.ErrorCode == wmodel.CodePayloadTooLarge {
			tooLarge++
		}
	}
	if tooLarge != 1 {
		t.Fatalf("%d WORKER_PAYLOAD_TOO_LARGE executions, want 1", tooLarge)
	}
	if code, _ := stored("3"); code != 200 {
		t.Fatalf("the large publish was not stored: %d", code)
	}

	// A rolled-back publish stages no after-action.
	errForced := errors.New("forced")
	err := store().Tx(t.Context(), func(ctx context.Context) error {
		mu.Lock()
		svc := &build.Service{Store: router.Store.(build.Store), Blobs: router.Blobs, Formats: ecosystem.For}
		mu.Unlock()
		if _, err := svc.Publish(ctx, "", []byte(doc("9", "https://ci.example/9", 9)), "admin", allBuilds{}); err != nil {
			return err
		}
		return errForced
	})
	if !errors.Is(err, errForced) {
		t.Fatalf("the rolled-back publish: %v", err)
	}

	// AFTER_BUILD_INFO_SAVE ran once per committed publish, with the stored
	// run: 1 and 2 succeed, and 3's input is over the limit too, recorded
	// as WORKER_PAYLOAD_TOO_LARGE without its payload. The rolled-back 9
	// never ran.
	eventually("the after-actions", func() bool { return len(runs("saved")) >= 3 && queued() == 0 })
	for number, want := range map[string]int{"1": 1, "2": 1, "9": 0} {
		if got := ran("saved", number); got != want {
			t.Errorf("saved ran %d times for run %s, want %d", got, number, want)
		}
	}
	succeeded, oversized := 0, 0
	for _, e := range runs("saved") {
		switch {
		case e.Status == wmodel.StatusSuccess && strings.Contains(string(e.Result), "generic-local/a.txt"):
			succeeded++
		case e.ErrorCode == wmodel.CodePayloadTooLarge:
			oversized++
		default:
			t.Fatalf("saved's run %+v %s", e, e.Result)
		}
	}
	if succeeded != 2 || oversized != 1 {
		t.Fatalf("saved: %d successes and %d too large, want 2 and 1", succeeded, oversized)
	}

	// Append, promote, rename and delete run neither action.
	before, after := len(runs("guard")), len(runs("saved"))
	must(204, http.MethodPost, "/artifactory/api/build/append/wb/1", `[{"id":"more"}]`)
	must(200, http.MethodPost, "/artifactory/api/build/promote/wb/1", `{"status":"staged","artifacts":false,"dependencies":false}`)
	must(200, http.MethodPost, "/artifactory/api/build/rename/wb?to=wb2", "")
	must(200, http.MethodDelete, "/artifactory/api/build/wb2?buildNumbers=1,2,3", "")
	time.Sleep(time.Second)
	eventually("the queue to drain", func() bool { return queued() == 0 })
	if g, s := len(runs("guard")), len(runs("saved")); g != before || s != after {
		t.Fatalf("append, promote, rename or delete ran a build-info worker: guard %d->%d, saved %d->%d", before, g, after, s)
	}
}

// allBuilds allows every build action.
type allBuilds struct{}

func (allBuilds) Build(string, string, bool, accessapi.Actions) bool { return true }

func (allBuilds) Item(repo.Config, string, accessapi.Actions) bool { return true }
