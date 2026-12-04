// Package archive administers archive policies that select eligible items and
// package versions for the cold tier.
//
// # Role
//
// retention module, core layer. Archived-item records and the cold indexes
// belong to artifacts, and this module reaches them through accessors
// (decision 0044, persistence).
//
// # Inputs
//
// Cold-storage archive policies and smart archiving policies share an
// archiving engine and scheduler (decision 0024).
//
// # Outputs
//
// Family-specific archive policy configuration and status.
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
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Policy administration is implemented. Run admission and execution retain their P16 owners.
package archive
