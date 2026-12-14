// Package runs runs workers on request: execute, the test runs, rerun and
// the execution history (EXE-02).
//
// # Role
//
// workers module, core layer. adapters/http calls it for the six
// operations; it authorises the caller, reads the worker and runs it
// through the execution engine (core/execute), which records and counts
// what it runs.
//
// # Inputs
//
//   - The workers Store, the Compiler a test's code is checked with, the
//     engine (a Runner) and workers.history_enabled.
//   - The request's principal and Decider in the context.
//
// # Outputs
//
//   - Service.Execute and Service.Rerun: a real run's model.Outcome.
//   - Service.Test: a test run's outcome with the action it answers under.
//   - Service.History: recorded executions, newest first.
//   - Error, with ErrFailed for a run that failed, and MaxHistoryItems.
//
// # Invariants
//
//   - Authorise before disclosure (baseline rule 12): anonymous gets 401
//     first. execute and rerun admit a platform administrator, the
//     administrator of the project projectKey names for that project's
//     workers, and any other authenticated caller for a shared worker;
//     that caller gets 403 for a worker that is not there, never 404.
//     Tests admit platform administrators, and project administrators with
//     a key and projectKey. A saved-key test requires the recorded creator
//     with full execution scope. The history admits platform administrators,
//     and project administrators with projectKey for that project.
//   - execute runs only GENERIC_EVENT workers; a disabled or blocked
//     worker is refused before any helper is used. rerun runs any action
//     with the recorded payload of an entry of that worker, found by its
//     traceId, through the worker's current source.
//   - A test changes nothing (baseline rule 13): the engine runs it as a
//     test run, so platformHttp only reads and no state, failure count or
//     back-off moves. It is recorded only for a saved worker sent with
//     debug=true. A key no worker has runs as unsaved code.
//   - A run that failed is ErrFailed with its errorCode and message,
//     except a test's script error, which its result reports.
//   - While the history is disabled, the history is empty and rerun finds
//     no entry. A list holds at most MaxHistoryItems entries.
//
// # References
//
//   - Spec: api/src/worker/paths-workers.yaml, executeHttpTriggeredWorker,
//     getWorkerExecutionHistory, rerunWorker, executeWorkerTestGeneric,
//     executeWorkerTest and executeWorkerTestV2.
//   - Pinned client (jfrog-cli-platform-services b4948e3a2cb1):
//     commands/execute_cmd.go, dry_run_cmd.go and
//     show_execution_history_cmd.go [J].
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md,
//     "Catalogue and tooling endpoints".
//   - https://github.com/weaveplatform/artifactweave/issues/2254 (EXE-02).
//
// # Status
//
// P18 OBS-06 distinguishes named unsaved tests from tests of saved workers
// for metric labels without changing execution identity.
//
// Implemented P17 (EXE-02). SEC-13 (#2410) verifies exact-input replay
// with current code and the refusal when truncation removed the input.
//
// SEC-14 enforces creator authority for saved-key tests that supply code.
//
// # Testing
//
// runs_test.go, over the in-memory store with a fake engine: the callers
// each operation admits, the refusals, the staged overlay, the rerun
// lookup and the history filters. adapters/http tests the wire shapes and
// internal/app runs the operations over SQLite and PostgreSQL with the
// real pool (TestAccWorkersExecutionOverStores).
package runs
