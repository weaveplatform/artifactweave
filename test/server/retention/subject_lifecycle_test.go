package retention_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	retapi "github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	retport "github.com/weaveplatform/artifactweave/internal/retention/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// occurrence fires the module's own handler for the build schedule kind, as
// the shared scheduler would, with the policy's current schedule position.
func (f *subjectFixture) occurrence(t *testing.T, key, id string) error {
	t.Helper()
	kind := cleanup.ScheduleKindOf(model.CleanupBuild)
	handler := f.module.ScheduleHandlers()[kind]
	if handler == nil {
		t.Fatal("the build cleanup schedule kind has no handler")
	}
	ref := schedule.Reference{Kind: kind, Key: key}
	revision, fire := "deleted-revision", f.now.Add(time.Hour)
	if state, err := f.db.Schedules().Get(f.ctx, ref); err == nil {
		revision, fire = state.Revision, state.Next
	}
	return handler(f.ctx, schedule.Trigger{Reference: ref, Revision: revision, Fire: fire, ID: id, Fence: func(context.Context) error { return nil }})
}

func (f *subjectFixture) runsOf(t *testing.T, key string) []model.CleanupRun {
	t.Helper()
	runs, _, err := f.db.Cleanup().Runs(f.ctx, retport.RunFilter{PolicyKey: key}, kernel.Page{Limit: 100})
	storekit.Must(t, err)
	return runs
}

func scheduledPolicy(key, project string) model.CleanupPolicy {
	p := subjectPolicy(key, model.CleanupBuild, project)
	p.CronExp = "0 0 2 * * ?"
	return p
}

// TestAccSubjectRunSchedule proves criterion 4 of CLN-01a for a build policy:
// the build kind's handler admits one run per occurrence, and only for the
// enabled revision of a policy its enabling caller may still administer.
func TestAccSubjectRunSchedule(t *testing.T) {
	onEveryStore(t, func(t *testing.T, newStore func(*testing.T) harness.Store) {
		for _, tc := range []struct {
			name   string
			change func(*testing.T, *subjectFixture)
		}{
			{"edited", func(t *testing.T, f *subjectFixture) {
				p := scheduledPolicy("build-policy", "")
				p.Description = "edited"
				storekit.Get[model.CleanupPolicy](t)(f.builds.Update(f.caller, p.Key, p))
			}},
			{"disabled", func(t *testing.T, f *subjectFixture) {
				storekit.Must(t, f.builds.Enable(f.caller, "build-policy", false))
			}},
			{"deleted", func(t *testing.T, f *subjectFixture) { storekit.Must(t, f.builds.Delete(f.caller, "build-policy")) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newSubjectFixture(t, newStore(t))
				storekit.Get[model.CleanupPolicy](t)(f.builds.Create(f.caller, "build-policy", scheduledPolicy("build-policy", "")))
				storekit.Must(t, f.builds.Enable(f.caller, "build-policy", true))
				ref := schedule.Reference{Kind: cleanup.ScheduleKindOf(model.CleanupBuild), Key: "build-policy"}
				before := storekit.Get[schedule.State](t)(f.db.Schedules().Get(f.ctx, ref))
				tc.change(t, f)
				// The occurrence queued before the change still names the old revision.
				err := f.module.ScheduleHandlers()[ref.Kind](f.ctx, schedule.Trigger{
					Reference: ref, Revision: before.Revision, Fire: before.Next, ID: "stale-occurrence", Fence: func(context.Context) error { return nil },
				})
				storekit.Must(t, err)
				if len(f.runsOf(t, "build-policy")) != 0 {
					t.Fatal("a stale occurrence admitted a run")
				}
			})
		}
		t.Run("repeated_occurrence", func(t *testing.T) {
			f := newSubjectFixture(t, newStore(t))
			f.subjects.add(f.subject(model.CleanupBuild, "app-a", "1", 10))
			storekit.Get[model.CleanupPolicy](t)(f.builds.Create(f.caller, "build-policy", scheduledPolicy("build-policy", "")))
			storekit.Must(t, f.builds.Enable(f.caller, "build-policy", true))
			for range 3 {
				storekit.Must(t, f.occurrence(t, "build-policy", "occurrence-1"))
			}
			runs := f.runsOf(t, "build-policy")
			if len(runs) != 1 || runs[0].Manual || runs[0].ItemType != model.CleanupBuild || runs[0].DisplayActor() != "system" {
				t.Fatal("a repeated occurrence did not admit exactly one scheduled build run", len(runs))
			}
			e := storekit.Get[model.CleanupExecution](t)(f.db.Cleanup().ExecutionForOccurrence(f.ctx, "occurrence-1"))
			if e.RunID != runs[0].ID || e.Policy.ItemType != model.CleanupBuild {
				t.Fatal("the occurrence lost its run")
			}
			// The package kind's handler never admits a build policy.
			storekit.Must(t, f.module.ScheduleHandlers()[cleanup.ScheduleKind](f.ctx, schedule.Trigger{
				Reference: schedule.Reference{Kind: cleanup.ScheduleKind, Key: "build-policy"}, Revision: e.Policy.Revision, Fire: f.now, ID: "package-occurrence",
				Fence: func(context.Context) error { return nil },
			}))
			if len(f.runsOf(t, "build-policy")) != 1 {
				t.Fatal("the package handler admitted a build run")
			}
			w, _ := f.lease(t, runs[0], "scheduled-worker")
			storekit.Must(t, f.executor.Execute(f.ctx, w))
			if finished := f.run(t, runs[0]); finished.Status != retapi.RunCompleted || finished.CleanedItems != 1 {
				t.Fatal("the scheduled build run did not remove its subject", finished.Status)
			}
		})
		t.Run("revoked_before_admission", func(t *testing.T) {
			f := newSubjectFixture(t, newStore(t))
			owner, revoke := f.projectAdmin(t)
			storekit.Get[model.CleanupPolicy](t)(f.builds.Create(owner, "build-policy", scheduledPolicy("build-policy", "alpha")))
			storekit.Must(t, f.builds.Enable(owner, "build-policy", true))
			revoke()
			storekit.WantErr(t, f.occurrence(t, "build-policy", "occurrence-1"), kernel.ErrForbidden)
			if len(f.runsOf(t, "build-policy")) != 0 {
				t.Fatal("an occurrence admitted a run for a caller who lost the project")
			}
		})
		t.Run("revoked_after_admission", func(t *testing.T) {
			f := newSubjectFixture(t, newStore(t))
			owner, revoke := f.projectAdmin(t)
			first, second := f.subject(model.CleanupBuild, "app-a", "1", 10), f.subject(model.CleanupBuild, "app-b", "1", 10)
			first.ProjectKey, second.ProjectKey = "alpha", "alpha"
			f.subjects.add(first, second)
			storekit.Get[model.CleanupPolicy](t)(f.builds.Create(owner, "build-policy", scheduledPolicy("build-policy", "alpha")))
			storekit.Must(t, f.builds.Enable(owner, "build-policy", true))
			storekit.Must(t, f.occurrence(t, "build-policy", "occurrence-1"))
			runs := f.runsOf(t, "build-policy")
			if len(runs) != 1 {
				t.Fatal("the occurrence did not admit its run", len(runs))
			}
			_, fence := f.lease(t, runs[0], "revoked-worker")
			f.removing(t, runs[0], fence, 1)
			revoke()
			for range 10 {
				done, err := f.executor.Step(f.ctx, runs[0].ID, fence)
				storekit.Must(t, err)
				if done {
					break
				}
			}
			finished := f.run(t, runs[0])
			p := storekit.Get[model.CleanupProgress](t)(f.db.Cleanup().Progress(f.ctx, runs[0].ID))
			if finished.Status != retapi.RunFailed || p.Reason != "authority_revoked" || finished.CleanedItems != 1 {
				t.Fatal("a revoked caller's run did not fail", finished.Status, p.Reason, finished.CleanedItems)
			}
			if f.subjects.removals(first) != 1 || f.subjects.removals(second) != 0 || !f.subjects.present(second) {
				t.Fatal("a subject was removed after the caller lost the project")
			}
		})
	})
}

// TestAccSubjectRunStopsAndResumes proves criterion 5 of CLN-01a: the package
// run's stop, duration, fencing and retry behaviour hold for a subject run.
func TestAccSubjectRunStopsAndResumes(t *testing.T) {
	onEveryStore(t, func(t *testing.T, newStore func(*testing.T) harness.Store) {
		for _, tc := range []struct {
			name, reason string
			stop         func(*testing.T, *subjectFixture, model.CleanupRun)
		}{
			{"stop", "stop_requested", func(t *testing.T, f *subjectFixture, r model.CleanupRun) {
				storekit.Must(t, f.bundles.Stop(f.caller, r.ID))
			}},
			// Stop all is the package service's; it stops every type's runs.
			{"stop_all", "stop_requested", func(t *testing.T, f *subjectFixture, _ model.CleanupRun) {
				storekit.Must(t, f.policies.StopAll(f.caller))
			}},
			{"duration_limit", "duration_limit", func(_ *testing.T, f *subjectFixture, _ model.CleanupRun) { f.now = f.now.Add(time.Minute) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newSubjectFixture(t, newStore(t))
				subjects := threeSubjects(f)
				f.enabled(t, "bundle-policy", model.CleanupReleaseBundle)
				r, w, fence := f.admit(t, "bundle-policy", model.CleanupReleaseBundle, false)
				f.removing(t, r, fence, 1)
				tc.stop(t, f, r)
				storekit.Must(t, f.executor.Execute(f.ctx, w))
				finished := f.run(t, r)
				p := storekit.Get[model.CleanupProgress](t)(f.db.Cleanup().Progress(f.ctx, r.ID))
				if finished.Status != retapi.RunStopped || p.Reason != tc.reason || finished.CleanedItems != 1 {
					t.Fatal("the subject run did not stop", finished.Status, p.Reason, finished.CleanedItems)
				}
				removedOnce(t, f, subjects[:1], subjects[1:])
				storekit.Same(t, "stopped outcomes", []string{"app-a deleted removed", "app-b pending selected", "app-c pending selected"}, f.outcomes(t, r))
			})
		}
		t.Run("worker_restart", func(t *testing.T) {
			f := newSubjectFixture(t, newStore(t))
			subjects := threeSubjects(f)
			f.enabled(t, "bundle-policy", model.CleanupReleaseBundle)
			r, first, fence := f.admit(t, "bundle-policy", model.CleanupReleaseBundle, false)
			f.removing(t, r, fence, 1)
			// The first worker dies between two removals and its lease is taken over.
			storekit.Must(t, f.db.WorkQueue().Release(f.ctx, first.Kind, first.Key, first.Generation, f.now))
			second, _ := f.lease(t, r, "restarted-worker")
			storekit.WantErr(t, f.executor.Execute(f.ctx, first), kernel.ErrConflict)
			if stale := f.run(t, r); stale.CleanedItems != 1 || stale.Status.Terminal() {
				t.Fatal("the old worker published a removal or an outcome", stale.CleanedItems, stale.Status)
			}
			removedOnce(t, f, subjects[:1], subjects[1:])
			// A new worker holds no state of the old one but the durable progress.
			restarted := f.executor
			storekit.Must(t, restarted.Execute(f.ctx, second))
			if finished := f.run(t, r); finished.Status != retapi.RunCompleted || finished.TotalItems != 3 || finished.CleanedItems != 3 {
				t.Fatal("the restarted worker did not finish the run", finished.Status, finished.CleanedItems)
			}
			removedOnce(t, f, subjects, nil)
		})
		t.Run("retries_exhausted", func(t *testing.T) {
			f := newSubjectFixture(t, newStore(t))
			subjects := threeSubjects(f)
			f.subjects.refuse = func(s model.CleanupSubject) error {
				if s.Name == subjects[1].Name {
					return errSubjectStore
				}
				return nil
			}
			f.enabled(t, "bundle-policy", model.CleanupReleaseBundle)
			r := storekit.Get[model.CleanupRun](t)(f.bundles.ManualRun(f.caller, "bundle-policy", false))
			queue := storekit.Get[*work.Queue](
				t,
			)(
				work.New(f.db, work.Options{MaxAttempts: 2, Lease: time.Hour, Now: func() time.Time { return f.now }, Backoff: func(int) time.Duration { return 0 }}),
			)
			storekit.Must(t, queue.Handle(cleanup.WorkKind, f.executor.Execute))
			for attempt := range 2 {
				n, err := queue.RunDue(f.ctx, cleanup.WorkKind)
				storekit.Must(t, err)
				if n != 1 {
					t.Fatal("the queue did not run the admitted subject run", attempt, n)
				}
			}
			finished := f.run(t, r)
			if finished.Status != retapi.RunFailed || finished.TotalItems != 3 || finished.CleanedItems != 1 {
				t.Fatal("exhausted retries did not fail the run", finished.Status, finished.TotalItems, finished.CleanedItems)
			}
			_, err := f.db.WorkQueue().Get(f.ctx, cleanup.WorkKind, strconv.FormatInt(r.ID, 10))
			storekit.WantErr(t, err, kernel.ErrNotFound)
			storekit.Same(t, "exhausted outcomes", []string{"app-a deleted removed", "app-b failed work_retries_exhausted", "app-c skipped run_failed"}, f.outcomes(t, r))
			removedOnce(t, f, subjects[:1], subjects[1:])
			p := subjectPolicy("bundle-policy", model.CleanupReleaseBundle, "")
			p.Description = "after the failed run"
			storekit.Get[model.CleanupPolicy](t)(f.bundles.Update(f.caller, p.Key, p))
			storekit.Must(t, f.bundles.Delete(f.caller, p.Key))
		})
	})
}

func threeSubjects(f *subjectFixture) []model.CleanupSubject {
	subjects := []model.CleanupSubject{
		f.subject(model.CleanupReleaseBundle, "app-a", "1", 10),
		f.subject(model.CleanupReleaseBundle, "app-b", "1", 20),
		f.subject(model.CleanupReleaseBundle, "app-c", "1", 30),
	}
	f.subjects.add(subjects...)
	return subjects
}

// removedOnce checks that each removed subject was removed exactly once and
// each kept one is still stored.
func removedOnce(t *testing.T, f *subjectFixture, removed, kept []model.CleanupSubject) {
	t.Helper()
	for _, s := range removed {
		if f.subjects.removals(s) != 1 || f.subjects.present(s) {
			t.Fatal("a subject was not removed exactly once", s.Name, f.subjects.removals(s))
		}
	}
	for _, s := range kept {
		if f.subjects.removals(s) != 0 || !f.subjects.present(s) {
			t.Fatal("a subject was removed after the run stopped", s.Name)
		}
	}
}
