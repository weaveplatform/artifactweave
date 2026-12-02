// Package bundlev1 manages release bundle v1 versions: creation and update
// from AQL queries, the frozen artifact list, the reads and deletes of the
// Distribution API, and Artifactory's view of signed and received bundles.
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
// artifacts are stored through the module's port.Store. View reads the
// same store, the work queue's store jobs (StoreKind) for a signed
// version's status, and removes a deleted version's folder through
// artifacts/api.BundleItems.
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
//   - View: the Artifactory bundle view. List of one side (signed and
//     stored source versions, or received ones) and Versions of one name
//     from both, newest first with a ViewStatus each (COMPLETE,
//     IN_PROGRESS, FAILED); Get of one version; Delete of a signed source
//     version's storing repository folder and record in one transaction.
//     OPEN versions are not part of the view.
//
// Planned: signing and the stored manifest (RB-05), storage in a
// releasebundles repository and retention (plan P15).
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
// P15: the version operations (RB-03) and the Artifactory view (RB-06).
// Signing, the signed forms and storage in a releasebundles repository
// are implemented by later P15 tickets; until then nothing makes a version
// SIGNED, so the view's source side stays empty, and DIST-03 records the
// received versions its target side lists.
package bundlev1
