package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	pschedule "github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// clock is the injected scheduling clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// run is one call of the fake engine.
type run struct {
	key     string
	trigger model.WorkerTrigger
	payload string
	by      string
	at      time.Time
}

// runner records each run at the clock's time and answers err.
type runner struct {
	mu    sync.Mutex
	clock *clock
	runs  []run
	err   error
}

func (r *runner) Run(_ context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage,
	opts execute.RunOptions,
) (model.Outcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, run{key: w.Key, trigger: t, payload: string(payload), by: opts.TriggeredBy, at: r.clock.Now()})
	return model.Outcome{}, r.err
}

func (r *runner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.runs)
}

// compiler compiles every source.
type compiler struct{}

func (compiler) Compile(_ context.Context, source string) (model.Program, error) {
	return model.Program{Hash: "h", JS: []byte(source)}, nil
}

type fixture struct {
	db     *inmem.Store
	clock  *clock
	runner *runner
	sched  *Scheduler
	defs   *definitions.Service
	ctx    context.Context
}

func newFixture(t *testing.T, at time.Time) *fixture {
	t.Helper()
	db := inmem.New()
	c := &clock{now: at}
	r := &runner{clock: c}
	f := &fixture{
		db: db, clock: c, runner: r,
		sched: &Scheduler{Store: db, Engine: r, Now: c.Now},
		defs:  definitions.New(definitions.Deps{Store: db, Compiler: compiler{}}),
		ctx:   kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true}),
	}
	f.defs.Observe(f.sched.Observe)
	return f
}

func ptr[T any](v T) *T { return &v }

// save is a v1 save of a SCHEDULED_EVENT worker with cron in zone.
func save(key, cron, zone string, enabled bool) definitions.Save {
	return definitions.Save{
		Key: key, Action: ptr(scheduledAction), Enabled: ptr(enabled), SourceCode: ptr("export default async () => 1;"),
		Filter: &definitions.Filter{Schedule: &model.Schedule{Cron: cron, Timezone: zone}},
	}
}

// state reads a reference's schedule row; found is false when there is none.
func (f *fixture) state(t *testing.T, ref pschedule.Reference) (pschedule.State, bool) {
	t.Helper()
	s, err := f.db.Schedules().Get(t.Context(), ref)
	if errors.Is(err, kernel.ErrNotFound) {
		return s, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return s, true
}

// TestUnitScheduleObserver: create, an unchanged save, disable, enable,
// a one-to-two variant edit and back, an action change both ways, and
// delete leave the schedule rows each should.
func TestUnitScheduleObserver(t *testing.T) {
	start := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC) // a Monday, 09:00 in Paris
	f := newFixture(t, start)
	primary, dow := References("w")
	paris, _ := time.LoadLocation("Europe/Paris")

	// A worker on another action has no schedule.
	if err := f.defs.Create(f.ctx, definitions.Save{
		Key: "g", Action: ptr("GENERIC_EVENT"), Enabled: ptr(true), SourceCode: ptr("export default async () => 1;"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.state(t, pschedule.Reference{Kind: Kind, Key: "g"}); ok {
		t.Fatal("a GENERIC_EVENT worker has a schedule")
	}

	if err := f.defs.Create(f.ctx, save("w", "0 9 * * 1-5", "Europe/Paris", true)); err != nil {
		t.Fatal(err)
	}
	created, ok := f.state(t, primary)
	if !ok || created.Cron != "0 0 9 ? * 2-6" || created.Zone != "Europe/Paris" || !created.Enabled ||
		!created.Next.Equal(time.Date(2026, 3, 3, 9, 0, 0, 0, paris)) {
		t.Fatalf("created %+v", created)
	}
	if _, ok := f.state(t, dow); ok {
		t.Fatal("a single-variant schedule has a day-of-week reference")
	}

	// An unchanged save keeps the position.
	f.clock.Set(start.Add(time.Hour))
	if err := f.defs.Update(f.ctx, save("w", "0 9 * * 1-5", "Europe/Paris", true)); err != nil {
		t.Fatal(err)
	}
	if again, _ := f.state(t, primary); again != created {
		t.Fatalf("an unchanged save moved the schedule: %+v", again)
	}

	// Disabled, then enabled three days on: from then, without catching up.
	if err := f.defs.Update(f.ctx, definitions.Save{Key: "w", Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if off, _ := f.state(t, primary); off.Enabled || !off.Next.IsZero() {
		t.Fatalf("disabled %+v", off)
	}
	f.clock.Set(start.Add(72*time.Hour + time.Minute)) // Thursday, 09:01 in Paris
	if err := f.defs.Update(f.ctx, definitions.Save{Key: "w", Enabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	on, _ := f.state(t, primary)
	if !on.Enabled || on.Revision == created.Revision || !on.Next.Equal(time.Date(2026, 3, 6, 9, 0, 0, 0, paris)) {
		t.Fatalf("enabled %+v", on)
	}

	// Either day: two variants; back to one removes the second.
	if err := f.defs.Update(f.ctx, save("w", "0 0 1 * 1", "UTC", true)); err != nil {
		t.Fatal(err)
	}
	one, _ := f.state(t, primary)
	two, ok := f.state(t, dow)
	if one.Cron != "0 0 0 1 * ?" || !ok || two.Cron != "0 0 0 ? * 2" || !two.Enabled || two.Zone != "UTC" {
		t.Fatalf("two variants %+v %+v", one, two)
	}
	if err := f.defs.Update(f.ctx, definitions.Save{Key: "w", Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if two, _ := f.state(t, dow); two.Enabled {
		t.Fatalf("disabling left the day-of-week variant enabled: %+v", two)
	}
	if err := f.defs.Update(f.ctx, save("w", "0 9 * * *", "UTC", true)); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.state(t, dow); ok {
		t.Fatal("the day-of-week reference outlived its variant")
	}

	// To GENERIC_EVENT and back.
	if err := f.defs.Update(f.ctx, definitions.Save{Key: "w", Action: ptr("GENERIC_EVENT"), Filter: &definitions.Filter{}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.state(t, primary); ok {
		t.Fatal("a GENERIC_EVENT worker kept its schedule")
	}
	if err := f.defs.Update(f.ctx, save("w", "0 0 1 * 1", "UTC", true)); err != nil {
		t.Fatal(err)
	}
	_, ok1 := f.state(t, primary)
	_, ok2 := f.state(t, dow)
	if !ok1 || !ok2 {
		t.Fatal("a change to SCHEDULED_EVENT made no schedule")
	}

	// Deleting the worker removes both.
	if err := f.defs.Delete(f.ctx, "w", ""); err != nil {
		t.Fatal(err)
	}
	_, ok1 = f.state(t, primary)
	_, ok2 = f.state(t, dow)
	if ok1 || ok2 {
		t.Fatal("a deleted worker kept its schedule")
	}
}

// TestUnitScheduleNeverFires: a variant without a future fire, as
// February 30th is, gets no reference, and the other variant still does.
func TestUnitScheduleNeverFires(t *testing.T) {
	f := newFixture(t, time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC))
	if err := f.defs.Create(f.ctx, save("w", "0 0 30 2 0", "UTC", true)); err != nil {
		t.Fatal(err)
	}
	primary, dow := References("w")
	if _, ok := f.state(t, primary); ok {
		t.Fatal("February 30th has a schedule")
	}
	if s, ok := f.state(t, dow); !ok || s.Cron != "0 0 0 ? 2 1" {
		t.Fatalf("Sundays in February: %+v", s)
	}
}

// TestUnitScheduleReconcile: a worker saved while its observer could not
// run is scheduled, and orphaned references are removed; a second pass
// moves nothing.
func TestUnitScheduleReconcile(t *testing.T) {
	f := newFixture(t, time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC))
	ctx := t.Context()
	// Saved straight to the store: the observer never ran.
	if err := f.db.Workers().Create(ctx, model.Worker{
		Key: "w", Action: scheduledAction, Enabled: true, Schedule: &model.Schedule{Cron: "0 0 1 * 1", Timezone: "UTC"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Workers().Create(ctx, model.Worker{Key: "g", Action: "GENERIC_EVENT", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	scheduler := pschedule.Service{Store: f.db, Now: f.clock.Now}
	for _, key := range []string{"gone", "gone/dow", "g"} {
		if _, err := scheduler.Configure(ctx, pschedule.Reference{Kind: Kind, Key: key}, "0 * * * * ?", "", true); err != nil {
			t.Fatal(err)
		}
	}
	other := pschedule.Reference{Kind: "cleanup", Key: "gone"}
	if _, err := scheduler.Configure(ctx, other, "0 * * * * ?", "", true); err != nil {
		t.Fatal(err)
	}
	if err := f.sched.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	refs, err := f.db.Schedules().List(ctx, Kind)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, r := range refs {
		keys = append(keys, r.Key)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"w", "w/dow"}) {
		t.Fatalf("after reconciliation: %v", keys)
	}
	if _, ok := f.state(t, other); !ok {
		t.Fatal("reconciliation removed another owner's schedule")
	}
	f.clock.Set(f.clock.Now().Add(time.Hour))
	if err := f.sched.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	again, err := f.db.Schedules().List(ctx, Kind)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(again, func(a, b pschedule.State) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(refs, func(a, b pschedule.State) int { return strings.Compare(a.Key, b.Key) })
	if !slices.Equal(again, refs) {
		t.Fatalf("a second reconciliation moved %v to %v", refs, again)
	}
}

// faultStore fails one call of each kind it is given.
type faultStore struct {
	*inmem.Store
	list, lock, schedules error
}

func (s faultStore) Workers() port.WorkerStore { return faultWorkers{s.Store.Workers(), s} }

func (s faultStore) Schedules() pschedule.Store { return faultSchedules{s.Store.Schedules(), s} }

type faultWorkers struct {
	port.WorkerStore
	s faultStore
}

func (w faultWorkers) List(ctx context.Context, f port.WorkerFilter) ([]model.Worker, error) {
	if w.s.list != nil {
		return nil, w.s.list
	}
	return w.WorkerStore.List(ctx, f) //nolint:wrapcheck // a test double
}

func (w faultWorkers) Lock(ctx context.Context, key string) (model.Worker, error) {
	if w.s.lock != nil {
		return model.Worker{}, w.s.lock
	}
	return w.WorkerStore.Lock(ctx, key) //nolint:wrapcheck // a test double
}

func (w faultWorkers) Get(ctx context.Context, key string) (model.Worker, error) {
	if w.s.lock != nil {
		return model.Worker{}, w.s.lock
	}
	return w.WorkerStore.Get(ctx, key) //nolint:wrapcheck // a test double
}

type faultSchedules struct {
	pschedule.Store
	s faultStore
}

func (f faultSchedules) List(ctx context.Context, kind string) ([]pschedule.State, error) {
	if f.s.schedules != nil {
		return nil, f.s.schedules
	}
	return f.Store.List(ctx, kind) //nolint:wrapcheck // a test double
}

func (f faultSchedules) Delete(ctx context.Context, ref pschedule.Reference) error {
	if f.s.schedules != nil {
		return f.s.schedules
	}
	return f.Store.Delete(ctx, ref) //nolint:wrapcheck // a test double
}

func (f faultSchedules) Put(ctx context.Context, state pschedule.State) error {
	if f.s.schedules != nil {
		return f.s.schedules
	}
	return f.Store.Put(ctx, state) //nolint:wrapcheck // a test double
}

var errDown = errors.New("store down")

// TestUnitScheduleStoreFailures: a failing store fails Sync, Reconcile
// and Handle, the last for the queue's retry, and the observer logs it.
func TestUnitScheduleStoreFailures(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	if err := db.Workers().Create(ctx, model.Worker{
		Key: "w", Action: scheduledAction, Enabled: true, Schedule: &model.Schedule{Cron: "* * * * *", Timezone: "UTC"},
	}); err != nil {
		t.Fatal(err)
	}
	c := &clock{now: time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name  string
		store faultStore
	}{
		{"list workers", faultStore{Store: db, list: errDown}},
		{"lock", faultStore{Store: db, lock: errDown}},
		{"schedules", faultStore{Store: db, schedules: errDown}},
	} {
		s := &Scheduler{Store: tc.store, Engine: &runner{clock: c}, Now: c.Now}
		if err := s.Reconcile(ctx); !errors.Is(err, errDown) {
			t.Errorf("%s: Reconcile = %v", tc.name, err)
		}
		if tc.name == "list workers" {
			continue
		}
		if err := s.Sync(ctx, "w"); !errors.Is(err, errDown) {
			t.Errorf("%s: Sync = %v", tc.name, err)
		}
		// The observer only logs.
		w := model.Worker{Key: "w", Action: scheduledAction, Schedule: &model.Schedule{Cron: "* * * * *"}}
		s.Observe(ctx, nil, &w)
		s.Observe(ctx, &w, nil)
	}
	s := &Scheduler{Store: faultStore{Store: db, lock: errDown}, Engine: &runner{clock: c}, Now: c.Now}
	primary, _ := References("w")
	if err := s.Handle(ctx, pschedule.Trigger{Reference: primary, Fire: c.Now()}); !errors.Is(err, errDown) {
		t.Fatalf("Handle over a failing store = %v", err)
	}
	// A schedule that no longer translates cannot start to on a retry.
	if err := db.Workers().Create(ctx, model.Worker{
		Key: "bad", Action: scheduledAction, Enabled: true, Schedule: &model.Schedule{Cron: "bad", Timezone: "UTC"},
	}); err != nil {
		t.Fatal(err)
	}
	s.Store = db
	bad, _ := References("bad")
	if err := s.Handle(ctx, pschedule.Trigger{Reference: bad, Fire: c.Now()}); !errors.Is(err, work.ErrPermanent) {
		t.Fatalf("Handle of an invalid schedule = %v", err)
	}
	if err := s.Sync(ctx, "bad"); !errors.Is(err, model.ErrInvalidWorker) {
		t.Fatalf("Sync of an invalid schedule = %v", err)
	}
}

// TestUnitScheduleHandle: an occurrence runs the worker once, triggered by
// the scheduler with its triggerID; a missing, unscheduled, disabled or
// blocked worker and a missed occurrence are skipped; only ErrRetry goes
// back to the queue.
func TestUnitScheduleHandle(t *testing.T) {
	fire := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	f := newFixture(t, fire.Add(2*time.Second))
	ctx := t.Context()
	if err := f.db.Workers().Create(ctx, model.Worker{
		Key: "w", Action: scheduledAction, Enabled: true, Schedule: &model.Schedule{Cron: "* * * * *", Timezone: "UTC"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Workers().Create(ctx, model.Worker{Key: "g", Action: "GENERIC_EVENT", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	ref, _ := References("w")
	trigger := pschedule.Trigger{Reference: ref, Fire: fire, ID: "occurrence-1"}
	if err := f.sched.Handle(ctx, trigger); err != nil {
		t.Fatal(err)
	}
	want := run{
		key: "w", trigger: model.TriggerScheduled, payload: `{"triggerID":"occurrence-1"}`,
		by: execute.SchedulerPrincipal, at: fire.Add(2 * time.Second),
	}
	if len(f.runner.runs) != 1 || f.runner.runs[0] != want {
		t.Fatalf("runs %+v", f.runner.runs)
	}
	for _, key := range []string{"missing", "g"} {
		if err := f.sched.Handle(ctx, pschedule.Trigger{Reference: pschedule.Reference{Kind: Kind, Key: key}, Fire: fire}); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	// The next occurrence, 09:01, is already due at 09:01: this one is
	// skipped, so downtime costs one run, not one per missed minute.
	f.clock.Set(fire.Add(time.Minute))
	if err := f.sched.Handle(ctx, trigger); err != nil {
		t.Fatal(err)
	}
	if f.runner.count() != 1 {
		t.Fatalf("a missed occurrence ran: %+v", f.runner.runs)
	}
	f.clock.Set(fire.Add(30 * time.Second))
	for _, tc := range []struct {
		err   error
		retry bool
	}{
		{fmt.Errorf("w: %w", execute.ErrNotRunnable), false},
		{fmt.Errorf("w: %w", execute.ErrBlocked), false},
		{fmt.Errorf("%w: store", execute.ErrRetry), true},
		{context.Canceled, true},
	} {
		f.runner.err = tc.err
		err := f.sched.Handle(ctx, trigger)
		if (err != nil) != tc.retry || tc.retry && !errors.Is(err, tc.err) {
			t.Errorf("engine %v: Handle = %v", tc.err, err)
		}
	}
}

// TestUnitScheduleParisWeekdays: "0 9 * * 1-5" in Europe/Paris fires at
// 09:00 Paris time Monday to Friday, never at the weekend, across the
// March 2026 change to summer time, driven by the platform scheduler on
// the injected clock.
func TestUnitScheduleParisWeekdays(t *testing.T) {
	start := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC) // Friday
	f := newFixture(t, start)
	if err := f.defs.Create(f.ctx, save("w", "0 9 * * 1-5", "Europe/Paris", true)); err != nil {
		t.Fatal(err)
	}
	var got []time.Time
	for _, at := range tick(t, f, start.Add(14*24*time.Hour)) {
		got = append(got, at.UTC())
	}
	var want []time.Time
	for _, d := range []int{23, 24, 25, 26, 27} {
		want = append(want, time.Date(2026, 3, d, 8, 0, 0, 0, time.UTC)) // UTC+1
	}
	for _, d := range []int{30, 31, 32, 33, 34} { // to Friday April 3rd
		want = append(want, time.Date(2026, 3, d, 7, 0, 0, 0, time.UTC)) // UTC+2 from March 29th
	}
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("runs %v, want %v", got, want)
	}
}

// TestUnitScheduleEitherDay: "0 0 1 * 1" runs on every 1st and every
// Monday, once when the 1st is a Monday, as robfig does over a year, with
// both references driven by the platform scheduler and each occurrence
// handled as the queue would hand it over.
func TestUnitScheduleEitherDay(t *testing.T) {
	start := time.Date(2025, 12, 31, 23, 59, 0, 0, time.UTC)
	f := newFixture(t, start)
	if err := f.defs.Create(f.ctx, save("w", "0 0 1 * 1", "UTC", true)); err != nil {
		t.Fatal(err)
	}
	got := tick(t, f, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC))
	want := robfigFires(t, "0 0 1 * 1", "UTC", start, 63)
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("runs %v, robfig %v", got, want)
	}
}

// tick moves the clock to each due fire until end, lets the platform
// scheduler admit it and hands every occurrence it advanced to Handle, as
// the queue would, at its fire time; it returns the runs' times.
func tick(t *testing.T, f *fixture, end time.Time) []time.Time {
	t.Helper()
	ctx := t.Context()
	scheduler := pschedule.Service{Store: f.db, Now: f.clock.Now}
	primary, dow := References("w")
	for {
		var next time.Time
		before := map[pschedule.Reference]pschedule.State{}
		for _, ref := range []pschedule.Reference{primary, dow} {
			if s, ok := f.state(t, ref); ok {
				before[ref] = s
				if next.IsZero() || s.Next.Before(next) {
					next = s.Next
				}
			}
		}
		if next.IsZero() || next.After(end) {
			break
		}
		f.clock.Set(next)
		if _, err := scheduler.Tick(ctx, 10); err != nil {
			t.Fatal(err)
		}
		for ref, s := range before {
			if after, _ := f.state(t, ref); !after.Next.Equal(s.Next) {
				if err := f.sched.Handle(ctx, pschedule.Trigger{Reference: ref, Revision: s.Revision, Fire: s.Next}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	var at []time.Time
	for _, r := range f.runner.runs {
		at = append(at, r.at)
	}
	return at
}
