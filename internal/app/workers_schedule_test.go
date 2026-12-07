package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	wschedule "github.com/weaveplatform/artifactweave/internal/workers/core/schedule"
)

// scheduleClock is the injected clock of the shared scheduler and the
// workers' schedules (RuntimeOptions.ScheduleClock). It starts in the past:
// the queue's leases run on real time, and a scheduler clock ahead of them
// would see every lease as expired.
type scheduleClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *scheduleClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *scheduleClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// scheduleStart is 08:59:30 UTC on a Monday.
var scheduleStart = time.Date(2026, 3, 2, 8, 59, 30, 0, time.UTC)

// scheduledWorker is a v1 definition of a SCHEDULED_EVENT worker on cron
// that logs its triggerID; failing makes it throw.
func scheduledWorker(t *testing.T, key, cron string, debug, failing bool) *workergen.WorkerCreateRequest {
	t.Helper()
	src := `export default async (context, data) => { console.log("trigger " + data.triggerID); return { message: "ok" }; }`
	if failing {
		src = `export default async () => { throw new Error("boom"); }`
	}
	raw, err := json.Marshal(map[string]any{
		"key": key, "action": "SCHEDULED_EVENT", "enabled": true, "debug": debug, "sourceCode": src,
		"filterCriteria": map[string]any{"schedule": map[string]any{"cron": cron}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var body workergen.WorkerCreateRequest
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return &body
}

// scheduleInstance is one runtime with its scheduler on the shared clock.
type scheduleInstance struct {
	rt    *Runtime
	clock *scheduleClock
}

func openScheduleInstance(t *testing.T, cfg config.Config, clock *scheduleClock) *scheduleInstance {
	t.Helper()
	rt, err := OpenRuntime(context.Background(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{ScheduleClock: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	inst := &scheduleInstance{rt: rt, clock: clock}
	t.Cleanup(func() { inst.close(t) })
	return inst
}

// close stops the runtime once.
func (i *scheduleInstance) close(t *testing.T) {
	t.Helper()
	if i.rt == nil {
		return
	}
	rt := i.rt
	i.rt = nil
	cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := rt.Close(cctx); err != nil {
		t.Error(err)
	}
}

func adminContext(t *testing.T) context.Context {
	return kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
}

// executions returns the worker's recorded executions, oldest first.
func executions(t *testing.T, rt *Runtime, key string) []wmodel.WorkerExecution {
	t.Helper()
	got, _, err := rt.Store.Workers().Executions(t.Context(), port.ExecutionQuery{Worker: key, Page: kernel.Page{Limit: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	for i, j := 0, len(got)-1; i < j; i, j = i+1, j-1 {
		got[i], got[j] = got[j], got[i]
	}
	return got
}

// settle waits until every enabled workers.scheduled position is past the
// clock and no occurrence is queued or running: every occurrence due by
// then has been admitted and handled. It does not depend on how fast that
// happens, only that it ends within the generous bound.
func settle(t *testing.T, rt *Runtime, clock *scheduleClock) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if settled(t, rt, clock.Now()) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("scheduled occurrences did not settle")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func settled(t *testing.T, rt *Runtime, now time.Time) bool {
	t.Helper()
	states, err := rt.Store.Schedules().List(t.Context(), wschedule.Kind)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range states {
		if s.Enabled && !s.Next.IsZero() && !s.Next.After(now) {
			return false
		}
	}
	stats, err := rt.Store.WorkQueue().Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stats {
		if s.Kind == schedule.WorkKind && s.Pending+s.Leased+s.Parked > 0 {
			return false
		}
	}
	return true
}

// TestAccWorkersScheduledOverStores runs scheduled workers (EXE-03) in the
// application over SQLite and PostgreSQL with the real worker-host pool, on
// an injected scheduler clock: "*/1 * * * *" runs once a minute, recorded
// as triggered by the scheduler; a blocked worker's occurrence is skipped
// and counts nothing; a script failure is recorded once and not retried;
// a disabled worker stops; a restart neither repeats an occurrence nor runs
// each missed one; the start-up reconciliation schedules a worker whose
// observer never ran and removes an orphaned reference; deleting a worker
// removes its schedule.
func TestAccWorkersScheduledOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersScheduledOverStores(t, backend) })
	}
}

func testWorkersScheduledOverStores(t *testing.T, backend string) {
	cfg := testConfig(t)
	cfg.Workers.HistoryEnabled = true
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	clock := &scheduleClock{now: scheduleStart}
	inst := openScheduleInstance(t, cfg, clock)
	ctx := adminContext(t)
	api := inst.rt.modules.workers.HTTP()
	if _, err := api.CreateWorker(ctx, workergen.CreateWorkerRequestObject{
		Body: scheduledWorker(t, "tick", "*/1 * * * *", true, false),
	}); err != nil {
		t.Fatal(err)
	}

	// Three minutes, three runs, each triggered by the scheduler with its
	// own triggerID.
	for minute := range 3 {
		clock.Set(scheduleStart.Add(time.Duration(minute)*time.Minute + 30*time.Second))
		settle(t, inst.rt, clock)
	}
	runs := executions(t, inst.rt, "tick")
	seen := map[string]bool{}
	for _, e := range runs {
		var data struct{ TriggerID string }
		if err := json.Unmarshal(e.Payload, &data); err != nil || data.TriggerID == "" || seen[data.TriggerID] ||
			e.TriggeredBy != "scheduler" || e.Trigger != wmodel.TriggerScheduled || e.Status != wmodel.StatusSuccess ||
			!strings.Contains(string(e.Logs), "trigger "+data.TriggerID) {
			t.Fatalf("run %+v (%v)", e, err)
		}
		seen[data.TriggerID] = true
	}
	if len(runs) != 3 {
		t.Fatalf("%d runs in three minutes, want 3", len(runs))
	}

	// Blocked: the 09:03 occurrence is skipped and counts no failure.
	ws := inst.rt.Store.Workers()
	w, err := ws.Get(ctx, "tick")
	if err != nil {
		t.Fatal(err)
	}
	w.BlockedUntil = time.Now().Add(time.Hour)
	if err := ws.Update(ctx, w); err != nil {
		t.Fatal(err)
	}
	clock.Set(scheduleStart.Add(3*time.Minute + 30*time.Second))
	settle(t, inst.rt, clock)
	if got, err := ws.Get(ctx, "tick"); err != nil || got.Failures != 0 || len(executions(t, inst.rt, "tick")) != 3 {
		t.Fatalf("a blocked worker ran or counted: %+v %v", got, err)
	}
	if err := ws.ClearFailures(ctx, "tick"); err != nil {
		t.Fatal(err)
	}

	// A script failure at 09:04 is recorded and counted once, and the
	// occurrence is complete: the queue does not retry it.
	if _, err := api.CreateWorker(ctx, workergen.CreateWorkerRequestObject{
		Body: scheduledWorker(t, "fails", "* * * * *", false, true),
	}); err != nil {
		t.Fatal(err)
	}
	clock.Set(scheduleStart.Add(4*time.Minute + 30*time.Second))
	settle(t, inst.rt, clock)
	failed := executions(t, inst.rt, "fails")
	if len(failed) != 1 || failed[0].ErrorCode != wmodel.CodeScriptError || failed[0].TriggeredBy != "scheduler" {
		t.Fatalf("script failure records %+v", failed)
	}
	if got, err := ws.Get(ctx, "fails"); err != nil || got.Failures != 1 {
		t.Fatalf("script failure counted %+v %v", got, err)
	}

	// Disabled at 09:04:30, it runs no more.
	disabled := false
	if _, err := api.UpdateWorker(ctx, workergen.UpdateWorkerRequestObject{
		Body: &workergen.WorkerUpdateRequest{Key: "fails", Enabled: &disabled},
	}); err != nil {
		t.Fatal(err)
	}
	clock.Set(scheduleStart.Add(5*time.Minute + 30*time.Second))
	settle(t, inst.rt, clock)
	if n, m := len(executions(t, inst.rt, "fails")), len(executions(t, inst.rt, "tick")); n != 1 || m != 5 {
		t.Fatalf("after disabling: fails %d runs, tick %d, want 1 and 5", n, m)
	}

	// A crash after a save's commit leaves a worker without a schedule
	// and a deleted worker's references behind.
	if err := ws.Create(ctx, wmodel.Worker{
		Key: "late", Action: "SCHEDULED_EVENT", Enabled: true, SourceCode: "export default async () => 1;",
		Schedule: &wmodel.Schedule{Cron: "0 10 * * *", Timezone: "UTC"},
	}); err != nil {
		t.Fatal(err)
	}
	scheduler := schedule.Service{Store: inst.rt.Store, Now: clock.Now}
	for _, key := range []string{"gone", "gone/dow"} {
		if _, err := scheduler.Configure(ctx, schedule.Reference{Kind: wschedule.Kind, Key: key}, "0 0 0 * * ?", "", true); err != nil {
			t.Fatal(err)
		}
	}

	// Down from 09:05:30 to 09:15:30: back up, the occurrences already run
	// do not repeat, the ten missed ones run once, and the reconciliation
	// repairs both.
	inst.close(t)
	clock.Set(scheduleStart.Add(15*time.Minute + 30*time.Second))
	inst = openScheduleInstance(t, cfg, clock)
	settle(t, inst.rt, clock)
	runs = executions(t, inst.rt, "tick")
	if len(runs) != 6 {
		t.Fatalf("%d runs after the outage, want 6", len(runs))
	}
	states, err := inst.rt.Store.Schedules().List(ctx, wschedule.Kind)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]schedule.State{}
	for _, s := range states {
		keys[s.Key] = s
	}
	if _, ok := keys["gone"]; ok || len(keys) != 3 || keys["late"].Cron != "0 0 10 * * ?" ||
		!keys["late"].Next.Equal(time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)) || keys["fails"].Enabled {
		t.Fatalf("after reconciliation: %+v", keys)
	}

	// Deleting a worker removes its schedule.
	if _, err := inst.rt.modules.workers.HTTP().DeleteWorker(ctx, workergen.DeleteWorkerRequestObject{WorkerKey: "tick"}); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.rt.Store.Schedules().Get(ctx, schedule.Reference{Kind: wschedule.Kind, Key: "tick"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a deleted worker's schedule: %v", err)
	}
}

// TestAccWorkersScheduledTwoInstances: two instances over one PostgreSQL
// database, both scheduling, run each occurrence once.
func TestAccWorkersScheduledTwoInstances(t *testing.T) {
	dsn := sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	clock := &scheduleClock{now: scheduleStart}
	var instances []*scheduleInstance
	for range 2 {
		cfg := testConfig(t)
		cfg.Workers.HistoryEnabled = true
		cfg.Database.Driver, cfg.Database.DSN = "postgres", dsn
		instances = append(instances, openScheduleInstance(t, cfg, clock))
	}
	ctx := adminContext(t)
	if _, err := instances[0].rt.modules.workers.HTTP().CreateWorker(ctx, workergen.CreateWorkerRequestObject{
		Body: scheduledWorker(t, "tick", "* * * * *", true, false),
	}); err != nil {
		t.Fatal(err)
	}
	const minutes = 5
	for minute := range minutes {
		clock.Set(scheduleStart.Add(time.Duration(minute)*time.Minute + 30*time.Second))
		for _, inst := range instances {
			settle(t, inst.rt, clock)
		}
	}
	runs := executions(t, instances[1].rt, "tick")
	ids := map[string]bool{}
	for _, e := range runs {
		var data struct{ TriggerID string }
		_ = json.Unmarshal(e.Payload, &data)
		ids[data.TriggerID] = true
	}
	if len(runs) != minutes || len(ids) != minutes {
		t.Fatalf("%d runs of %d occurrences over two instances, want %d", len(runs), len(ids), minutes)
	}
}
