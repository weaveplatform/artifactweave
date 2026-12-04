// Package selection shares metadata predicates between retention policies.
//
// # Role
//
// Retention core helpers used by cleanup and archive selection.
//
// # Inputs
//
// Opaque package/version patterns, metadata timestamps and the policy clock.
//
// # Outputs
//
// Pattern and age comparisons with the retention policy's wildcard and
// cutoff semantics.
//
// # References
//
// Decision 0024, docs/research/decisions/0024-cold-storage-tier.md.
//
// # Status
//
// Shared by cleanup and smart archive policy selection in P16.
package selection
