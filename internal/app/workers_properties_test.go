package app

import (
	"context"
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
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// TestAccWorkersPropertiesOverStores runs the property workers (HOOK-05)
// through the real server, engine, event bus, work queue and worker-host
// pool over SQLite and PostgreSQL. Filtered to wpp-libs: BEFORE_PROPERTY_CREATE
// refuses a recursive set for one jar below the folder, by name or by the
// number 2, changing nothing, proceeds everywhere else and warns;
// BEFORE_PROPERTY_DELETE refuses a removal and runs for no key an item
// lacks; PATCH /api/metadata runs one gate per key and none for stats; AQL
// properties.update is refused; a deploy's matrix parameters run no
// before-action; a worker filtered elsewhere never runs.
// AFTER_PROPERTY_CREATE runs once per committed key with the values current
// when it runs, tags through platformHttp, and never runs for an event
// whose transaction rolled back. Saving an after-property worker without a
// repository filter is refused.
func TestAccWorkersPropertiesOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersPropertiesOverStores(t, backend) })
	}
}

// propertyCreateGuardSource refuses release on a jar by name, the key two
// by number, and the value stop; warns on the key warn (BEFORE_PROPERTY_CREATE).
const propertyCreateGuardSource = `export default async (context, data) => {
	const p = data.metadata.repoPath.path;
	if (data.name === "release" && p.endsWith(".jar")) {
		return { status: "BEFORE_PROPERTY_CREATE_STOP", message: "no release for " + p };
	}
	if (data.name === "two") {
		return { status: 2, message: "no two on " + p };
	}
	if (data.values.includes("stop")) {
		return { status: "BEFORE_PROPERTY_CREATE_STOP", message: "no stop on " + p };
	}
	if (data.name === "warn") {
		return { status: "BEFORE_PROPERTY_CREATE_WARN", message: "warned " + p };
	}
	return { status: "BEFORE_PROPERTY_CREATE_PROCEED" };
};`

// propertyDeleteGuardSource refuses removing keep (BEFORE_PROPERTY_DELETE).
const propertyDeleteGuardSource = `export default async (context, data) => {
	if (data.name === "keep") {
		return { status: "BEFORE_PROPERTY_DELETE_STOP", message: "keep stays on " + data.metadata.repoPath.path };
	}
	return { status: "BEFORE_PROPERTY_DELETE_PROCEED" };
};`

// afterPropertySource marks an item whose release was set with the values
// it reads, through platformHttp (AFTER_PROPERTY_CREATE).
const afterPropertySource = `export default async (context, data) => {
	const r = data.metadata.repoPath;
	if (data.name === "release" && data.values.length > 0) {
		await context.clients.platformHttp.put("/artifactory/api/storage/" + r.key + "/" + r.path +
			"?recursive=0&properties=marked=" + data.values.join(","));
	}
	return { message: data.name + "=" + data.values.join(",") + " on " + r.id };
};`

func testWorkersPropertiesOverStores(t *testing.T, backend string) {
	const password = "workers-props-admin"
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
	refused := func(method, path, body, contentType, message string) {
		t.Helper()
		resp, out := send(method, path, body, contentType)
		if want := `{"errors":[{"message":"` + message + `","status":403}]}`; resp.StatusCode != 403 || out != want {
			t.Fatalf("%s %s: %d %s, want 403 %s", method, path, resp.StatusCode, out, want)
		}
	}
	// props returns the properties answer of repoPath, "" when it has none.
	props := func(repoPath string) string {
		t.Helper()
		resp, out := send(http.MethodGet, "/artifactory/api/storage/"+repoPath+"?properties", "", "")
		switch resp.StatusCode {
		case http.StatusOK:
			return out
		case http.StatusNotFound:
			return ""
		}
		t.Fatalf("properties of %s: %d %s", repoPath, resp.StatusCode, out)
		return ""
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
	// ran counts key's runs whose input holds every one of parts.
	ran := func(key string, parts ...string) int {
		t.Helper()
		n := 0
	next:
		for _, e := range runs(key) {
			for _, p := range parts {
				if !strings.Contains(string(e.Payload), p) {
					continue next
				}
			}
			n++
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
	path := func(p string) string { return `"path":"` + p + `"` }
	key := func(k string) string { return `"name":"` + k + `"` }
	// gates counts key's runs but those for marked, the key afterset sets
	// while the test goes on. It counts from one read of the history:
	// subtracting a second read's marked runs from the first's total lost
	// a gate whenever afterset's queued run landed between the two (#2304).
	gates := func(k string) int {
		t.Helper()
		n := 0
		for _, e := range runs(k) {
			if !strings.Contains(string(e.Payload), key("marked")) {
				n++
			}
		}
		return n
	}

	for _, k := range []string{"wpp-libs", "wpp-other"} {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+k, `{"rclass":"local","packageType":"generic"}`)
	}
	for _, p := range []string{"d/a.txt", "d/sub/b.jar", "e/x.txt", "e/y.txt", "q/k.jar", "last.txt"} {
		must(201, http.MethodPut, "/artifactory/wpp-libs/"+p, p)
	}
	must(201, http.MethodPut, "/artifactory/wpp-other/o.jar", "o")

	// An after-property worker needs a repository filter.
	for _, action := range []string{"AFTER_PROPERTY_CREATE", "AFTER_PROPERTY_DELETE"} {
		must(400, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, map[string]any{
			"key": "nofilter", "action": action, "enabled": true,
			"sourceCode": `export default async () => ({ message: "x" });`,
		}))
	}
	for k, def := range map[string]map[string]any{
		"pcguard":    {"action": "BEFORE_PROPERTY_CREATE", "sourceCode": propertyCreateGuardSource},
		"pdguard":    {"action": "BEFORE_PROPERTY_DELETE", "sourceCode": propertyDeleteGuardSource},
		"afterset":   {"action": "AFTER_PROPERTY_CREATE", "sourceCode": afterPropertySource},
		"afterunset": {"action": "AFTER_PROPERTY_DELETE", "sourceCode": `export default async (c, d) => ({ message: "removed " + d.name });`},
	} {
		def["key"], def["enabled"], def["debug"] = k, true, true
		def["filterCriteria"] = map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"wpp-libs"}}}
		must(201, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, def))
	}
	must(201, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, map[string]any{
		"key": "elsewhere", "action": "BEFORE_PROPERTY_CREATE", "enabled": true, "debug": true,
		"filterCriteria": map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"wpp-nothing"}}},
		"sourceCode":     `export default async () => ({ status: "BEFORE_PROPERTY_CREATE_STOP", message: "never" });`,
	}))

	// A worker filtered to the repository refuses a recursive set for one
	// jar below the folder, by name or by number: no item gains the key.
	refused(http.MethodPut, "/artifactory/api/storage/wpp-libs/d?properties=release=yes", "", "", "no release for d/sub/b.jar")
	refused(http.MethodPut, "/artifactory/api/storage/wpp-libs/d?properties=two=1", "", "", "no two on d")
	for _, p := range []string{"d", "d/a.txt", "d/sub", "d/sub/b.jar"} {
		if got := props("wpp-libs/" + p); strings.Contains(got, "release") || strings.Contains(got, `"two"`) {
			t.Fatalf("a refused edit changed %s: %s", p, got)
		}
	}

	// PROCEED sets the key everywhere; WARN sets it with the warning.
	must(204, http.MethodPut, "/artifactory/api/storage/wpp-libs/e?properties=release=yes;keep=1", "")
	for _, p := range []string{"e", "e/x.txt", "e/y.txt"} {
		if got := props("wpp-libs/" + p); !strings.Contains(got, `"release":["yes"]`) {
			t.Fatalf("%s lacks release: %s", p, got)
		}
	}
	resp, _ := must(204, http.MethodPut, "/artifactory/api/storage/wpp-libs/e/x.txt?properties=warn=1", "")
	if got := resp.Header.Get(artapi.GateWarningHeader); got != "warned e/x.txt" {
		t.Fatalf("warning %q", got)
	}

	// A refused removal leaves the key on every item; removing a key no
	// item holds answers 204 and runs no worker.
	refused(http.MethodDelete, "/artifactory/api/storage/wpp-libs/e?properties=keep", "", "", "keep stays on e")
	for _, p := range []string{"e", "e/x.txt", "e/y.txt"} {
		if got := props("wpp-libs/" + p); !strings.Contains(got, `"keep":["1"]`) {
			t.Fatalf("a refused removal took keep from %s: %s", p, got)
		}
	}
	must(204, http.MethodDelete, "/artifactory/api/storage/wpp-libs/e?properties=absent", "")
	if n := ran("pdguard", key("absent")); n != 0 {
		t.Fatalf("pdguard ran %d times for a key no item holds", n)
	}

	// PATCH /api/metadata: one create gate for a, one delete gate for
	// warn; stats alone run none.
	creates, deletes := gates("pcguard"), gates("pdguard")
	must(204, http.MethodPatch, "/artifactory/api/metadata/wpp-libs/e/x.txt", `{"props":{"a":"1","warn":null}}`)
	if c, d := gates("pcguard")-creates, gates("pdguard")-deletes; c != 1 || d != 1 ||
		ran("pcguard", path("e/x.txt"), key("a")) != 1 || ran("pdguard", path("e/x.txt"), key("warn")) != 1 {
		t.Fatalf("PATCH ran %d create and %d delete gates", c, d)
	}
	creates, deletes = gates("pcguard"), gates("pdguard")
	must(204, http.MethodPatch, "/artifactory/api/metadata/wpp-libs/e/x.txt", `{"stats":{"downloadCount":3}}`)
	if c, d := gates("pcguard")-creates, gates("pdguard")-deletes; c != 0 || d != 0 {
		t.Fatalf("a stats-only PATCH ran %d create and %d delete gates", c, d)
	}

	// AQL properties.update is refused by the same worker and changes
	// nothing.
	must(204, http.MethodPut, "/artifactory/api/storage/wpp-libs/q/k.jar?properties=kind=lib", "")
	refused(http.MethodPost, "/artifactory/api/search/aql",
		`properties.update({"item.repo":"wpp-libs","item.name":"k.jar"}).keys("kind").newValue("stop").dryRun("false")`,
		"text/plain", "no stop on q/k.jar")
	if got := props("wpp-libs/q/k.jar"); !strings.Contains(got, `"kind":["lib"]`) {
		t.Fatalf("a refused AQL update changed k.jar: %s", got)
	}

	// A deploy's matrix parameters run no before-action, though the guard
	// refuses release on a jar, and do run the after-action.
	must(201, http.MethodPut, "/artifactory/wpp-libs/m/z.jar;release=matrix", "z")
	if n := ran("pcguard", path("m/z.jar"), key("release")); n != 0 {
		t.Fatalf("a deploy's matrix parameters ran pcguard %d times", n)
	}

	// A worker filtered to another repository never runs.
	must(204, http.MethodPut, "/artifactory/api/storage/wpp-other/o.jar?properties=release=yes", "")
	if n := len(runs("elsewhere")); n != 0 {
		t.Fatalf("a worker filtered elsewhere ran %d times", n)
	}

	// A property event staged in a transaction that rolls back runs
	// nothing.
	errForced := errors.New("forced")
	err := store().Tx(t.Context(), func(ctx context.Context) error {
		facts := artapi.PropertyEvent{
			Item:     artapi.EventArtifact{Repository: artapi.EventRepository{Key: "wpp-libs"}, Path: "ghost.txt"},
			Property: "release",
		}
		if err := artifactevents.Emit(ctx, router.Store.(artifactevents.Store), artapi.PropertyAdded,
			"property/ghost/release", time.Now(), facts); err != nil {
			return err
		}
		return errForced
	})
	if !errors.Is(err, errForced) {
		t.Fatalf("the rolled-back transaction: %v", err)
	}

	// The after-actions: AFTER_PROPERTY_CREATE marks each item whose release
	// was set with the values it read when it ran.
	must(204, http.MethodPut, "/artifactory/api/storage/wpp-libs/last.txt?properties=release=final", "")
	eventually("the last edit's run", func() bool { return ran("afterset", path("last.txt"), key("release")) == 1 })
	eventually("an idle after-action queue", func() bool { return queued() == 0 })
	for p, values := range map[string]string{
		"e": `["yes"]`, "e/x.txt": `["yes"]`, "e/y.txt": `["yes"]`, "m/z.jar": `["matrix"]`, "last.txt": `["final"]`,
	} {
		if n := ran("afterset", path(p), key("release"), `"values":`+values); n != 1 {
			t.Errorf("afterset ran %d times on %s with %s, want once", n, p, values)
		}
		if got := props("wpp-libs/" + p); !strings.Contains(got, `"marked":`+values) {
			t.Errorf("%s was not marked %s: %s", p, values, got)
		}
	}
	if n := ran("afterset", path("d/a.txt"), key("release")); n != 0 {
		t.Errorf("afterset ran for a refused edit")
	}
	if n := ran("afterset", path("ghost.txt")); n != 0 {
		t.Errorf("afterset ran %d times for a rolled-back event", n)
	}
	if n := ran("afterunset", path("e/x.txt"), key("warn")); n != 1 {
		t.Errorf("afterunset ran %d times for warn on e/x.txt, want once", n)
	}
	for _, e := range runs("afterset") {
		if e.Status != wmodel.StatusSuccess || e.Trigger != wmodel.TriggerEvent {
			t.Fatalf("afterset's run %+v", e)
		}
	}
}
