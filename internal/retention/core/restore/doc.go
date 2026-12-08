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
// plans, and the worker's exclusive queue lease.
//
// # Outputs
//
// Restored items, byte-identical to what was archived, with properties and
// package membership. A durable execution records progress with publication,
// and each failed unit's reason with its failed count: a refusing worker's
// message or a fixed code, never error text (#2297). Failures lists them for
// the restore history with each unit's archived items.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 328.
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
// Implemented in P16.
package restore
