// Package itemkit is the item kit: the item helpers that the artifacts
// management handlers and the ecosystem HTTP handlers both call, in one
// package that both can import. It resolves repositories and callers, looks
// items up through local, remote and virtual repositories, serves files
// through the download redirect, reads remote repositories through the source
// boundary, queues and awaits reindexes, and maps the item service's errors
// onto statuses. The composition builds a Kit from Deps and supplies the
// format overlays and the private-path predicate.
//
// # Role
//
// artifacts module, HTTP adapter layer: the shared item kit. The artifacts
// HTTP adapter, the ecosystem HTTP packages (ecosystem/<type>/http) and the
// router in app embed or call it. It never imports app or an ecosystem HTTP
// package. It reaches the access module only through access/api, and the
// configuration module not at all: the descriptor's minimum redirect size
// reaches it as a function in Deps.
//
// # Inputs
//
//   - Deps: the metadata store, through Store: the item service's store
//     (item.Store), in which the kit resolves repositories, reads items and
//     the remote cache and queues work, and over which it builds the item
//     service, with the upload sessions that the Docker REST operations'
//     registry service keeps. Then the blob store, the remote sources, the
//     work queue, the formats and their settings, the access module's API,
//     the redirect policy and the descriptor's minimum size, the logger,
//     the overlays and the private-path predicate, and PackageOptions, the
//     router kit's options, over which Packages builds an overlay's walk
//     through a virtual repository. Protector, which every item service
//     the kit builds asks about promoted files: a kit built without it
//     would let its route replace and delete them.
//   - The request's principal and decider in its context, which the
//     authentication middleware put there.
//
// # Outputs
//
//   - Store, the store Deps.Store holds, which Content returns and each
//     Overlay is handed. It names no access or configuration-module store.
//   - ServeContent: http.ServeContent for the indexes and metadata the
//     package routes build, answered as the download answers a file.
//   - Kit and its methods: GetItem (an item GET or HEAD), ServeFile,
//     RedirectManifest, Items (the item service), Format, ItemCaller,
//     ItemError, MayBeIdentical, Content, InternalError, Log, Reindex,
//     ReindexAs, OperationRepo, Enqueue, Queue, Await, ServeRemoteStream,
//     RemoteDeliveryAllowed, and ForceAuthentication, the router's
//     middleware that challenges a request without credentials to a
//     repository Forced reports.
//   - File name headers: FilenameHeader, ItemDisposition,
//     PackageDisposition, FileDisposition and Browsable, which name a
//     downloaded file as 7.x does, by its repository's content browsing
//     flag, and StreamNames, which names a remote's streamed file so for
//     pkgroute.ServeNamedStream.
//   - Item values and helpers: ItemRequest, ParseItemPath,
//     ParseEscapedItemPath, Found, Download, Lookup, StatusWriter,
//     ResolveRepo, DeployTarget, ItemDeployTarget, NoDeployTarget,
//     ItemCreated, ItemNotFound, MemberRead, OverwriteRefusal, ChecksumsJSON,
//     DownloadURI, SplitRepoPath, NotFoundRepo, View and Forced.
//   - The download's answers, for an overlay to write: Missed, Refused,
//     Mismatched, Rejected, ReadAnswer, RemoteReadError, NotServed and
//     ErrFolderAtPath.
//   - Access, Target and AccessFor: the questions handlers ask the
//     request's permission decider.
//   - Virtual index helpers for the format overlays: Packages, the router
//     kit (pkgroute.ItemKit) whose walk, merge and cache an overlay builds a
//     virtual repository's index with; Access.VirtualReads and VirtualGate,
//     the read through a virtual repository that a caller who may read the
//     path in it or in a member passes (decision 0008, R3); and
//     VirtualRefused, its refusal, hidden as 404 while the repository hides
//     unauthorized resources (R4).
//   - The per-format remote source requests (AlpineSourceRequest and the
//     others), RemoteResource, and ReindexOps, the reindex operations by
//     package type.
//
// # Invariants
//
//   - ForceAuthentication answers 401 "Unauthorized" with the Basic
//     challenge to every request without credentials under
//     /artifactory/<key>/ (not api, ui or webapp), whatever its method or
//     query, when <key> names a Maven virtual repository with
//     forceMavenAuthentication on or a P2 virtual repository with
//     forceP2Authentication on, before the router routes it and whether
//     anonymous access is on or off, as 7.x's force-authentication filter
//     does (OssForceAuthenticationFilter, 7.161.26). While anonymous access
//     is on, the anonymous user's Basic credentials, a blank Basic user name
//     and a Bearer token that does not verify or whose subject is anonymous
//     count as none, as in that filter; any other credential, verified or
//     not, is left to authentication, and so are the values the filter does
//     not class as Basic or Bearer: "Basic Og==", a lowercase "basic" and an
//     empty Authorization header. Only the repository the path names
//     counts, so a format that reads a member through GetItem never asks the
//     member's flag.
//   - GetItem tries Deps.Overlays in order and stops at the first that
//     answers. A format's route takes precedence over the generic lookup and
//     over every overlay after it, so the composition lists them in one
//     fixed dispatch order: agent marketplace, Alpine, Conda, machine
//     learning, Chef, CRAN, Debian, RPM, opkg, P2.
//   - GetItem reads a file a remote's cache does not hold from the
//     upstream, at <url>/<path>, on a remote of every type. Generic, the
//     Maven family and P2 read through their source first, and Debian, RPM
//     and Alpine do for a path the cache does not hold; CRAN and opkg fetch
//     through their overlays. Every other type asks the upstream once the
//     cache lookup has not found the file (getColdRemoteItem), so the
//     lookup's download policy and a format's own refusal answer first. A
//     path the format builds itself keeps the lookup's answer, and an npm
//     remote asks only for a tarball path, <name>/-/<file> [I] (#1507).
//     An archive entry a remote's cache lacks has its archive fetched
//     first, with none of the request's query, matrix parameters or
//     headers, as 7.161.26's RemoteRepoBase.getRemoteZipRepoResource
//     downloads it; a caller who may not fill the cache gets 404 "Could
//     not download '<entry>' from main zip resource", and a remote that
//     stores nothing keeps the lookup's answer [I] (remoteArchive, #1535).
//   - Deps.Private names the paths whose content a checksum deploy may
//     never reuse. Trash and transfer test the format predicates themselves,
//     because each format relocates and archives its private paths by its
//     own rule.
//   - Item lookups, downloads and deploys keep their routes, statuses,
//     error texts and log lines, which clients and log readers rely on. An
//     archive entry whose archive's blob is lost or cannot be read answers
//     500 "internal error", as a file whose blob is lost does, and logs the
//     failure; once the entry's 200 is sent, a failure is only logged. An
//     entry the archive lacks, one too corrupt to read through, or one of
//     a file that is no archive or a corrupt one, answers 404. An entry is
//     otherwise answered as a file's download, with its own checksums and
//     the archive's time, and counts as a download of the archive
//     (https://github.com/weaveplatform/artifactweave/issues/1593).
//   - A GET or HEAD that fails because the store stayed busy answers 503
//     with Retry-After in place of its usual answer, a hosted download's
//     admission included (httpkit.BusyRead;
//     https://github.com/weaveplatform/artifactweave/issues/2913).
//   - DeployTarget is where every route that publishes a file through a
//     virtual repository writes: its local or federated default deployment
//     repository (core/virtual.DeployTarget), and Write is then checked on
//     that repository's path, never the virtual's. Without one it answers
//     7.x's 405 with Allow: GET (NoDeployTarget; decision 0008, R6). The
//     item routes' PUT answers a remote repository or its cache 404
//     (ItemDeployTarget), while the native protocols that call
//     DeployTarget keep their 405 for one (P10's
//     https://github.com/weaveplatform/artifactweave/issues/1534).
//   - GetItem answers a file request, a path not ending in a slash, to a
//     local, federated, remote or cache repository that misses, that the
//     caller may not read or whose file a matrix parameter does not match
//     as 7.161.26's DownloadServiceImpl.respondResourceNotFound does
//     (#1572): the repository's reason and "; Path: '<key>:<path>'", where
//     <path> is the file an archive entry or a checksum names (missed,
//     refused, mismatched). Read is checked on that file before a miss is
//     answered, as checkDownloadIsAllowed checks it before getInfo. A
//     folder request, a member read of a virtual repository (MemberRead)
//     and an entry an archive lacks keep ItemNotFound and httpkit.Denied.
//   - A refused file request, direct or through a virtual repository, is an
//     apierror.Hideable: while the security configuration's
//     hideUnauthorizedResources is on, httpkit.WriteErr and the trace give
//     404 "Resource not found" with the same suffix in its place, as
//     shouldHideUnauthorisedResponse reads that setting for every download
//     (#1903). VirtualReadRefused does the same for the overlays' virtual
//     read gate; a deployment's VirtualRefused is not hidden by it.
//   - The download policy's refusal of such a file request
//     (format.RejectionError.Policy: a blackout, the include and exclude
//     patterns, Maven's release and snapshot handling) takes the same
//     suffix, under the key the request named and for the file a checksum
//     or an archive entry names, with the policy's own status, Maven's 409
//     included (#1630, lookupRefusal): 7.161.26's createUnfoundRepoResource
//     makes an unfound resource of every such refusal. The policy is
//     checked on the file a checksum or an archive entry names, so a
//     refused file's checksum or entry is refused with it. A cached NuGet,
//     PyPI or VCS file is also refused by an exclude that names it where
//     its package route judges it (CheckCached). A request that
//     named a remote's cache takes the reason in the cache's words
//     (asNamed, format.RejectionError.Named), in its answer and its trace,
//     as 7.x's cache repository checks the remote's settings under its own
//     key. A folder request keeps the refusal without a suffix, and in the
//     remote's words, as 7.x answers it through its directory listing.
//   - A read through a virtual repository never asks Read of the virtual
//     repository itself (Access.Admits): its members decide, and its root
//     is readable where any member's is (#1533). The walk (lookupMember)
//     checks each member's download policy, then Read, then the item and
//     its matrix parameters, passing over each member that does not serve
//     the path and keeping the first Read refusal; a file that lacks a
//     matrix parameter the request names serves it only when no later
//     local member, or remote one that synchronizes properties, holds one
//     that carries it (processStandard's closest match). After every
//     member's own copy, a remote member's upstream step reads it as
//     getRemoteItem reads that remote directly, with its own source
//     request, and the route answers what it finds as that read
//     (readRemoteItem, serveRemoteRead): a checksum and an archive entry
//     through the file they name. An upstream miss or failure, an offline
//     or blacked-out remote and the remote's policy pass over it, a Read
//     refusal is kept as any member's, and a refused cache fill or a
//     failure of this server's own reads is answered (upstreamMiss,
//     #1535). A remote member's cache step passes over a copy that has
//     expired by the rule a direct read revalidates it by (copyExpired,
//     remote.Fresh), where the member's upstream step would read it, and
//     that step serves the expired copy when it finds nothing (fallBack,
//     #1641). A file request
//     it finds nowhere answers 7.161.26's respondResourceNotFound
//     (virtual.Answer): 404 "Could not find resource", the first
//     refusal's 403, 404 "Resource not found" under
//     hideUnauthorizedResources, or the 401 challenge to anonymous, each
//     with "; Path: '<virtual>:<path>'"; a virtual repository with no
//     member to search, or whose patterns reject the path, answers "No
//     repository found to serve the request for <virtual>:<path>" with
//     the same suffix. A folder request through it answers the folder
//     index below.
//   - A folder GET or HEAD through a virtual repository, its root
//     included, answers the HTML index of every member's children
//     (listVirtualFolder), as 7.161.26's RepositoryBrowsingServiceImpl.
//     getVirtualRepoBrowsableChildrenData merges them (#1537). Each member
//     whose folder the caller may read lists its stored children, a remote
//     member its cache's and, when it lists remote folder items, its
//     upstream's; the member's patterns and those of every virtual
//     repository on the route (virtualRepoAccepts) filter them, and a
//     Maven group virtual repository hides Maven index paths. A name
//     several members hold shows once, a folder where any member's is one
//     [I], and an upstream acquisition failure leaves only that member's
//     live children out [I]. Trusted source/authority failures abort
//     composition instead, and every final disclosure check must succeed
//     before cached children or other members are shown (#1723). Source
//     failures keep SourceError's response; stored-child and walk errors
//     keep InternalError. Where no member the caller may read holds the
//     folder and no upstream lists it, the request keeps ItemNotFound, and
//     httpkit.Denied when every member that could hold it refused the
//     caller.
//   - An overlay answers the same miss, refusal and mismatch on the item
//     route (#1599), since 7.161.26's RepoFilter sends every GET and HEAD
//     through DownloadServiceImpl whatever the package type: Missed,
//     Refused and Mismatched for its own checks, ReadAnswer for a failed
//     read, and NotServed for a path it has no file for. A folder where
//     the overlay wants a file keeps ItemNotFound (ErrFolderAtPath) [I],
//     and a remote's revalidation keeps pkgroute.SourceError's answer.
//     ReadAnswer answers a cache fill the caller may not make, one the
//     storage quota refused and an assumed-offline upstream as the item
//     route does (remoteMissAnswer, #1587, #2497, #1601); an overlay's own index read keeps the source's failure
//     for it with RemoteReadError, and a package found through its index
//     answers a refused fill of the index for its own path [I].
//   - ?trace asks the overlays first, as GetItem does (#1595): 7.161.26's
//     RepoFilter.doGetOrHeadRequest answers ?trace by running the download
//     itself under a TraceLoggingResponse. The overlay runs against a
//     writer that records its status and error and refuses content;
//     ServeContent, ServeItemFile, an archive entry's download and
//     RemoteDeliveryAllowed record what they found and serve, redirect and
//     count nothing, and a remote stream is closed unread. A read the
//     overlay makes through GetItem is decided, not traced again, and a
//     path no overlay answers keeps the generic trace. A direct request's
//     refusal by the download policy is traced in 7.161.26's words
//     ("Download denied (<reason>) - returning un-found resource", then
//     "Responding with unfound resource" whatever its status), a virtual
//     repository's own refusal as getInfoFromSearchableRepositories logs
//     it, and a file's matrix parameters as DbStoringRepoMixin.getInfo
//     matches them, as the walk does (#1630). 7.x traces no folder
//     request, so a folder's refusal keeps "Request is forbidden by
//     <key>".
//   - A file download, streamed, redirected or from a remote's stream,
//     answers If-None-Match and If-Modified-Since as 7.x's download does
//     (pkgroute.FileNotModified): one If-None-Match line at a time, less a
//     W/ prefix and its quotes, equal to the file's SHA-1, or to its MD5
//     when X-Artifactory-If-None-Match-MD5 asks, so neither "*" nor a list
//     on one line matches; If-Range as http.ServeContent does; a range past
//     its end with 416, Content-Range alone and no body; and it ignores
//     If-Match and If-Unmodified-Since, which Artifactory's download never
//     evaluates. Every index or metadata document a package route
//     builds, through ServeContent, ignores those two as well and keeps
//     http.ServeContent's other answers, and a HEAD of one answers 200 with its
//     whole length whatever Range it sends. A checksum file, local, virtual
//     or remote, answers as 7.x's download answers one: an If-None-Match
//     naming its file's SHA-1, or an If-Modified-Since its file has not
//     changed since, answers 304 with the file's headers, If-Match and
//     If-Unmodified-Since are never read, a HEAD answers 200 with the
//     checksum's length and the file's headers, and a GET sends the
//     checksum alone, dated now, with Range applied whatever If-Range says
//     and a 416 without a body. On a remote of any type whose files the
//     item route reads, a checksum file whose file the cache does not hold
//     is answered from the file's info, the upstream's answer to one HEAD,
//     and the file is not kept, as 7.x's RemoteRepoBase.getChecksum answers
//     it. On a remote that stores artifacts locally, the remote's checksum
//     policy reads the info, so only pass-thru finds a value, the one the
//     upstream declared. On a Maven-family remote that stores nothing, and
//     on a generic remote with retrieveSha256FromServer for any algorithm,
//     the upstream's own <file>.<alg> answers next: its first checksum.
//     With no value the answer is 404 "Checksum not found for <file>". CRAN
//     and opkg checksum requests reach this answer only for a file their
//     routes fetch (fileChecksumRoute), and P2's only for a classified file.
//     A folder listing and an archive entry keep their own answers.
//
// # References
//
//   - Decision 0004: docs/research/decisions/0004-storage-sql-metadata-and-blobs.md
//     (the item model and content-addressed blobs).
//   - Decision 0007: docs/research/decisions/0007-remote-repositories.md
//     (remote delivery through the source boundary).
//   - Decision 0029: docs/research/decisions/0029-cdn-delivery-and-download-redirect.md
//     (the redirect policy and its minimum size).
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (format routes before the generic lookup).
//   - Decision 0006:
//     docs/research/decisions/0006-authorization-native-permission-model.md
//     (the permission checks).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Dependency rules": a module reaches another only through its api).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (artifacts/adapters/http).
//   - https://github.com/weaveplatform/artifactweave/issues/1075 and
//     https://github.com/weaveplatform/artifactweave/issues/1090
//   - https://github.com/weaveplatform/artifactweave/issues/1314 (the
//     preconditions a download ignores), with
//     https://github.com/weaveplatform/artifactweave/issues/1438 (the
//     documents the package routes build),
//     https://github.com/weaveplatform/artifactweave/issues/1436 (remote
//     checksum files),
//     https://github.com/weaveplatform/artifactweave/issues/1362 (local
//     checksum files), and
//     https://github.com/weaveplatform/artifactweave/issues/1476 (a Maven
//     remote's checksum file for a file the cache does not hold), and
//     https://github.com/weaveplatform/artifactweave/issues/1495 (the same
//     answer on a remote of every type).
//   - https://github.com/weaveplatform/artifactweave/issues/1435 (Force
//     Authentication on the item routes); JFrog's virtual repository
//     settings, https://docs.jfrog.com/artifactory/docs/virtual-repositories,
//     and maven-repositories, "Force Authentication on Virtual Maven
//     Repositories".
//
// # Status
//
// RUN-02 (#2363) keeps stored RPM keys readable when the request limit changes.
//
// Implemented P1 to P9c as the server root's item routes and helpers;
// split out as the item kit in P9d (WEB-06), which also narrowed its store
// to Store (ART-22). P10 gave DeployTarget 7.x's answers for a virtual
// repository and the item routes' PUT its own for a remote one (#1534),
// the walk through a virtual repository its remote members' upstream
// steps (#1535) and their caches' expiry (#1641), a virtual repository's
// folder index every member's children (#1537), and the format overlays
// the walk, merge and cache of the package handlers for a virtual
// repository's index (Packages, VirtualGate; #1551).
// P17 (HOOK-01, #2256) added the download gates (download_gate.go):
// beforeDownload in serveFile, serveRemoteStream and getArchiveEntry, the
// item route's BEFORE_DOWNLOAD_REQUEST with its rewrite, and GateDownload
// for the protocols and the registry. HOOK-03 (#2258) added GateWrites
// (write_gate.go), the router middleware that hands the item services' write
// gates each write request's headers and answers their warnings, and the
// item services Kit.Items builds carry the gate. HOOK-09 (#2264) added the
// download-outcome seam (download_outcome.go): TrackDownloads, the router
// middleware that watches a download's answer while an AFTER_DOWNLOAD or
// AFTER_DOWNLOAD_ERROR worker is enabled, GateDownload recording the file
// it gates, and the item route recording a readable file's miss and a
// checksum request. HOOK-10 (#2265) added TrackRemoteReads
// (remote_hooks.go), the router middleware that hands a GET or HEAD's
// request facts and warning carrier to the remote retrieval policy while a
// remote Worker is enabled; HOOK-11 (#2266) extended it to the four
// ALT_ actions.
//
// # Testing
//
// kit_test.go tests the kit over the in-memory world of kittest, without a
// router: the overlay order, the private-path default, the error mapping and
// the lookup through a virtual repository. answers_test.go tests the
// download's answers, the download policy's refusal with its path and its
// trace step among them. busy_read_test.go tests a download from a busy
// store, and an archive entry from a remote that a busy store kept from
// storing the archive, asked for directly and through a virtual repository.
// access_test.go tests AccessFor,
// and Forced, ForceAuthentication's branches and the credentials it counts
// as none over an in-memory store, and which paths a remote's -cache alias
// reads through the remote source (aliasRemoteMetadata); remote_fill_test.go
// the answers to a refused cache fill and an assumed-offline miss
// (remoteMissAnswer); remote_member_test.go a walk's upstream steps over
// a fake remote source: each failure it passes over or answers, a found
// file, a checksum and an archive (upstreamMiss, fileStep, archiveStep,
// remoteArchive); virtual_listing_test.go a virtual
// repository's folder index, its merge, filters, misses and store faults;
// virtual_listing_fence_test.go separates acquisition fallback from initial
// and final current-authority failures;
// virtual_read_test.go the read gate through a virtual repository, its
// refusals and Packages;
// redirect_test.go the signing-failure
// throttle, the descriptor's minimum redirect size, the request copy
// without the preconditions a download ignores, the request the download
// reads, ServeContent, the checksum file's answers, the browser and
// content browsing rules of a download (download_headers.go), and that no
// ecosystem handler but Docker's calls http.ServeContent directly; they share one
// file because tools/citestselection lists this package's test files by
// name. kittest.WantDownloadConditionals checks a package route's
// built documents from its own package's tests. The route suites under
// test/server/artifacts and the router's guards in app reach the rest
// through the router. download_gate_test.go tests the gates over a router:
// no gate asked without a worker, the refusal before the redirect, the 304
// and the count, HEAD, the warning, a virtual repository's member, the
// request gate's rewrite and the archive entry and remote stream sites;
// download_sites_test.go keeps the inventory of handler sites that serve
// content, each gated or generated (TestUnitDownloadSitesAreGated), and
// that the after-download seam is the gate's entry
// (TestUnitAfterDownloadSeamIsTheGate). download_outcome_test.go tests the
// seam over a router with a fake hook: each status's classification, an
// interrupted stream, a redirect, a virtual repository, the refusals that
// stage nothing, and no allocation without workers. remote_hooks_test.go
// tests TrackRemoteReads: nothing wrapped or allocated without workers,
// the request facts and warnings with them.
package itemkit
