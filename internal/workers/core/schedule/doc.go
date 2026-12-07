// Package schedule runs SCHEDULED_EVENT workers on their cron schedule,
// through the platform scheduler (internal/platform/schedule).
//
// # Role
//
// workers module, core layer. The module registers Scheduler.Observe with
// the definitions service, runs Scheduler.Reconcile at start-up and hands
// Scheduler.Handle to internal/app as the platform scheduler's handler for
// Kind. Runs go through the engine (core/execute).
//
// # Inputs
//
//   - A worker's filterCriteria.schedule: a five-field cron in the pinned
//     client's dialect (model.ParseCron) and an IANA timezone.
//   - The workers store with the platform's schedule positions and work
//     queue, the engine, and a clock.
//   - The platform scheduler's Trigger for each occurrence.
//
// # Outputs
//
//   - ToQuartz: one or two Quartz expressions whose fires together are the
//     cron's, and the timezone.
//   - Schedule references Kind/<workerKey> and, for a second variant,
//     Kind/<workerKey>DowSuffix, configured with the worker's enabled flag.
//   - One engine run per occurrence, triggered by "scheduler" with the
//     payload {"triggerID": <Trigger.ID>} [I].
//
// # Invariants
//
//   - The translation is exact. Day of week shifts from cron's Sunday 0 to
//     Quartz's Sunday 1. robfig/cron v3, which the pinned client validates
//     with, ANDs the day fields when either is * or ? (stepped by 1 at
//     most) and ORs them otherwise; Quartz has only the AND, so an OR is
//     split into a day-of-month and a day-of-week variant, and the latter
//     skips a minute the former also fires (Plan.Overlaps).
//   - The schedule follows the worker's row, read under its row lock after
//     each committed change, never the change's own before and after.
//     Configure keeps an unchanged variant's position; an edit or a
//     re-enable starts from now without catching up; a delete or an action
//     change removes both references.
//   - Reconcile at start-up repairs a crash between a definition's commit
//     and its observer, both ways: missing references are configured and
//     orphaned ones deleted.
//   - Each occurrence is admitted once across instances by the platform
//     scheduler's position and the queue lease; the engine's single flight
//     keeps one run of a worker at a time on an instance.
//   - A missed occurrence, one whose next occurrence is already due, is
//     skipped [I]: an instance back from downtime runs a worker once.
//   - A run's script failure is recorded and counted by the engine and is
//     never retried; an ErrRetry failure goes back to the queue, so a run
//     may repeat after a crash mid-run (at least once) [I].
//
// # References
//
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Decision 0033: docs/research/decisions/0033-persistent-work-queue.md.
//   - jfrog-cli-platform-services b4948e3a2cb1, commands/common/manifest.go
//     ValidateScheduleCriteria and commands/edit_schedule_cmd.go [J].
//   - robfig/cron v3 parser.go and spec.go (dayMatches).
//   - https://github.com/weaveplatform/artifactweave/issues/2255 (EXE-03).
//
// # Status
//
// Implemented P17 (EXE-03).
//
// # Testing
//
// cron_test.go compares every translated expression's fires with
// robfig/cron v3's; scheduler_test.go drives the observer, Reconcile and
// Handle over the in-memory store with an injected clock; the acceptance
// tests TestAccWorkersScheduledOverStores and
// TestAccWorkersScheduledTwoInstances run them in the application.
package schedule
