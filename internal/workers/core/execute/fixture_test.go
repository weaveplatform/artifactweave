package execute

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

// fakeCompiler compiles any source but one holding "SYNTAX".
type fakeCompiler struct{}

func (fakeCompiler) Compile(_ context.Context, source string) (model.Program, error) {
	if strings.Contains(source, "SYNTAX") {
		return model.Program{}, model.CompileErrors{{Line: 1, Column: 1, Message: "Unexpected SYNTAX"}}
	}
	sum := sha256.Sum256([]byte(source))
	return model.Program{Hash: hex.EncodeToString(sum[:]), JS: []byte(source)}, nil
}

// fakeSandbox answers each Run with run, or with a success returning
// {"status":1} by default, and counts the calls and the SetActive values.
type fakeSandbox struct {
	mu      sync.Mutex
	calls   int
	inputs  []model.RunInput
	active  []bool
	running int
	most    int
	run     func(ctx context.Context, p model.Program, in model.RunInput, svc port.ContextServices) (model.RunOutput, error)
}

func (s *fakeSandbox) Run(ctx context.Context, p model.Program, in model.RunInput, svc port.ContextServices) (model.RunOutput, error) {
	s.mu.Lock()
	s.calls++
	s.inputs = append(s.inputs, in)
	s.running++
	s.most = max(s.most, s.running)
	run := s.run
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running--
		s.mu.Unlock()
	}()
	if run == nil {
		return model.RunOutput{Value: json.RawMessage(`{"status":1}`), StagedState: in.State}, nil
	}
	return run(ctx, p, in, svc)
}

func (s *fakeSandbox) SetActive(active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = append(s.active, active)
}

func (s *fakeSandbox) Ready(context.Context) error { return nil }

func (s *fakeSandbox) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// fakeSession records the executions it was built for and its closes.
type fakeSession struct {
	exec   runctx.Execution
	closed *int
	mu     *sync.Mutex
}

func (f fakeSession) Call(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`null`), nil
}

func (f fakeSession) Close(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f.closed++
	return nil
}

// clock is a settable time.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

var t0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

type fixture struct {
	engine  *Engine
	store   port.Store
	sandbox *fakeSandbox
	clock   *clock
	log     *bytes.Buffer

	mu     sync.Mutex
	execs  []runctx.Execution
	closed int
}

// newFixture returns an engine over an in-memory store with the history
// enabled, a fake sandbox, an injected clock and a logger at DEBUG
// writing to a buffer; limits adjusts the defaults.
func newFixture(t *testing.T, limits func(*workersapi.Limits)) *fixture {
	t.Helper()
	l := workersapi.DefaultLimits()
	l.HistoryEnabled = true
	if limits != nil {
		limits(&l)
	}
	f := &fixture{
		store: wrkinmem.New(memtx.New()), sandbox: &fakeSandbox{}, clock: &clock{now: t0},
		log: &bytes.Buffer{},
	}
	var logMu sync.Mutex
	f.engine = New(Deps{
		Store: f.store, Compiler: fakeCompiler{}, Sandbox: f.sandbox, BaseURL: "http://registry.test",
		Limits: l, Now: f.clock.Now,
		Log: slog.New(slog.NewTextHandler(&lockedWriter{mu: &logMu, w: f.log}, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Services: func(e runctx.Execution) Session {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.execs = append(f.execs, e)
			return fakeSession{exec: e, closed: &f.closed, mu: &f.mu}
		},
	})
	return f
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b) //nolint:wrapcheck // a test buffer
}

// save stores w and returns it as the store reads it back.
func (f *fixture) save(t *testing.T, w model.Worker) model.Worker {
	t.Helper()
	if w.SourceCode == "" {
		w.SourceCode = "export default async () => ({ status: 1 });"
	}
	if err := f.store.Workers().Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	return f.get(t, w.Key)
}

func (f *fixture) get(t *testing.T, key string) model.Worker {
	t.Helper()
	w, err := f.store.Workers().Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// history returns every recorded execution, test runs included, newest
// first.
func (f *fixture) history(t *testing.T) []model.WorkerExecution {
	t.Helper()
	out, _, err := f.store.Workers().Executions(t.Context(), port.ExecutionQuery{IncludeTests: true})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// answer makes the sandbox return value for every run.
func (f *fixture) answer(value string) {
	f.sandbox.run = func(_ context.Context, _ model.Program, in model.RunInput, _ port.ContextServices) (model.RunOutput, error) {
		return model.RunOutput{Value: json.RawMessage(value), StagedState: in.State}, nil
	}
}

// fail makes the sandbox fail every run with code.
func (f *fixture) fail(code string) {
	f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
		c, m := model.ErrorFor(code)
		if m == "" {
			m = "boom"
		}
		return model.RunOutput{ErrorCode: c, ErrorMessage: m}, nil
	}
}
