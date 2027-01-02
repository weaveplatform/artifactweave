# 0008: Virtual repositories

Status: Accepted (2026-12-10)

Implementation status (2026-12-10): **virtual behaviour delivered in P10** ([P10 sign-off](../../testing/phase10-signoff.md)).
The Build status row reads "Implementation delivered; qualification in progress" while [QUA-01](https://github.com/weaveplatform/artifactweave/issues/2378) reconciles the final combined-main evidence.
P28 and the named format phases own the remaining client contracts, and P35 owns multi-node cache coordination.
P19 owns the Artifactory comparisons on [#216](https://github.com/weaveplatform/artifactweave/issues/216).

Checked against: **Artifactory 7.161.32** on 2026-10-17 ([research 25 section 11](../25-npm.md#11-artifactory-7x-check), [#341](https://github.com/weaveplatform/artifactweave/issues/341)). Rules R1 to R11 amended on 2026-11-15 against the Artifactory 7.161.26 sources, JFrog's documentation, the 7.x release notes and public Jira ([#1530](https://github.com/weaveplatform/artifactweave/issues/1530)).

## Context

A virtual repository aggregates local, remote and other virtual repositories under one
URL. Clients resolve through it and, for most formats, publish through it. Artifactory
searches local members before remote caches and remote caches before remote upstreams
(R1), writes to the `defaultDeploymentRepo` (R6), merges per-format metadata across
members and, for some package types, caches the merged result for
`virtualRetrievalCachePeriodSecs` (R8).

## Decision

`internal/artifacts/core/virtual` holds the shared engine, as decision
[0044](0044-modular-monolith-migration.md) and the target layout
([5-modular-monolith](../architecture-options/5-modular-monolith.md#remote-and-virtual-repositories))
place it. `resolve.go` handles member order and final download answers. `deploy.go`
resolves the `defaultDeploymentRepo`. `merge.go` defines the `Merger` contract and
`cache.go` applies `virtualRetrievalCachePeriodSecs`. Each format's merge lives in
`internal/artifacts/ecosystem/<type>/virtual.go`.

Rules R1 to R11 are Artifactory 7.x's, and P10 implements them. The P10 delivery
tickets are merged; the [qualification record](../../testing/phase10-signoff.md)
maps their evidence and remaining final-gate work. The P9c sections below retain
their historical scope; the delivered P10 rules and current format guides take
precedence where adoption changed an adapter. Each rule names
its sources. Class names and line numbers are 7.161.26's, under
`backend/core/src/main/java/org/artifactory/` unless another path is given. **[I]** marks
an answer that no source settles; #216 lists each one for the comparison in P19.

### R1. Member order

A virtual repository searches its real members in six groups:

1. local and federated members with `priorityResolution`;
2. the caches of remote members with `priorityResolution`;
3. the upstreams of remote members with `priorityResolution`;
4. the other local and federated members;
5. the other remote members' caches;
6. the other remote members' upstreams.

Within a group the order is the configured order after nested virtuals are flattened depth
first (R2). A remote listed before a local is therefore searched after it, unless only the
remote has `priorityResolution`. Package handlers walk the same list and leave the caches
out while remote members remain in it, so each remote is asked once. RubyGems native
handlers use this package order without the priority groups.

A remote's cache step checks the copy it finds for expiry. An expired copy is not found
there, so a later cache's fresh copy wins. Otherwise the remote's own step revalidates the
file, and serves the expired copy when the remote does not find it. An offline remote's
copies never expire, and neither does a release. This server judges a copy expired by the
rule a direct read of the remote revalidates it by (`remote.Fresh`)
([#1641](https://github.com/weaveplatform/artifactweave/issues/1641)).

Sources: `repo/virtual/VirtualRepositoriesResolver.assembleSearchRepositoriesList` 104-143,
over `VirtualRepositoryConfigResolverImpl.getRepoConfigs` 61-90, which lists every local
and federated member before every remote one; `repo/db/DbCacheRepo.getInfo` 127-149 and
`isExpired` 235-245; `repo/RemoteRepoBase.internalGetInfo` 517-555; `ph/PackageRepoServiceImpl.getSubRepositories`
318-339; JFrog's [Virtual Resolution Order](https://docs.jfrog.com/artifactory/docs/virtual-repositories#virtual-resolution-order):
"local repositories first, then remote repository caches, and finally remote repositories
themselves", each in "the order in which they are listed in the configuration".

### R2. Nesting, cycles and duplicates

One set of visited virtual keys spans the whole walk, the requested virtual's own key
included. A virtual reached a second time, through a cycle, a diamond or as its own member,
is skipped without an error. A real member reached twice keeps its first position. When the
request names a path, a nested virtual whose own include or exclude patterns reject it is
dropped with its members. 7.x has no cycle refusal at save time: its code saves a cycle and
JFrog's page only warns "Be careful not to create an infinite loop of nested repositories".
Whether the UI or the REST validator refuses one is **[I]**.

This is the effective-member walk. Search consumers that evaluate each permitted route
through the graph use the [route-aware walk](../../implementation/virtual-traversal.md#one-traversal-two-policies).

Sources: `repo/virtual/VirtualRepositoryConfigResolverImpl.VirtualConfigResolverHelper.resolve`
109-143; `repo/virtual/VirtualResolverRequestFilter.accepts` 90-109 and `comparePaths`
111-128; the "Nesting" part of JFrog's
[Virtual Repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories) page.

### R3. Fall-through and the final status

Every member miss passes over to the next member: not found, a member's blackout or pattern
refusal, an offline remote and a Read denial alike. The first member that has the item
answers. A file whose properties conflict with a matrix parameter of the request passes over
like a miss (`PropertiesImpl.matchQuery`'s `CONFLICT`); one that lacks a parameter the
request names (`NO_MATCH`) is only the closest match: the walk looks on in local members, and
in remote members that synchronize properties, for a file that carries it, and answers the
closest match when none does (`processStandard`'s `closestMatch` and
`isNotSynchronizeProperties` 479-481). On the item routes, and on the Maven routes, a walk that finds nothing answers 403
only if a member denied Read, and otherwise 404 `Could not find resource`. Package handlers
count a member the caller cannot read as not found, so they answer their own not-found and
never 403: [7.146.25](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-714625-self-managed)
fixed NuGet V2 (RTDEV-88743, "An unreadable constituent is now treated as 'not found'
during virtual resolution"), [7.146.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed)
a Docker push's tag check (RTDEV-81046), and
[RTFACT-30175](https://jfrog.atlassian.net/browse/RTFACT-30175) the Docker catalog. 7.x's npm
and Go handlers are closed code, so that they answer the same is **[I]**. A remote member
whose upstream answers 401, 403 or 5xx, or cannot be reached or times out, is passed over
and never counts toward the 403: 7.161.26's `HttpRepo.shouldReturnUnfoundResource` makes
every upstream answer to the info request but 200 and 204 an unfound resource with status
404 (206 and 416 count as success with `useRangeForReplacedGet`), and
`RemoteRepoBase.handleGenericException` marks the remote assumed offline and returns an
unfound resource for a connection failure or timeout of a remote without `hardFail`, which
`processStandard` passes over like any miss ([#1535](https://github.com/weaveplatform/artifactweave/issues/1535)). The
package handlers' shared walk does the same (`pkgroute.PassedOver`,
[#2502](https://github.com/weaveplatform/artifactweave/issues/2502)); that 7.x's closed
package handlers do is **[I]**. Two exceptions in 7.x: an upstream 403 that carries
`X-Artifactory-Id` or Xray headers is a curation or Xray block
(`HttpRepo.assertNotBlockedByCurationOrXray`), and a remote with `hardFail` turns a
connection failure or timeout with no expired copy into a `RuntimeException` that stops
the walk. artifactweave stops there too
([#2515](https://github.com/weaveplatform/artifactweave/issues/2515), `source.HardFailure`):
no catch on the way up takes it (`ArtifactoryVirtualDownloadStrategy.processStandard`,
`VirtualRepo.getInfo`, and `DownloadServiceImpl.processDownloadInternal`, which catches only
`IOException`), so `RepoFilter.doDownload` answers 500 `Could not process download request:
<remote>: Error in getting information for '<path>'.` **[S]**, for a direct read of the
remote as for a virtual over it. A `hardFail` member that holds an expired copy serves it
and the walk stops there: 7.161.26's `RemoteRepoBase.handleGenericException` throws only when no expired copy is cached, and `internalGetInfo` returns the expired copy for any unfound upstream answer **[S]**, although JFrog's docs say `hardFail` fails immediately. An upstream's own HTTP answer, a 5xx included, is still an
unfound resource, and a remote already assumed offline is not asked, so neither stops the
walk. The package handlers' shared walk, the item route's and Docker's manifest, blob and
tag-list walks stop with the same 500. JFrog 7.184.0 was captured doing so for plain files,
gems and `maven-metadata.xml`, but not for a document merged from the members, such as an npm
packument or a Debian `Packages`, which passes the member over. There artifactweave keeps the
500, confirmed by the maintainer on 2027-01-01: a silently shorter document can make a client
resolve another version, which `hardFail` is set to prevent
([DV-229](../../implementation/deviations.md#api-behaviour)). A
cache fill that the storage quota refuses is no miss: the walk has
already found the file when `RemoteRepoBase.downloadAndSave` refuses to keep it, so the
virtual repository answers that 413 (decision
[0007](0007-remote-repositories.md), [#2497](https://github.com/weaveplatform/artifactweave/issues/2497)).

A document of the whole repository is not one package's, so the not-found above does not
apply to it: a virtual repository serves it only to a caller who may read the root of some
member, refuses anyone else with 403 (401 for an anonymous caller), and checks its own
patterns first (R5) (`pkgroute.Kit.RequireRoot`). These are the RubyGems spec indexes and
metadata, the LuaRocks manifest, the Bower package list and search, CocoaPods' `all_pods.txt`,
its `all_pods_versions_*` shards, `CocoaPods-version.yml` and `deprecated_podspecs.txt`, and
Composer's `packages.json`; pub and Swift serve none. 7.x's gate for the root of a virtual is
`AuthorizationServiceBase.computeUserHasPermissionsOnRepositoryRoot` 1047-1078 (Read on the
root of any member), and its native browser refuses a virtual's listing when no member is
readable (`BaseBrowseNativeService.isItemListEmptyDueAnonymousMissingPermission` 281-318).
Which of the closed package handlers ask it is **[I]**
([#1652](https://github.com/weaveplatform/artifactweave/issues/1652)). A package's own
document keeps the not-found.

Sources: `repo/virtual/ArtifactoryVirtualDownloadStrategy.processStandard` 209-260;
`repo/db/DbLocalRepo.checkDownloadIsAllowed` 212-219 and
`repo/RemoteRepoBase.checkDownloadIsAllowed` 744-758 (R10);
`repo/HttpRepo.shouldReturnUnfoundResource` and `RemoteRepoBase.handleGenericException`
(upstream failures).

### R4. Hiding unauthorized resources

When the virtual's `hideUnauthorizedResources` (default false) or the global security setting
of that name is on, a 401 or 403 that the item download walk would answer becomes 404
`Resource not found; Path: '<repoPath>'`. Otherwise an anonymous caller who would get 403
gets the 401 challenge; the challenge's body is **[I]**, since `sendAuthorizationRequired`
is closed code: artifactweave writes `Unauthorized`, as 6.20's
`HttpArtifactoryResponse.sendAuthorizationRequired` does and as a direct request's challenge
does ([0032](0032-package-format-handlers.md#decision)).

The global setting is the descriptor's `security.hideUnauthorizedResources`, which the
access module stores and the item routes read at each refusal
([#1903](https://github.com/weaveplatform/artifactweave/issues/1903)). Since
`shouldHideUnauthorisedResponse` reads it for whatever repository a download names, it
hides a local, remote or remote-cache file's refusal too, not only a virtual walk's
([research 06](../06-system-configuration-and-descriptor.md#hiding-unauthorized-resources)).

Sources: `engine/DownloadServiceImpl.respondResourceNotFound` 1465-1497,
`shouldHideUnauthorisedResponse` 1499-1518 and `shouldSendAuthRequired` 1460-1463;
`base/common/src/main/java/org/artifactory/repo/VirtualRepositoryConfigurationImpl` line 74;
JFrog's [Hide Existence of Unauthorized Resources](https://docs.jfrog.com/administration/docs/security-configuration#hide-existence-of-unauthorized-resources).

### R5. Include and exclude patterns

The virtual's own patterns are checked first, on the request path, and apply to
administrators too. When they reject the path no member is searched, and the answer is 404
`No repository found to serve the request for <key>:<path>`. Each nested virtual's patterns
then drop that virtual (R2), and each real member's own patterns apply to that member alone:
a member whose patterns reject the path is passed over (R3). Merged listings and indexes are
filtered by the patterns before they are paged
([RTFACT-26524](https://jfrog.atlassian.net/browse/RTFACT-26524) for the Docker catalog,
[RTFACT-29600](https://jfrog.atlassian.net/browse/RTFACT-29600) for PyPI,
[RTFACT-30802](https://jfrog.atlassian.net/browse/RTFACT-30802) for Terraform).

An Alpine, Debian or Opkg index names every package of the members whose index the caller
may read, one the caller may not download included, whether the repository is local, remote or
virtual: 7.184.0 answers such an index 200 and refuses only the package's GET (captured,
[#2878](https://github.com/weaveplatform/artifactweave/issues/2878)). The index is signed or
named by a signed Release, so it cannot be filtered for each caller. Debian's `Sources` and
by-hash copies follow `Packages`, a virtual Opkg feed, which 7.184.0 does not have, follows the
other two, and a remote member of a virtual repository follows the remote itself **[I]**. A Debian snapshot still takes only the packages its caller may read, and its
indexes are read as before.

Sources: JFrog's [Virtual Repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories)
page ("Include and Exclude Patterns apply to all users, including admin users");
`repo/virtual/ArtifactoryVirtualDownloadStrategy.getInfoFromSearchableRepositories` 158-169;
`repo/RealRepoBase.assertValidPath` 126-143; decision
[0032](0032-package-format-handlers.md#r5-virtual-repositories), R5.

### R6. Writes

An upload to a virtual goes to its `defaultDeploymentRepo`, which is a local or federated
member, and needs Deploy on that repository's path, not on the virtual's. With none set, or
with one that names no local or federated repository, it answers 405 with `Allow: GET` and
`No local repository was configured as local deployment repository for the (<key>) virtual repository.`
before any permission is checked. This holds for a plain, checksum, archive or folder deploy,
so for the checksum deploy that ends the CLI's multipart upload too. The create of a
multipart upload refuses no repository for its class: through a virtual it checks Deploy on
the `defaultDeploymentRepo`'s path, whatever that names, or on the virtual's own path when it
names none, which an administrator always holds and otherwise only a grant on any repository
covers; a caller without it gets 403 `The user is not allowed to deploy to this location`
([#1627](https://github.com/weaveplatform/artifactweave/issues/1627)). An upload begun
through a virtual without a local or federated one fails at that closing checksum deploy
with this 405.
An upload to a remote repository's key, or its cache's, answers 404
`Could not find a local repository named <key> to deploy to.`, the key as the request gave it.
A virtual cannot be another virtual's `defaultDeploymentRepo`
([RTFACT-31328](https://jfrog.atlassian.net/browse/RTFACT-31328) is an open request for it).
A save that sets a remote or virtual repository, the virtual itself included, as the
`defaultDeploymentRepo` answers 400
`Cannot set repository reference '<ddr>' as the default deployment repository for virtual repository '<key>' since it is not a local repository`
**[I]**: 7.161.26 fails that save on a remote with a `ClassCastException` and drops a virtual
silently (`base/config/.../descriptor/repo/VirtualRepoDescriptor` 357-361), neither of which
is meant, while its UI keeps only a local or federated one (`RepoConfigDescriptorBuilder`)
and JFrog's deploy page says to "set one of the local repositories aggregated by the virtual
repository as the default deployment target". The other save rules for the
`defaultDeploymentRepo` are R11's.
A package protocol's own delete through a virtual reaches the `defaultDeploymentRepo` and no
other member, asking Delete there, as captured on JFrog 7.184.0: gem yank, `conan remove` and
NuGet's `DELETE {id}/{version}`. Without one each answers 400, with its own text, not the 405
of a deploy.
DELETE of a path through a virtual answers 404 with an empty body, since 7.x deletes only in local,
federated and cache repositories
([RTFACT-26096](https://jfrog.atlassian.net/browse/RTFACT-26096) is an open request to
forward it). Copy or move into a virtual is refused with
`Target repository <key> is a virtual repository. <copy|move> to virtual repositories is not allowed.`,
into a remote with `... is a remote repository. <copy|move> to remote repositories is not allowed.`
and into a cache with `... is a cache repository. <copy|move> to cache repositories is not allowed.`
Only a remote that stores artifacts locally has a cache, so another `<key>-cache` does not
exist. The status is **[I]**, inferred 400 from the `IllegalArgumentException` these throw,
and so is the envelope: artifactweave keeps the copy and move routes' `messages` report,
which JFrog's Copy Item and Move Item pages document for their 400s
([RTFACT-17750](https://jfrog.atlassian.net/browse/RTFACT-17750) saw a 409 on 7.11).
Copy or move out of a virtual, and properties set through one, keep their 400 **[I]**: 7.x's
code for them is closed, and its documentation names local and local-cached repositories
alone ([RTFACT-29704](https://jfrog.atlassian.net/browse/RTFACT-29704)).

Sources: `util/UploadServiceUtils.getTargetRepository` 248-261;
`engine/UploadServiceImpl.sendInvalidTargetRepositoryError` 337-352 and
`assertValidDeployPathAndPermissions`;
`repo/webdav/methods/DeleteMethod.handle` 75-83;
`repo/service/mover/RepoPathMover.throwExceptionIfTargetRepoIsForbidden` 121-138;
`repo/service/RepositoryServiceImpl` (a cache registered only for a remote that stores
artifacts locally); `MultipartUploadResource` and `MultipartUploadServiceImpl.generateToken`
and `getRepoPath` 80-119; `security/AuthorizationServiceBase.hasPermission` 298 (an
administrator), and `LegacyAuthorizationServiceImpl.hasMatchingRepoKey` 825-836 and
`AuthorizationServiceImpl.createArtifactPermissionScope` 682-687 (a virtual's key, or one no
repository has, matches only a grant on any repository or on that key);
JFrog's
[Configure Virtual Repositories for Deployment](https://docs.jfrog.com/artifactory/docs/deploy-artifacts#configure-virtual-repositories-for-deployment).

### R7. Requests from another Artifactory

`artifactoryRequestsCanRetrieveRemoteArtifacts` (default false) is about requests from
another Artifactory, not about requests between repositories of one instance. A request
comes from another Artifactory when it carries `X-Artifactory-Originated` or
`Origin-Artifactory`. While the flag is false, such a request skips the upstreams of remote
members, and their caches are still searched. artifactweave's upstream requests send both
headers, so a downstream artifactweave or Artifactory recognises them; the form of the host
id they carry is **[I]**. A download whose `X-Artifactory-Originated` holds more than one
value, one of them this node's host id, answers 404
`Recursive call detected for '<request>'. Returning nothing.` JFrog's page says the flag is
"Relevant for all package types except Swift, Terraform, and Composer". A Smart Remote keeps
its own loop guard ([Smart Remote synchronization](../../operations/smart-remote.md)).

Sources: `repo/virtual/VirtualRepositoriesResolver.addRemoteRepo` 145-159;
`base/common/src/main/java/org/artifactory/webapp/servlet/HttpArtifactoryRequest.isFromAnotherArtifactory`
102-105 and `isRecursive` 107-123; `engine/DownloadServiceImpl` 379-385;
`repo/HttpRepo.addDefaultHeadersAndQueryParams` 1658-1690; "Remote Requests Can Retrieve
Remote Artifacts" on JFrog's [Virtual Repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories)
page.

### R10. A member keeps its own rules

A member reached through a virtual answers under its own permission and download policy,
checked at the member's path (decision
[0032](0032-package-format-handlers.md#download-policy-rules-for-the-native-protocols-2026-11-11-1251), R4
and R5). In the walk 7.x checks a member's blackout and patterns before its Read permission,
so a refusal passes over silently and only a Read denial counts toward R3's 403. A request
to the member itself keeps decision 0032's order, Read first (DV-057). A remote member keeps
its own source rules: offline, blackout, `storeArtifactsLocally`, its retrieval policy, and
Read checked on its `<key>-cache` path. Filling or refreshing its cache from the upstream
also needs Deploy/Cache on that cache path (Annotate for a metadata file): JFrog's
[Permissions](https://docs.jfrog.com/administration/docs/permissions) page says Read on a
remote "only allows downloading from the remote cache", and 7.x checks the deploy path
before it fetches. A caller with Read alone therefore gets only what the cache holds. What
such a caller gets through a virtual for a file only a remote's upstream holds is **[I]**.
[RTFACT-30824](https://jfrog.atlassian.net/browse/RTFACT-30824) (closed without a
resolution) shows a package handler's answer: a read-only user got 404
`Could not find resource` for a PyPI page through a virtual over a Smart Remote that a
deploying user could read. On the item routes the walk finds the file from the upstream's
answer and the fetch is then refused, so the inferred answer is 403
`Rejected artifact download request: User <user> is not permitted to deploy '<path>' into '<remote>-cache:<path>'.`
(the 401 challenge for an anonymous caller). The remote policy checks the deploy path
since [#1587](https://github.com/weaveplatform/artifactweave/issues/1587), and a package
route's merge passes over a member whose fill is refused as over one that misses. Only a
request to the remote itself is told the missing right on a package route
([decision 0007](0007-remote-repositories.md),
[#2878](https://github.com/weaveplatform/artifactweave/issues/2878)).

Sources: `repo/db/DbLocalRepo.checkDownloadIsAllowed` 212-219;
`repo/RemoteRepoBase.checkDownloadIsAllowed` 744-758 and its fetch, which calls
`assertValidDeployPathAndPermissions` (846-855; `repo/service/RepositoryServiceImpl`
2817-2870) on the cache path; `engine/DownloadServiceImpl` 1006-1022;
`repo/RealRepoBase.assertReadPermissions` 145-153.

### Per-format merges

Each format handler implements a merge for its non-unique metadata, as a `virtual.Merger`
over the members' documents that `pkgroute.Collect` reads in the package handlers' walk
(R1 to R3, R5, R11), so a format's `virtual.go` holds its merge alone:

| Format | Merged artefact |
|---|---|
| Maven, Gradle, Ivy, SBT | `maven-metadata.xml` at artifact and snapshot level: union of versions, newest `lastUpdated`, newest snapshot |
| npm | packument `versions` union, `dist-tags` by member order, tarball URLs rewritten to the virtual |
| PyPI | simple index and project pages, union of files; JSON only when every member can |
| Bower | package list and search, union of names; a package's refs, union of versions, each archive from the first member that holds it |
| CocoaPods | `all_pods.txt` and the `all_pods_versions_*` shards, union of pods and versions; a podspec from the first member that has it, its source rewritten to the virtual |
| Ansible | Galaxy v3 version list, union of versions newest first, each version and its archive from the first member that lists it; a publish and its import task go through the default deployment repository (R6); built on every request **[I]** (R8) |
| Chef | cookbook and version records, union of versions highest first, each from the first member that lists it, kept for the virtual's period (R8); the catalog and search are paged from the members on every request **[I]**; a share lands in the default deployment repository (R6) **[I]**; delete keeps its 405 **[I]** |
| Puppet | release pages and module record, union of releases highest first, each from the first member that lists it whose patterns do not refuse its archive (R5); a release or module record no member lists from the first remote member whose upstream holds it; built on every request **[I]** (R8) |
| Conda | `repodata.json` and its CEP-16 shards per subdir, union of files, each from the first member that lists it; a remote member's part kept for the virtual's period, local and federated members read on every request (R8); a member that answers 404 for the shard index makes the virtual's shard index answer 404 (JFrog's Conda page), the one exception to R3 |
| Composer | `p2` metadata, union of releases, each version and its dist from the first member that lists it, kept for the virtual's period (R8); the order 7.x gives a merged list is **[I]** ([RTFACT-30366](https://jfrog.atlassian.net/browse/RTFACT-30366)) |
| Swift | release list, union of versions; the identifiers of a repository URL, union in walk order, at most 100 **[I]**; release metadata, `Package.swift` and the archive from the first member that has the release; a publish lands in the default deployment repository (R6), and is refused with 404 when the virtual repository's own patterns reject the archive's path, as captured on 7.184.0 |
| NuGet | registration pages, flat-container version lists and search results |
| Helm | `index.yaml` entries union, chart URLs rewritten; Helm and Helm OCI cannot share a virtual |
| Go | `@v/list` union; remote Go members are only reachable this way |
| Terraform | provider and module version lists |
| Docker, OCI | `tags/list` union, `_catalog` union; `resolveDockerTagsByTimestamp` picks the newest manifest for a tag |
| Alpine | `APKINDEX.tar.gz`, union of packages, each from the first member that lists it, signed with the virtual's own `keyPair` (members' keys ignored; unsigned without one, per alpine-linux-repositories.md); a member that fails is passed over **[I]** ([RTFACT-30422](https://jfrog.atlassian.net/browse/RTFACT-30422)) |
| RPM (YUM) | `repodata` (`repomd.xml`, primary, filelists, other) as one set, union of packages, each from the first member that lists it, signed with the virtual's GPG `keyPair`; `POST /api/yum/<virtual>` builds the set again **[I]**; a member that fails is passed over **[I]** (RTFACT-30422) |
| Opkg | `Packages`, `Packages.gz` and `Packages.sig`, union of packages, each from the first member that lists it, signed with the virtual's GPG `keyPair`; built on every request, as Opkg has no `virtualRetrievalCachePeriodSecs` |
| Debian | `dists/<distribution>/` (`Release`, each `Packages` form and its `by-hash` copies) as one set, union of packages by `Filename`, each from the first member that lists it, signed with the virtual's GPG `keyPair` (`InRelease`, `Release.gpg`); a remote member indexed only for the virtual's Indexed Remote Architectures (`debianDefaultArchitectures`, amd64 when unset) **[I]**; a Trivial-layout member and a member that fails are passed over **[I]**; kept for the virtual's period (R8); a snapshot builds its own copy |
| CRAN | `PACKAGES` and `PACKAGES.gz` as one set, one row per package name at the greatest version any member lists ([RTFACT-31049](https://jfrog.atlassian.net/browse/RTFACT-31049), [RTFACT-20544](https://jfrog.atlassian.net/browse/RTFACT-20544)), names that differ only in case kept apart; an archive from the first member that holds it; a member that fails is passed over **[I]**; kept for the virtual's period (R8) |
| P2 | `compositeContent.xml` and `compositeArtifacts.xml`, one child per direct member in the walk's order, a nested P2 virtual as one child ([RTFACT-9481](https://jfrog.atlassian.net/browse/RTFACT-9481), Deferred) **[I]**; a cycle or a member the walk already reached adds no child |

### R8. Merged metadata cache

7.x keeps a virtual's merged metadata in the virtual's own storage and expires it by age: an
entry older than `virtualRetrievalCachePeriodSecs` is built again, a negative period (-1) is
always expired, and 0 builds it on every request (JFrog's page: "A value of 0 indicates no
caching"). An entry is dropped when a member answers 404 for it on a read. 7.x does not
invalidate a merged entry when a member is written, except for Helm: a write to any member
drops every cached index of each Helm virtual that contains it, through nesting
([RTFACT-25909](https://jfrog.atlassian.net/browse/RTFACT-25909), 7.31.10). Chef, Conda,
CRAN, Conan, Debian, Helm, npm and YUM (RPM) virtuals carry the field (model default 600);
JFrog's page also lists it for Alpine and OCI, default 7200, and the OCI entry is **[I]**
because the 7.161.26 model leaves OCI out. Whether 7.x stores a negative period through the
REST API is **[I]**. 7.161.26's UI also saves a period for a Composer virtual
(`RepoConfigDescriptorBuilder.populateVirtualComposerDescriptor` 897-903), so artifactweave
keeps a Composer virtual's `p2` metadata, the document it merges from the members; which of
Composer's documents 7.x keeps is **[I]**. The UI's pub model has the field
(`PubTypeSpecificConfigModel` line 22) but `populateVirtualTypeSpecific` never saves it, and
RubyGems, LuaRocks, Bower, CocoaPods and Swift have none in the model, the UI, JFrog's page or
JFrog's Terraform provider. A RubyGems virtual's index is built by a reindex job
(`GemsVirtualIndexHandler`, [RTFACT-10024](https://jfrog.atlassian.net/browse/RTFACT-10024)),
not kept for a period; artifactweave merges it per request **[I]**
([#1652](https://github.com/weaveplatform/artifactweave/issues/1652)). artifactweave merges
the other types per request. It holds the cache in
each process, bounded, and keys an entry by what the caller may read, so no caller gets a
merge built from members it cannot read (Helm's index is per permission set,
[RTFACT-25936](https://jfrog.atlassian.net/browse/RTFACT-25936)). Coordination across nodes
is P35's ([shared remote retrieval policy](../../implementation/remote-cache-policy.md#concurrency-and-publication)).

For the types [#1553](https://github.com/weaveplatform/artifactweave/issues/1553) moved onto
the shared walk: a Chef virtual keeps its cookbook and version records, the documents it
merges from the members (`RepoConfigDescriptorBuilder.populateVirtualChefDescriptor`
944-950), and a member's 404 drops the entry
(`ArtifactoryVirtualDownloadStrategy.getInfoInternal` 90-136); its catalog and search are
paged from the members on every request **[I]**. A Conda virtual keeps each remote member's
part of a channel index for the period and reads its local and federated members on every
request, as JFrog's Conda page says (local members "in real-time", remote ones "renewed on
demand" by the virtual's Retrieval Cache Period; `populateVirtualCondaDescriptor` 953-959);
a part its source now refuses is dropped rather than served stale. An Ansible virtual merges
on every request: JFrog's Terraform provider round-trips the field for it, but 7.161.26's
`populateVirtualTypeSpecific` saves no period for Ansible and
`VirtualRepositoryConfigurationImpl` 91-93 leaves it out **[I]**. A Puppet virtual merges on
every request too: no 7.x model carries the field for it, and its reindex cache
([RTFACT-18934](https://jfrog.atlassian.net/browse/RTFACT-18934)) is a system property's
**[I]**.

The cache (`internal/artifacts/core/virtual/cache.go`, [#1543](https://github.com/weaveplatform/artifactweave/issues/1543))
keys an entry by virtual repository, document, member list, the members the caller may read
in whole, and base URL. A caller who may read only part of a member, or of the virtual
repository through an `ANY` target, gets a merge of its own on every request. Each node holds
at most `virtual.metadata_cache.max_entries` documents and `max_size` bytes, the least recently
used dropped first. A rebuild that fails answers the last merge, whether its entry aged out or
was zapped, because 7.x's zap only marks the cached file as never updated
(`RepositoryServiceImpl.zapFileFromVirtual`), the state age expiry leaves it in. The REST and
descriptor paths keep refusing a negative period: JFrog's Terraform provider validates
`retrieval_cache_period_seconds` with `IntAtLeast(0)`, and no source shows 7.x storing -1
through REST. A -1 that reaches the cache another way is always expired, as in 7.x.

Sources: `repo/virtual/VirtualRepo.isCachedResourceExpired` 658-662;
`repo/virtual/ArtifactoryVirtualDownloadStrategy.getInfoInternal` 90-136;
`base/common/src/main/java/org/artifactory/repo/VirtualRepositoryConfigurationImpl` 93-95;
"Metadata Retrieval Cache Period (sec)" on JFrog's
[Virtual Repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories) page.

## Rationale

7.x's member order (R1), its fall-through (R3) and per-format merging are what clients
observe; there is no simpler model that keeps `npm install` through a virtual over a local
and a remote behaving as it does on Artifactory.

**Alternatives considered:**
- *Resolving members in parallel and taking the first response*: faster, but changes
  which member wins and breaks `priorityResolution` semantics.
- *Walking members in plain configured order*, as this decision first said: simpler, but
  7.x serves a local member before a remote listed ahead of it (R1), so a client would get
  other bytes than Artifactory gives it.
- *Invalidating merged metadata on every member write*, as this decision first said:
  fresher, but it changes answers inside the cache period, which 7.x does for Helm alone (R8).

## Artifactory 7.x check

The 7.x compatibility review includes R1 to R11, checked against the 7.161.26 sources on
2026-11-15 (#1530), and these 7.161.32 findings:
- **Projects.** A virtual repository may include repositories not assigned or shared to its
  project ([7.104.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71045-self-managed)).
- **npm dist-tags.** Custom dist-tags resolve to the first member that has the tag, unless
  `artifactory.npm.merge.latest.dist.tag.base.strategy.enabled` is set (from 7.75.3,
  [research 25](../25-npm.md#7-latest)).
- **npm metadata cache.** npm virtual repositories default to a two-hour metadata retrieval
  cache on SaaS ([SaaS 7.165.0](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71650-saas)).
- **Version tokens** resolve in virtual repositories ([research 27](../27-maven.md#13-artifactory-7x-check)).
- **Docker pushes.** A Docker push through a virtual repository answers 404, not 403, when a
  tag existence check meets members the caller cannot read ([7.146.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed), RTDEV-81046).

## Constraints

### R9. Storage API and browsing

The storage API answers a virtual from its local, federated and cache members only, never
from a live remote listing. File and folder info come from the first member item the caller
can read, with `repo` set to the virtual's key; a folder's children are the union of those
members' children. `?lastModified` and `?permissions` answer 400
`This method can only be invoked on local/cached repositories.` `?properties` answers from
the first member with non-empty properties, and otherwise 404 `No properties could be found.`
`?list` is supported, including `?list&deep=1` on a nested virtual
([7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed),
RTDEV-62248). It leaves out the files and folders that the member's patterns or the virtual's own reject,
and a blacked-out member's, before it picks the member that lists a path (captured on JFrog
7.184.0; [decision 0032](0032-package-format-handlers.md)). `?stats` checks Read on
the virtual path. An admitted request answers 404 `Unable to find item path` because
virtual paths have no statistics of their own ([#1638](https://github.com/weaveplatform/artifactweave/pull/1638)).
HTML browsing of `/<virtual>/<folder>/` lists the remote members' live children too. Two answers are
**[I]**: that the children in the folder info ignore the virtual's own patterns, and that `?properties` checks
no Read on each member.

Sources: `web/rest/src/main/java/org/artifactory/rest/resource/artifact/ArtifactResource`
lines 420, 485-493, 550 and `prepareStorageInfoResponse` 569;
`repo/service/RepositoryBrowsingServiceImpl.getVirtualRepoItem` 727-759,
`getVirtualRepoItems` 762 and `getVirtualRepoBrowsableChildrenData` 370-428.

### R11. Package types

A virtual repository may have no members. Each member has the virtual's package type, with
three exceptions: a generic virtual takes members of any type; Maven, Gradle, Ivy, SBT and
P2 count as one type; OCI and Helm OCI count as one type. So Helm and Helm OCI cannot share a
virtual, and neither can Docker and OCI. A P2 virtual also takes a local Generic member,
which JFrog's [P2 Repositories](https://docs.jfrog.com/artifactory/docs/p2-repositories) page
names ("local Maven or Generic repositories") and 7.x's UI validator allows
(`RepoConfigValidator.filterByType`); whether the REST save refuses one, as the interceptor's
code would, is **[I]**. A P2 virtual's members of another type than P2 must be local.

7.x checks membership whenever the repositories API or the YAML configuration patch saves a
virtual, with these answers, each a 400:

- A member or `defaultDeploymentRepo` that does not exist, when the save adds it:
  `Cannot create or update repo '<key>': repo reference '<ref>' does not exist in the config descriptor.`
  A key the same request saves counts as existing, so a virtual may list itself (R2 skips it).
  A stored member that no longer exists is dropped, and a stored `defaultDeploymentRepo` the
  update keeps is cleared.
- A create, or a change of the `defaultDeploymentRepo`, naming one that is not a member:
  `Cannot set repository reference '<ddr>' as the default deployment repository for virtual repository '<key>' since it is not included in the repository references`.
  An update that takes the `defaultDeploymentRepo`'s member away and keeps it:
  `Cannot remove repository reference '<ddr>' since it is defined as the default deployment repository for the virtual repository '<key>'`.
  An update that changes neither keeps the existing deployment choice.
- A remote or virtual `defaultDeploymentRepo`: R6's answer.
- A member or `defaultDeploymentRepo` of a type the virtual does not take, checked for
  the member list when membership changes and for the deployment repository when that
  reference changes:
  `Virtual repository '<key>' has package type '<V>' but includes non-matching repository '<m>' with package type '<M>'`,
  where the types are `RepoType`'s names (`Npm`, `Maven`, `HelmOCI`, `YUM`). The create API
  refuses a mismatch from
  [7.133.3](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71333-self-managed)
  (RTDEV-62756; [research 03](../03-repository-configuration-model.md),
  [#394](https://github.com/weaveplatform/artifactweave/issues/394)).

No cycle is refused (R2). The interceptors run in no set order, so which message a save with
several faults gets is **[I]**; artifactweave checks in the order above. That each refusal
answers 400 is **[I]** too, from the exception mappers below, since the repositories
resource is closed code. artifactweave applies these rules from
[#1532](https://github.com/weaveplatform/artifactweave/issues/1532) (`repos.CheckMembers`).
NuGet's normalized-version compatibility check runs after reference validation and before
the deployment repository checks ([0038](0038-nuget.md)).

Sources: `repo/interceptor/config/VirtualRepoConfigChangeInterceptor` 56-156, gated by
`artifactory.virtual.block.package.type.mismatch` (default true);
`repo/interceptor/config/RepoConfigReferencesInterceptor` `handleNonFederatedRepositoryRefs`
and `handleDefaultDeploymentRepoRef`; `repo/interceptor/config/DefaultDeploymentRepoInterceptor`
44-89; `base/config/src/main/java/org/artifactory/descriptor/repo/RepoType.java` line 124
(`MAVEN_GROUP`); `web/rest/.../exception/mapper/ConfigurationExceptionMapper` and
`web/rest-common/.../exception/mapper/IllegalArgumentExceptionMapper`; JFrog's
[Kubernetes Helm Chart Repositories](https://docs.jfrog.com/artifactory/docs/kubernetes-helm-chart-repositories)
page.

### Merged metadata freshness

Merged metadata is cached per process (R8): a write to a member shows through the virtual
once the entry expires, except for Helm, whose member writes drop the entry at once.

## Owned follow-up

P10 owns virtual resolution and permission-filtered metadata merging. Its backlog,
[INDEX #1518](https://github.com/weaveplatform/artifactweave/issues/1518), implements R1 to
R11 through these epics: the shared engine
([EPIC-ENG #1521](https://github.com/weaveplatform/artifactweave/issues/1521)), the
Maven family ([#1524](https://github.com/weaveplatform/artifactweave/issues/1524)), npm
([#1525](https://github.com/weaveplatform/artifactweave/issues/1525)), PyPI
([#1527](https://github.com/weaveplatform/artifactweave/issues/1527)), NuGet
([#1526](https://github.com/weaveplatform/artifactweave/issues/1526)), Helm
([#1523](https://github.com/weaveplatform/artifactweave/issues/1523)), Go
([#1522](https://github.com/weaveplatform/artifactweave/issues/1522)), Terraform
([#1529](https://github.com/weaveplatform/artifactweave/issues/1529)), Docker, OCI and
Helm OCI ([#1520](https://github.com/weaveplatform/artifactweave/issues/1520)), the existing
native adapters ([EPIC-ADP #1519](https://github.com/weaveplatform/artifactweave/issues/1519))
and conformance and sign-off
([EPIC-QUA #1528](https://github.com/weaveplatform/artifactweave/issues/1528)). Each family
epic amends its own row of the format table when it lands. GitHub closed
[QUA-03 #1571](https://github.com/weaveplatform/artifactweave/issues/1571) with
documentation PR #1708. The [P10 sign-off](../../testing/phase10-signoff.md) records
the delivery evidence. [EPIC-QUA #1528](https://github.com/weaveplatform/artifactweave/issues/1528)
recorded the passing [repaired-baseline run](https://github.com/weaveplatform/artifactweave/actions/runs/44504114867)
before it closed. Final combined-main qualification remains pending reconciliation
of the evidence and the P10 Build status row by
[QUA-01 #2378](https://github.com/weaveplatform/artifactweave/issues/2378).

The P9c sections below describe the adapters before P10 adoption, including
Ansible's earlier failure and nested-member answers. All seven
[EPIC-ADP](https://github.com/weaveplatform/artifactweave/issues/1519) delivery tickets
are now closed and merged. R1 to R11 and the current operations guides apply to
those adapters, R3's fall-through included. The later
[23-adapter conformance table](../../implementation/virtual-adapter-conformance.md)
adds the guarded member-order/nesting/cycle qualification in merged #1715; the
[shared traversal](../../implementation/virtual-traversal.md) records the two
resolution contracts consolidated in merged #1718.

The current [P10 inference register](../../operations/virtual-repositories.md#inference-register)
links each **[I]** answer to its comparison entry on
[#216](https://github.com/weaveplatform/artifactweave/issues/216), including the
original "From #1530" entry and the
[published closeout update](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-6991066992).
The [ADR-03 comparison update](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7591076467)
adds the Chef and Puppet caching questions and the Debian architecture default.
Each retains its checked source version and capture limits. These questions are
registered for P19; their publication is not a live Artifactory observation.

P28 and the named format owners retain remaining protocol/client compatibility,
such as npm audit and private PyPI search. P29 to P33 retain the original
requirements for formats delivered through P9c and adopted here; they do not
count those adapters as new delivery. P35 coordinates the merged metadata cache
across nodes (R8). Any further virtual protocol work must prove member ordering,
upstream failure, visibility and native-client behavior. A generic file lookup
alone does not satisfy a native metadata contract.

The [capability roadmap](../../implementation/capability-roadmap.md) records the
phase boundaries under decision [0042](0042-capability-scope-and-supersession.md).
These assignments describe planned work, not current runtime support.

## Verification

- Merge unit tests per format with fixture member sets.
- `TestAccStorageAnswersStats` pins the virtual-path Read check and the absence of
  statistics on admitted virtual paths.
- Native acceptance: each supported virtual consumer resolves through local and remote
  members, including Go. Publication follows the family
  [DDR contract](../../operations/virtual-repositories.md#r6-deployment-deletion-and-transfers); exercise the
  native publication flow where supported and its intentional mutation refusals
  otherwise. Generic item deployment does not establish a native publishing API.
- Package-consumer proof is separate from provider configuration: the
  [33-resource scenario](../../../deploy/artifactweave/terraform/virtual-repositories)
  applies, updates, obtains a clean plan and destroys every in-scope
  `artifactory_virtual_*_repository` resource. The
  [qualification ledger](../../testing/phase10-signoff.md) records native workflows,
  the four provider absences and the qualification criteria.
  [QUA-01 #2378](https://github.com/weaveplatform/artifactweave/issues/2378)
  identifies the evidence from the later main commit that contains the P10 changes.

## References

- [03-repository-configuration-model](../03-repository-configuration-model.md), virtual fields
- [04-package-protocols](../04-package-protocols.md)
- <https://docs.jfrog.com/artifactory/docs/virtual-repositories>
- <https://docs.jfrog.com/artifactory/docs/deploy-artifacts#configure-virtual-repositories-for-deployment>
- <https://docs.jfrog.com/administration/docs/security-configuration#hide-existence-of-unauthorized-resources>
- Artifactory 7.161.26 sources: `VirtualRepositoriesResolver`, `VirtualRepositoryConfigResolverImpl`,
  `ArtifactoryVirtualDownloadStrategy`, `VirtualRepo`, `DownloadServiceImpl`, `UploadServiceImpl`,
  `RepoPathMover`, `DeleteMethod`, `VirtualRepoConfigChangeInterceptor`
- Decision [0032](0032-package-format-handlers.md), "Download policy rules for the native protocols"

## Puppet native delivery (P9c, #784)

The Puppet Forge v3 adapter implements the approved ordered-member behavior
for local, remote and one-node federated members. Release versions are unioned;
the first readable member wins a same-version conflict. Every advertised file
passes both virtual and member permissions and repository patterns. Module and
archive links stay relative to the requesting Forge endpoint. Each request
resolves the current membership; no merged shared response is persisted.

This delivers the Puppet-specific slice of this decision ahead of general P10.
Since [#1553](https://github.com/weaveplatform/artifactweave/issues/1553) the
release pages, release records and module records take their members from the
shared walk (R1 to R3): nested virtual members are walked, a cycle or duplicate
is skipped, the local members come before the remote ones, and a member that
misses, is refused or fails is passed over, a fault with a warning **[I]**. Read
is each member's alone (R3). Cross-peer federation remains a separate follow-up
contract. See [Puppet native evidence and connection recipe](../../testing/puppet.md).

## P9c Conda CEP-16 composition (2026-10-28)

Conda's opt-in shard view follows the shared walk (R1 to R3, since [#1553](https://github.com/weaveplatform/artifactweave/issues/1553)). It validates every source document, filters records by each member's permissions, and builds new content-addressed shards from the resulting per-name records. An upstream hash never names a changed virtual representation. Shard metadata retains concrete member source-policy and revision fences; it grants no independent virtual network authority. Classic indexes remain available, and shard failures do not become successful empty member views. A member the walk reads that answers 404 for the shard index makes the virtual answer 404 for it, so the client falls back to `repodata.json`, as JFrog's Conda page says.

The [Conda operations guide](../../operations/conda.md#cep-16-sharded-repodata) records the checked CEP/JFrog/client versions, opt-in setting, native proof, bounds and source URL constraints. [The native feature](../../../test/acceptance/features/conda.feature) requires shard requests through every approved class and fails on classic fallback. This format-specific P9c delivery does not change the remaining P10 general composition or P13 cross-peer work.

## P9c Ansible evidence (#782)

The Ansible Galaxy v3 adapter merges versions from the shared walk's members
(R1 to R3, since [#1553](https://github.com/weaveplatform/artifactweave/issues/1553)):
nested virtual members are walked and a cycle or duplicate skipped. Read is each
member's alone, the first readable duplicate version is retained and archive links
are rewritten to the virtual URL. A member that misses, is refused or fails is passed
over, a fault with a warning **[I]**. `ansible-galaxy collection publish` to a virtual
lands in its default deployment repository, whose import task the virtual answers;
without one it answers R6's 405. The pinned native ansible-core client installs a collection and its
ranged dependency through V in the [Ansible feature](../../../test/acceptance/features/ansible.feature).

## P9c Chef evidence (#783)

Chef's Supermarket adapter unions versions from ordered concrete L/R/F members.
The first readable member wins a duplicate version. Both virtual and member
permissions and repository patterns filter metadata before response generation;
links remain under the virtual URL and downloads retain the selected member's
source authority. Since [#1553](https://github.com/weaveplatform/artifactweave/issues/1553)
the members come from the shared walk (R1 to R3): nested virtual members are walked
and a cycle or duplicate skipped; Read is each member's alone; a member that misses,
is refused or fails is passed over, a fault with a warning **[I]**. The cookbook and
version records are kept for the virtual's period (R8). `knife supermarket share` to
a virtual lands in its default deployment repository (R6) **[I]**; delete keeps its
405 **[I]**. Current Knife installs a cookbook and its
dependency from distinct local and federated members in the
[Chef feature](../../../test/acceptance/features/chef.feature). This delivers the
Chef-specific part of this decision; general P10 and cross-peer P13 remain.
See the [connection recipe and native evidence](../../testing/chef.md).
