// Package model holds the workers module's entity values: worker
// definitions with their event filters, the limits on a worker's source and
// state, compiled programs and their compile errors, and the record of each
// execution.
//
// # Role
//
// workers module, core layer, entity values. The module's store port takes
// and returns them, and P17's runtime will build on them. The package
// imports the standard library and artifacts/api/repo (the repository class
// a filter selects on). WorkerFilter matches paths with a matcher of its
// own rather than the federation model's PatternFilter, because a module
// imports another only through that module's api (decision 0044, dependency
// rule 6).
//
// # Inputs
//
//   - For WorkerFilter.Matches, an event's repository key, repository class
//     and item path.
//   - For ValidateWorkerSource, a worker's source code and the source limit;
//     for ValidateWorkerState, its state entries; for ValidateCron and
//     ValidateTimezone, a schedule's cron expression and timezone.
//
// # Outputs
//
//   - Worker with Blocked, WorkerAction with Before, WorkerFilter with
//     Matches and AnyRepository, Schedule with DefaultTimezone, and
//     WorkerVersion with the MaxVersion* limits.
//   - ValidateCron and ValidateTimezone, whose errors match
//     ErrInvalidWorker.
//   - WorkerExecution and WorkerTrigger with its Trigger* constants.
//   - The MaxWorker* limits, ValidateWorkerSource and ValidateWorkerState,
//     and their sentinel ErrInvalidWorker.
//   - Program, the compiled worker a port.Compiler returns; CompileError,
//     CompileErrors and their sentinel ErrCompile.
//   - RunInput, RunOutput and LogEntry, an execution as port.Sandbox takes
//     and returns it.
//
// # Invariants
//
//   - The limits are JFrog's defaults (decision 0026). The source and state
//     limits count characters, not bytes.
//   - A source refused by ValidateWorkerSource matches both ErrInvalidWorker
//     and ErrCompile, so a save refuses it as it refuses any compile error.
//   - A Program's Hash is the lowercase hex SHA-256 of its source.
//   - A BEFORE_* action runs synchronously before its operation and can
//     refuse it.
//   - A filter's include patterns, when there are any, must match and its
//     exclude patterns must not: the federation model's PatternFilter rule,
//     so a change to one changes both.
//   - WorkerFilter keeps what was sent: Present for artifactFilterCriteria,
//     nil and empty lists apart, and its any* switches as *bool, so a
//     worker reads back as it was saved; Matches counts a nil switch as
//     false.
//   - A cron expression has the pinned client's five fields (robfig/cron's
//     standard parser): minute, hour, day of month, month and day of week.
//
// # References
//
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Dependency rules").
//   - Research 16: docs/research/16-enterprise-products.md. Research 15:
//     docs/research/15-data-model.md, lines 722 to 725 (the workers tables)
//     and line 768 (the executions table as built).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (a storage skeleton ahead of its phase), "Full
//     package tree" and "Workers (P17), a roadmap domain end to end" (the
//     workers module), "Storage and persistence" (each module owns its store
//     ports) and "Package mapping" (the shared types split into each module's
//     core/model).
//   - Plan: docs/implementation/plan.md#p2-stores, task 0, #p17-workers and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/957 (PLT-01,
//     which found the import of the federation model).
//   - https://github.com/weaveplatform/artifactweave/issues/1053
//   - https://github.com/weaveplatform/artifactweave/issues/2246 (RT-01:
//     Program, the compile errors and the character count).
//
// # Status
//
// Implemented P2: the worker values among the shared domain types (pull
// request 3). Moved here in P9d, where the filter took its own matcher. P17
// (RT-01) added Program and the compile errors, and made the source limit
// count characters and take the configured limit; API-02 (#2247) added
// ScriptTarget and made Before cover the ALT_ actions; API-03 (#2249) made
// the filter tri-state and added the schedule, properties, creator,
// version and cron and timezone checks; RT-03 (#2250) added RunInput and
// RunOutput. EXE-01 (#2253) added the error codes (moved from
// adapters/sandbox so the engine can name them), Decision and Outcome, the
// back-off (Worker.Fail and ClearFailures), the execution record's fields
// and RunInput.QueueDeadline, and made filter patterns Ant patterns.
//
// # Testing
//
//   - worker_test.go: TestUnitWorkers (Before, filter matching by
//     repository key, class and exclude pattern, Blocked, and the state
//     limits failing with ErrInvalidWorker).
//   - TestUnitValidateWorkerSourceCountsCharacters (100,000 two-byte
//     characters pass, 100,001 and the empty source fail, the limit is a
//     parameter) and TestUnitCompileErrors.
//   - cron_test.go: TestUnitWorkerFilterTriState, TestUnitValidateCron and
//     TestUnitValidateTimezone.
//   - backoff_test.go: TestUnitWorkerBackoff (ten failures in ten minutes,
//     2^level seconds up to level 10, the daily reset),
//     TestUnitDecisionAndOutcome and
//     TestUnitModelErrorCodesCarryJFrogMessages.
//
// The metadata store's Workers, WorkerState, WorkerSecrets,
// WorkerExecutions, WorkerExecutionQueries, WorkerBackoff, WorkerProperties
// and WorkerDefinitionRoundTrip contract
// subtests store and read these values on its in-memory, SQLite and
// PostgreSQL stores.
package model
