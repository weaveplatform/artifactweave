package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

// fakeRunner answers each worker with answers[key] and records the keys it
// ran, in order.
type fakeRunner struct {
	mu      sync.Mutex
	ran     []string
	opts    []execute.RunOptions
	payload json.RawMessage
	answers map[string]func() (model.Outcome, error)
}

func (f *fakeRunner) Run(_ context.Context, w model.Worker, _ model.WorkerTrigger, payload json.RawMessage,
	opts execute.RunOptions,
) (model.Outcome, error) {
	f.mu.Lock()
	f.ran = append(f.ran, w.Key)
	f.opts = append(f.opts, opts)
	f.payload = payload
	f.mu.Unlock()
	if a, ok := f.answers[w.Key]; ok {
		return a()
	}
	return model.Outcome{Decision: model.Proceed, Ran: true}, nil
}

func newStore() port.Store { return wrkinmem.New(memtx.New()) }

func on(b bool) *bool { return &b }

// save stores an enabled BEFORE_DOWNLOAD worker key with filter f.
func save(t *testing.T, st port.Store, key string, f model.WorkerFilter, mods ...func(*model.Worker)) {
	t.Helper()
	w := model.Worker{
		Key: key, Action: "BEFORE_DOWNLOAD", Enabled: true, Filter: f,
		SourceCode: "export default async () => ({ status: 1 });",
	}
	for _, m := range mods {
		m(&w)
	}
	if err := st.Workers().Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
}

func download(repoKey, p string, class repo.Class) artapi.GateRequest {
	return artapi.GateRequest{
		Action: artapi.ActionBeforeDownload, RepoKey: repoKey, Path: p,
		Principal: kernel.Principal{Name: "reader"},
		Payload:   artapi.DownloadPayload{Class: class, RepoPath: artapi.NewGateRepoPath(repoKey, p, false)},
	}
}

// TestUnitGateCombinesInKeyOrder: matching workers run in key order; WARN
// messages are joined; the first modifiedRepoPath wins; the first STOP
// refuses with its message and worker, and no later worker runs; a worker
// that fails or did not decide lets the operation proceed and is logged.
func TestUnitGateCombinesInKeyOrder(t *testing.T) {
	st := newStore()
	filter := model.WorkerFilter{Present: true, RepoKeys: []string{"generic-local"}}
	for _, k := range []string{"d-stop", "a-warn", "b-fail", "c-warn", "e-after", "z-blocked"} {
		save(t, st, k, filter)
	}
	runner := &fakeRunner{answers: map[string]func() (model.Outcome, error){
		"a-warn": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Warn, Message: "first", ModifiedRepoPath: json.RawMessage(`{"key":"r","path":"x"}`), Ran: true}, nil
		},
		"b-fail": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Proceed, ErrorCode: model.CodeScriptError, TraceID: "t-b", Ran: true}, nil
		},
		"c-warn": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Warn, ModifiedRepoPath: json.RawMessage(`"s/y"`), Ran: true}, nil
		},
		"d-stop": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Stop, Message: "refused", Ran: true}, nil
		},
	}}
	var logs bytes.Buffer
	g := New(Deps{Store: st, Runner: runner, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	d, err := g.Before(t.Context(), download("generic-local", "a.txt", repo.Local))
	if err != nil || d.Outcome != artapi.GateRefuse || d.Message != "refused" || d.Worker != "d-stop" {
		t.Fatalf("stop: %+v %v", d, err)
	}
	if strings.Join(runner.ran, ",") != "a-warn,b-fail,c-warn,d-stop" {
		t.Fatalf("ran %v", runner.ran)
	}
	if !strings.Contains(logs.String(), "worker=b-fail") || !strings.Contains(logs.String(), "trace_id=t-b") {
		t.Fatalf("failure not logged: %s", logs.String())
	}
	if runner.opts[0].TriggeredBy != "reader" || runner.opts[0].Target.Class != repo.Local {
		t.Fatalf("options %+v", runner.opts[0])
	}
	var payload map[string]any
	if json.Unmarshal(runner.payload, &payload) != nil || payload["repoPath"] == nil {
		t.Fatalf("payload %s", runner.payload)
	}

	// Without the STOP: the warnings joined, the first rewrite.
	runner.answers["d-stop"] = func() (model.Outcome, error) { return model.Outcome{Decision: model.Proceed, Ran: true}, nil }
	runner.answers["e-after"] = func() (model.Outcome, error) { return model.Outcome{}, errors.New("not decided") }
	runner.ran = nil
	d, err = g.Before(t.Context(), download("generic-local", "a.txt", repo.Local))
	if err != nil || d.Outcome != artapi.GateWarn || d.Message != "first; Worker 'c-warn' returned a warning" ||
		d.ModifiedRepoPath != "r/x" {
		t.Fatalf("warn: %+v %v", d, err)
	}
	if len(runner.ran) != 6 {
		t.Fatalf("ran %v", runner.ran)
	}
	refusal := artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "m", Worker: "w"}.Refusal("A")
	if !errors.Is(refusal, kernel.ErrForbidden) || refusal.Error() != "m" ||
		(artapi.GateDecision{}).Refusal("A") != nil {
		t.Fatalf("refusal %v", refusal)
	}
}

// TestUnitGateFiltersBeforeRunning: a worker whose filter does not select
// the item is never run; a worker selecting a class runs for that class
// alone; a blocked worker is not wanted.
func TestUnitGateFiltersBeforeRunning(t *testing.T) {
	st := newStore()
	save(t, st, "named", model.WorkerFilter{
		Present: true, RepoKeys: []string{"generic-local"},
		IncludePatterns: []string{"**/*.secret"},
	})
	save(t, st, "remotes", model.WorkerFilter{Present: true, AnyRemote: on(true), IncludePatterns: []string{"**/*.bin"}})
	save(t, st, "blocked", model.WorkerFilter{Present: true, RepoKeys: []string{"blocked-local"}},
		func(w *model.Worker) { w.BlockedUntil = time.Now().Add(time.Hour) })
	runner := &fakeRunner{}
	g := New(Deps{Store: st, Runner: runner})
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action, key, path string
		want              bool
	}{
		{artapi.ActionBeforeDownload, "generic-local", "a/b.secret", true},
		{artapi.ActionBeforeDownload, "generic-local", "a/b.txt", false},
		{artapi.ActionBeforeDownload, "generic-local", "", true},
		{artapi.ActionBeforeDownload, "other-local", "", true}, // remotes' class is unknown here
		{artapi.ActionBeforeDownload, "other-local", "x.ok", false},
		{artapi.ActionBeforeDownload, "blocked-local", "x.txt", false},
		{artapi.ActionBeforeDownloadRequest, "generic-local", "", false},
	} {
		if got := g.Wants(tc.action, tc.key, tc.path); got != tc.want {
			t.Errorf("Wants(%s, %s, %q) = %t", tc.action, tc.key, tc.path, got)
		}
	}
	if _, err := g.Before(t.Context(), download("other-local", "x.bin", repo.Local)); err != nil || len(runner.ran) != 0 {
		t.Fatalf("ran %v for a local repository", runner.ran)
	}
	if _, err := g.Before(t.Context(), download("cache", "x.bin", repo.Remote)); err != nil ||
		strings.Join(runner.ran, ",") != "remotes" {
		t.Fatalf("ran %v for a remote repository", runner.ran)
	}
}

// TestUnitGateIndexRefreshes: a definition commit refreshes the index at
// once (Observe), and the loop refreshes it for other instances' changes.
func TestUnitGateIndexRefreshes(t *testing.T) {
	st := newStore()
	g := New(Deps{Store: st, Runner: &fakeRunner{}, Interval: 10 * time.Millisecond})
	if g.Wants(artapi.ActionBeforeDownload, "generic-local", "") {
		t.Fatal("an empty index wants a download")
	}
	save(t, st, "first", model.WorkerFilter{Present: true, RepoKeys: []string{"generic-local"}})
	g.Observe(t.Context(), nil, nil)
	if !g.Wants(artapi.ActionBeforeDownload, "generic-local", "") {
		t.Fatal("not refreshed after a commit")
	}
	if err := g.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := g.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Stop)
	save(t, st, "second", model.WorkerFilter{Present: true, RepoKeys: []string{"other-local"}})
	deadline := time.Now().Add(time.Minute)
	for !g.Wants(artapi.ActionBeforeDownload, "other-local", "") {
		if time.Now().After(deadline) {
			t.Fatal("the loop never refreshed the index")
		}
		time.Sleep(5 * time.Millisecond)
	}
	g.Stop()
	g.Stop()
}

// staleStore's first List reads the workers, then holds its answer until
// release closes: a loop refresh whose read began before a save commits.
type staleStore struct {
	port.Store
	read, release chan struct{}
	once          sync.Once
}

func (s *staleStore) Workers() port.WorkerStore { return staleWorkers{s.Store.Workers(), s} }

type staleWorkers struct {
	port.WorkerStore
	s *staleStore
}

func (w staleWorkers) List(ctx context.Context, f port.WorkerFilter) ([]model.Worker, error) {
	list, err := w.WorkerStore.List(ctx, f)
	first := false
	w.s.once.Do(func() { first = true })
	if first {
		close(w.s.read)
		<-w.s.release
	}
	return list, err
}

// TestUnitGateObserveWinsOverAStaleRefresh: a refresh that read the store
// before a save and stores its index after the save's Observe began must
// not replace the index Observe builds, or a worker saved before a request
// would not be asked for up to RefreshInterval (#2304). The stale refresh is
// released when Observe returns, or after a moment if Observe waits for it:
// without the refresh mutex Observe returns first and the stale index lands
// last.
func TestUnitGateObserveWinsOverAStaleRefresh(t *testing.T) {
	st := &staleStore{Store: newStore(), read: make(chan struct{}), release: make(chan struct{})}
	g := New(Deps{Store: st, Runner: &fakeRunner{}})
	stale := make(chan error, 1)
	go func() { stale <- g.Refresh(t.Context()) }()
	<-st.read
	save(t, st, "saved", model.WorkerFilter{Present: true, RepoKeys: []string{"generic-local"}})
	observed := make(chan struct{})
	go func() { g.Observe(t.Context(), nil, nil); close(observed) }()
	select {
	case <-observed:
	case <-time.After(50 * time.Millisecond):
	}
	close(st.release)
	if err := <-stale; err != nil {
		t.Fatal(err)
	}
	<-observed
	if !g.Wants(artapi.ActionBeforeDownload, "generic-local", "") {
		t.Fatal("a refresh that read before the save replaced the index Observe built")
	}
}

// TestUnitModifiedRepoPath reads the object and the string forms and
// refuses what names no path.
func TestUnitModifiedRepoPath(t *testing.T) {
	for raw, want := range map[string]string{
		`{"key":"r","path":"/a/b"}`: "r/a/b",
		`"r/a"`:                     "r/a",
		`"/r/a"`:                    "r/a",
	} {
		if got, err := ModifiedRepoPath(json.RawMessage(raw)); err != nil || got != want {
			t.Errorf("%s: %q %v", raw, got, err)
		}
	}
	for _, raw := range []string{`"r"`, `{"key":"r"}`, `{"path":"a"}`, `7`, `"r:x/a"`} {
		if _, err := ModifiedRepoPath(json.RawMessage(raw)); !errors.Is(err, errModifiedRepoPath) {
			t.Errorf("%s accepted", raw)
		}
	}
}

// stopSandbox answers every run STOP.
type stopSandbox struct{ runs int }

func (s *stopSandbox) Run(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
	s.runs++
	return model.RunOutput{Value: json.RawMessage(`{"status":"DOWNLOAD_STOP","message":"no"}`)}, nil
}
func (*stopSandbox) SetActive(bool)              {}
func (*stopSandbox) Ready(context.Context) error { return nil }
func (*stopSandbox) Close(context.Context) error { return nil }

type plainCompiler struct{}

func (plainCompiler) Compile(_ context.Context, src string) (model.Program, error) {
	return model.Program{Hash: "h", JS: []byte(src)}, nil
}

type noSession struct{}

func (noSession) Call(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}
func (noSession) Close(context.Context) error { return nil }

// TestUnitGateSkipsTheChain: with the real engine, a worker already on the
// request's call chain, as its own platformHttp download is, is skipped and
// the download proceeds; off the chain it refuses.
func TestUnitGateSkipsTheChain(t *testing.T) {
	st := newStore()
	save(t, st, "self", model.WorkerFilter{Present: true, RepoKeys: []string{"generic-local"}})
	sb := &stopSandbox{}
	engine := execute.New(execute.Deps{
		Store: st, Compiler: plainCompiler{}, Sandbox: sb,
		Services: func(runctx.Execution) execute.Session { return noSession{} },
	})
	g := New(Deps{Store: st, Runner: engine})
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	inner := workersapi.WithChain(t.Context(), workersapi.Chain{"self"})
	if d, err := g.Before(inner, download("generic-local", "a.txt", repo.Local)); err != nil ||
		d.Outcome != artapi.GateProceed || sb.runs != 0 {
		t.Fatalf("on the chain: %+v %v, %d runs", d, err, sb.runs)
	}
	if d, err := g.Before(t.Context(), download("generic-local", "a.txt", repo.Local)); err != nil ||
		d.Outcome != artapi.GateRefuse || d.Message != "no" || sb.runs != 1 {
		t.Fatalf("off the chain: %+v %v, %d runs", d, err, sb.runs)
	}
}

// BenchmarkUnitWantsWithoutWorkers is the cost a download pays when no
// worker wants it: an index with workers of another action, and one whose
// BEFORE_DOWNLOAD worker names another repository (HOOK-01: under 1 µs).
func BenchmarkUnitWantsWithoutWorkers(b *testing.B) {
	st := newStore()
	for _, k := range []string{"a", "b", "c"} {
		w := model.Worker{
			Key: k, Action: "BEFORE_DOWNLOAD", Enabled: true, SourceCode: "x",
			Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"elsewhere"}},
		}
		if err := st.Workers().Create(context.Background(), w); err != nil {
			b.Fatal(err)
		}
	}
	g := New(Deps{Store: st, Runner: &fakeRunner{}})
	if err := g.Refresh(context.Background()); err != nil {
		b.Fatal(err)
	}
	b.Run("no worker of the action", func(b *testing.B) {
		for b.Loop() {
			_ = g.Wants(artapi.ActionBeforeDownloadRequest, "generic-local", "a/b.txt")
		}
	})
	b.Run("workers of other repositories", func(b *testing.B) {
		for b.Loop() {
			_ = g.Wants(artapi.ActionBeforeDownload, "generic-local", "a/b.txt")
		}
	})
}

// TestUnitGateHas: Has answers whether any enabled worker of an action is
// indexed, whatever its filter (HOOK-09's download tracking asks it
// before the repository is known).
func TestUnitGateHas(t *testing.T) {
	st := newStore()
	save(t, st, "elsewhere", model.WorkerFilter{Present: true, RepoKeys: []string{"elsewhere"}})
	save(t, st, "off", model.WorkerFilter{}, func(w *model.Worker) { w.Action, w.Enabled = "AFTER_DOWNLOAD_ERROR", false })
	g := New(Deps{Store: st, Runner: &fakeRunner{}})
	if g.Has(artapi.ActionBeforeDownload) {
		t.Fatal("an empty index has a worker")
	}
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !g.Has(artapi.ActionBeforeDownload) || g.Has(artapi.ActionAfterDownloadError) || g.Has(artapi.ActionAfterDownload) {
		t.Fatal("Has does not follow the enabled workers")
	}
}
