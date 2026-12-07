package workers

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	wschedule "github.com/weaveplatform/artifactweave/internal/workers/core/schedule"
)

// TestUnitModuleSchedules: with a sandbox, the module hands the platform
// scheduler its handler of scheduled workers, keeps a saved worker's
// schedule on the module's clock and reconciles one saved past its
// observer; without one it schedules nothing.
func TestUnitModuleSchedules(t *testing.T) {
	db := inmem.New()
	now := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	m, err := New(Deps{Store: db, Compiler: compiler, Sandbox: &recordingSandbox{}, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if h := m.ScheduleHandlers(); len(h) != 1 || h[wschedule.Kind] == nil {
		t.Fatalf("handlers %v", h)
	}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	var body workergen.WorkerCreateRequest
	if err := json.Unmarshal([]byte(`{"key":"w","action":"SCHEDULED_EVENT","enabled":true,`+
		`"sourceCode":"export default async () => ({ message: 'ok' });",`+
		`"filterCriteria":{"schedule":{"cron":"0 9 * * *"}}}`), &body); err != nil {
		t.Fatal(err)
	}
	if _, err := m.HTTP().CreateWorker(ctx, workergen.CreateWorkerRequestObject{Body: &body}); err != nil {
		t.Fatal(err)
	}
	ref, _ := wschedule.References("w")
	if s, err := db.Schedules().Get(ctx, ref); err != nil || !s.Next.Equal(now.Add(time.Hour)) {
		t.Fatalf("schedule %+v %v", s, err)
	}
	if err := db.Workers().Create(ctx, wmodel.Worker{
		Key: "late", Action: "SCHEDULED_EVENT", Enabled: true, Schedule: &wmodel.Schedule{Cron: "0 9 * * *", Timezone: "UTC"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.ReconcileSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	late, _ := wschedule.References("late")
	if _, err := db.Schedules().Get(ctx, late); err != nil {
		t.Fatalf("not reconciled: %v", err)
	}
	failing, err := New(Deps{Store: failingStore{db}, Compiler: compiler, Sandbox: &recordingSandbox{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := failing.ReconcileSchedules(ctx); !errors.Is(err, errDown) {
		t.Fatalf("ReconcileSchedules over a failing store = %v", err)
	}

	bare, err := New(Deps{Store: db, Compiler: compiler})
	if err != nil {
		t.Fatal(err)
	}
	if len(bare.ScheduleHandlers()) != 0 || bare.ReconcileSchedules(ctx) != nil {
		t.Fatal("a module without a sandbox schedules")
	}
}
