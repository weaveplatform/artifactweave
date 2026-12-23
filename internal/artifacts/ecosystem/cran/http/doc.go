// Package cranhttp serves the CRAN protocol over the item kit: every
// class's PACKAGES and PACKAGES.gz, listing only the packages the caller
// has Read permission on, with a virtual repository's members merged in
// order; a virtual or remote repository's packages; the native source and
// binary uploads (POST /api/cran/{repoKey}/sources and /binaries); and the
// artifactory spec's legacy archive migration
// (GET /api/cran/{repoKey}/move-archives).
//
// # Role
//
// artifacts module, ecosystem cran, HTTP layer: the CRAN slice's protocol
// handlers, beside the format rules of artifacts/ecosystem/cran. It is named
// cranhttp so that it does not shadow net/http. Outside tests, only its own
// http subtree, the module's http adapters and app may import it (decision
// 0044, dependency rule 9).
//
// # Inputs
//
//   - Driving: the router, which embeds CranAPI in the artifactory spec's
//     strict server, lists TryCranItem sixth among the item kit's overlays
//     (itemkit.Deps.Overlays), so that an item GET or HEAD in a CRAN
//     repository reaches it before the generic lookup, and mounts the
//     uploads with RegisterCranRoutes among the item routes.
//   - Driven: the item kit (artifacts/adapters/http/itemkit), whose store
//     (itemkit.Store) the overlay is handed and the handlers read
//     repositories and items from, moving archives in one of its
//     transactions, and which resolves the request, the caller's access and
//     an upload's target repository, reads items and blobs, waits for a
//     repository's index rebuild, serves stored files and remote streams,
//     deploys an upload and moves archives through the item service, and
//     writes errors; the kit's remote source service, which fetches a
//     remote's or a remote member's index and packages under the kit's CRAN
//     source request (itemkit.CranSourceRequest); the generic download
//     policy (artifacts/ecosystem/generic); pkgroute, for an upload's
//     declared checksums and the source errors; and the format package
//     (artifacts/ecosystem/cran), which decodes and encodes indexes, takes
//     an uploaded package's identity from its archive and finds the archives
//     still in the legacy layout.
//   - Settings: CranAPI.ArchiveMoverEnabled, which the router sets from
//     cran.archive_mover_enabled (off by default).
//
// # Outputs
//
//   - CranAPI: the CRAN partial strict server over the kit, whose
//     MoveCranArchives answers the archive migration.
//   - TryCranItem: the overlay that serves the indexes and a virtual or
//     remote repository's packages, and leaves every other request to the
//     overlays after it and the generic lookup.
//   - RegisterCranRoutes: mounts POST /artifactory/api/cran/{repoKey}/sources
//     and /binaries.
//
// # Invariants
//
//   - An index lists only the packages the caller has Read permission on,
//     and a remote's index checks each one against the caller's current
//     permission through the remote source (source.Result.CheckPermission)
//     before listing it. The download policy does not filter an index: a
//     package whose file the include and exclude patterns reject stays
//     listed and only its GET is refused, as in 7.x's Debian and RPM
//     indexes (RTFACT-30830, RTFACT-30656). A local or federated
//     repository's index is served once its rebuild is done, and every
//     index is read up to 32 MiB.
//   - An index, and a remote or virtual package, is read under the download
//     policy at its own path, after the Read permission check (DV-057): a
//     blacked-out repository, or patterns that reject the path, answer the
//     item route's 404 and message, and a virtual repository's own patterns
//     answer that no repository serves the request. A remote's index is
//     read from its source under the remote's policy at the index's own
//     path (source.Resource.PolicyPath), never at the feed folder its Read
//     permission is checked on, and the index lookup a package GET makes to
//     find the package and pin its MD5 checks only the remote's blackout
//     (source.Resource.BlackoutOnly).
//   - A virtual repository merges its members' indexes through the package
//     handlers' walk (pkgroute.Collect; #1552): 7.x's order, nested virtual
//     repositories flattened with a cycle or a self-membership skipped, and
//     a missing member, one of another package type, one whose index the
//     caller may not read or the member's download policy refuses, and one
//     that fails passed over, the failure logged [I]. The caller's Read in
//     the member that lists a row decides it, the virtual repository's read
//     gate (itemkit.Kit.VirtualGate) only whether the caller may read
//     through it. A package name is listed once, at the greatest version a
//     member lists (cran.Merger), and the merged PACKAGES and PACKAGES.gz
//     are kept for the virtual's virtualRetrievalCachePeriodSecs
//     (pkgroute.Kit.Merged). A virtual package's GET walks the members at
//     the package's own path and serves it from the first member that
//     lists that file, passing over a member whose file the matrix
//     parameters do not match to the next one. It checks a member's policy at the package's own path, never
//     at the index it reads to find the package, so there only a
//     blacked-out member is skipped for its index.
//   - A virtual or remote repository serves a package only when the index
//     of the repository that holds it lists that path, and pins a remote's
//     download to the MD5 that index gives.
//   - A server built without a remote source service answers a remote
//     index or package read, made directly or through a virtual
//     repository, 500, a fault of its own, not the upstream's.
//   - An index and a remote or virtual package take a query and matrix
//     parameters as any other file's GET does, once read permission and
//     the download policy are settled (#1350): a query, such as
//     skipUpdateStats (RTFACT-25636), changes nothing, and matrix
//     parameters are matched against the file's properties (JFrog's
//     guide, Using Properties in Deployment and Resolution), a local or
//     federated index's against the stored PACKAGES. A virtual
//     repository's composed index carries none [I], so only a mandatory
//     key refuses it, and a virtual package's GET passes over a member
//     whose file does not match to the next member that lists it [I]. A
//     remote's index and packages match the copy its cache holds before
//     the upstream is asked, and pass the query, under Propagate Query
//     Params, and the matrix parameters to the upstream (#1371); the index
//     read that pins a package's MD5 passes neither.
//   - An upload is spooled up to 512 MiB and read in full before the item
//     service commits it, under the file name its archive's name and
//     version give in the feed the URL names; it needs write on both.
//   - The archive migration answers 404 while ArchiveMoverEnabled is off,
//     needs an administrator and a local or federated CRAN repository, and
//     moves every legacy archive in one transaction or none: an existing
//     destination or a concurrent change answers 409.
//   - Statuses and error and log text stay byte-identical.
//
// # References
//
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (format routes come before the generic item lookup, in a fixed order,
//     and its CRAN archive migration section); decision 0033:
//     docs/research/decisions/0033-persistent-work-queue.md (an index read
//     waits for the queued rebuild).
//   - docs/testing/cran.md (connecting R, the upload forms and the archive
//     migration).
//   - JFrog CRAN repositories:
//     https://docs.jfrog.com/artifactory/docs/cran-repositories, and the
//     archive migration API:
//     https://docs.jfrog.com/artifactory/reference/movecranarchives.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Summary" (the ecosystem http rule) and "Full package tree" (the root's
//     cran.go and cran_upload.go, which cran_archive.go joins).
//   - Plan: docs/implementation/plan.md#p32-data-and-model-repositories
//     and #p9d-modular-monolith-migration, epic WEB
//     (https://github.com/weaveplatform/artifactweave/issues/944).
//   - https://github.com/weaveplatform/artifactweave/issues/778,
//     https://github.com/weaveplatform/artifactweave/issues/1084,
//     https://github.com/weaveplatform/artifactweave/issues/1090 and
//     https://github.com/weaveplatform/artifactweave/issues/1247
//
// # Status
//
// RUN-05 (#2365) CRAN packages bypass the bounded-body deadline.
//
// Implemented P9c, which delivered the plan's P32 group (issues #777 to
// #780 and #789), as the server root's cran.go, cran_upload.go and
// cran_archive.go. P9d made it the CRAN partial strict server with its own
// upload route registrar (WEB-08), and moved it here (WEB-15).
//
// # Testing
//
// The tests call the protocol's code without the router, over in-memory
// stores (fixture_test.go, which keeps the names of the root fixtures the
// tests used):
//
//   - cran_test.go: the kit's CRAN source request checks the published
//     index and archive, and a local repository's -cache alias reads no
//     index.
//   - cran_routes_test.go: the read authority behind each listed package,
//     the source request's compressed index and Windows binary, and an
//     upload without a store or an authenticated caller.
//   - cran_archive_test.go: an archive deleted after the listing is not
//     moved back, and a migration over more than a page of items is
//     cancelled, then completed through the archive migration operation.
//     Its requests run through the artifacts module's item routes and the
//     artifactory strict handler with the CRAN partial alone.
//   - cran_nosource_test.go: remote reads, direct and through a virtual
//     repository, on a server built without a remote source service.
//
// The route suite test/server/artifacts/cran checks the protocol through
// the router, the download policy's answers and the packages it keeps
// listed among it, and the @cran acceptance partition
// (test/acceptance/features/cran.feature) is the native R evidence.
package cranhttp
