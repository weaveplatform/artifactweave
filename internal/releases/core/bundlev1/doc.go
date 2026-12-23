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
//     of ListPage from an offset, Delete and DeleteAll, which with
//     archive=true mark the versions archived and keep them [I]. A conflicting
//     version, a signed version's update, an empty query result and a
//     clashing target path are refused before anything is stored.
//   - MapPath, ExcludeProps, AddProps and Assemble: the spec's rules, which
//     turn resolved items into the frozen artifact list sorted by target
//     path. Mapping inputs are anchored regular expressions (RE2) and
//     outputs expand $n Java-style; excluded property patterns are globs.
//   - Service.Sign, and Create or Update with Content.Sign: the version
//     signed with the selected or default bundle signing key (Keys), recorded SIGNED
//     with a StoreKind work item (Work) in one transaction that re-reads
//     it under a lock; ErrNoSigningKey without a key, ErrChanged when the
//     version changed while it was signed. The storing repository must be
//     a local or federated releasebundles one (Repositories).
//   - Storer, StoreKind's handler: the artifacts copied by SHA-256 to
//     <storing repository>/StoreKey/<target path> in transactions of
//     Batch, then ManifestFile and JWSFile and the STORED state in a last
//     one. Content collected since the version froze parks the item, and
//     a version deleted meanwhile stops it at the next batch.
//   - RemoveStored: a signed source version's folder in its storing
//     repository, removed with the record by Service.Delete and
//     DeleteAll (given Items), which the Distribution deletes, the view's
//     delete and retention's all pass through.
//   - View: the Artifactory bundle view. List of one side (signed and
//     stored source versions, or received ones) and Versions of one name
//     from both, newest first with a ViewStatus each (COMPLETE,
//     IN_PROGRESS, FAILED); Get of one version; Delete of a signed source
//     version's storing repository folder and record in one transaction.
//     OPEN versions are not part of the view.
//   - Reader: the releasesapi.BundleReader over the view, for the
//     artifacts module's AQL release domains. Releases lists a window of
//     the view from a cursor (the listing's offset, a non-negative integer,
//     else kernel.ErrInvalid) of at most kernel.MaxLimit rows, each SOURCE
//     with its storing repository or TARGET with its source service id,
//     and the keep mark; ReleaseArtifacts maps a source version's artifacts
//     to their stored copies under <storing repository>/StoreKey and a
//     received one's to their target paths.
//   - Exporter: Start records an export IN_PROGRESS and queues ExportKind;
//     Run writes a signed version's archive (WriteArchive: manifest,
//     signature, JWS, bundle.json and each content once by SHA-256) into
//     the export directory as ExportFile under a temporary name, renamed
//     and recorded COMPLETED in one transaction; Status reads
//     NOT_EXPORTED without a record; Delete removes the record and file.
//     A version delete (Service.Delete and DeleteAll, which the view and
//     retention use) takes the record with the row and removes the file
//     once it commits (Service.ExportDir).
//   - Importer: reads an archive (OpenArchive, bounded by ArchiveLimits)
//     by plain file name from the import directory only, through os.Root
//     so a link cannot lead out; every content is checked against its
//     three checksums before any is written to the blob store, then the
//     Applier (the receiving side, core/distribution) verifies and places
//     the version as a received one, the import's status recorded in the
//     same transaction. Import runs at once (the Distribution import);
//     Start and StartUpload queue ImportKind (the Artifactory import).
//
// Planned: retention (plan P15).
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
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
// P18 checks project ownership on writes and signs with an explicitly selected bundle key.
//
// P15: the version operations (RB-03), the Artifactory view (RB-06) and
// signing and storage in a releasebundles repository (RB-05), and the
// deletes' refusal of archive=true (RET-02, which P19a #2146 replaced with
// archiving), and export and import
// (RB-07, #2098). DIST-03
// records the received versions the view's target side lists. DIST-08
// (#2102) stages release_bundle created, signed and deleted in the
// transactions of Create, Sign (and a create or update that signs) and
// every delete.
//
// Reader, with the release listing and stored-path rules, moved here from
// the module root (DRIFT-03e).
//
// # Testing
//
// Unit tests over the module's in-memory store, with fake repositories,
// items and a recording queue; sign_test.go verifies the OpenPGP
// signature and the JWS against the key's public half. internal/app's
// TestAccReleaseBundleSigningOverStores runs the work item on SQLite and
// PostgreSQL, and TestAccReleaseBundleExportImportOverStores export and
// import; test/peers carries an export between two instances.
// reader_test.go: TestUnitReader; the module root's TestAccBundlesOf reads
// the same rows through its binding on SQLite and PostgreSQL.
// P18 reports committed source versions, first signings and deletions
// through the Distribution instruments. Source creates and deletes of
// the same name serialize the first-version decision.
package bundlev1
