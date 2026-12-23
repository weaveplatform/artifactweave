// Package condahttp serves the native Conda channel protocol at
// /artifactory/api/conda/{repoKey}: GET and HEAD of a channel's
// repodata.json, current_repodata.json and their .zst forms, notices.json,
// the opt-in CEP-16 shard index and shards, and its package archives,
// below an optional subchannel prefix. Index responses are built from
// validated package records and filtered by the caller's rights.
//
// # Role
//
// artifacts module, ecosystem layer: the native Conda channel protocol of
// the Conda slice. It is named condahttp so that it does not shadow
// net/http. Outside tests, only its own http subtree, the module's http
// adapters and app may import it (decision 0044, dependency rule 9).
//
// # Inputs
//
//   - Driving: the server, which mounts Protocol through the router kit
//     (pkgroute) for repositories of package type conda, local, federated,
//     virtual or remote, with the remote source service and the format's
//     Settings.
//   - Driven: the router kit (pkgroute.Kit), whose store (pkgroute.Store)
//     the handlers also reach through DB(), and which resolves the
//     repository and the caller, checks permissions, reads items and blobs,
//     serves stored items and writes errors; the remote source service,
//     which fetches upstream repodata, shard indexes, shards and archives
//     into the remote cache; the generic download policy
//     (artifacts/ecosystem/generic); and the format package, whose rules
//     parse every path and check every document.
//
// # Outputs
//
//   - Protocol: the routes, the source of each repository class and the
//     Artifactory error profile.
//   - Answers: each index rebuilt for the caller, as JSON or zstd; an
//     empty notices.json; the shard index and shards when sharding is on
//     (404 when it is off); and package archives. repodata.json.bz2
//     answers 404.
//
// # Invariants
//
//   - An index lists only the archives the caller may read, and an archive
//     is served only when an index the caller may read lists it.
//   - A remote's repodata, shard index and shards are validated before they
//     are cached or disclosed, and every shard is pinned to the digest its
//     index names. Only a missing upstream shard index (404) falls back to
//     classic repodata, and shard and package URLs stay inside the
//     configured remote's origin and path.
//   - A remote archive must have the size and digests its index record
//     gives and be a valid Conda archive.
//   - The download policy (#1251): an index document is checked at its own
//     path, where 7.x calculates or caches it (Kit.CheckDocument), after
//     Read permission, so a blacked-out repository or a pattern on the
//     requested document answers 404 naming it; notices.json is not
//     checked. An index lists a package whose file the patterns reject
//     (RTFACT-24940), and a package download is checked at the package's
//     own path, its index lookup refused by the blackout alone.
//   - A virtual repository's index leaves out a blacked-out member and one
//     whose patterns reject the requested document, and its own patterns
//     rejecting the document refuse it; a package download passes over a
//     member whose policy refuses the package.
//   - A virtual repository combines its members' readable records
//     (condafmt.Merger) in the package handlers' walk, nested virtual
//     repositories flattened with a cycle or duplicate skipped, the first
//     member to list a file name winning (decision 0008, R1, R2). Read is
//     each member's alone, and a member that misses, is refused or fails is
//     passed over, a fault with a warning [I] (R3), except that a member's
//     404 for the shard index answers the virtual repository's 404 for it,
//     as JFrog's Conda page says. A remote member's part is kept for the
//     virtual repository's virtualRetrievalCachePeriodSecs, local and
//     federated members read on every request (R8). It never lends one
//     member's rights or source permits to another (#1553).
//   - A channel document 7.x stores (repodata.json, current_repodata.json,
//     their .zst forms, the shard index and shards) answers as a stored
//     file in the package download service's form (serveDocument,
//     mamba-org/mamba#2105): X-Artifactory-Filename, Content-Disposition,
//     the X-Checksum headers of the bytes served, their SHA-1 as the
//     ETag, Last-Modified from the stored or cached index, Accept-Ranges,
//     and 7.x's conditional answer. The repodata documents send
//     Cache-Control: no-store; the shard index is private and never stored
//     by a shared cache, and a shard is immutable but must be revalidated.
//     notices.json is private and never stored by a shared cache.
//   - Statuses and error texts stay byte-identical.
//
// # References
//
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (the router kit and format handlers); decision 0007:
//     docs/research/decisions/0007-remote-repositories.md (remote
//     repositories).
//   - docs/operations/conda.md (connecting a client, remote and virtual
//     channels, and CEP-16 sharding).
//   - JFrog Conda repositories:
//     https://docs.jfrog.com/artifactory/docs/conda-repositories, and the
//     CEP-16 sharded repodata specification:
//     https://conda.org/learn/ceps/cep-0016/.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (ecosystem/conda) and "Package mapping" (the mapping
//     row).
//   - Plan: docs/implementation/plan.md#p32-data-and-model-repositories
//     and #p9d-modular-monolith-migration, epic ECO
//     (https://github.com/weaveplatform/artifactweave/issues/943).
//   - https://github.com/weaveplatform/artifactweave/issues/777,
//     https://github.com/weaveplatform/artifactweave/issues/1039 and
//     https://github.com/weaveplatform/artifactweave/issues/1089
//
// # Status
//
// Implemented P9c, which delivered the plan's P32 group (issues #777 to
// #780 and #789). Moved here in P9d.
//
// # Testing
//
//   - conda_test.go: the source and authority checks before any byte is
//     written, the archive kind lookup, the recursion and path guards, and
//     the virtual class's source.
//   - shards_test.go: the shard URL confinement and the metadata reader's
//     bounds.
//
// The routes are also tested end to end from test/server/artifacts/conda
// (conda_test.go; conda_index_headers_test.go, the channel documents'
// file headers and revalidation; conda_remote_test.go over the application
// runtime;
// served_copy_fault_test.go, a served index whose read times out answers
// 500, not 504).
package condahttp
