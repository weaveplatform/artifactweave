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
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestAccWorkersRepositoryOverStores runs the repository workers (HOOK-06)
// through the real server, engine, event bus, work queue and worker-host
// pool over SQLite and PostgreSQL:
//   - BEFORE_REPO_CREATE refuses a key without the team- prefix, by name
//     and by the number 2, with 409 and nothing created; a batch with one
//     refused configuration creates none; a P2 virtual repository's planned
//     remote is asked as a create; WARN creates with the warning header;
//   - BEFORE_REPO_UPDATE sees the changes and never a password, and its
//     STOP leaves the configuration as it was, single or batched;
//   - BEFORE_REPO_DELETE's STOP keeps the repository and its content with
//     409, and a batch delete keeps only the stopped keys, as 7.x's bulk
//     delete is best effort;
//   - a project's build-info repository asks no worker;
//   - AFTER_REPO_CREATE, AFTER_REPO_UPDATE and AFTER_REPO_DELETE run once
//     per committed change, never for a rolled-back one, and a worker whose
//     repoKeys leave the repository out never runs.
func TestAccWorkersRepositoryOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersRepositoryOverStores(t, backend) })
	}
}

// repoCreateGuardSource accepts team- keys only: a key starting num- is
// refused with the number 2, team-warn warns.
const repoCreateGuardSource = `export default async (context, data) => {
	const k = data.metadata.repositoryKey;
	if (k.startsWith("team-warn")) {
		return { status: "BEFORE_REPO_CREATE_WARN", message: "creating " + k };
	}
	if (k.startsWith("num-")) {
		return { status: 2, message: "numbered " + k };
	}
	if (!k.startsWith("team-")) {
		return { status: "BEFORE_REPO_CREATE_STOP", message: "keys start with team-, got " + k };
	}
	return { status: "BEFORE_REPO_CREATE_PROCEED", message: "" };
};`

// repoUpdateGuardSource refuses a description of "frozen" and warns on
// "warned".
const repoUpdateGuardSource = `export default async (context, data) => {
	const d = data.changeAttributes.find(a => a.attributeName === "description");
	if (d && d.newValue === "frozen") {
		return { status: "BEFORE_REPO_UPDATE_STOP", message: "frozen " + data.metadata.repositoryKey };
	}
	if (d && d.newValue === "warned") {
		return { status: 3, message: "warned " + data.metadata.repositoryKey };
	}
	return { status: 1, message: "" };
};`

// repoDeleteGuardSource keeps team-keep and warns on team-warn-del.
const repoDeleteGuardSource = `export default async (context, data) => {
	const k = data.metadata.repositoryKey;
	if (k === "team-keep") {
		return { status: "BEFORE_REPO_DELETE_STOP", message: "keep " + k + " for " + data.userContext.id };
	}
	if (k === "team-warn-del") {
		return { status: "BEFORE_REPO_DELETE_WARN", message: "deleting " + k };
	}
	return { status: "BEFORE_REPO_DELETE_PROCEED", message: "" };
};`

func testWorkersRepositoryOverStores(t *testing.T, backend string) {
	const password = "workers-repo-admin"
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
	must := func(want int, method, path, body string) (*http.Response, string) {
		t.Helper()
		resp, out := send(method, path, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, out, want)
		}
		return resp, out
	}
	refused := func(method, path, body, message string) {
		t.Helper()
		resp, out := send(method, path, body)
		if want := `{"errors":[{"message":"` + message + `","status":409}]}`; resp.StatusCode != 409 || out != want {
			t.Fatalf("%s %s: %d %s, want 409 %s", method, path, resp.StatusCode, out, want)
		}
	}
	exists := func(key string) bool {
		t.Helper()
		resp, out := send(http.MethodGet, "/artifactory/api/repositories/"+key, "")
		switch resp.StatusCode {
		case http.StatusOK:
			return true
		case http.StatusBadRequest, http.StatusNotFound:
			return false
		}
		t.Fatalf("read %s: %d %s", key, resp.StatusCode, out)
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
	ran := func(key, repoKey string) int {
		t.Helper()
		n := 0
		for _, e := range runs(key) {
			if strings.Contains(string(e.Payload), `"repositoryKey":"`+repoKey+`"`) {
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

	byClass := map[string]any{"anyLocal": true, "anyRemote": true}
	for key, def := range map[string]map[string]any{
		"createguard": {"action": "BEFORE_REPO_CREATE", "sourceCode": repoCreateGuardSource, "filter": byClass},
		"updateguard": {"action": "BEFORE_REPO_UPDATE", "sourceCode": repoUpdateGuardSource, "filter": byClass},
		"deleteguard": {
			"action": "BEFORE_REPO_DELETE", "sourceCode": repoDeleteGuardSource,
			"filter": map[string]any{"repoKeys": []string{"team-keep", "team-warn-del", "team-gone"}},
		},
		"aftercreate": {
			"action": "AFTER_REPO_CREATE", "sourceCode": `export default async (c, d) => ({ message: "created " + d.config.key });`,
			"filter": map[string]any{"repoKeys": []string{"team-after"}},
		},
		"afterupdate": {
			"action": "AFTER_REPO_UPDATE", "sourceCode": `export default async (c, d) => ({ message: "changed " + d.changeAttributes.length });`,
			"filter": map[string]any{"repoKeys": []string{"team-after"}},
		},
		"afterdelete": {
			"action": "AFTER_REPO_DELETE", "sourceCode": `export default async (c, d) => ({ message: "deleted " + d.statusCode });`,
			"filter": map[string]any{"repoKeys": []string{"team-after"}},
		},
		"afterother": {
			"action": "AFTER_REPO_CREATE", "sourceCode": `export default async () => ({ message: "other" });`,
			"filter": map[string]any{"repoKeys": []string{"elsewhere"}},
		},
	} {
		filter := def["filter"]
		delete(def, "filter")
		def["key"], def["enabled"], def["debug"] = key, true, true
		def["filterCriteria"] = map[string]any{"artifactFilterCriteria": filter}
		must(201, http.MethodPost, "/worker/api/v1/workers", mustJSON(t, def))
	}
	generic := `{"rclass":"local","packageType":"generic"}`

	// BEFORE_REPO_CREATE: a key without team- is refused, by name or by
	// number, and is not created; team- keys are; WARN creates with the
	// warning header.
	refused(http.MethodPut, "/artifactory/api/repositories/plain", generic, "keys start with team-, got plain")
	refused(http.MethodPut, "/artifactory/api/repositories/num-one", generic, "numbered num-one")
	for _, key := range []string{"team-libs", "team-keep", "team-gone", "team-warn-del", "team-after"} {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+key, generic)
	}
	resp, _ := must(200, http.MethodPut, "/artifactory/api/repositories/team-warn", generic)
	if got := resp.Header.Get(artapi.GateWarningHeader); got != "creating team-warn" {
		t.Fatalf("create warning %q", got)
	}
	if exists("plain") || exists("num-one") || !exists("team-libs") || !exists("team-warn") {
		t.Fatal("a refused create stored its repository, or an allowed one did not")
	}
	// A batch with one refused configuration creates none of them.
	refused(http.MethodPut, "/artifactory/api/v2/repositories/batch",
		`[{"key":"team-b1","rclass":"local","packageType":"generic"},{"key":"b2","rclass":"local","packageType":"generic"}]`,
		"keys start with team-, got b2")
	if exists("team-b1") || exists("b2") {
		t.Fatal("a refused batch created a repository")
	}
	// A P2 virtual repository's planned remote is asked as a create, and
	// its refusal refuses the virtual repository too.
	refused(http.MethodPut, "/artifactory/api/repositories/team-p2",
		`{"rclass":"virtual","packageType":"p2","p2Urls":["https://p2.example/site"]}`,
		"keys start with team-, got p2.example")
	if exists("team-p2") || exists("p2.example") {
		t.Fatal("a refused P2 plan created a repository")
	}
	for _, e := range runs("createguard") {
		if strings.Contains(string(e.Payload), `"password"`) && !strings.Contains(string(e.Payload), `"password":""`) {
			t.Fatalf("a create payload carries a password: %s", e.Payload)
		}
	}

	// BEFORE_REPO_UPDATE: a STOP leaves the configuration as it was, alone
	// or batched; WARN updates with the header; no payload holds a password.
	must(200, http.MethodPut, "/artifactory/api/repositories/team-remote",
		`{"rclass":"remote","packageType":"generic","url":"https://up.example","username":"u","password":"s3cret-pass"}`)
	refused(http.MethodPost, "/artifactory/api/repositories/team-libs", `{"description":"frozen"}`, "frozen team-libs")
	refused(http.MethodPost, "/artifactory/api/v2/repositories/batch",
		`[{"key":"team-warn","description":"fine"},{"key":"team-libs","description":"frozen"}]`, "frozen team-libs")
	for _, key := range []string{"team-libs", "team-warn"} {
		if _, out := must(200, http.MethodGet, "/artifactory/api/repositories/"+key, ""); strings.Contains(out, "frozen") || strings.Contains(out, "fine") {
			t.Fatalf("a refused update changed %s: %s", key, out)
		}
	}
	resp, _ = must(200, http.MethodPost, "/artifactory/api/repositories/team-libs", `{"description":"warned"}`)
	if got := resp.Header.Get(artapi.GateWarningHeader); got != "warned team-libs" {
		t.Fatalf("update warning %q", got)
	}
	must(200, http.MethodPost, "/artifactory/api/repositories/team-remote", `{"password":"n3w-pass","description":"rotated"}`)
	if ran("updateguard", "team-remote") != 1 {
		t.Fatal("the remote's update asked no worker")
	}
	for _, e := range runs("updateguard") {
		if strings.Contains(string(e.Payload), "s3cret-pass") || strings.Contains(string(e.Payload), "n3w-pass") {
			t.Fatalf("an update payload carries a password: %s", e.Payload)
		}
		if strings.Contains(string(e.Payload), "team-remote") &&
			!strings.Contains(string(e.Payload), `{"attributeName":"password","oldValue":"***","newValue":"***"}`) {
			t.Fatalf("the password change is not masked: %s", e.Payload)
		}
	}

	// BEFORE_REPO_DELETE: a STOP keeps the repository and its content; a
	// batch deletes the keys no worker stopped, 207, or none, 409; WARN
	// deletes with the header.
	must(201, http.MethodPut, "/artifactory/team-keep/a.txt", "kept")
	const stopped = `"statusMsg":"Cannot delete repository: 'team-keep', Reason: keep team-keep for admin"`
	resp, out := send(http.MethodDelete, "/artifactory/api/repositories/team-keep", "")
	if resp.StatusCode != 409 || !strings.Contains(out, stopped) {
		t.Fatalf("a refused delete: %d %s", resp.StatusCode, out)
	}
	must(200, http.MethodGet, "/artifactory/team-keep/a.txt", "")
	resp, out = send(http.MethodDelete, "/artifactory/api/v2/repositories/batch", `["team-keep"]`)
	if resp.StatusCode != 409 || !strings.Contains(out, stopped) || !exists("team-keep") {
		t.Fatalf("a stopped batch delete: %d %s", resp.StatusCode, out)
	}
	resp, out = send(http.MethodDelete, "/artifactory/api/v2/repositories/batch", `["team-gone","team-keep"]`)
	if resp.StatusCode != 207 || !strings.Contains(out, stopped) || exists("team-gone") || !exists("team-keep") {
		t.Fatalf("a partly stopped batch delete: %d %s", resp.StatusCode, out)
	}
	resp, _ = must(200, http.MethodDelete, "/artifactory/api/repositories/team-warn-del", "")
	if got := resp.Header.Get(artapi.GateWarningHeader); got != "deleting team-warn-del" || exists("team-warn-del") {
		t.Fatalf("delete warning %q", got)
	}

	// A project's build-info repository asks no worker, though its key has
	// no team- prefix, and still commits its repository.created event.
	must(201, http.MethodPost, "/access/api/v1/projects", `{"project_key":"wrp","display_name":"Workers repo"}`)
	if !exists("wrp-build-info") || ran("createguard", "wrp-build-info") != 0 {
		t.Fatal("the project's build-info repository was gated")
	}

	// The after-actions run once per committed change, never for a
	// rolled-back one, and never for a worker whose repoKeys leave the
	// repository out.
	errForced := errors.New("forced")
	err := store().Tx(t.Context(), func(ctx context.Context) error {
		rs := repos.NewRepositories(router.Store.(repos.Store), nil, nil)
		c := *repo.Defaults(&repo.Config{Key: "team-after", Class: repo.Local, PackageType: repo.Generic, Description: "ghost"})
		if err := rs.Update(ctx, c); err != nil {
			return err
		}
		return errForced
	})
	if !errors.Is(err, errForced) {
		t.Fatalf("the rolled-back update: %v", err)
	}
	must(200, http.MethodPost, "/artifactory/api/repositories/team-after", `{"description":"after"}`)
	must(200, http.MethodDelete, "/artifactory/api/repositories/team-after", "")
	eventually("the after-actions", func() bool {
		return ran("afterdelete", "team-after") == 1 && queued() == 0
	})
	for key, want := range map[string]int{"aftercreate": 1, "afterupdate": 1, "afterdelete": 1, "afterother": 0} {
		if n := ran(key, "team-after"); n != want {
			t.Errorf("%s ran %d times on team-after, want %d", key, n, want)
		}
	}
	if n := len(runs("afterother")); n != 0 {
		t.Errorf("afterother ran %d times", n)
	}
	for _, e := range runs("afterupdate") {
		if !strings.Contains(string(e.Payload), `"newValue":"after"`) || e.Status != wmodel.StatusSuccess {
			t.Fatalf("afterupdate's run %+v %s", e, e.Payload)
		}
	}
}
