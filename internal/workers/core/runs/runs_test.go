package runs_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runs"
)

var (
	admin   = caller(kernel.Principal{Name: "admin", Admin: true}, &accessapitest.Decider{Admin: true})
	p1Admin = caller(kernel.Principal{Name: "pa"}, &accessapitest.Decider{
		ManagesProjectFunc: func(key string, op accessapi.ProjectOperation) bool {
			return key == "p1" && op == accessapi.ProjectManage
		},
	})
	user      = caller(kernel.Principal{Name: "user"}, &accessapitest.Decider{})
	anonymous = caller(kernel.Principal{Name: "anonymous", Anonymous: true}, &accessapitest.Decider{})
)

func caller(p kernel.Principal, d accessapi.Decider) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context { return accessapi.WithCaller(ctx, p, d) }
}

// noDecider is a platform administrator's principal without the decider
// the router binds: the principal's own flag decides.
func noDecider(ctx context.Context) context.Context {
	return kernel.WithPrincipal(ctx, kernel.Principal{Name: "root", Admin: true})
}

// fakeCompiler compiles anything but a source holding "SYNTAX" or
// "import", as the transpiler refuses them, or "BROKEN", which fails
// without a compile error.
type fakeCompiler struct{}

func (fakeCompiler) Compile(_ context.Context, source string) (model.Program, error) {
	switch {
	case strings.Contains(source, "SYNTAX"):
		return model.Program{}, model.CompileErrors{{Line: 1, Column: 7, Message: `Expected ";" but found "SYNTAX"`}}
	case strings.Contains(source, "import"):
		return model.Program{}, model.CompileErrors{{Message: "imports are not allowed in worker code"}}
	case strings.Contains(source, "BROKEN"):
		return model.Program{}, errors.New("compiler unavailable")
	}
	return model.Program{Hash: "h"}, nil
}

// run is one call the fake engine took.
type run struct {
	w       model.Worker
	trigger model.WorkerTrigger
	payload string
	opts    execute.RunOptions
}

// fakeEngine answers every run with out and err, and records it.
type fakeEngine struct {
	out  model.Outcome
	err  error
	runs []run
}

func (f *fakeEngine) Run(
	_ context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage, opts execute.RunOptions,
) (model.Outcome, error) {
	f.runs = append(f.runs, run{w: w, trigger: t, payload: string(payload), opts: opts})
	return f.out, f.err
}

func (f *fakeEngine) last(t *testing.T) run {
	t.Helper()
	if len(f.runs) == 0 {
		t.Fatal("the engine ran nothing")
	}
	return f.runs[len(f.runs)-1]
}

// ok is a successful run.
var ok = model.Outcome{Decision: model.Proceed, Ran: true, TraceID: "t", Value: json.RawMessage(`{"a":1}`)}

type fixture struct {
	store  port.Store
	engine *fakeEngine
	svc    *runs.Service
}

func newFixture(t *testing.T, history bool) *fixture {
	t.Helper()
	store := wrkinmem.New(memtx.New())
	engine := &fakeEngine{out: ok}
	f := &fixture{store: store, engine: engine, svc: runs.New(runs.Deps{
		Store: store, Compiler: fakeCompiler{}, Engine: engine, HistoryEnabled: history,
	})}
	for _, w := range []model.Worker{
		{Key: "hook", CreatedBy: "admin", Action: "GENERIC_EVENT", Enabled: true},
		{Key: "shared", CreatedBy: "admin", Action: "GENERIC_EVENT", Enabled: true, Shared: true},
		{Key: "p1-hook", CreatedBy: "pa", Action: "GENERIC_EVENT", Enabled: true, ProjectKey: "p1"},
		{Key: "gate", Action: "BEFORE_DOWNLOAD", Enabled: true},
		{
			Key: "blocked", Action: "GENERIC_EVENT", Enabled: true,
			BlockedUntil: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
		},
	} {
		if err := store.Workers().Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// status is the status the HTTP adapter answers err with: a typed
// refusal's own, 400 or 404 for a runs.Error, 500 for anything else.
func status(err error) int {
	var (
		typed   *apierror.Error
		refusal *runs.Error
	)
	switch {
	case err == nil:
		return http.StatusOK
	case errors.As(err, &typed):
		return typed.Status
	case errors.As(err, &refusal) && errors.Is(err, kernel.ErrNotFound):
		return http.StatusNotFound
	case errors.As(err, &refusal):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func want(t *testing.T, err error, code int, msg string) {
	t.Helper()
	if got := status(err); got != code || (msg != "" && (err == nil || err.Error() != msg)) {
		t.Fatalf("error %v (status %d), want %d %q", err, got, code, msg)
	}
}

// TestUnitExecuteAuthorisation: a platform administrator runs any worker
// and is told of one that is not there; a project administrator runs their
// project's with projectKey; anyone else signed in runs a shared worker
// and is refused the others, a missing one included; anonymous gets 401
// first.
func TestUnitExecuteAuthorisation(t *testing.T) {
	f := newFixture(t, true)
	cases := []struct {
		name    string
		as      func(context.Context) context.Context
		key     string
		project string
		want    int
	}{
		{"admin", admin, "hook", "", 200},
		{"admin without a decider", noDecider, "hook", "", 200},
		{"admin, a project worker without projectKey", admin, "p1-hook", "", 200},
		{"admin, missing", admin, "none", "", 404},
		{"admin, another project", admin, "hook", "p1", 404},
		{"project admin", p1Admin, "p1-hook", "p1", 200},
		{"project admin without projectKey", p1Admin, "p1-hook", "", 403},
		{"project admin, a platform worker", p1Admin, "hook", "p1", 404},
		{"project admin, shared", p1Admin, "shared", "", 200},
		{"user, shared", user, "shared", "", 200},
		{"user, unshared", user, "hook", "", 403},
		{"user, missing", user, "none", "", 403},
		{"user, shared under another project", user, "shared", "p1", 403},
		{"anonymous, shared", anonymous, "shared", "", 401},
		{"no principal", func(ctx context.Context) context.Context { return ctx }, "shared", "", 401},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := f.svc.Execute(c.as(t.Context()), c.key, c.project, json.RawMessage(`{"x":1}`))
			want(t, err, c.want, "")
			if c.want == 200 && string(out.Value) != `{"a":1}` {
				t.Fatalf("value %s", out.Value)
			}
		})
	}
	r := f.engine.last(t)
	if r.trigger != model.TriggerHTTP || r.payload != `{"x":1}` || r.opts.TriggeredBy != "user" || r.opts.TestRun {
		t.Fatalf("run %+v", r)
	}
}

// TestUnitExecuteRefusals: another action, a disabled or blocked worker, a
// failed run, a skipped run and an engine fault each have their answer.
func TestUnitExecuteRefusals(t *testing.T) {
	f := newFixture(t, true)
	ctx := admin(t.Context())
	_, err := f.svc.Execute(ctx, "gate", "", nil)
	want(t, err, 400, "worker gate is not an HTTP-triggered worker")

	f.engine.err = fmt.Errorf("worker hook: %w", execute.ErrNotRunnable)
	_, err = f.svc.Execute(ctx, "hook", "", nil)
	want(t, err, 400, "worker hook is disabled")

	f.engine.err = fmt.Errorf("worker blocked: %w", execute.ErrBlocked)
	_, err = f.svc.Execute(ctx, "blocked", "", nil)
	want(t, err, 400, "worker blocked is blocked until 2030-01-02T03:04:05Z")

	f.engine.out, f.engine.err = model.Outcome{Ran: true, ErrorCode: model.CodeScriptError, ErrorMessage: "boom"}, nil
	_, err = f.svc.Execute(ctx, "hook", "", nil)
	want(t, err, 400, "WORKER_SCRIPT_ERROR: boom")
	if !errors.Is(err, runs.ErrFailed) {
		t.Fatalf("a failed run is not ErrFailed: %v", err)
	}

	f.engine.out = model.Outcome{Ran: true, ErrorCode: model.CodePayloadTooLarge}
	_, err = f.svc.Execute(ctx, "hook", "", nil)
	want(t, err, 400, "WORKER_PAYLOAD_TOO_LARGE")

	// A queue timeout is a failed run, though it may be retried.
	f.engine.out = model.Outcome{Ran: true, ErrorCode: model.CodeQueueTimeout, ErrorMessage: "waited"}
	f.engine.err = fmt.Errorf("%w: queue", execute.ErrRetry)
	_, err = f.svc.Execute(ctx, "hook", "", nil)
	want(t, err, 400, "WORKER_QUEUE_TIMEOUT: waited")

	// A store fault the engine could not get past is the server's.
	f.engine.out = model.Outcome{Ran: true}
	_, err = f.svc.Execute(ctx, "hook", "", nil)
	want(t, err, 500, "")
	f.engine.out, f.engine.err = model.Outcome{}, errors.New("sandbox gone")
	_, err = f.svc.Execute(ctx, "hook", "", nil)
	want(t, err, 500, "")

	f.engine.out, f.engine.err = model.Outcome{Decision: model.Proceed}, nil
	_, err = f.svc.Execute(ctx, "hook", "", nil)
	want(t, err, 400, "worker hook was not run: it is already running in this call chain, "+
		"or the chain is at its depth limit")
}

// TestUnitRerun: an entry found by its traceId replays its payload
// through the worker's current source as a rerun; an unknown entry, one
// of another worker and every entry while the history is off are 404; an
// entry without its payload is 400.
func TestUnitRerun(t *testing.T) {
	f := newFixture(t, true)
	ctx := admin(t.Context())
	ws := f.store.Workers()
	for _, e := range []model.WorkerExecution{
		{ID: "e1", TraceID: "e1", WorkerKey: "gate", Payload: []byte(`{"repo":"r"}`), Started: time.Now()},
		{ID: "e2", TraceID: "e2", WorkerKey: "hook", Payload: []byte(`{}`), Started: time.Now()},
		{ID: "e3", TraceID: "e3", WorkerKey: "gate", Truncated: true, Started: time.Now()},
	} {
		if err := ws.AddExecution(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	out, err := f.svc.Rerun(ctx, "gate", "", "e1", true)
	if err != nil || string(out.Value) != `{"a":1}` {
		t.Fatalf("rerun: %+v %v", out, err)
	}
	r := f.engine.last(t)
	if r.w.Key != "gate" || r.trigger != model.TriggerRerun || r.payload != `{"repo":"r"}` ||
		!r.opts.ForceRecord || r.opts.TriggeredBy != "admin" || r.opts.TestRun {
		t.Fatalf("rerun ran %+v", r)
	}
	_, err = f.svc.Rerun(ctx, "gate", "", "none", false)
	want(t, err, 404, "execution none not found")
	_, err = f.svc.Rerun(ctx, "gate", "", "e2", false)
	want(t, err, 404, "execution e2 not found")
	_, err = f.svc.Rerun(ctx, "gate", "", "e3", false)
	want(t, err, 400, "execution e3 has no recorded input")
	_, err = f.svc.Rerun(ctx, "gate", "", "", false)
	want(t, err, 400, "historyEntryId is required")
	_, err = f.svc.Rerun(ctx, "none", "", "e1", false)
	want(t, err, 404, "worker none not found")
	_, err = f.svc.Rerun(user(t.Context()), "gate", "", "e1", false)
	want(t, err, 403, "")
	_, err = f.svc.Rerun(anonymous(t.Context()), "gate", "", "e1", false)
	want(t, err, 401, "")

	// A failed rerun answers as execute does.
	f.engine.out = model.Outcome{Ran: true, ErrorCode: model.CodeCPULimit, ErrorMessage: "Worker used too much cpu time"}
	_, err = f.svc.Rerun(ctx, "gate", "", "e1", false)
	want(t, err, 400, "WORKER_CPU_LIMIT: Worker used too much cpu time")

	// The history off, no entry exists.
	off := newFixture(t, false)
	if err := off.store.Workers().AddExecution(ctx, model.WorkerExecution{
		ID: "e1", TraceID: "e1", WorkerKey: "gate", Payload: []byte(`{}`), Started: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	_, err = off.svc.Rerun(ctx, "gate", "", "e1", false)
	want(t, err, 404, "execution e1 not found")
	if len(off.engine.runs) != 0 {
		t.Fatal("a rerun ran with the history off")
	}
}

func str(s string) *string { return &s }

// TestUnitWorkerKeyedTestAuthority checks admission before the engine
// receives any request-supplied code or saved worker context: the creator
// and any platform administrator may test supplied code against a saved
// worker (#2505), another project administrator and a token capping the
// creator's scope may not.
func TestUnitWorkerKeyedTestAuthority(t *testing.T) {
	f := newFixture(t, true)
	in := runs.TestRequest{
		Key: "p1-hook", Project: "p1", Action: "GENERIC_EVENT",
		Code: "export default async () => 1", Data: json.RawMessage(`{}`),
	}
	owner := p1Admin(t.Context())
	if _, err := f.svc.Test(owner, in); err != nil {
		t.Fatalf("creator keyed test: %v", err)
	}
	r := f.engine.last(t)
	if r.w.CreatedBy != "pa" || r.opts.TriggeredBy != "pa" || r.opts.Code != in.Code || !r.opts.TestRun {
		t.Fatalf("creator keyed test: %+v", r)
	}
	if _, err := f.svc.Test(admin(t.Context()), in); err != nil {
		t.Fatalf("platform administrator keyed test: %v", err)
	}
	if r := f.engine.last(t); r.w.CreatedBy != "pa" || r.opts.TriggeredBy != "admin" || r.opts.Code != in.Code {
		t.Fatalf("platform administrator keyed test: %+v", r)
	}
	narrow := kernel.Principal{
		Name: "pa", TokenID: "project-role",
		Scope: kernel.Scope{Entries: []kernel.ScopeEntry{{Kind: kernel.ScopeRoles, Project: "p1", Names: []string{"Project Admin"}}}},
	}
	d, _ := accessapi.DeciderFrom(owner)
	peer := caller(kernel.Principal{Name: "pb"}, d)
	for _, denied := range []context.Context{peer(t.Context()), accessapi.WithCaller(t.Context(), narrow, d)} {
		_, err := f.svc.Test(denied, in)
		want(t, err, http.StatusForbidden, "")
	}
	if len(f.engine.runs) != 2 {
		t.Fatalf("engine received %d tests, want the creator's and the platform administrator's", len(f.engine.runs))
	}
}

// TestUnitTestRuns: the unsaved test is a platform administrator's; a
// keyed test runs as the saved worker, with the staged secrets and
// properties and the request's code, recorded only with debug; a key no
// worker has runs as unsaved code and is never recorded; a key of a worker
// outside the project named is 404.
func TestUnitTestRuns(t *testing.T) {
	f := newFixture(t, true)
	staged := []definitions.Entry{{Key: "token", Value: str("staged")}, {Key: "old", Remove: true}}
	base := runs.TestRequest{
		Action: "GENERIC_EVENT", Code: "export default async () => 1", Data: json.RawMessage(`{"n":1}`),
		StagedSecrets: staged, StagedProperties: staged,
	}

	res, err := f.svc.Test(admin(t.Context()), base)
	if err != nil || res.Action.Name != "GENERIC_EVENT" || string(res.Outcome.Value) != `{"a":1}` {
		t.Fatalf("unsaved: %+v %v", res, err)
	}
	r := f.engine.last(t)
	if r.w.Key != "" || r.trigger != model.TriggerTest || !r.opts.TestRun || !r.opts.Unsaved || r.opts.ForceRecord ||
		r.opts.Code != base.Code || r.payload != `{"n":1}` || len(r.opts.StagedSecrets) != 2 || r.opts.TriggeredBy != "admin" {
		t.Fatalf("unsaved ran %+v", r)
	}
	for _, as := range []func(context.Context) context.Context{p1Admin, user} {
		_, err = f.svc.Test(as(t.Context()), base)
		want(t, err, 403, "")
	}
	_, err = f.svc.Test(anonymous(t.Context()), base)
	want(t, err, 401, "")

	// A saved worker, as its administrator and with debug.
	keyed := base
	keyed.Key, keyed.Project, keyed.Debug, keyed.Action = "p1-hook", "p1", true, "BEFORE_DOWNLOAD"
	if _, err = f.svc.Test(p1Admin(t.Context()), keyed); err != nil {
		t.Fatal(err)
	}
	r = f.engine.last(t)
	if r.w.Key != "p1-hook" || r.w.ProjectKey != "p1" || r.w.Action != "BEFORE_DOWNLOAD" || r.opts.Unsaved || !r.opts.ForceRecord ||
		!r.opts.KeepLogs || len(r.opts.StagedProperties) != 2 {
		t.Fatalf("keyed ran %+v", r)
	}
	// Without debug it is not recorded.
	keyed.Debug = false
	if _, err = f.svc.Test(p1Admin(t.Context()), keyed); err != nil || f.engine.last(t).opts.ForceRecord {
		t.Fatalf("keyed without debug: %+v %v", f.engine.last(t), err)
	}
	// A key never deployed runs as unsaved code, debug or not.
	keyed.Key, keyed.Debug = "never-deployed", true
	if _, err = f.svc.Test(p1Admin(t.Context()), keyed); err != nil {
		t.Fatal(err)
	}
	if r = f.engine.last(t); r.w.Key != "never-deployed" || !r.opts.Unsaved || r.opts.ForceRecord || !r.opts.KeepLogs {
		t.Fatalf("unsaved key ran %+v", r)
	}
	// A key of a worker outside the project named.
	keyed.Key = "hook"
	_, err = f.svc.Test(p1Admin(t.Context()), keyed)
	want(t, err, 404, "worker hook not found")
	// A project administrator names a project, and a key.
	keyed.Project = ""
	_, err = f.svc.Test(p1Admin(t.Context()), keyed)
	want(t, err, 403, "")
	// The v2 application must be the action's.
	v2 := base
	v2.Key, v2.Application = "hook", "worker"
	if _, err = f.svc.Test(admin(t.Context()), v2); err != nil {
		t.Fatal(err)
	}
	v2.Application = "artifactory"
	_, err = f.svc.Test(admin(t.Context()), v2)
	want(t, err, 400, `action.application "artifactory" is not "worker", the application of GENERIC_EVENT`)
	// An alias answers as its canonical action.
	alias := base
	alias.Action = "BEFORE_UPLOAD_REQUEST"
	if res, err = f.svc.Test(admin(t.Context()), alias); err != nil || res.Action.Name != "BEFORE_UPLOAD" {
		t.Fatalf("alias: %+v %v", res.Action.Name, err)
	}
}

// TestUnitTestRefusals: a missing field, an unknown action, code that
// does not compile and a chainKey naming no Chain are 400 before anything
// runs; a script error is the result's, a limit 400, and an engine fault
// 500.
func TestUnitTestRefusals(t *testing.T) {
	f := newFixture(t, true)
	ctx := admin(t.Context())
	base := runs.TestRequest{Action: "GENERIC_EVENT", Code: "export default 1", Data: json.RawMessage(`{}`)}
	for _, c := range []struct {
		name string
		edit func(*runs.TestRequest)
		msg  string
	}{
		{"no code", func(r *runs.TestRequest) { r.Code = "" }, "code is required"},
		{"no action", func(r *runs.TestRequest) { r.Action = "" }, "action is required"},
		{"no data", func(r *runs.TestRequest) { r.Data = nil }, "data is required"},
		{"unknown action", func(r *runs.TestRequest) { r.Action = "BEFORE_LUNCH" }, `action "BEFORE_LUNCH" is not a worker action`},
		{"compile error", func(r *runs.TestRequest) { r.Code = "SYNTAX" }, `1:7: Expected ";" but found "SYNTAX"`},
		{"import", func(r *runs.TestRequest) { r.Code = `import x from "y"` }, "imports are not allowed in worker code"},
		{"bad base64", func(r *runs.TestRequest) { r.Code = "base64:%%%" }, `code is not valid base64 after "base64:"`},
		{"empty chain", func(r *runs.TestRequest) { r.Chain = new(string) }, "chainKey must not be empty"},
		{"chain", func(r *runs.TestRequest) { k := "shared"; r.Chain = &k }, "chain shared does not exist"},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := base
			c.edit(&in)
			_, err := f.svc.Test(ctx, in)
			want(t, err, 400, c.msg)
		})
	}
	if len(f.engine.runs) != 0 {
		t.Fatal("a refused test ran")
	}
	// base64 code compiles decoded.
	enc := base
	enc.Code = "base64:" + base64.StdEncoding.EncodeToString([]byte("export default 2"))
	if _, err := f.svc.Test(ctx, enc); err != nil {
		t.Fatal(err)
	}
	broken := base
	broken.Code = "BROKEN"
	_, err := f.svc.Test(ctx, broken)
	want(t, err, 500, "")

	f.engine.out = model.Outcome{Ran: true, ErrorCode: model.CodeScriptError, ErrorMessage: "boom"}
	res, err := f.svc.Test(ctx, base)
	if err != nil || res.Outcome.ErrorCode != model.CodeScriptError {
		t.Fatalf("script error: %+v %v", res, err)
	}
	f.engine.out = model.Outcome{Ran: true, ErrorCode: model.CodeMemoryLimit, ErrorMessage: "Worker used too much memory"}
	_, err = f.svc.Test(ctx, base)
	want(t, err, 400, "WORKER_MEMORY_LIMIT: Worker used too much memory")
	f.engine.out, f.engine.err = model.Outcome{}, errors.New("sandbox gone")
	_, err = f.svc.Test(ctx, base)
	want(t, err, 500, "")
	f.engine.out, f.engine.err = model.Outcome{Decision: model.Proceed}, nil
	_, err = f.svc.Test(ctx, base)
	want(t, err, 400, "worker  was not run: it is already running in this call chain, "+
		"or the chain is at its depth limit")
}

// TestUnitTestChainKey: a test's chainKey follows the test definitions'
// rules (executeworkertest.md). A member accepts only its own Chain, and
// without a chainKey the engine is left to find its Chain; a worker in no
// Chain, an unsaved one included, takes a Chain of its project, and a
// worker with no project any Chain. Each refusal is 400 before anything
// runs.
func TestUnitTestChainKey(t *testing.T) {
	f := newFixture(t, true)
	ws := f.store.Workers()
	ctx := t.Context()
	for _, w := range []model.Worker{
		{Key: "member", CreatedBy: "admin", Action: "GENERIC_EVENT", Enabled: true, ProjectKey: "p1"},
		{Key: "p2-hook", Action: "GENERIC_EVENT", Enabled: true, ProjectKey: "p2"},
	} {
		if err := ws.Create(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []model.Chain{
		{Key: "c1", ProjectKey: "p1", Members: []string{"member"}},
		{Key: "c1b", ProjectKey: "p1", Members: []string{"p1-hook"}},
		{Key: "c2", ProjectKey: "p2", Members: []string{"p2-hook"}},
	} {
		if err := ws.CreateChain(ctx, c, nil); err != nil {
			t.Fatal(err)
		}
	}
	// p1-hook leaves c1b, so that it is in no chain but c1b stays.
	if err := ws.AddChainMember(ctx, "c1b", "shared"); err != nil {
		t.Fatal(err)
	}
	if err := ws.RemoveChainMember(ctx, "c1b", "p1-hook"); err != nil {
		t.Fatal(err)
	}
	test := func(key, project string, chain *string) (string, error) {
		t.Helper()
		before := len(f.engine.runs)
		as := admin(ctx)
		if key == "p1-hook" {
			as = p1Admin(ctx)
		}
		_, err := f.svc.Test(as, runs.TestRequest{
			Key: key, Project: project, Action: "GENERIC_EVENT", Code: "export default 1", Data: json.RawMessage(`{}`),
			Chain: chain,
		})
		if err != nil {
			if len(f.engine.runs) != before {
				t.Fatalf("%s with %v: refused but ran", key, chain)
			}
			return "", err
		}
		return f.engine.last(t).opts.ChainKey, nil
	}
	for _, c := range []struct {
		name, key, project string
		chain              *string
		want               string
	}{
		{"a member with its own chain", "member", "p1", str("c1"), "c1"},
		{"a member without a chainKey", "member", "p1", nil, ""},
		{"a worker in no chain, its project's chain", "p1-hook", "p1", str("c1"), "c1"},
		{"a worker with no project, any chain", "hook", "", str("c2"), "c2"},
		{"unsaved, its project's chain", "never-deployed", "p1", str("c1b"), "c1b"},
		{"unsaved with no project", "", "", str("c2"), "c2"},
	} {
		got, err := test(c.key, c.project, c.chain)
		if err != nil || got != c.want {
			t.Fatalf("%s: chain %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	for _, c := range []struct {
		name, key, project string
		chain              *string
		msg                string
	}{
		{"a member with another chain", "member", "p1", str("c1b"), "worker member belongs to chain c1, not to chain c1b"},
		{"a member of another project's chain", "shared", "", str("c2"), "worker shared belongs to chain c1b, not to chain c2"},
		{"another project's chain", "p1-hook", "p1", str("c2"), "chain c2 belongs to another project than the worker"},
		{"unsaved, another project's chain", "never-deployed", "p1", str("c2"), "chain c2 belongs to another project than the worker"},
		{"no such chain", "member", "p1", str("nope"), "chain nope does not exist"},
	} {
		_, err := test(c.key, c.project, c.chain)
		want(t, err, 400, c.msg)
	}
}

// TestUnitHistory: platform administrators see every worker's entries and
// project administrators, with projectKey, their project's; the filters
// select by worker, project, test runs and start time, inclusive on the
// millisecond; maxItems defaults to and is capped at 100; the history off
// lists none.
func TestUnitHistory(t *testing.T) {
	f := newFixture(t, true)
	ctx := admin(t.Context())
	base := time.UnixMilli(1_700_000_000_000)
	add := func(id, worker, project string, at time.Duration, test bool) {
		t.Helper()
		if err := f.store.Workers().AddExecution(ctx, model.WorkerExecution{
			ID: id, TraceID: id, WorkerKey: worker, ProjectKey: project, Started: base.Add(at), TestRun: test,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add("a", "hook", "", 0, false)
	add("b", "hook", "", time.Second+500*time.Microsecond, false)
	add("c", "p1-hook", "p1", 2*time.Second, false)
	add("d", "hook", "", 3*time.Second, true)

	ids := func(q runs.HistoryQuery, as func(context.Context) context.Context) (string, error) {
		list, err := f.svc.History(as(t.Context()), q)
		var out []string
		for _, e := range list {
			out = append(out, e.ID)
		}
		return strings.Join(out, ","), err
	}
	ms := func(d time.Duration) *int64 { v := base.Add(d).UnixMilli(); return &v }
	for _, c := range []struct {
		name string
		q    runs.HistoryQuery
		want string
	}{
		{"all, newest first", runs.HistoryQuery{}, "c,b,a"},
		{"with test runs", runs.HistoryQuery{IncludeTests: true}, "d,c,b,a"},
		{"one worker", runs.HistoryQuery{Worker: "hook", IncludeTests: true}, "d,b,a"},
		{"an unknown worker", runs.HistoryQuery{Worker: "none"}, ""},
		{"one project", runs.HistoryQuery{Project: "p1"}, "c"},
		{"from a start", runs.HistoryQuery{Start: ms(time.Second)}, "c,b"},
		{"to an end, inclusive", runs.HistoryQuery{End: ms(time.Second)}, "b,a"},
		{"a window", runs.HistoryQuery{Start: ms(time.Second), End: ms(time.Second)}, "b"},
		{"maxItems", runs.HistoryQuery{MaxItems: 2}, "c,b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ids(c.q, admin)
			if err != nil || got != c.want {
				t.Fatalf("got %q %v, want %q", got, err, c.want)
			}
		})
	}
	if got, err := ids(runs.HistoryQuery{Project: "p1"}, p1Admin); err != nil || got != "c" {
		t.Fatalf("project administrator: %q %v", got, err)
	}
	for _, c := range []struct {
		as      func(context.Context) context.Context
		project string
		want    int
	}{{p1Admin, "", 403}, {p1Admin, "p2", 403}, {user, "", 403}, {anonymous, "", 401}} {
		_, err := ids(runs.HistoryQuery{Project: c.project}, c.as)
		want(t, err, c.want, "")
	}

	// maxItems: default and cap 100.
	for i := range 120 {
		add(fmt.Sprintf("m%03d", i), "shared", "", 10*time.Second+time.Duration(i)*time.Millisecond, false)
	}
	for _, n := range []int{0, -1, 101, 1000} {
		list, err := f.svc.History(ctx, runs.HistoryQuery{MaxItems: n})
		if err != nil || len(list) != runs.MaxHistoryItems {
			t.Fatalf("maxItems %d: %d entries, %v", n, len(list), err)
		}
	}

	off := newFixture(t, false)
	if err := off.store.Workers().AddExecution(ctx, model.WorkerExecution{ID: "x", WorkerKey: "hook", Started: base}); err != nil {
		t.Fatal(err)
	}
	if list, err := off.svc.History(ctx, runs.HistoryQuery{}); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("history off: %v %v", list, err)
	}
}

func TestUnitWorkerHistoryRetentionContract(t *testing.T) {
	f := newFixture(t, true)
	ctx := p1Admin(t.Context())
	ws := f.store.Workers()
	const payload = `{ "fixture": "invented-input-value", "sequence": 9007199254740993 }`
	record := model.WorkerExecution{
		ID: "first", TraceID: "first", WorkerKey: "p1-hook", ProjectKey: "p1",
		Payload: []byte(payload), Result: []byte(`"answer"`), Logs: []byte(`[]`),
		ErrorCode: model.CodeScriptError, Error: "***", Started: time.Now(), ExecutedVersion: "1", TestRun: true, Truncated: true,
	}
	if err := ws.AddExecution(ctx, record); err != nil {
		t.Fatal(err)
	}
	listed, err := f.svc.History(ctx, runs.HistoryQuery{Project: "p1", IncludeTests: true})
	if err != nil || len(listed) != 1 || listed[0].TraceID != record.TraceID {
		t.Fatalf("project history: %d entries, %v", len(listed), err)
	}
	item := listed[0]
	if item.Payload != nil || item.Result != nil || item.Logs != nil || item.Error != "***" || item.ErrorCode != model.CodeScriptError {
		t.Fatal("history listing must carry only execution metadata and the redacted diagnostic")
	}
	w, err := ws.Get(ctx, record.WorkerKey)
	if err != nil {
		t.Fatal(err)
	}
	w.SourceCode = "export default () => 2"
	w.Version = &model.WorkerVersion{Number: "2"}
	if err := ws.Update(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Rerun(ctx, w.Key, "p1", listed[0].TraceID, false); err != nil {
		t.Fatal(err)
	}
	r := f.engine.last(t)
	if r.payload != payload || r.w.SourceCode != w.SourceCode || r.opts.TestRun || r.opts.TriggeredBy != "pa" {
		t.Fatal("rerun must use the retained bytes and current source as a real run")
	}
	record.ID, record.TraceID, record.Payload = "cut", "cut", nil
	if err := ws.AddExecution(ctx, record); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.Rerun(ctx, w.Key, "p1", record.TraceID, false)
	want(t, err, 400, "execution cut has no recorded input")
	if len(f.engine.runs) != 1 {
		t.Fatal("a record without input reached the engine")
	}
}
