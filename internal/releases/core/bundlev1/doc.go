// Package bundlev1 manages release bundle v1 versions: creation and update
// from AQL queries, the frozen artifact list, and the reads and deletes of
// the Distribution API.
//
// # Role
//
// releases module, core layer.
//
// # Inputs
//
// Service takes a version's content: description, release notes, storing
// repository and spec (AQL queries with their path mappings, added
// properties and excluded property patterns). Each query resolves once,
// as the caller, through artifacts/api.BundleQueries, so a version holds
// only what its author may read (decision 0023). Versions and their
// artifacts are stored through the module's port.Store.
//
// # Outputs
//
//   - Service: Create (201, or a dry run that stores nothing), Update of an
//     OPEN version, Get, Latest, List and ListByName newest first in pages
//     of ListPage from an offset, Delete and DeleteAll. A conflicting
//     version, a signed version's update, an empty query result and a
//     clashing target path are refused before anything is stored.
//   - MapPath, ExcludeProps, AddProps and Assemble: the spec's rules, which
//     turn resolved items into the frozen artifact list sorted by target
//     path. Mapping inputs are anchored regular expressions (RE2) and
//     outputs expand $n Java-style; excluded property patterns are globs.
//   - Service.Sign, and Create or Update with Content.Sign: the version
//     signed with the default bundle signing key (Keys), recorded SIGNED
//     with a StoreKind work item (Work) in one transaction that re-reads
//     it under a lock; ErrNoSigningKey without a key, ErrChanged when the
//     version changed while it was signed. The storing repository must be
//     a local or federated releasebundles one (Repositories).
//   - Storer, StoreKind's handler: the artifacts copied by SHA-256 to
//     <storing repository>/StoreKey/<target path> in transactions of
//     Batch, then ManifestFile and JWSFile and the STORED state in a last
//     one. Content collected since the version froze parks the item.
//
// Planned: retention (plan P15).
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 351.
//   - Plan:
//     docs/implementation/plan.md#p15-release-bundles-v1-and-distribution.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// P15: the version operations (RB-03), signing and storage in a
// releasebundles repository (RB-05). Retention is implemented by a later
// P15 ticket.
//
// # Testing
//
// Unit tests over the module's in-memory store, with fake repositories,
// items and a recording queue; sign_test.go verifies the OpenPGP
// signature and the JWS against the key's public half. internal/app's
// TestAccReleaseBundleSigningOverStores runs the work item on SQLite and
// PostgreSQL.
package bundlev1
