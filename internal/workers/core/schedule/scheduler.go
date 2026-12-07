package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	pschedule "github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// Kind is the platform scheduler's owner kind of a worker's schedule.
const Kind = "workers.scheduled"

// DowSuffix ends the key of a worker's day-of-week variant. A worker key
// never holds a slash, so it cannot collide with another worker's key.
const DowSuffix = "/dow"

// scheduledAction is the action whose workers run on their cron.
const scheduledAction = "SCHEDULED_EVENT"

// References returns the platform scheduler's references of the worker
// key: the single or day-of-month variant's, and the day-of-week
// variant's.
func References(key string) (primary, dow pschedule.Reference) {
	return pschedule.Reference{Kind: Kind, Key: key}, pschedule.Reference{Kind: Kind, Key: key + DowSuffix}
}

// Store is the workers store with the platform's schedule positions and
// work queue, in one unit of work.
type Store interface {
	port.Store
	Schedules() pschedule.Store
	WorkQueue() work.WorkQueue
}

// Runner runs a worker: execute.Engine.
type Runner interface {
	Run(ctx context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage,
		opts execute.RunOptions) (model.Outcome, error)
}

// Scheduler keeps each SCHEDULED_EVENT worker's schedule in the platform
// scheduler and runs the worker at each occurrence (EXE-03).
type Scheduler struct {
	Store  Store
	Engine Runner
	// Now is the scheduling clock, shared with the platform scheduler so
	// that a test moves both; time.Now when nil.
	Now func() time.Time
	// Log is artifactweave.workers; nil discards.
	Log *slog.Logger
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Scheduler) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

// scheduled reports whether w runs on a cron: a SCHEDULED_EVENT worker,
// alias included, with filterCriteria.schedule.
func scheduled(w *model.Worker) bool {
	if w == nil || w.Schedule == nil {
		return false
	}
	name, ok := catalogue.Canonical(string(w.Action))
	return ok && name == scheduledAction
}

// Observe is a definitions.Observer. A change that leaves no scheduled
// worker on either side cannot move a schedule and costs nothing; any other
// is synced from the worker's row, not from before and after: two edits
// whose observers run out of order would otherwise leave the older one's
// settings. A failure is logged; the next start's Reconcile repairs it.
func (s *Scheduler) Observe(ctx context.Context, before, after *model.Worker) {
	if !scheduled(before) && !scheduled(after) {
		return
	}
	key := ""
	if after != nil {
		key = after.Key
	} else {
		key = before.Key
	}
	// The change has committed: a client that disconnects now must not
	// leave its schedule behind.
	if err := s.Sync(context.WithoutCancel(ctx), key); err != nil {
		s.log().WarnContext(ctx, "worker schedule not updated; the next start reconciles it",
			"worker", key, "error", err)
	}
}

// Sync brings the worker key's schedule references in line with its row,
// read under the row lock that definition writes wait for: one per variant
// with the worker's enabled flag, and none for a missing worker or one
// that is not scheduled. Configure keeps an unchanged variant's position,
// so a sync without a change moves nothing.
func (s *Scheduler) Sync(ctx context.Context, key string) error {
	scheduler := pschedule.Service{Store: s.Store, Now: s.Now}
	primary, second := References(key)
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		w, err := s.Store.Workers().Lock(ctx, key)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("lock worker %q: %w", key, err)
		}
		var variants []Variant
		var zone string
		if err == nil && scheduled(&w) {
			if variants, zone, err = ToQuartz(w.Schedule.Cron, w.Schedule.Timezone); err != nil {
				return err
			}
		}
		for _, ref := range []pschedule.Reference{primary, second} {
			i := slices.IndexFunc(variants, func(v Variant) bool { return v.DayOfWeek == (ref == second) })
			if i >= 0 && fires(variants[i].Expression, zone, s.now()) {
				if _, err := scheduler.Configure(ctx, ref, variants[i].Expression, zone, w.Enabled); err != nil {
					return fmt.Errorf("schedule %s: %w", ref.Key, err)
				}
				continue
			}
			if err := s.Store.Schedules().Delete(ctx, ref); err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return fmt.Errorf("remove schedule %s: %w", ref.Key, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sync worker schedule: %w", err)
	}
	return nil
}

// fires reports whether a variant has a fire after now. One that never
// does, such as February 30th, is saved as robfig accepts it and simply
// gets no reference: Configure would refuse to enable it, and that
// refusal inside Sync's transaction would roll back the other variant too.
func fires(expression, zone string, now time.Time) bool {
	e, err := pschedule.Parse(expression, zone)
	if err != nil {
		return true // Configure reports it.
	}
	_, err = e.Next(now)
	return !errors.Is(err, pschedule.ErrNoFuture)
}

// Reconcile syncs every scheduled worker and every worker a workers.scheduled
// reference names, so a crash between a definition's commit and its
// observer leaves nothing stale after a restart: the missing schedule is
// configured and the orphaned reference deleted. internal/app runs it once
// at start-up, before the scheduler dispatches.
func (s *Scheduler) Reconcile(ctx context.Context) error {
	all, err := s.Store.Workers().List(ctx, port.WorkerFilter{})
	if err != nil {
		return fmt.Errorf("reconcile worker schedules: %w", err)
	}
	keys := map[string]bool{}
	for _, w := range all {
		if scheduled(&w) {
			keys[w.Key] = true
		}
	}
	refs, err := s.Store.Schedules().List(ctx, Kind)
	if err != nil {
		return fmt.Errorf("reconcile worker schedules: %w", err)
	}
	for _, ref := range refs {
		keys[strings.TrimSuffix(ref.Key, DowSuffix)] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if err := s.Sync(ctx, key); err != nil {
			return fmt.Errorf("reconcile worker %q: %w", key, err)
		}
	}
	return nil
}

// Plan is a worker's schedule as parsed Quartz expressions, the single or
// day-of-month variant first.
type Plan struct {
	variants []pschedule.Expression
}

// NewPlan parses the worker schedule's variants.
func NewPlan(sch model.Schedule) (Plan, error) {
	variants, zone, err := ToQuartz(sch.Cron, sch.Timezone)
	if err != nil {
		return Plan{}, err
	}
	var p Plan
	for _, v := range variants {
		e, err := pschedule.Parse(v.Expression, zone)
		if err != nil {
			return Plan{}, fmt.Errorf("worker schedule variant %q: %w", v.Expression, err)
		}
		p.variants = append(p.variants, e)
	}
	return p, nil
}

// Next is the schedule's first fire after t, over every variant; zero when
// none fires again.
func (p Plan) Next(after time.Time) time.Time {
	var next time.Time
	for _, e := range p.variants {
		if n, err := e.Next(after); err == nil && (next.IsZero() || n.Before(next)) {
			next = n
		}
	}
	return next
}

// Overlaps reports whether the first variant also fires at fire, a fire
// of the day-of-week variant: the minute runs once, under the first
// variant, as robfig runs a minute both day fields select once.
func (p Plan) Overlaps(fire time.Time) bool {
	n, err := p.variants[0].Next(fire.Add(-time.Second))
	return err == nil && n.Equal(fire)
}

// payload is the SCHEDULED_EVENT data a run receives [I]: the occurrence's
// identity, stable across the queue's retries.
type payload struct {
	TriggerID string `json:"triggerID"` //nolint:tagliatelle // the catalogue's SCHEDULED_EVENT field
}

// Handle is the platform scheduler's handler for Kind. It runs outside the
// admission transaction, and the worker run holds none (baseline rule 13).
// It returns nil, skipping the occurrence, for a worker that is gone, no
// longer scheduled, disabled or blocked, for a day-of-week fire the first
// variant also has, and for a missed occurrence: one whose next occurrence
// is already due, so that an instance back from downtime runs the worker
// once, not once per missed fire [I]. A run's success and its script
// failure return nil too; only an error the engine marks ErrRetry, or an
// ended context, goes back to the queue for its retry.
func (s *Scheduler) Handle(ctx context.Context, trigger pschedule.Trigger) error {
	key, dow := strings.CutSuffix(trigger.Reference.Key, DowSuffix)
	w, err := s.Store.Workers().Get(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read scheduled worker %q: %w", key, err)
	}
	if !scheduled(&w) {
		return nil
	}
	plan, err := NewPlan(*w.Schedule)
	if err != nil {
		// A saved schedule always translates (TestUnitCronToQuartzGrammar);
		// one that does not cannot start to on a retry.
		return fmt.Errorf("worker %q: %w: %w", key, err, work.ErrPermanent)
	}
	if dow && plan.Overlaps(trigger.Fire) {
		return nil
	}
	if next := plan.Next(trigger.Fire); !next.IsZero() && !next.After(s.now()) {
		s.log().InfoContext(ctx, "missed worker schedule occurrence skipped", "worker", key,
			"fire", trigger.Fire.UTC().Format(time.RFC3339), "next", next.UTC().Format(time.RFC3339))
		return nil
	}
	data, err := json.Marshal(payload{TriggerID: trigger.ID})
	if err != nil {
		return fmt.Errorf("scheduled worker %q payload: %w", key, err)
	}
	_, err = s.Engine.Run(ctx, w, model.TriggerScheduled, data, execute.RunOptions{TriggeredBy: execute.SchedulerPrincipal})
	switch {
	case err == nil, errors.Is(err, execute.ErrNotRunnable):
		return nil
	case errors.Is(err, execute.ErrBlocked):
		s.log().InfoContext(ctx, "blocked worker's schedule occurrence skipped", "worker", key, "error", err)
		return nil
	}
	return fmt.Errorf("run scheduled worker %q: %w", key, err)
}
