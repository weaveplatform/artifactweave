package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// The Chain operations (#2311): platform administrators, or project
// administrators of the chain's project (internal/workers/adapters/http
// tests the project cases).
const (
	stChList   = "GET /worker/api/v1/chains"
	stChCreate = "POST /worker/api/v1/chains"
	stChGet    = "GET /worker/api/v1/chains/{chainKey}"
	stChUpdate = "PUT /worker/api/v1/chains/{chainKey}"
	stChDelete = "DELETE /worker/api/v1/chains/{chainKey}"
	stChAdd    = "POST /worker/api/v1/chains/{chainKey}/members"
	stChRemove = "DELETE /worker/api/v1/chains/{chainKey}/members/{workerKey}"
)

// withChainWorkers is withWorkers with project p1, the only project a
// chain of the tables is created in. Parts tune in order, and this part
// follows the workers part, so its module replaces that one; p1 changes
// none of the workers part's answers.
func withChainWorkers(cfg *RouterConfig) {
	limits := workersapi.DefaultLimits()
	limits.HistoryEnabled = true
	m, err := workers.New(workers.Deps{
		Store: cfg.Store.(workers.Store), Compiler: sandbox.NewTranspiler(0), Sandbox: testPool(), Limits: limits,
		Projects: &accessapitest.Projects{Projects: map[string]accessapitest.Project{"p1": {}}},
	})
	if err != nil {
		panic(err)
	}
	cfg.Workers = m
}

// chainWorkerSeeded saves the GENERIC_EVENT worker key of project.
func chainWorkerSeeded(t *testing.T, db *inmem.Store, key, project string) {
	t.Helper()
	err := db.Workers().Create(t.Context(), wmodel.Worker{
		Key: key, Action: "GENERIC_EVENT", Enabled: true, ProjectKey: project, SourceCode: "export default 1",
	})
	if err != nil && !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
}

var workersChainsStatusPart = statusPart{
	generated: map[string]bool{
		stChList: true, stChCreate: true, stChGet: true, stChUpdate: true, stChDelete: true, stChAdd: true,
		stChRemove: true,
	},
	tune: withChainWorkers,
	seed: func(t *testing.T, db *inmem.Store, _ blob.Store) {
		for key, project := range map[string]string{"chs-a": "p1", "chs-b": "p1", "chs-c": "p1", "chs-o": "p2"} {
			chainWorkerSeeded(t, db, key, project)
		}
	},
	rows: func() []statusCase {
		const (
			base    = "/worker/api/v1/chains"
			chain   = base + "/chs"
			members = chain + "/members"
		)
		body := `{"key":"chs","projectKey":"p1","workers":["chs-a","chs-b"],` +
			`"properties":[{"key":"k","value":"v"}],"secrets":[{"key":"s","value":"x"}]}`
		// In order, over one fixture: the chain is created, listed, read,
		// changed, joined and left, and deleted.
		return []statusCase{
			{stChCreate, base, "", body, 401},
			{stChCreate, base, "anonymous", body, 401},
			{stChCreate, base, "forged", body, 401},
			{stChCreate, base, "user", body, 403},
			{stChCreate, base, "admin", `{"key":"chs","workers":["chs-a"]}`, 400},
			{stChCreate, base, "admin", `{"key":"chs","projectKey":"p9","workers":["chs-a"]}`, 400},
			{stChCreate, base, "admin", `{"key":"chs","projectKey":"p1","workers":["chs-o"]}`, 400},
			{stChCreate, base, "admin", body, 201},
			{stChCreate, base, "admin-token", body, 409},
			{stChCreate, base, "admin", `{"key":"chs2","projectKey":"p1","workers":["chs-a"]}`, 409},
			{stChList, base, "", "", 401},
			{stChList, base, "user", "", 403},
			{stChList, base + "?projectKey=p1", "user", "", 403},
			{stChList, base, "admin", "", 200},
			{stChList, base + "?projectKey=p1", "admin-token", "", 200},
			{stChGet, chain, "", "", 401},
			{stChGet, chain, "user", "", 403},
			{stChGet, base + "/none", "user", "", 403},
			{stChGet, chain, "admin", "", 200},
			{stChGet, base + "/none", "admin", "", 404},
			{stChUpdate, chain, "", `{"description":"d"}`, 401},
			{stChUpdate, chain, "user", `{"description":"d"}`, 403},
			{stChUpdate, base + "/none", "admin", `{"description":"d"}`, 404},
			{stChUpdate, chain, "admin", `{"properties":[{"key":"k","value":""}]}`, 400},
			{stChUpdate, chain, "admin", `{"description":"d","secrets":[{"key":"s","markedForRemoval":true},` +
				`{"key":"s","value":"y"}]}`, 200},
			{stChAdd, members, "", `{"workerKey":"chs-c"}`, 401},
			{stChAdd, members, "user", `{"workerKey":"chs-c"}`, 403},
			{stChAdd, base + "/none/members", "admin", `{"workerKey":"chs-c"}`, 404},
			{stChAdd, members, "admin", `{"workerKey":"none"}`, 400},
			{stChAdd, members, "admin", `{"workerKey":"chs-o"}`, 400},
			{stChAdd, members, "admin", `{"workerKey":"chs-c"}`, 204},
			{stChAdd, members, "admin-token", `{"workerKey":"chs-c"}`, 204},
			{stChRemove, members + "/chs-c", "", "", 401},
			{stChRemove, members + "/chs-c", "user", "", 403},
			{stChRemove, base + "/none/members/chs-c", "admin", "", 404},
			{stChRemove, members + "/chs-o", "admin", "", 404},
			{stChRemove, members + "/chs-c", "admin", "", 204},
			{stChDelete, chain, "", "", 401},
			{stChDelete, chain, "user", "", 403},
			{stChDelete, chain, "admin", "", 204},
			{stChDelete, chain, "admin-token", "", 404},
		}
	},
}

// chainSeeded seeds the workers chw-{p} and cha-{p} of p1, and the chain
// chs-{p} of p1 whose member is chw-{p}, for the principal p.
func chainSeeded(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	chainWorkerSeeded(t, f.db, "chw-"+p, "p1")
	chainWorkerSeeded(t, f.db, "cha-"+p, "p1")
	err := f.db.Workers().CreateChain(t.Context(), wmodel.Chain{Key: "chs-" + p, ProjectKey: "p1", Members: []string{"chw-" + p}}, nil)
	if err != nil && !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
}

// chainWorkerOnly seeds the worker cw-{p} of p1 for the principal p.
func chainWorkerOnly(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	chainWorkerSeeded(t, f.db, "cw-"+p, "p1")
}

var workersChainsMatrixPart = matrixPart{
	tune: withChainWorkers,
	rows: func() []matrixRow {
		const chain = "/worker/api/v1/chains/chs-{p}"
		return []matrixRow{
			at(stChList, "", administrators, 200),
			at(stChCreate, `{"key":"cc-{p}","projectKey":"p1","workers":["cw-{p}"]}`, administrators, 201).
				seeding(chainWorkerOnly),
			row(stChGet, chain, "", administrators, 200).seeding(chainSeeded),
			row(stChUpdate, chain, `{"description":"d"}`, administrators, 200).seeding(chainSeeded),
			row(stChAdd, chain+"/members", `{"workerKey":"cha-{p}"}`, administrators, 204).seeding(chainSeeded),
			row(stChRemove, chain+"/members/chw-{p}", "", administrators, 204).seeding(chainSeeded).alone(),
			row(stChDelete, chain, "", administrators, 204).seeding(chainSeeded).alone(),
		}
	},
}

// TestAccWorkersChainsOverStores serves the Chains (#2311) from the real
// server over SQLite and PostgreSQL, with the runtime's worker-host pool:
// a chain of a project's worker and a worker with no project, whose shared
// properties and secrets reach both members at execution under each one's
// own keys; reads that name the chain and never a secret's value; an
// update that merges by key and replaces a secret; the 50-key limit; test
// runs whose chainKey takes the worker's own Chain, or for unsaved code a
// Chain, and refuses another project's; Delete Worker refusing a member
// with 409; and the chain deleted with its last member.
func TestAccWorkersChainsOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersChainsOverStores(t, backend) })
	}
}

// chainReader reports the keys a member reads: its own and its Chain's.
const chainReader = `export default async (context, data) => {
	const prop = (k) => context.properties.get(k) ?? null;
	const secret = async (k) => (await context.secrets.get(k)) ?? null;
	return { own: prop("own"), shared: prop("shared"), token: await secret("token"), skey: await secret("skey") };
};`

func chainWorker(key, project string, own bool) string {
	doc := map[string]any{
		"key": key, "action": "GENERIC_EVENT", "enabled": true, "sourceCode": chainReader, "projectKey": project,
	}
	if own {
		doc["properties"] = []map[string]string{{"key": "own", "value": "worker"}}
		doc["secrets"] = []map[string]string{{"key": "token", "value": "worker-token"}}
	}
	b, _ := json.Marshal(doc)
	return string(b)
}

func testWorkersChainsOverStores(t *testing.T, backend string) {
	const password = "workers-chains-admin"
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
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
	send := func(method, path, body string) (int, string) {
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
	reads := func(worker string) string {
		t.Helper()
		var doc struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal([]byte(must(200, http.MethodPost, "/worker/api/v1/execute/"+worker, `{}`)), &doc); err != nil {
			t.Fatal(err)
		}
		return string(doc.Data)
	}

	for _, p := range []string{"chp", "chq"} {
		must(201, http.MethodPost, "/access/api/v1/projects", `{"project_key":"`+p+`","display_name":"Chains `+p+`"}`)
	}
	must(201, http.MethodPost, "/worker/api/v1/workers", chainWorker("ch-a", "chp", true))
	must(201, http.MethodPost, "/worker/api/v1/workers", chainWorker("ch-b", "", false))
	must(201, http.MethodPost, "/worker/api/v1/workers", chainWorker("ch-q", "chq", false))

	// Create: the answer has the members, the properties and the secrets'
	// keys alone.
	out := must(201, http.MethodPost, "/worker/api/v1/chains", `{"key":"chn","projectKey":"chp","description":"d",
		"workers":["ch-b","ch-a"],
		"properties":[{"key":"own","value":"chain"},{"key":"shared","value":"s1"}],
		"secrets":[{"key":"token","value":"chain-token"},{"key":"skey","value":"chain-secret"}]}`)
	want := `{"description":"d","key":"chn","projectKey":"chp","properties":[{"key":"own","value":"chain"},` +
		`{"key":"shared","value":"s1"}],"secrets":[{"key":"skey"},{"key":"token"}],"workers":["ch-a","ch-b"]}`
	if out != want {
		t.Fatalf("create:\n%s\nwant\n%s", out, want)
	}
	if got := must(200, http.MethodGet, "/worker/api/v1/chains/chn", ""); got != want {
		t.Fatalf("get:\n%s\nwant\n%s", got, want)
	}
	if got := must(200, http.MethodGet, "/worker/api/v1/chains?projectKey=chq", ""); got != "[]" {
		t.Fatalf("list of chq: %s", got)
	}
	must(409, http.MethodPost, "/worker/api/v1/chains", `{"key":"chx","projectKey":"chp","workers":["ch-a"]}`)
	must(400, http.MethodPost, "/worker/api/v1/chains", `{"key":"chx","projectKey":"chp","workers":["ch-q"]}`)
	if got := must(200, http.MethodGet, "/worker/api/v1/workers/ch-a", ""); !strings.Contains(got, `"chainKey":"chn"`) {
		t.Fatalf("a member's read: %s", got)
	}
	if got := must(200, http.MethodGet, "/worker/api/v1/workers/ch-q", ""); strings.Contains(got, "chainKey") {
		t.Fatalf("a read of a worker in no chain: %s", got)
	}

	// Every shared key reaches every member; the worker's own key wins.
	if got := reads("ch-a"); got != `{"own":"worker","shared":"s1","token":"worker-token","skey":"chain-secret"}` {
		t.Fatalf("ch-a read %s", got)
	}
	if got := reads("ch-b"); got != `{"own":"chain","shared":"s1","token":"chain-token","skey":"chain-secret"}` {
		t.Fatalf("ch-b read %s", got)
	}
	if got := reads("ch-q"); got != `{"own":null,"shared":null,"token":null,"skey":null}` {
		t.Fatalf("ch-q read %s", got)
	}

	// An update merges by key and replaces a secret's value.
	out = must(200, http.MethodPut, "/worker/api/v1/chains/chn", `{"properties":[{"key":"shared","markedForRemoval":true}],
		"secrets":[{"key":"skey","markedForRemoval":true},{"key":"skey","value":"rotated"}]}`)
	if strings.Contains(out, "rotated") || !strings.Contains(out, `"properties":[{"key":"own","value":"chain"}]`) {
		t.Fatalf("update: %s", out)
	}
	if got := reads("ch-b"); got != `{"own":"chain","shared":null,"token":"chain-token","skey":"rotated"}` {
		t.Fatalf("ch-b after the update read %s", got)
	}
	var many []string
	for i := range 49 {
		many = append(many, fmt.Sprintf(`{"key":"k%d","value":"v"}`, i))
	}
	must(400, http.MethodPut, "/worker/api/v1/chains/chn", `{"properties":[`+strings.Join(many, ",")+`]}`)
	must(200, http.MethodPut, "/worker/api/v1/chains/chn", `{"properties":[`+strings.Join(many[:47], ",")+`]}`)

	// Test runs: a member takes its own Chain, with or without chainKey;
	// unsaved code takes a Chain; another project's Chain is refused.
	test := func(path, chain string) (int, string) {
		t.Helper()
		body := map[string]any{"action": "GENERIC_EVENT", "code": chainReader, "data": map[string]any{}}
		if chain != "" {
			body["chainKey"] = chain
		}
		b, _ := json.Marshal(body)
		return send(http.MethodPost, path, string(b))
	}
	must(201, http.MethodPost, "/worker/api/v1/chains", `{"key":"chq1","projectKey":"chq","workers":["ch-q"]}`)
	for _, c := range []struct {
		path, chain string
		status      int
		has         string
	}{
		{"/worker/api/v1/test/ch-b", "", 200, `"skey":"rotated"`},
		{"/worker/api/v1/test/ch-b", "chn", 200, `"skey":"rotated"`},
		{"/worker/api/v1/test/ch-b", "chq1", 400, "belongs to chain chn"},
		{"/worker/api/v1/test", "chq1", 200, `"own":null`},
		{"/worker/api/v1/test", "chn", 200, `"token":"chain-token"`},
		{"/worker/api/v1/test/never-deployed?projectKey=chq", "chn", 400, "belongs to another project"},
		{"/worker/api/v1/test", "nope", 400, "chain nope does not exist"},
	} {
		status, out := test(c.path, c.chain)
		if status != c.status || !strings.Contains(out, c.has) {
			t.Fatalf("test %s with %q: %d %s, want %d with %s", c.path, c.chain, status, out, c.status, c.has)
		}
	}

	// A member cannot be deleted; once it leaves, it can. The last
	// member's removal deletes the chain.
	if status, out := send(http.MethodDelete, "/worker/api/v1/workers/ch-a", ""); status != 409 ||
		!strings.Contains(out, "Worker belongs to a Chain") {
		t.Fatalf("delete a member: %d %s", status, out)
	}
	must(204, http.MethodDelete, "/worker/api/v1/chains/chn/members/ch-a", "")
	must(204, http.MethodDelete, "/worker/api/v1/workers/ch-a", "")
	must(204, http.MethodDelete, "/worker/api/v1/chains/chn/members/ch-b", "")
	must(404, http.MethodGet, "/worker/api/v1/chains/chn", "")
	if got := reads("ch-b"); got != `{"own":null,"shared":null,"token":null,"skey":null}` {
		t.Fatalf("ch-b after its chain read %s", got)
	}
	must(204, http.MethodDelete, "/worker/api/v1/chains/chq1", "")
	if got := must(200, http.MethodGet, "/worker/api/v1/chains", ""); got != "[]" {
		t.Fatalf("chains at the end: %s", got)
	}
}
