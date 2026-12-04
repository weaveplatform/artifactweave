// Package cold verifies byte copies to the configured archive tier.
//
// # Role
//
// Platform blob infrastructure. Artifacts stages content here before its
// metadata transaction publishes the archive records and cold references.
//
// # Inputs
//
// Hot and cold blob stores, the expected SHA-256 digest, and the byte count
// recorded for the hot item.
//
// # Outputs
//
// CopyVerified confirms that the cold store can read back the expected bytes.
// An already stored object goes through the same verification.
//
// # References
//
//   - docs/research/decisions/0024-cold-storage-tier.md.
//   - docs/research/decisions/0044-modular-monolith-migration.md.
//   - docs/implementation/plan.md#p16-cold-storage-archive-and-retention.
//
// # Status
//
// Implemented in P16 for verified hot-to-cold copies. Restore staging is
// owned by the restore work.
//
// # Testing
//
// TestAccCopyVerified uses filesystem stores to exercise a new copy, an
// existing copy, corrupt read-back, and a missing hot object.
package cold
