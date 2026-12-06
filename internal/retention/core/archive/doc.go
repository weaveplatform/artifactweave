// Package archive manages policies and executes durable runs that move eligible
// items and package versions to the cold tier.
//
// # Role
//
// retention module, core layer. Archived-item records and the cold indexes
// belong to artifacts, and this module reaches them through accessors
// (decision 0044, persistence).
//
// # Inputs
//
// Legacy and smart archive policy configuration, current caller authority, a
// selection clock and the hot item and package indexes.
//
// # Outputs
//
// Family-specific policy status, candidate identities, whole-version groups,
// estimates and exactly representable items AQL. Durable runs record admission,
// per-unit progress, cooperative stop and execution history.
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
// Policy administration, selection, saved legacy and unsaved preview, manual and
// scheduled admission, execution, legacy history and smart archive run
// reporting are implemented.
package archive
