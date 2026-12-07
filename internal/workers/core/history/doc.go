// Package history keeps the workers execution history within its bounds:
// the periodic prune of entries past workers.history_max_age and beyond
// workers.history_max_entries per worker.
//
// # Role
//
// workers module, core layer. The module registers Pruner.Prune as the
// periodic work item PruneKind, every PruneInterval (decision 0033); the
// engine (core/execute) writes the entries and EXE-02 reads them.
//
// # Inputs
//
//   - The workers Store, the maximum age and per-worker count of entries,
//     a batch size and a clock.
//
// # Outputs
//
//   - Pruner.Prune, which returns how many entries it removed.
//   - PruneKind, PruneInterval and DefaultBatch.
//
// # Invariants
//
//   - Entries older than MaxAge go oldest first, at most Batch per
//     transaction; then each worker keeps its MaxEntries newest, test runs
//     included, in a transaction of its own.
//   - Nothing else is changed: a worker's state, secrets and back-off stay.
//
// # References
//
//   - JFrog's self-managed Workers YAML (worker-yaml-configuration):
//     maxTrimLength 100, streamTtlDurationSeconds 1296000 (15 days) and
//     trimIntervalMillis 60000 [D].
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Decision 0033 (periodic work): docs/research/decisions/0033-persistent-work-queue.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2253 (EXE-01).
//
// # Status
//
// Implemented P17 (EXE-01).
//
// # Testing
//
// prune_test.go (TestUnitPruneHistory and TestUnitPruneHistoryFailures),
// over the in-memory store: the age
// limit, the per-worker cap, the batching and the failures named.
package history
