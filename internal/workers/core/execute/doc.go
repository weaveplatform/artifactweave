// Package execute is the workers execution engine: every trigger runs a
// worker through Engine.Run, which decides whether it runs, admits one
// execution per worker, hands the compiled program to the sandbox and
// turns the script's answer into one model.Outcome.
//
// # Role
//
// workers module, core layer. Each trigger (EXE-02's execute, test and
// rerun, EXE-03's schedules, HOOK-01's gates, HOOK-02's after-actions and
// the later hooks) builds the payload and applies the outcome; none of
// them re-implements the filters, statuses, history or back-off held here.
// Activation keeps the sandbox active while an enabled worker exists.
//
// # Inputs
//
//   - A model.Worker, its trigger, the JSON payload and RunOptions: the
//     principal, a test run, a forced record, a test's staged secrets,
//     properties and code, whether to keep the redacted logs, and the
//     artifact the event concerns.
//   - The call chain the context carries (workersapi.ChainFrom).
//   - Deps: the workers Store, a port.Compiler, a port.Sandbox, the
//     context services of each execution (core/runctx), the base URL, the
//     workers.* limits, a logger and a clock.
//
// # Outputs
//
//   - Execution counts, duration, queue delay, CPU time and last peak heap
//     by worker, skip counts by reason and aggregate JFrog metrics for
//     non-test runs. Never-saved programs share _unsaved. Saved keys starting
//     with an underscore gain another. Forget drops the peak heap on the
//     next scrape. Counters and histograms remain until restart.
//   - Engine with Run and Wants, the trigger's cheap filter pre-check.
//   - model.Outcome: the decision (Proceed, Stop or Warn), the message, the
//     extras the action defines, GENERIC_EVENT's data, the script's value
//     as it returned it, the redacted logs when asked for, the trace id and
//     a failure's code and message.
//   - ErrNotRunnable, ErrBlocked and ErrRetry, which wraps the error of a
//     failure a queued trigger may retry.
//   - One history entry per recorded execution, the saved state, the
//     failure count and block of the worker, and Activation's SetActive
//     calls.
//
// # Invariants
//
//   - A worker already on the call chain, one past workers.max_call_depth
//     and one whose filter does not select the artifact is not run, costs
//     no helper, and is neither recorded nor counted.
//   - A disabled worker runs only in a test run; a blocked worker runs only
//     in a test run and gets no record and no failure count.
//   - At most one execution of a worker runs at a time in this process;
//     the wait counts against workers.queue_timeout with the sandbox's.
//   - No transaction spans the sandbox: the state is read before, and the
//     state, the record and the failure count are written after, each in
//     its own short transaction (baseline rule 13).
//   - Statuses normalise per action family; an invalid one is
//     WORKER_SCRIPT_ERROR "invalid status for <ACTION>". Only the extras
//     the catalogue lists for the action survive.
//   - The state is saved only after a successful run, within the limits,
//     and never by a test run.
//   - The history is written only with workers.history_enabled: a failure
//     always, a success when the worker is debug or the run forces it, a
//     test run only when forced. Entries are cut to
//     workers.history_max_entry_size across logs, result, payload and error.
//   - Stored results and errors, returned test console lines and debug logs
//     mask saved, staged and Chain secrets and the issued platform token.
//   - Ten counted failures in ten minutes block the worker for 2^level
//     seconds, up to 1,024 s; the counting restarts after 24 hours. Queue
//     timeouts, a closing pool and test runs do not count.
//   - A failing before-action never refuses its operation: its Outcome is
//     Proceed with the error code set.
//
// # References
//
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Research 17, Worker action table and execution history:
//     docs/research/17-undocumented-shapes.md.
//   - Spec: api/src/worker/paths-workers.yaml (WorkerExecutionHistoryEntry
//     and the recording rule of execution_history).
//   - JFrog's self-managed Workers YAML (worker-yaml-configuration):
//     errorRateLimiter, the history's maxTrimLength, maxEntrySizeKb,
//     streamTtlDurationSeconds and enabled.
//   - https://github.com/weaveplatform/artifactweave/issues/2253 (EXE-01).
//
// # Status
//
// P18 OBS-06 reports runs independently of debug logging and execution history.
//
// Implemented P17 (EXE-01). EXE-02 (#2254) calls it for execute, rerun
// and the test runs; EXE-03, HOOK-01 and HOOK-02 add the other triggers.
// HOOK-08 (#2263) dropped BEFORE_TOKEN_EXPIRY's status family: it returns
// a message only. P18 SEC-13 (#2410) bounds retained content and masks every
// execution secret source in history output and debug logs.
//
// # Testing
//
// engine_test.go, status_test.go and activation_test.go (TestUnitEngine*),
// over the in-memory store with a fake
// Sandbox, fake context services and an injected clock: the filter
// pre-check, disabled and blocked workers, the call chain and its depth,
// single flight and the queue timeout, the status table of every family,
// the extras, the state, the record matrix, truncation, redaction, the
// back-off sequence, ErrRetry and Activation's transitions. The
// application's TestAccWorkersEngineOverStores runs it on SQLite and
// PostgreSQL with the real pool.
package execute
