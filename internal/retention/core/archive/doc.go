// Package archive manages policies and selects eligible items and package versions
// for the cold tier.
//
// # Role
//
// retention module, core layer. Archived-item records and the cold indexes
// belong to artifacts, and this module reaches them through accessors
// (decision 0044, persistence).
//
// # Inputs
//
// Legacy and smart archive policy configuration, a selection clock and the hot
// item and package indexes.
//
// # Outputs
//
// Family-specific policy configuration and status, read-only candidate
// identities, whole-version groups, estimates and exactly representable items AQL.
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
// Policy administration, selection and unsaved preview are implemented. Run
// admission, execution and saved preview retain their P16 owners.
package archive
