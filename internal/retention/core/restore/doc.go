// Package restore runs restore jobs that bring verified archived items back
// from the cold tier.
//
// # Role
//
// Retention core. Artifacts selects archive records and publishes warm items.
//
// # Inputs
//
// Authenticated restore requests, archived file references and destination
// plans, and the worker's exclusive queue lease. The module root binds the
// cold tier's presence, the archive namespace, the restore planner, the
// caller rules of core/caller and the project lifetimes.
//
// # Outputs
//
// Restored items, byte-identical to what was archived, with properties and
// package membership. A durable execution records progress with publication,
// and each failed unit's reason with its failed count: a refusing worker's
// message or a fixed code, never error text (#2297). Failures lists them for
// the restore history with each unit's archived items.
//
// The rules that decide before a job exists: where a legacy or a Smart
// restore may write (LegacyRestore, SmartRestore), which caller may restore
// and within which project lifetime (RefreshCaller, AuthorizeSmartRestore),
// the Smart file limit (MaxSmartRestoreFiles), the scoped search of archived
// packages, the administrator's history and failures, and whether a keyed
// request may replay (the Guard and Confirm pairs).
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan:
//     docs/implementation/plan.md#p16-cold-storage-archive-and-retention.
//   - Context map: the retention row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0024: docs/research/decisions/0024-cold-storage-tier.md.
//   - Decision 0033: docs/research/decisions/0033-persistent-work-queue.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Implemented in P16. The restore rules moved here from the module root
// (DRIFT-03c).
package restore
