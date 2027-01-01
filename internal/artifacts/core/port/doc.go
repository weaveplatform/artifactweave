// Package port declares the artifacts module's store ports: repositories,
// items, the blob and replica indexes, the trash can, the package index,
// builds, the remote cache, Git LFS locks, Bower registrations, upload
// digests and archived items, the values their calls take and return, the checks every store
// applies before it writes, and Store, every store the module owns.
//
// # Role
//
// artifacts module, core layer, driven store ports. The module's adapters
// (adapters/sql and adapters/inmem) implement every port here, and each
// satisfies Store; the metadata store's SQL and in-memory stores delegate
// every artifacts accessor to them and satisfy Store too. The ports take
// and return the module's core/model values, repository configurations
// (artifacts/api/repo), AQL queries and hits (core/aql), kernel.Page, the
// platform's blob row and the mirror's replica rows.
//
// # Inputs
//
//   - Repository configurations, items with their properties and
//     statistics, blob and replica rows, trash entries, packages and
//     versions, build runs with their promotions and retention, remote
//     cache keys, tokens and entries, Git LFS locks, Bower registrations,
//     an upload's digests and archived items, to store; keys, paths, ids and checksums to look
//     up.
//   - A RepoFilter, GitLFSLockFilter, ArchivedFilter or the mirror's
//     ReplicaFilter, with a kernel.Page, to narrow a listing; an AQL query
//     with its options to search items or builds.
//   - The context of the caller's transaction, which every call joins.
//
// # Outputs
//
//   - RepoStore with RepoFilter, and its Page with RepoListing, RepoSet,
//     RepoSummary and RepoPage: one window of the repository list, its
//     filters and the caller's visibility applied in the store (#1408), or
//     the window after a key (RepoListing.After) for a caller that streams
//     the whole list (#1409); ItemStore with Download, DeleteResult and
//     RepoUsage, whose DescendantsByFullPath walks a folder's descendants in
//     the storage file list's order, so that list is written a page at a
//     time (#1409); BlobIndex with the sentinel ErrDeleting; ReplicaIndex;
//     TrashStore, whose BelowByPath walks the trash can's tree in path
//     order, so its storage views are written a page at a time (#1409);
//     and PackageStore, which embeds PackageVersionNames: a
//     package's version names alone, in Versions' order, which the Puppet,
//     Ansible and Chef lists count and order before they read their page's
//     records for a caller who may read only some paths (#1404), and their
//     count and a page of them for one who may read every path
//     (CountVersions, VersionNamesAt); and PackagePages, with PackageRange,
//     NuGetShown, VersionTally, ReleaseName and CandidatesAt: a
//     repository's packages with a version, and their versions, counted
//     and paged by name, tallied and listed by release, which npm's and
//     NuGet's searches, NuGet's V2 feeds and the Chef and Puppet lists read
//     for such a caller (#1425, #1426).
//   - DockerPageStore, the item store's reader of a registry repository's
//     image layout a page at a time (ItemStore.DockerPages), with
//     DockerFolderQuery, DockerImageQuery, DockerImageManifest and
//     DockerFold.
//   - BuildStore with NormaliseBuild, whose DependencyPage is one keyset
//     page of FindDependencies, which the dependency search streams (#1409); BowerRegistrationStore;
//     UploadDigestStore, the SHA-1 and MD5 an upload computed, by the
//     content's SHA-256 (#1581);
//     GitLFSLockStore with GitLFSLockFilter; and ArchivedItemStore with
//     ArchivedFilter.
//   - CleanProperties, CheckPropertyKeys and CheckBuildPropertyKeys, how
//     every store keeps and checks properties.
//   - RemoteCacheStore, with NewRemoteSource, RemoteConfigChanged,
//     RemoteSourceConfig, RemotePolicyChanged, RemoteCacheID,
//     ValidateRemoteKey, RemotePathMatches and ValidateRemoteEntry.
//   - StorageUsage: scalar current-project and repository logical byte totals
//     for quota initialization and ownership changes. Item-backed cache entries
//     are counted through items; raw positive bodies are counted separately,
//     including when a later negative response retains their content.
//   - Store: tx.Runner and the 14 accessors Repos, RemoteCache, Items,
//     Blobs, Replicas, Trash, Packages, GitLFSLocks, BowerRegistrations,
//     UploadDigests, Builds, ArchivedItems, ColdBlobs and ColdReplicas.
//
// # Invariants
//
//   - Every store joins the caller's unit of work: a call made with a
//     context inside Tx is part of that transaction, and is rolled back
//     with it.
//   - ColdBlobs and ColdReplicas index the cold tier (the cold_blobs and
//     cold_blob_replicas tables) with the same code as Blobs and Replicas,
//     so they return the same port types (decision 0024).
//   - BlobIndex and ReplicaIndex satisfy the mirror's own index ports,
//     because they take and return the mirror's replica rows and the
//     platform's blob row rather than copies of them (decision 0028).
//   - Errors are the kernel's sentinels, wrapped, and ErrDeleting for a
//     blob that garbage collection is removing: a deleting row refuses
//     references, so no deploy references content that is about to go
//     (decision 0010).
//   - Every store checks property keys before it writes and keeps values
//     as CleanProperties returns them, so a property write stores every
//     key or none, whichever route it came by.
//
// # References
//
//   - Decision 0004: docs/research/decisions/0004-storage-sql-metadata-and-blobs.md.
//   - Decision 0007: docs/research/decisions/0007-remote-repositories.md
//     (the remote cache and its fences).
//   - Decision 0010: docs/research/decisions/0010-retention-trash-and-gc.md
//     (the trash can and blob garbage collection).
//   - Decision 0012: docs/research/decisions/0012-search-and-aql.md.
//   - Decision 0014: docs/research/decisions/0014-build-info.md.
//   - Decision 0018: docs/research/decisions/0018-package-index.md.
//   - Decision 0024: docs/research/decisions/0024-cold-storage-tier.md.
//   - Decision 0028: docs/research/decisions/0028-blob-mirroring.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence" and "Names the migration introduces", which lists
//     Store).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (the artifacts module's core/port/store.go),
//     "Storage and persistence" (each module owns its store ports), "Storage
//     and persistence" (the artifacts port) and "Package mapping" (the
//     metadata store split into each module's core/port/store.go).
//   - Plan: docs/implementation/plan.md#p2-stores,
//     #p5-full-aql-searches-build-info, #p9-remote-repositories,
//     #p9b-newly-identified-artifactory-formats and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1055
//   - https://github.com/weaveplatform/artifactweave/issues/1062
//
// # Status
//
// Implemented P2: RepoStore, ItemStore, BlobIndex, TrashStore and
// PackageStore, with the metadata store's in-memory, SQLite and PostgreSQL
// stores (pull request 3), and ReplicaIndex with the blob mirror (pull
// request 30). Later phases added BuildStore (pull request 193), the
// property key checks (pull request 348), RemoteCacheStore (pull request
// 646), GitLFSLockStore (pull request 849) and BowerRegistrationStore (pull
// request 912). Moved here in P9d, which added ArchivedItemStore and Store.
// DockerPageStore pages the registry's tags lists and catalogs (#1402).
// RepoStore.Page pages Get Repositories in the store (#1408).
// UploadDigestStore keeps a Hugging Face LFS upload's SHA-1 and MD5 for its
// commit (#1581).
//
// # Testing
//
// target_test.go holds what a permission target carries of a configuration
// (TestUnitTargetCarriesWithheld) and that a lost share is no change of a
// remote's settings (TestUnitWithheldIsNoSettingsChange). The stores have no
// tests here. The module's adapters declare at
// compile time that their stores satisfy Store (adapters/inmem/store.go and
// adapters/sql/store.go), and the metadata store's in-memory and SQL stores
// are checked against it beside the other modules' ports
// (internal/app/adapters/inmem/inmem_test.go and
// internal/app/adapters/sql/store_test.go). The module's contract suite,
// adapters/storetest, runs every port on the module's adapters
// (adapters/inmem's TestUnitContract, and adapters/sql's TestAccContract on
// SQLite in memory and in a file) and on the metadata store's in-memory,
// SQLite and PostgreSQL backends from inside its contract suite.
package port
