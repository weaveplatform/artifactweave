package workers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/history"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// recordingSandbox runs every program as a success and records SetActive.
type recordingSandbox struct {
	mu     sync.Mutex
	active []bool
}

func (s *recordingSandbox) Run(context.Context, wmodel.Program, wmodel.RunInput, port.ContextServices) (wmodel.RunOutput, error) {
	return wmodel.RunOutput{Value: json.RawMessage(`{"message":"ok"}`)}, nil
}

func (s *recordingSandbox) SetActive(active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = append(s.active, active)
}

func (s *recordingSandbox) Ready(context.Context) error { return nil }

// TestUnitModuleActivatesSandbox: at start-up the module tells the sandbox
// whether an enabled worker exists, and its saves and deletes keep it so:
// the first enabled worker activates it, disabling or deleting the last
// deactivates it.
func TestUnitModuleActivatesSandbox(t *testing.T) {
	sb := &recordingSandbox{}
	m, err := New(Deps{Store: inmem.New(), Compiler: compiler, Sandbox: sb})
	if err != nil {
		t.Fatal(err)
	}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	if err := m.Activate(ctx); err != nil {
		t.Fatal(err)
	}
	api := m.HTTP()
	src := "export default async () => ({ message: 'ok' });"
	if _, err := api.CreateWorker(ctx, workergen.CreateWorkerRequestObject{Body: &workergen.WorkerCreateRequest{
		Key: "w", Action: "AFTER_BUILD_INFO_SAVE", Enabled: true, SourceCode: src,
	}}); err != nil {
		t.Fatal(err)
	}
	disabled := false
	if _, err := api.UpdateWorker(ctx, workergen.UpdateWorkerRequestObject{
		Body: &workergen.WorkerUpdateRequest{Key: "w", Enabled: &disabled},
	}); err != nil {
		t.Fatal(err)
	}
	enabled := true
	if _, err := api.UpdateWorker(ctx, workergen.UpdateWorkerRequestObject{
		Body: &workergen.WorkerUpdateRequest{Key: "w", Enabled: &enabled},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := api.DeleteWorker(ctx, workergen.DeleteWorkerRequestObject{WorkerKey: "w"}); err != nil {
		t.Fatal(err)
	}
	if want := []bool{false, true, false, true, false}; !slices.Equal(sb.active, want) {
		t.Fatalf("SetActive calls %v, want %v", sb.active, want)
	}
	// Without a sandbox there is no engine to activate.
	bare, err := New(Deps{Store: nothingStore{}, Compiler: compiler})
	if err != nil {
		t.Fatal(err)
	}
	if bare.Engine() != nil || bare.Activate(ctx) != nil {
		t.Fatal("an engine without a sandbox")
	}
	if err := (&Module{activation: &execute.Activation{Store: failingStore{inmem.New()}, Sandbox: sb}}).
		Activate(ctx); !errors.Is(err, errDown) {
		t.Fatalf("Activate over a failing store = %v", err)
	}
}

// TestUnitModuleEngineRecords: the module's engine runs a saved worker
// through its sandbox and records it when the history is enabled.
func TestUnitModuleEngineRecords(t *testing.T) {
	db := inmem.New()
	limits := workersapi.DefaultLimits()
	limits.HistoryEnabled = true
	m, err := New(Deps{Store: db, Compiler: compiler, Sandbox: &recordingSandbox{}, Limits: limits})
	if err != nil {
		t.Fatal(err)
	}
	w := wmodel.Worker{
		Key: "w", Action: "AFTER_CREATE", Enabled: true, Debug: true,
		SourceCode: "export default async () => ({ message: 'ok' });",
	}
	if err := db.Workers().Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	out, err := m.Engine().Run(t.Context(), w, wmodel.TriggerEvent, json.RawMessage(`{}`), execute.RunOptions{})
	if err != nil || out.Message != "ok" {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := db.Workers().ExecutionByTrace(t.Context(), out.TraceID); err != nil {
		t.Fatalf("not recorded: %v", err)
	}
}

// TestUnitModuleRegistersHistoryPrune: RegisterWork registers the periodic
// prune and queues its item; a run prunes by workers.history_max_age and
// queues the next.
func TestUnitModuleRegistersHistoryPrune(t *testing.T) {
	db := inmem.New()
	limits := workersapi.DefaultLimits()
	limits.HistoryMaxAge = time.Hour
	m, err := New(Deps{Store: db, Compiler: compiler, Limits: limits})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(t.Context(), nil); !errors.Is(err, errNoQueue) {
		t.Fatalf("RegisterWork without a queue = %v", err)
	}
	queue, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(t.Context(), queue); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WorkQueue().Get(t.Context(), history.PruneKind, "prune"); err != nil {
		t.Fatalf("no prune item: %v", err)
	}
	if err := m.RegisterWork(t.Context(), queue); err == nil {
		t.Fatal("a second registration was accepted")
	}
	ws := db.Workers()
	if err := ws.Create(t.Context(), wmodel.Worker{Key: "w", Action: "GENERIC_EVENT"}); err != nil {
		t.Fatal(err)
	}
	if err := ws.AddExecution(t.Context(), wmodel.WorkerExecution{
		ID: "old", WorkerKey: "w",
		Started: time.Now().Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.RunDue(t.Context(), history.PruneKind); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Execution(t.Context(), "old"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the old entry stayed: %v", err)
	}
	if _, err := db.WorkQueue().Get(t.Context(), history.PruneKind, "prune"); err != nil {
		t.Fatalf("the next prune was not queued: %v", err)
	}
}
