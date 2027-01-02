// Package swifthttp serves the Swift Package Registry API on Artifactory's
// /artifactory/api/swift/{repo} prefix, on Swift local, federated, remote
// and virtual repositories: a package's release list, a release's
// metadata, its manifests and source archive, the identifier lookup, and
// publishing a release. Archive validation and the identity rules are the
// format package's (artifacts/ecosystem/swift); this package answers HTTP
// with them.
//
// # Role
//
// artifacts module, ecosystem layer: the native Swift Package Registry API
// of the Swift slice. It is named swifthttp so that it does not shadow
// net/http. Outside tests, only its own http subtree, the module's http
// adapters and app may import it (decision 0044, dependency rule 9).
//
// # Inputs
//
//   - Driving: the server, which mounts Protocol through the router kit
//     (pkgroute) for repositories of package type swift. JFrog's reindex
//     operation, /api/swift/{repoKey}/reindex, is served beside the
//     protocol, not by it.
//   - Driven: the router kit (pkgroute.Kit), whose store (pkgroute.Store)
//     the handlers also reach through DB(), and which resolves the
//     repository and the caller, checks permissions, reads the package
//     index, items, their properties and blobs, stores a published archive
//     through the item service, where the format's hooks admit it, builds a
//     virtual repository's member requests, serves items and writes errors;
//     the remote source service, which fetches a remote's upstream release
//     lists, release metadata, manifests and archives into the remote
//     cache; and the format package, whose rules check every identity and
//     archive.
//
// # Outputs
//
//   - Protocol and Options: the routes, the source of each repository
//     class, the reserved reindex operation and the Swift registry error
//     profile (RFC 7807 problem JSON with Content-Version 1, which SwiftPM
//     needs before it shows an error's detail).
//   - Answers, with Content-Version 1: a release list whose URLs name this
//     repository; a release's metadata, with its source archive's SHA-256
//     and the metadata its publisher gave; a manifest, Package.swift or the
//     one for a swift-version, with Link headers to the alternates, or 303
//     to Package.swift when that version has none; the source archive; the
//     identifiers of the packages that declare a repository URL, or 404;
//     and 201 with the release's URL for a publish.
//
// # Invariants
//
//   - A path segment must be canonical, without escapes, semicolons,
//     backslashes or NUL (400), and only the identifier lookup and a
//     manifest's swift-version take a query (400).
//   - Local and federated repositories publish, with PUT
//     /{scope}/{name}/{version}, and a virtual repository publishes into
//     its default deployment repository, or answers 405 with Allow: GET
//     without one (decision 0008, R6); a remote answers 405. Publishing
//     needs write permission on the archive's path in the repository the
//     release lands in. The multipart form carries one source-archive part,
//     binary or base64, of at most 512 MiB (413), and an optional metadata
//     JSON object of at most 64 KiB, of which a release keeps 900
//     characters: a longer description is cut, and longer metadata without
//     it is refused (400), as captured on JFrog 7.184.0; a signed release is
//     refused (422) until signatures are validated, an invalid archive, an
//     empty one included, is refused (422), and a stored release is never
//     replaced (409).
//   - Release lists show only the releases the caller may read; a stored
//     release whose archive is gone is not listed.
//   - A remote filters upstream release lists by the caller's permissions,
//     takes release metadata only with exactly one valid source-archive
//     resource, delivers an archive only when it validates and matches that
//     resource's SHA-256, and rechecks the caller's read when it delivers.
//   - The identifier lookup compares URLs exactly and names a package only
//     to a caller who may read a release that declares the URL, or, on a
//     remote, the package's folder. An unknown URL and a package the caller
//     may not read get one 404. Where the caller may read nothing in a
//     repository that is not virtual, it answers, 401 to an anonymous
//     caller, before any search or upstream request. An upstream's answer
//     loses what is no valid identifier. One answer names at most
//     swiftfmt.MaxIdentifiers packages.
//   - A virtual repository reads its members through the package
//     handlers' walk (pkgroute.Collect, decision 0008): nested virtual
//     repositories flattened, cycles and duplicates skipped, in 7.x's
//     effective order. Release lists merge (swiftfmt.Releases), the first
//     member that holds a version supplies it, and manifests are served
//     without the member's Link headers and with redirects onto the
//     virtual URL. Each member decides Read on what it serves; a member
//     that misses, refuses, may not be read or whose upstream fails is
//     passed over, the last with a warning in the log
//     (pkgroute.Kit.WarnPassedOver) [I], and none answers the registry's
//     404.
//   - The download policy (decision 0032) is checked after Read
//     permission. A blacked-out local or federated repository refuses
//     every read, the release list, release metadata and Package.swift at
//     the requested path before anything is computed; patterns refuse only
//     a release's archive, which the list, the metadata and Package.swift
//     still name, local and remote alike. An archive refused answers the
//     policy's own 404 and message, with no archive header. A virtual
//     repository's own patterns refuse an archive with "No repository found
//     to serve the request", and a member that refuses an archive, remote
//     ones included, is passed over. They refuse a publish of the archive
//     too, with 404, to a caller who may publish it.
//   - Statuses and error texts stay byte-identical.
//
// # References
//
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (the router kit and format handlers); decision 0007:
//     docs/research/decisions/0007-remote-repositories.md (remote
//     repositories).
//   - docs/testing/swift.md (connecting SwiftPM, the native operations,
//     signed releases and the evidence), and docs/client-recipes/swift.md
//     (the client recipe, whose evidence is swift_test.go, remote_test.go
//     and problem_test.go).
//   - JFrog Swift repositories:
//     https://docs.jfrog.com/artifactory/docs/swift-repositories, and the
//     Swift Package Registry specification:
//     https://github.com/swiftlang/swift-package-manager/blob/main/Documentation/PackageRegistry/Registry.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (ecosystem/swift) and "Package mapping" (the mapping
//     row).
//   - Plan: docs/implementation/plan.md#p30-language-package-repositories
//     and #p9d-modular-monolith-migration, epic ECO
//     (https://github.com/weaveplatform/artifactweave/issues/943).
//   - https://github.com/weaveplatform/artifactweave/issues/766,
//     https://github.com/weaveplatform/artifactweave/issues/1048 and
//     https://github.com/weaveplatform/artifactweave/issues/1089
//   - https://github.com/weaveplatform/artifactweave/issues/1278 (the
//     errors' Content-Version) and
//     https://github.com/weaveplatform/artifactweave/issues/1235 (an empty
//     archive).
//   - https://github.com/weaveplatform/artifactweave/issues/2885 (the
//     identifier lookup) and
//     https://github.com/weaveplatform/artifactweave/issues/2901 (the
//     length of metadata).
//
// # Status
//
// RUN-05 (#2365) Swift releases bypass the bounded-body deadline.
//
// Implemented P9c, which delivered the plan's P30 group (issues #762 to
// #768). Moved here in P9d. Errors carry Content-Version 1 (#1278), and an
// empty source archive is refused as invalid, not as too large (#1235).
//
// # Testing
//
//   - swift_test.go: native publish and read, malformed archives and
//     identities, the identifier lookup, and delete, restore and reindex;
//     and the SwiftPM client's anonymous and authenticated publishing
//     (TestAccSwiftPMAnonymousPublish, TestAccSwiftPMAuthenticatedPublish).
//   - remote_test.go: the remote's cache, offline reads and permissions,
//     absent or invalid checksums, a virtual repository's local-then-remote
//     order, and the SwiftPM client against remote and virtual repositories
//     offline (TestAccSwiftPMRemoteVirtualAndOffline).
//   - coverage_test.go: refused publish forms and writers, manifest
//     alternates and queries, bad remote representations, virtual member
//     refusals and failures, stale or unreadable releases, and read aliases
//     and authorization.
//   - cache_fence_test.go: input and cancellation bounds, and the cached
//     metadata's blob and permission fence.
//   - policy_test.go: the download policy on local, remote and virtual
//     reads: blackout, patterns on one archive, members passed over or
//     left out, and the virtual repository's own patterns.
//   - metadata_test.go: metadata of more than 900 characters, shortened or
//     refused.
//   - problem_test.go: Content-Version 1 on the errors of the handlers,
//     the authentication middleware and the request limiter through the
//     production router, and none on the reindex operation's; an empty
//     archive refused as invalid; the archive size limit at its boundary;
//     and SwiftPM printing a refused publish's detail
//     (TestAccSwiftPMPrintsProblemDetails).
//   - identifiers_test.go: the identifier lookup on local, federated,
//     remote and virtual repositories: after a delete, restore, copy, move
//     and reindex, by permission, warm and offline, and with a failing
//     member. remote_test.go's TestAccSwiftPMVirtualLocalRemoteAndPublish
//     resolves a Git URL through it with SwiftPM.
//
// The TestAccSwiftPM tests skip unless ARTIFACTWEAVE_SWIFT_IMAGE names the
// SwiftPM client image or ARTIFACTWEAVE_SWIFT_CLIENT_LOCAL=1 is set with
// swift installed; the acceptance job's SwiftPM step runs them with the CI
// image. The @swift acceptance scenarios drive the package through the
// whole server.
package swifthttp
