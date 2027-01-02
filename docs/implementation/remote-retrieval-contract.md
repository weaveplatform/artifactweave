# P9 remote retrieval contract

Implementation contract for [#613](https://github.com/weaveplatform/artifactweave/issues/613),
reviewed **2026-10-21**, against main `16d84b59` and the sources below. It elaborates
[ADR0007](../research/decisions/0007-remote-repositories.md), whose status remains
**Proposed**. This specification was written against the P8 baseline; the current P9
implementation and remaining qualification are recorded in the
[sign-off ledger](../testing/phase9-signoff.md). Existing cache aliases, item service,
authorization, format hooks and durable work queue are building blocks.

## Storage implementation checkpoint (#619)

`Store.RemoteCache` now has matching reference, SQLite and PostgreSQL implementations.
Repository creation allocates a durable repository incarnation, and source edits and
deletion maintain those lifetimes transactionally.
`Begin` captures a path epoch and completion revision before upstream I/O. `Put`,
`Negative` and `Revalidate` compare those fences when publishing. `PolicyRevision`
separately fences edits such as offline, TTL and no-store without invalidating the
identity of already cached bytes. `SettingsRevision` partitions entries and cooldown
state when referenced proxy or certificate secrets rotate independently of a repository
edit; the effective-settings resolver and policy must compare it again before publication.

`item.Service.Cache` fully consumes and validates a response through the existing blob
hashing, item and format-hook path. Artifacts use `Cached=true` and the item-owned blob
reference; raw upstream metadata owns a separate reference outside the derived item/index
tree. Item-backed entries verify the current item's hashes before reuse, so replacing a
path with another query/media variant cannot return the wrong variant's bytes. Metadata
is limited to 64 MiB by default; callers may impose a smaller limit. Artifact bodies have
no additional storage-layer size cap and use bounded memory while spooling. No-store
uses an owned temporary reader whose close removes the file, without creating a durable
item, blob reference, raw metadata or package index.

Known checksum headers remain integrity evidence under the selected remote checksum
policy, regardless of `retrieveSha256FromServer`. That flag lets a cold checksum
request on a generic remote read the upstream's checksum file when the file's info has
no value ([#1495](https://github.com/weaveplatform/artifactweave/issues/1495)); this
storage path always computes all four hashes.
MIME/header validation, HTML error-page rejection, length and checksum failures preserve
the prior entry. For extensionless HTML metadata, adapters must supply a trusted
`ExpectedContentType`; it is never inferred from an upstream header or arbitrary caller
Accept. Format-specific parsing and rewriting of raw metadata remain with the format
adapters. Failed durable candidates are unreferenced blob-GC material. Publication
reuses the existing item service's exceptional content-existence check for a revived GC
tombstone; ordinary upstream transfer never holds a SQL transaction.

`List` exposes bounded keyset pages including raw metadata, negatives and empty path
checkpoints. `Invalidate` preserves those checkpoints to fence late completions and
supports metadata-only expiry separately from full removal. #622 joins explicit path
deletion, zap, restore and cleanup to this invalidation in the same transaction. Its
[maintenance worker](remote-cache-maintenance.md) combines entry usage with successful
item-download accounting, persists bounded scan cursors, and rechecks zero configuration
and repository incarnation before removal. No-store
requests do not call `Begin` merely to manufacture cache state. These APIs are building
blocks for the now-implemented shared HTTP policy, runtime route activation and native
remote-format adapters in #620–#633; final qualification remains #639.

The storage tests cover reference/SQLite/PostgreSQL contracts, upgrade/reopen/down-migration,
source change and delete/recreate during a blocked response stream, SQL statement failure
rollback, raw metadata versus derived indexes, all checksum policies, MIME/length errors,
blob failures, no-store file cleanup and GC races. They prove artifactweave behavior;
existing [I] live-Artifactory capture obligations below remain open.

## Evidence and precedence

The research target remains **Artifactory 7.161.32 self-managed** (7.x review dated
2026-10-17). Current web documentation was checked on 2026-10-21; its later SaaS
behavior is not retrospectively attributed to that target. **[D]** means documented,
**[S]** means primary source, and **[I]** identifies unobserved vendor behavior.
Rules called **implementation decisions** below are what artifactweave must implement;
where public sources do not settle vendor equivalence, the numbered captures retain it
as [I]. An error reported as a vendor bug does not become a compatibility requirement.

| Evidence | Contract established; limits |
|---|---|
| [D] [Remote repositories](https://docs.jfrog.com/artifactory/docs/remote-repositories) | Normal URLs may fetch; cache URLs avoid update checks. Offline uses cache. Retrieval and missing-entry periods differ; ordinary binaries do not expire like metadata. The current page describes ten connection retries but does not bind their timing to 7.161.32. |
| [D] [Zap Cache](https://docs.jfrog.com/artifactory/reference/zapCache) | Zap expires metadata, leaves immutable binaries, and refreshes before returning on the next normal request; unavailable upstreams allow stale fallback. Manage or Delete is required. |
| [S] [provider v12.11.14 remote model](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/remote/remote.go), [client-go v1.55.0 remote model](https://github.com/jfrog/jfrog-client-go/blob/v1.55.0/artifactory/services/remoterepository.go) | Wire field names, checksum policy values, HEAD preflight, and metadata retrieval wait timeout. Provider descriptions are not server traces; its zero retrieval-period allowance does not override the newer minimum validation already implemented in research 03. |
| [D] [Smart Remote](https://docs.jfrog.com/artifactory/docs/smart-remote-repositories) | Statistics, property synchronization and source absence are separate capabilities. Generic absence detection is unsupported; Docker digest pulls do not synchronize tag properties; Go requires a virtual endpoint. |
| [D] [Maintenance](https://docs.jfrog.com/administration/docs/regular-maintenance-operations#cleanup-unused-cached-artifacts) | Unused age makes a cached artifact eligible; scheduled cleanup removes it. Precise activity clocks need capture. |
| [D] [RFC 9111](https://httpwg.org/specs/rfc9111.html), especially sections 3, 4.1 and 4.3 | HTTP cache identity, validators and incomplete representations. Artifactweave's repository cache also has application policy; do not confuse it with a transparent shared HTTP cache. |

Research [03](../research/03-repository-configuration-model.md#remote-fields) remains
canonical for defaults, accepted spellings and validation; [04](../research/04-package-protocols.md)
and each format ADR remain canonical for client protocol shapes. This document owns
shared retrieval ordering, cache identity and the P9 ticket/test allocation.

## Source and representation identity

**Implementation decision — [#616](https://github.com/weaveplatform/artifactweave/issues/616)/#619.** A source has a tagged `SourceIdentity`:
`ExternalHTTP` (configured remote authority and adapter endpoints) or
`ProjectRepository` (source repository identity). It is not just a URL. Keep separate
`RepositoryIncarnation`, `SourceGeneration` and per-path invalidation epoch. Recreating
an identically named repository creates a new incarnation. Never encode credentials in
these identifiers, logs, error messages or durable work keys.

The source boundary accepts an authorized `RetrievalIntent`: `CacheOnly` or `MayFetch`,
plus a separate authorization-derived `UpstreamNetworkAllowed` capability.
It also identifies artifact, metadata, version-query or listing work and the format's
representation kind. A result distinguishes a committed item, a transient body, a
negative result and a typed failure; a successful body has one owner responsible for
closing it. No upstream network request holds a SQL transaction. These semantic requirements
extend the existing `Source` seam; [#616](https://github.com/weaveplatform/artifactweave/issues/616) chooses Go signatures without importing server
packages into format code.

Before cache lookup, flight joining or network access, resolve the actual repository,
check token scope and Read, blackout, include/exclude and path policy. Recheck current
policy before publishing/serving a completed fetch. Read on a normal external remote
serves only what its cache already holds: filling the cache with a file it does not
hold, or refreshing a copy the upstream has changed, also needs Deploy/Cache on
`<remote>-cache:<path>` (Annotate for a `<file>:<metadata>` path), the path 7.x keeps the
file at, checked before the read joins a flight. JFrog's
[Permissions](https://docs.jfrog.com/administration/docs/permissions) page says Read on
a remote "only allows downloading from the remote cache", and 7.161.26's
`RemoteRepoBase.downloadAndSave` calls `assertValidDeployPathAndPermissions` on the cache
path before it downloads. For a caller without it the upstream is asked with a HEAD, as
7.x's `getInfo` asks before any download: its 404 is the miss, a copy it has not changed
(304, or a 200 with the copy's ETag or a Last-Modified no later than the copy's) is
served and made fresh again, and a file it would send is refused. The item route
answers that refusal 403 `Rejected artifact download request: User <user> is not
permitted to deploy '<path>' into '<remote>-cache:<path>'.`
(`DownloadServiceImpl.respondFoundResource`), or the 401 challenge for an anonymous
caller, and so does a format route for a request to the remote itself (captured on
JFrog 7.184.0). The npm package document, the PyPI project page, NuGet's v3 service
index and registration, and Conda's `repodata.json` answer 404, and a
virtual repository passes over the member ([RTFACT-30824](https://jfrog.atlassian.net/browse/RTFACT-30824));
[decision 0007](../research/decisions/0007-remote-repositories.md) lists what is [I]. Delete/Overwrite is not asked: 7.x checks it only to replace a
file it does not treat as expirable without a forced expiry check
(`DbStoringRepoMixin.assertOverride`), and neither 7.x nor this policy refreshes such a
file. A read that stores nothing (R13), a checksum request, a folder listing and a
search's metadata read, which 7.x keeps no file of, need Read alone
([#1587](https://github.com/weaveplatform/artifactweave/issues/1587)). Internal
project sources additionally restrict network access: read-only sharing or a read-only
consumer may traverse to producer stored bytes but cannot trigger external upstream fill.
An explicit consumer CacheOnly request never traverses to that producer. Source/share revocation can deny
already-cached content too. [#614](https://github.com/weaveplatform/artifactweave/issues/614)
and [ADR0013](../research/decisions/0013-projects-and-environments.md) own that P11 contract;
never implement it with administrator loopback HTTP or forward the caller's credentials.

A cache/flight identity includes incarnation, source generation, normalized logical
path, representation/media variant and upstream query identity. Sensitive query values
use an opaque keyed fingerprint; do not place them in observable keys. HTTP and JSON
PyPI indexes, NuGet resource versions and OCI manifest Accept variants cannot collide.
Those Accept values are the adapter's own. A client's `Accept` never reaches the
upstream or the cache identity, so one cached file serves every client whatever it
accepts: 7.161.26's `HttpRepo.whiteListHeaders` sends upstream only the headers an
internal request delegates, never a client's, and `RemoteRepoBase.internalGetInfo`
looks a cached file up by its path ([#1390](https://github.com/weaveplatform/artifactweave/issues/1390)).
The client's `Accept` is read only as the requested types of the MIME check.
Configured credentials, TLS/proxy authority, custom headers/cookies and source endpoints
belong to the generation, not a global client pool. Caller Authorization is never part
of an upstream request. Stateful upstream responses that vary by unmodeled headers or
cookies are transient; do not persist them under a path-only key. `Vary: *` is transient.

**Raw and rewritten metadata.** Retain the validated upstream representation and its
upstream validators separately from the downstream representation. Rewrite URLs only
when rendering a response, through the existing base-URL resolver and adapter policy.
The downstream ETag describes the emitted bytes/variant, including the effective base
URL when it changes those bytes. Never compare a downstream validator to an upstream
one, or forward a caller's conditional header as an upstream validator. Preserve signed
archives, manifests, checksum files and signatures byte for byte. An upstream version
list is authoritative even when none of its listed binaries are cached; reindex may
rebuild the cached-binary index but must not replace that upstream list with a subset.

## Retrieval decision table

Apply authorization first, then cache-only/offline, then no-store, then freshness.
"Usable" below means complete, validated content in the current source generation;
explicit cache-only reads may inspect retained older-generation content if still
authorized. A timeout or network failure never advances a success/freshness clock.
An actual origin 404 with a retained complete file follows the unexpire transition below.
Rows R1–R14 are required table-driven cases in [#620](https://github.com/weaveplatform/artifactweave/issues/620), with [#615](https://github.com/weaveplatform/artifactweave/issues/615) recording requests and
fake time. [#621](https://github.com/weaveplatform/artifactweave/issues/621) and the format tickets repeat the applicable rows through HTTP.

| ID | State and request | Upstream work | Response and stored transition |
|---|---|---|---|
| R1 | Unique bytes, absent; normal GET or HEAD | HEAD then GET unless bypassed | Validate and atomically publish full body; then serve, a HEAD from the published file ([#1391](https://github.com/weaveplatform/artifactweave/issues/1391)). Failure publishes nothing. |
| R2 | Unique bytes, usable hit | None | Serve indefinitely until explicit deletion or source change; TTL and zap do not refetch it. |
| R3 | Mutable upstream metadata, absent | Bounded fetch | Commit complete raw representation and validators; derive downstream response. |
| R4 | Mutable upstream metadata, fresh hit | None | Serve; client conditional GET/HEAD is evaluated against the downstream representation. |
| R5 | Mutable metadata, expired or explicitly zapped | One shared synchronous conditional refresh | Wait up to `metadataRetrievalTimeoutSecs`; successful 200 replaces, matching 304 revalidates. Error follows R10–R12. No unconditional stale-while-refresh promise. |
| R6 | Locally derived metadata | No independent upstream fetch | Rebuild from its declared authoritative inputs; local `EnsureFresh` is not remote retrieval freshness. A remote view depends on R3–R5, not just locally cached packages. |
| R7 | Fresh negative entry | None | 404. A new cold miss creates no item/blob/index row; historical negatives may still retain older bytes, which are not disclosed while the negative is fresh. Expiry permits another fetch; zero missing TTL disables negative persistence. |
| R8 | Any `-cache` GET/HEAD; or entrypoint requires CacheOnly | None, including Smart Remote side effects | Serve retained complete bytes, even expired/zapped, or 404. No probe, eager fetch, refresh, remote listing or statistics callback. |
| R9 | Explicit `offline=true` | None | Same cache behavior as R8, regardless of `hardFail`; offline is intentional, not a failed request. |
| R10 | Assumed-offline cooldown | No request until cooldown expires | Retained complete bytes, even expired, whatever `hardFail` or their Cache-Control says, or 404 `<key>: is assumed offline, '<key>:<path>' is not found at '<path>'.; Path: '<key>:<path>'` on the item route and each format route's own miss on a miss, as 7.161.26's `RemoteRepoBase.internalGetInfo` answers while `isOffline` holds ([#1601](https://github.com/weaveplatform/artifactweave/issues/1601)); a folder listing, a search's metadata read and a POST query, which 7.x keeps no file for, and Smart Remote's own discovery, property and statistics exchanges keep the 502 [I]. One permitted demand at expiry probes; peers share it. A fresh/immutable hit that needs no upstream remains a hit. |
| R11 | Timeout, disconnect, 429 or 5xx while refresh is needed | One bounded attempt; no per-waiter retry | A file read may return last usable bytes whatever `hardFail` says, as 7.161.26's `RemoteRepoBase.handleGenericException` throws only when no expired copy is cached, and `internalGetInfo` returns the expired copy for any unfound upstream answer **[S]**; JFrog's docs say `hardFail` fails immediately, and this follows the source ([#2515](https://github.com/weaveplatform/artifactweave/issues/2515)). A document 7.x keeps in memory may only when `hardFail=false` [I]. Otherwise sanitized failure below. Never create 404 or extend freshness. With `hardFail` set, a file read that cannot reach the upstream or times out, with no cached copy at all, answers 500 `Could not process download request: <key>: Error in getting information for '<path>'.` instead of the 502 or 504, and stops a virtual repository's walk, as 7.161.26's `RemoteRepoBase.handleGenericException` throws and `RepoFilter.doDownload` answers **[S]** ([#2515](https://github.com/weaveplatform/artifactweave/issues/2515)); format routes answer the same **[I]**. |
| R12 | Upstream 401/403; invalid checksum, MIME or destination policy | No fallback to stale bytes for this normal read, except an item-route MIME refusal | Return sanitized failure; keep prior complete bytes for an authorized explicit cache read. No negative miss, no false successful refresh. An item-route read whose label 7.x's rule refuses is served its expired cached bytes, whatever `hardFail` says, and they are made fresh again, as 7.x's `RemoteRepoBase.internalGetInfo` and `getInfo` (`unexpireIfExists`) do; the refusal answers the path's next reads ([#1376](https://github.com/weaveplatform/artifactweave/issues/1376)). |
| R13 | `storeArtifactsLocally=false`, normal online read | Fetch every request, a HEAD with a HEAD only; bypass durable positive/negative cache | Stream transient content; do not create item, blob reference, raw metadata, package index or negative record. Existing cache is not erased; R8/R9 can still read it. |
| R14 | Concurrent callers for identical identity and intent | One bounded fill/revalidation per process when storing | Each authorized waiter gets the result; cancellation detaches one waiter. Cancel the fill when the last waiter leaves. No-store bodies are not unbounded multicast buffers; each caller has its own bounded stream. |

Mutable binary names (for example non-unique Maven snapshots) are explicitly classified
by [#625](https://github.com/weaveplatform/artifactweave/issues/625) as refreshable payloads. They follow R3–R5's clock but **metadata-only zap does
not invalidate their bytes**. Delete the payload to force a new download. OCI tag
manifests are mutable metadata; digest manifests and blobs are immutable. A filename
extension alone must not decide mutability.

### HTTP outcomes and body ownership

These are **implementation decisions [I]** for exact vendor status/fallback parity
(capture RC-2). Local permission failures retain existing protocol statuses; the table
concerns failures from an already-authorized source request. Adapters render typed
errors in their established envelope, never relay upstream HTML, cookies, credentials
or authentication challenges as artifactweave credentials.

| Upstream result | Fetch/cache action | Client result when no permitted fallback |
|---|---|---|
| HEAD 200, then GET 200 | GET headers, validators, length and bytes are authoritative if HEAD disagrees; commit only after EOF and validation | 200; normal client range/conditional processing then applies |
| HEAD 405 or 501 | One GET fallback; remember no permanent capability from a single error | GET result |
| HEAD 404 or GET 404 | For a currently complete repository-file resource, retain its bytes and validators, refresh its validation clock under current source/token fences and clear an expired historical negative; do not record a new miss. Artifact kind denotes a file; raw metadata needs trusted file-reader provenance, which the npm packument has too (captured on JFrog 7.184.0). Other protocol-owned API metadata keeps its existing 404/negative handling, independently of how its raw representation is persisted. | Serve the retained file, including to a Read-only caller; cold/changed content still needs Deploy/Cache. Existing strict HTTP rules remain RC-3. Without a permitted retained file, 404. See [#1645 research](../research/expired-remote-copy.md), including its clock correction and file/API boundary. |
| HEAD/GET 304 | Requires a complete corresponding stored representation and matching upstream validator; update validation time, no blob write | Serve stored body or downstream 304; unexpected 304 without a usable entry is 502 |
| HEAD/GET 401 or 403 | Never negative-cache or mark assumed-offline; preserve status, sanitize body/challenge | 401 or 403; no stale fallback even when `hardFail=false` |
| 429 | No negative entry or connection-offline state; honor a bounded `Retry-After` cooldown | 429 with sanitized bounded `Retry-After` |
| 5xx | Preserve valid upstream 5xx code, sanitize message; no negative entry | Same 5xx; stale fallback only under R11 |
| DNS/connect failure, broken body, invalid TLS, redirect violation | Transport error; only connectivity/timeouts trip assumed-offline, never security validation failures | 502; no security/integrity fallback |
| Network/metadata deadline | Cancel request; discard incomplete candidate | 504; stale fallback only under R11 |
| Unexpected 2xx, unsafe redirect or unsolicited 206 on full fetch | Not a full cacheable artifact; typed protocol error | 502 |
| GET 200 or 304 whose stored or spooled copy fails to open or read while the format's check (`Validate`, `ValidateMetadata`, its inspection, a 304's re-admission, or a publication hook such as Hex's `Deployed`) reads it, or while a format route reads the copy the source service served it (LuaRocks, Bower, Composer, Ansible, Bazel modules, CocoaPods, Conda and Hugging Face metadata, [#1462](https://github.com/weaveplatform/artifactweave/issues/1462); npm package documents, Hex tarballs and registry resources, Debian and CRAN indexes and P2 site archives, [#1488](https://github.com/weaveplatform/artifactweave/issues/1488)); or whose copy the blob store fails to write or commit, whose spool file cannot be written, or whose publication meets a failed store call (the fence, the item or entry write, the transaction's begin or commit), or a statement the store failed to run under a format's hook (`kernel.ErrStore`, which the SQL store's `Wrap` marks; [#1470](https://github.com/weaveplatform/artifactweave/issues/1470)) or as the authority fence re-reads the repository or its options, or as the repository's availability state (the assumed-offline circuit) is read before the upstream exchange or the upstream's answer is recorded in it after ([#1489](https://github.com/weaveplatform/artifactweave/issues/1489); 7.x keeps that state in memory [I]) | The server's storage fault, not the upstream's: publish nothing, keep the prior entry, never trip assumed-offline; a failed read of the upstream's body stays the upstream's ([#1269](https://github.com/weaveplatform/artifactweave/issues/1269)) | 500 "internal error" [I] where the error on its own would answer a 502 with no fallback; a read or write that times out or ends short keeps its 504 or 502 and R11 fallback; the store's verdicts (not found, conflict, invalid) map as before |

Source identity and cache-entry lookups preserve an existing trusted
`kernel.ErrStore` through source sanitization, alongside `format.ErrStorageFault`
([#1692](https://github.com/weaveplatform/artifactweave/issues/1692)). A genuine
failed statement reaches the router as an internal fault, with its original cause
available for one fault log; it does not become an upstream failure, network
attempt or circuit event. Missing rows, conflicts and ended statements keep their
existing store/source verdicts. Arbitrary upstream/context errors acquire no store
marker. Exact modern vendor status remains **[I]**, with no live vendor capture.

This preservation does not classify every content error as a lookup failure.
The virtual metadata interceptor retains its separate lookup/content phases
([#1686](https://github.com/weaveplatform/artifactweave/issues/1686));
`ContentOpenError` retains a selected cached-content origin and its existing cause,
including physical verification of a retained blob after an origin 404. That
producer marker does not cover entry/item lookup, clock publication or failed
current-authority/token checks.
Its omission/partial merge, ordinary body-read failures and malformed-document
handling remain unchanged. Publication fault mapping and stale/offline rules are
unchanged by the source-sanitization fix.

A downstream HEAD on a remote that stores artifacts locally fills the cache as a GET
does, in the GET's own flight (the upstream's HEAD, then its GET, unless
`bypassHeadRequests`), and is answered from what it published: the file's own type,
length, checksums and SHA-1 ETag, never the upstream's label or claimed checksums. An
expired copy is refreshed the same way. 7.161.26's `DownloadServiceImpl.respond`
answers a HEAD from the upstream's info alone only where the remote does not store
artifacts locally, "otherwise download the artifact normally and return the full info
for the head request", and a download that fails after the info request answers the
HEAD as it answers the GET, since both take `respondFoundResource`. The HEAD's
download is not a download in the statistics (`StatsServiceImpl.updateDownloadStatsIfNeeded`
skips a HEAD) and does not touch the cleanup clock beyond the commit's own
([#1391](https://github.com/weaveplatform/artifactweave/issues/1391)). A checksum
request's HEAD (a `.md5`, `.sha1`, `.sha256` or `.sha512` path the item route answers
from the file it names) downloads nothing: `respond` hands a checksum request, HEAD or
GET, to `respondForChecksumRequest`, which answers from the file's info. A checksum
request for a file the cache holds, even one due for a refresh, reads that copy as a
GET does. Every other checksum request the item route answers, on a remote of any type
whose files it reads (every type, below, and for CRAN, opkg and P2 the files their routes
fetch), reads the file's info alone, with one upstream HEAD of the file,
and keeps nothing, as 7.161.26's `RemoteRepoBase.getChecksum` does
([#1476](https://github.com/weaveplatform/artifactweave/issues/1476),
[#1495](https://github.com/weaveplatform/artifactweave/issues/1495),
[#1507](https://github.com/weaveplatform/artifactweave/issues/1507)). The value is
found in this order, and none answers 404 "Checksum not found for <file>":

1. On a remote that stores artifacts locally, the remote's checksum policy reads the
   info's checksums, which hold only the upstream's `X-Checksum-*` declarations, so
   only `pass-thru` finds a value (`localCacheRepo.getChecksum`).
2. On a Maven-family remote that stores nothing, the upstream's own checksum file,
   `<file>.<alg>` (`getRemoteChecksum`, `getRemoteChecksumFromPath`).
3. On a generic remote with `retrieveSha256FromServer`, the upstream's own checksum
   file, for any algorithm, not only SHA-256, since `getChecksumByExternalSha256`
   downloads the request's own path (RTFACT-22923 asked for SHA-256, SHA-1 and MD5).

The checksum file is a checksum-only read under no checksum policy that asks for no
checksum of it, bounded to 4096 bytes, and the answer is its first token; an empty file
or an upstream 404 gives no value. A HEAD finds the value as a GET does, since
`respondForChecksumRequest` reads it for both. Like every GET sent upstream, the
checksum file's follows a HEAD unless `bypassHeadRequests`. A file the upstream does not have answers the file's own
404 before any checksum file is read. Never publish
an item from an upstream HEAD alone: a HEAD that downloads nothing (R13, a checksum request, a checksum-only or
transient resource, or an answer the cache may not keep) sends the upstream one HEAD,
and the caller closes the response without publishing anything from it. A route that
reads what it serves, as the Debian index route does, answers a HEAD with the length the
source reports for it, the length its GET's body has, without reading it, as 7.161.26's
`RequestResponseHelper.sendHeadResponse` sends the resource's size
([#1478](https://github.com/weaveplatform/artifactweave/issues/1478)).
`bypassHeadRequests` suppresses only the preflight of a GET. [#621](https://github.com/weaveplatform/artifactweave/issues/621) may perform a full, validated GET when its download path needs
computed hashes; that is an explicit fill, not proof that a HEAD cached bytes. A cold
Range request with storage enabled fetches a complete 200 into the ordinary ingestion
path, then serves the requested range; an upstream 206 is never labeled complete. A
no-store range may relay a validated 206 without durable caching ([#621](https://github.com/weaveplatform/artifactweave/issues/621)).

The item route, `/artifactory/<remote>/<path>`, reads a file its cache does not hold
from `<url>/<path>` on a remote of every type, under the checks a generic remote's
download makes: Read first, then the download policy (DV-057), the remote's patterns, its
checksum policy and its store setting (R1, R13). JFrog's remote repositories page says
that URL "returns the remote artifact and stores it in the cache if it isn't stored yet",
and 7.161.26's `RemoteRepoBase.getInfo` and `HttpRepo.retrieveInfo` ask the upstream for
the path whatever the package type. Generic, the Maven family and P2 read through their
source first; Debian, RPM and Alpine do for a file the cache does not hold; CRAN and opkg
fetch through their overlays; every other type asks the upstream once the cache lookup
has not found the file, so a copy the cache holds, an overlay's answer and a format's own
refusal keep their answers: a Nix remote's generic download (400), a Hugging Face Xet
record, a Conda shard. Helm's `index.yaml` and RubyGems' index files other than `names` are
read from the upstream too, as metadata that goes stale with the retrieval cache period, so
a client given `/artifactory/<remote>` works on a cold cache, as captured on JFrog 7.184.0;
a body that is no such index answers 502, where JFrog serves it. Such a cold index is the
upstream's own file and holds the upstream's own URLs; the native route's is rewritten. A `-cache` key reads the
cache alone (R8), and so does any other path the format builds itself, which answers
a miss without asking the upstream [I]. A cold file an offline remote lacks (R9), or one its
upstream does not have, answers 404 as on a generic remote, with 7.161.26's download text
and the path `DownloadServiceImpl.respondResourceNotFound` appends (#1572): an offline
remote's `<key>: is offline, '<key>:<path>' is not found at '<path>'.`
(`RemoteRepoBase.internalGetInfo`), otherwise the reason phrase of the upstream's status
line (`HttpRepo.returnUnfoundResource`), "Not Found" [I], each followed by
`; Path: '<key>:<path>'`. A `-cache` key's miss answers `DbStoringRepoMixin.getInfo`'s
`File not found.; Path: '<key>-cache:<path>'`, and a caller without Read is refused, before
the upstream is asked, with `Download request for repo:path '<key>-cache:<path>' is
forbidden for user: '<user>'.` and the path, or 401 "Unauthorized" when anonymous, as 7.x
checks Read on the cache's key. On an npm remote only a
tarball path (`<name>/-/<file>`) is read: the upstream answers `<url>/<name>` with the
package's document, which kept as a file would take the place of the folder holding the
package's tarballs, and no 7.x source says what its npm remote does with that path [I].
A file outside its type's layout, such as `pkg/file.bin` or `docs/notes.crate` on a
Chef, Cargo, Puppet, Swift, Pub, Hex, Bower or Git LFS remote, is kept as a plain file
that indexes nothing, as on a generic remote, and a remote that stores nothing streams it
(`format.RemoteCopy`). 7.161.26 checks a layout only for a local repository's own deploys
(`PackageStorageInterceptorImpl.beforeCreate` skips a cache), and its type predicates,
such as `CargoAddon.isCargoFile`, only choose the tabs its UI shows a file with; that no
Pro interceptor refuses such a file is [I]
([#1575](https://github.com/weaveplatform/artifactweave/issues/1575)). A file at a path
the layout claims still meets the format's checks: a Chef or Cargo archive that names
another package, or a Git LFS object whose SHA-256 is not its name, answers 502 "Bad
Gateway" as a format route's refused upstream file does and is not kept [I]
([#1507](https://github.com/weaveplatform/artifactweave/issues/1507)).

`?trace` on a remote follows the download, as 7.161.26's `RepoFilter.doGetOrHeadRequest`
runs the download itself under a `TraceLoggingResponse`: a cold file the download would
fetch is fetched, and kept where the download keeps it, and the trace names the resource
it found ("Returning found resource from `<remote>-cache:<path>`", or "Returning
validated transient resource" for a remote that stores nothing), a checksum request
answers from the same source the download's does, and the download's refusals (the
client `Accept` MIME check, the store setting, the checksum policy) end it as they end
the download. The trace counts no download
([#1576](https://github.com/weaveplatform/artifactweave/issues/1576)).

A remote file served from a stream, the upstream's on a remote that stores nothing
(R13) or a document the cache keeps without an item, such as a `maven-metadata.xml`,
answers a GET and a HEAD with the type of its path, as its kept copy does, never the
upstream's label: 7.161.26 serves a remote that stores nothing from the
`RemoteRepoResource`, whose `getMimeType` is `NamingUtils.getMimeType` of its path, and a
cached file from the `FileResource`, typed by its path when it carries no content-type
property, and `RequestResponseHelper` sends that type. The upstream's `Content-Type`
serves only the MIME check and an adapter's own negotiation, such as Docker's; a format
route that builds its document per request keeps the type it sets
([#1477](https://github.com/weaveplatform/artifactweave/issues/1477)).

Such a file answers with its SHA-1, bare, as its ETag, beside `X-Checksum-Sha1`,
whether the upstream's answer or the cached copy serves it, and `If-None-Match` is
matched against that SHA-1 alone: the upstream's `ETag` stays in the cache entry for the
remote's own conditional request and never reaches a client, as 7.161.26's
`RequestResponseHelper.setBasicHeaders` sets every downloaded resource's ETag to its
SHA-1 ([#1484](https://github.com/weaveplatform/artifactweave/issues/1484)). A file an
upstream's HEAD answers without a SHA-1 sends no ETag; `If-None-Match` then matches
nothing, `*` and a list included, and only `If-Modified-Since` finds it unchanged, as
`DownloadServiceImpl.isNotModified` reads them, whether or not the upstream sent a
length ([#1487](https://github.com/weaveplatform/artifactweave/issues/1487)). A route
that chooses its own validator, as the registry does for a manifest, keeps it.

A file a remote that stores nothing serves from the upstream's stream (R13) is named as
the copy a remote that stores it serves: `X-Artifactory-Filename`, and the
`Content-Disposition` by the remote's content browsing flag, in the form the route names
its kept copy with (the item route's, or the package download service's on PyPI, Conda,
Vagrant, RubyGems and NuGet), on a GET, a HEAD, a range and a 304, and a browser's GET
with the flag gets the sandboxed view. 7.161.26 answers that `RemoteRepoResource`
("resource will be stream directly to the user", `RemoteRepoBase`) through
`RequestResponseHelper.sendBodyResponse` and `sendHeadResponse`, as it answers a cached
file, and `setBasicHeaders` names both alike. No capture of such an answer is known [I]
([#1594](https://github.com/weaveplatform/artifactweave/issues/1594)). A document a route
builds per request names no file.

`storeArtifactsLocally=false` is a repository setting, and treated as nonpersistent. An
upstream `Cache-Control: no-store` is not: the remote keeps that answer like any other,
under the repository's retrieval cache period, and serves it offline and as failure-time
stale. 6.20's remote fetch (`HttpRepo`) never reads the upstream Cache-Control. 7.x sends
`no-store` on Docker manifests (RTFACT-27199) and on Maven metadata and snapshots
(RTFACT-15016, RTFACT-6983) for the proxies in front of it (RTFACT-17758), and a 7.x
remote over a 7.x upstream still caches that metadata (RTFACT-30785, an edge's Smart
Remote over its main server). Honouring it would leave a remote over artifactweave or
Artifactory with nothing to serve offline. A response whose `Vary` names anything but
`Accept` and `Accept-Encoding` stays nonpersistent, as above. A response marked
`private` is restricted to its configured repository/source identity; `no-cache` requires
validation, and `must-revalidate` forbids failure-time stale fallback. Do not expose a
cached authenticated response to another repository. The other HTTP header interaction
and the repository TTL override are [I] RC-3: P9 takes the more restrictive freshness
requirement.

No-store artifacts use bounded buffers and do not promise a clean error status after
headers have been sent: a truncated stream must terminate with a read/framing error,
never look like a complete successful download. Policies requiring whole-body checks
may spool to bounded temporary storage before response headers, deleting it on every
exit; this is not a durable cache. Rewritten metadata must be fully parsed/validated
within its size limit before response headers. No automatic retry after any client
body bytes have been sent.

## Atomic state, invalidation and clocks

**[#619](https://github.com/weaveplatform/artifactweave/issues/619)/#622 implementation decisions [I], RC-4.** Fetch to a provisional blob outside
SQL transactions; calculate SHA-256, SHA-512, SHA-1 and MD5 in one pass. At EOF validate
length, upstream checksum policy, MIME and format admission. Publish the item, blob
reference, authoritative raw metadata pointer, cache-state record, format index changes
and required durable work together through the existing item/store contracts. A blob
left by a failed transaction is unreferenced GC material, never a readable item. A failed
refresh leaves the former committed version intact. No-store never acquires a durable
reference. Preserve original upstream checksums separately from calculated hashes:
`pass-thru` may expose an upstream checksum, but it cannot corrupt content addressing.

Cache state needs `fetchedAt`, `validatedAt`, validators, representation kind,
`negativeUntil`, last failure/cooldown and the identity/epoch above. They are distinct
from Item.Created/Modified/Updated and from download/usage statistics. Success times
are stamped on successful completion, not request start or stale access. TTL is computed
from `validatedAt`; 304 advances it only after current-generation validation. On restart,
keep complete data/negatives and deadlines, lose process flights; tolerate backward
wall-clock movement without manufacturing freshness. Use injected clocks in tests.

| Mutation | Required transition and race protection |
|---|---|
| Metadata zap, path-scoped or whole remote | Increment affected metadata/negative epoch; expire mutable metadata, clear matching negatives, retain complete bytes and binary entries. No eager network request. An older in-flight completion cannot undo the zap. |
| Path/cache deletion or unused cleanup | Remove matching positive/negative state, validators and indexes with existing item/blob/trash semantics; advance epoch even if only a negative existed. A matching in-flight fetch cannot resurrect the path. |
| URL, source endpoints/layout, credential, TLS/proxy or request-header/query change | Advance source generation; rebuild client and cookie/token state, invalidate negatives and normal-read reuse. Retain old bytes only for an authorized explicit cache read; never fall back across generations. |
| Offline, hardFail, TTL, no-store or allow/deny policy change | Re-evaluate on each request and at commit; cancel prohibited work. TTL uses existing success time; shortening it can expire an entry immediately. Enabling no-store fences old fills. Cosmetic description/notes changes do not invalidate bytes. |
| Delete/recreate repository | New incarnation; cancel flights/work/clients and remove state. Old completion cannot bind to the reused key. |
| Restore from trash/reindex | Restore bytes as cached content with fresh invalidation epoch, not invented upstream validation time. Reindex reconstructs local indexes; normal remote metadata remains unvalidated until checked. |

Before publishing a candidate, compare incarnation, source generation and path epoch
inside the transaction. If changed, discard; do not retry silently under an obsolete
authorization. A caller retries as a new authorized operation. During a singleflight,
CacheOnly callers never join a MayFetch operation, and a network-forbidden project
caller cannot join an external-fill flight. Multi-node deduplication/leases are
P35; atomic generation checks are required in all stores now.

The application's authority fence (`Policy.CheckCurrent`) re-reads the repository and
the options built from it (its proxy and client certificate). Options that read but
changed supersede the read, 503, and so does a read that fails, unless the store failed
to run its statement (`kernel.ErrStore`): that is the server's storage fault, 500
"internal error", logged once [I]
([#1489](https://github.com/weaveplatform/artifactweave/issues/1489)). As a read starts,
before any upstream exchange, a failed options read keeps its 502 and a failed
repository read its 503.

**Cleanup clock [I], RC-5.** [#622](https://github.com/weaveplatform/artifactweave/issues/622) uses last successful content use, initialized on first
cache commit, as the inactivity clock. Successful GET/range delivery and successful
signed delivery issuance count under existing download-accounting rules; HEAD,
validation probes and failed reads do not. Update activity even when a proxy cache hit
avoids a download counter increment. Recheck eligibility transactionally before delete;
zero disables cleanup. Run bounded durable batches, with protected/derived/sidecar
ownership handled through existing services. The exact vendor activity exclusions and
trash behavior remain a capture obligation, not a reason to leave cleanup inert.

## Transport, security and work bounds

The following are artifactweave limits and decisions, not claimed vendor defaults.
[#617](https://github.com/weaveplatform/artifactweave/issues/617)/#618 implement transport controls; [#620](https://github.com/weaveplatform/artifactweave/issues/620) owns scheduling; [#615](https://github.com/weaveplatform/artifactweave/issues/615) must prove they hold.

- Only HTTP(S) external sources. Reject dot traversal (including decoded variants),
  fragments, userinfo and scheme/authority confusion before requesting. Normalize repeated
  path separators by default; `disableUrlNormalization` preserves them, not traversal.
  Preserve escaped package slashes and signed raw query spelling. Append configured query
  pairs after source pairs and propagated client pairs last, without silently replacing
  duplicate names; [#617](https://github.com/weaveplatform/artifactweave/issues/617) tests order and escaping. Do not append credentials or unrelated
  client query parameters to metadata-provided signed download URLs. `propagateQueryParams`
  is opt-in; meaningful propagated query variants partition response identity.
- A client request's matrix parameters follow the upstream path, after its last segment,
  as Artifactory appends them to the remote request URL (#1371); an external or
  metadata-provided URL takes none, and neither do the checksum files a Maven remote reads
  beside an artifact. They do not partition response identity: the answer is cached at the
  bare path, and a cached copy is matched against them before the upstream is asked.
  Every byte a path segment may not carry is percent-encoded, so `/`, `?`, `#` and a space
  in a key or value travel as `%2F`, `%3F`, `%23` and `%20` rather than moving the request
  elsewhere; an escape already made is kept and a stray `%` becomes `%25`. A backslash,
  NUL, CR or LF travels as `%5C`, `%00`, `%0D` or `%0A`, the bytes Artifactory sends
  (#1420); the transport accepts those escapes only in the matrix string the request
  appended (`CheckedRequestURL`), and still refuses them, escaped or not, in the
  repository URL and the item path (`CheckedURL`). A string whose decoded form holds a
  piece between `/`, `\` or NUL that reads as a dot segment, `.` or `..` alone or before a
  `;`, `?` or `#`, is left off whole and the bare path asked for: Artifactory sends its
  `/`, `;` and dots unescaped, so the upstream resolves another file, and escaped it
  would still be a dot segment for an upstream that decodes before it resolves, strips
  path parameters or splits off the query.
- At most 10 redirects. Re-evaluate destination policy at every hop, DNS resolution and
  token realm. Explicit private upstream authorities may be configured; metadata may not
  grant itself loopback/link-local/metadata-service or arbitrary internal access. Default
  cross-origin redirects strip repository credentials and sensitive custom headers.
  `allowAnyHostAuth=true` permits repository auth on an otherwise allowed HTTPS redirect,
  not caller auth, proxy auth, a TLS downgrade, or an unrestricted SSRF bypass. Cookies
  stay in a per-source-generation jar with domain/path/secure rules. [#618](https://github.com/weaveplatform/artifactweave/issues/618) records the
  deliberate security restrictions and their compatibility captures (RC-6).
- `socketTimeoutMillis` bounds connection establishment and idle network progress;
  `metadataRetrievalTimeoutSecs` bounds a complete metadata attempt including waiting for
  a shared flight. Zero disables that particular configured timer, not cancellation or
  concurrency limits. A client disconnect cancels its work/wait. Shutdown cancels all
  work and closes idle clients. Metadata/body/error limits apply after decompression.
- Initial parser limits: 64 MiB metadata/listing body, 64 KiB upstream error body,
  1 MiB response headers; stream artifacts with a fixed-size buffer. Oversize metadata
  is 502, not a partially cached success. File size is not constrained by metadata limits.
  [#617](https://github.com/weaveplatform/artifactweave/issues/617)/#619 expose injectable limits for tests; changes need documented compatibility
  evidence, not a silent test-only higher limit.
- Initial admission limits: 8 active upstream operations per repository, 64 per process,
  with at most 256 queued waiters per repository. Excess demand receives 503 rather than
  an unbounded goroutine/queue. Deadlines include queue waits. Reserve no parallel slots
  while waiting recursively for work owned by the same source.
- Transport performs no automatic status retry. The policy permits at most ten consecutive
  connection-error attempts before entering assumed-offline, sharing the attempt counter
  per source generation. Back off between attempts, capped by the assumed-offline period;
  every attempt remains within the caller/metadata deadline. If that deadline expires
  earlier, stop and retain the counter for subsequent demand rather than extending the
  request. Successful communication resets the counter. `assumedOfflinePeriodSecs=0`
  disables assumed-offline; it does not permit an unbounded per-request retry loop. At
  cooldown expiry one on-demand probe is admitted; failure restarts the cooldown, success
  clears it. This scheduling of the documented ten attempts across demand is **[I] RC-7**,
  not a verified 7.161.32 retry timeline. A 429 uses
  a separate per-source cooldown, `Retry-After` capped at 300 seconds (1 second when
  missing/invalid); no automatic retry during the caller's request.
- Eager Maven companions and Smart Remote side effects use durable, deduplicated work,
  at most 3 attempts with backoff per queued operation, then a visible failed state;
  they cannot multiply the foreground request. Cache-only/offline disables their network
  dispatch. [#634](https://github.com/weaveplatform/artifactweave/issues/634) must document a peer statistics idempotency contract before enabling
  retries; otherwise use at-most-once submission and surface uncertainty.
- [#635](https://github.com/weaveplatform/artifactweave/issues/635) listing is nonrecursive by default, at most 100 pages and 10,000 entries per
  query; [#636](https://github.com/weaveplatform/artifactweave/issues/636) uses the documented AQL remote-member limit (5) and rejects cycles. Shared
  source nesting has a visited-identity set and maximum depth 8. Exhaustion is a typed
  error, never a falsely complete empty or partial list. Browsing now implements HTML
  directory indexes and authenticated Smart Folder Info, caching only raw metadata.
  Cache-only storage/aliases do not initiate listings. For
  [#213](https://github.com/weaveplatform/artifactweave/issues/213), Maven `remote=1`
  consults metadata independently of the browsing flag; non-Maven layout searches
  require `listRemoteFolderItems`, as documented by
  [JFrog's version-search API](https://docs.jfrog.com/artifactory/reference/searchVersions).
  [#672](https://github.com/weaveplatform/artifactweave/issues/672) implements the
  [mapped discovery contract](../operations/mapped-remote-discovery.md): canonical
  scopes and exact-file grants are separate from upstream lexical cursors, with
  lossless paired download paths and atomic layout-edit source fences. Cache-only
  searches never contact upstream (RC-8).
  [Search bounds and visibility](../operations/upstream-search.md) retain the live comparison obligations.

### Worker hooks (#2265, #2266)

Remote Workers run in 7.x's workflow order around a read's upstream requests
([worker event types](https://docs.jfrog.com/administration/docs/worker-event-types.md)):
- `ALT_REMOTE_PATH` once, just before the read's first upstream request;
- `BEFORE_REMOTE_INFO` right before the information request (the `HEAD` preflight, a
  caller's `HEAD`, or a request the policy marks `Info`);
- `BEFORE_REMOTE_DOWNLOAD` right before the content `GET`;
- `ALT_ALL_RESPONSES` (every status) and the deprecated `ALT_RESPONSE` (200 and 206
  only **[I]**) on the response the policy receives, before it acts on it;
- `ALT_REMOTE_CONTENT` on a 200 to a content `GET`, before any of the body is admitted;
- `AFTER_REMOTE_DOWNLOAD` once the fill's cached copy is committed.

The response actions answer proceed, refuse or warn only. 7.x's documented results carry
no replacement response, headers or content, so none is supported **[I]**.

- The policy runs the hooks only for a read that goes upstream; a cache hit, offline,
  assumed-offline, cooldown, Smart Remote peer read and remote search run none **[I]**.
- `remote.Request.Hooks` carries the read's hooks to the transport, which calls each
  just before its exchange; a `bypassHeadRequests` remote sends no `HEAD`, so only the
  download hook runs **[I]**. Each hook runs at most once per read, so a registry auth
  retry does not run it again; the docker registry path sends only `GET`s **[I]**.
- `Request.Header` cannot carry a worker's headers, because credential preparation
  rebuilds a request's headers from the remote's settings. The transport adds them after
  preparation, never replacing the remote's own, and re-adds them only on a same-origin
  redirect **[I]**.
- A read a worker wants leaves the single flight (RC-4's fences still apply) and skips
  the shared assumed-offline recovery probe; a superseded fill serves the copy the other
  fill published **[I]**.
- A `STOP` is a `remote.WorkerRefusal` (403), checked before every failure path: no
  failure is recorded, no negative or positive entry is cached, and no stale copy is
  served **[I]**. A worker error proceeds.
- A `STOP` from a response action is answered the same way. The response's body is
  closed unread, and neither its status nor a failure is recorded, because a refusal is
  not the upstream's state **[I]**.
- `ALT_REMOTE_PATH`'s `modifiedRepoPath` becomes `Request.Path` for every exchange of
  the read: `HEAD`, `GET` and revalidation. The cache key, the item path and the
  downstream answer stay the requested path **[I]**. The path is used only when it names
  the same repository and is a clean relative file path that the transport would send
  as it is. It then resolves under the remote's configured URL, so it cannot reach
  another host. Otherwise, and for a read whose format maps its own upstream path
  (`Resource.UpstreamPath`, `ExternalURL`), it is ignored with a WARN line naming the
  worker **[I]**.

## Field ownership and required evidence

This matrix covers every common/remote field in research 03 and `internal/artifacts/api/repo.Config`,
including inherited ecosystem fields and the nested `contentSynchronisation` flags. **Stored** means accepted/echoed at the P8 baseline,
not effective remote behavior. **Existing** names a reusable current control. Every P9
row includes a concrete implementation owner and success/denial/failure evidence; all
rows additionally require [#637](https://github.com/weaveplatform/artifactweave/issues/637) create/update/read and secret-masking fixtures. Tests
must assert upstream counts and persisted state, not only response status. [#639](https://github.com/weaveplatform/artifactweave/issues/639) cannot
sign off an unimplemented P9 row. Phase-owned rows are intentionally still inert in P9.

| Fields | Baseline; runtime/storage/security owner | Success / denial / failure and invalidation evidence |
|---|---|---|
| `key`, `rclass`, `packageType` | Existing CRUD validation; [#616](https://github.com/weaveplatform/artifactweave/issues/616)/#619 incarnation and source dispatch | Accepted remote vs wrong class/type; no client deploy; delete/recreate race cannot reuse content. |
| `description`, `notes` | Existing metadata/access masking; [#637](https://github.com/weaveplatform/artifactweave/issues/637) | Echo administrator notes, hide public notes; update changes no cache identity. |
| `projectKey`, `environments` | Stored project association; [#614](https://github.com/weaveplatform/artifactweave/issues/614) design, P11/#487 authorization closure | [#616](https://github.com/weaveplatform/artifactweave/issues/616) tagged source seam tests; P11 cross-project read-only/read-write, unshare and deletion tests. P9 does not claim sharing works. |
| `includesPattern`, `excludesPattern`, `blackedOut` | Existing read policy, [#616](https://github.com/weaveplatform/artifactweave/issues/616)/#621 integration | Allowed request fetches; denied/blackout makes zero calls even on cache hit; policy change during fetch fences response. |
| `repoLayoutRef`, `remoteRepoLayoutRef` | Existing layout parsing, upstream mapping stored; [#616](https://github.com/weaveplatform/artifactweave/issues/616)/#625, [#213](https://github.com/weaveplatform/artifactweave/issues/213) | Mapped artifact/version lookup; malformed/unrepresentable path denied before I/O; layout change advances generation. |
| `propertySets` | Stored without effect: no property set constrains an item's properties (P28); [#619](https://github.com/weaveplatform/artifactweave/issues/619)/#634 | Cached item/property behavior; unauthorized annotation fails; sync failure retains prior complete properties. |
| `priorityResolution` | Stored selection flag; P10 | Ordered/priority merge and permission filtering; P9 must not reorder one-source responses. |
| `downloadRedirect`, `cdnRedirect`, `signedUrlTtl` | Existing delivery machinery/read-only TTL, which a read gives as `90` when unset (`Full`, [#1479](https://github.com/weaveplatform/artifactweave/issues/1479)); [#621](https://github.com/weaveplatform/artifactweave/issues/621) | Cold fill then warm signed delivery yields same bytes; unauthorized request gets no signed URL; signing/backend failure preserves cache. |
| `primaryKeyPairRef`, `secondaryKeyPairRef` | Existing signing keys for `primaryKeyPairRef`; nothing signs with `secondaryKeyPairRef` (P29); remote use adapter-specific; [#630](https://github.com/weaveplatform/artifactweave/issues/630)/#632 preserve upstream signatures | Rotation cannot re-sign foreign content or trust stale credentials; invalid provenance/checksum fails. P23 delivered the operations that set and clear both fields (#2769); P28 owns the remaining signing surfaces, P29/P30 later formats. |
| `xrayIndex`, `xrayDataTtl` | Stored/read-only metadata; P26 | Scanner/index/TTL success and denied/failing scanner proofs belong P26; no P9 scanning claim. |
| `url` | Stored; [#617](https://github.com/weaveplatform/artifactweave/issues/617) transport, [#618](https://github.com/weaveplatform/artifactweave/issues/618) destination policy, [#619](https://github.com/weaveplatform/artifactweave/issues/619) generation | HTTP/HTTPS fetch; reject unsupported/traversing destination; source rotation cannot reuse prior source bytes. |
| `username`, `password`, `enableTokenAuthentication` | Sealed/masked config; [#618](https://github.com/weaveplatform/artifactweave/issues/618) Basic/Bearer, [#623](https://github.com/weaveplatform/artifactweave/issues/623) Docker challenge | Correct auth vs wrong credentials; no caller credential forwarding; rotation invalidates clients/flights/cache identity. |
| `proxy`, `disableProxy`, `localAddress` | Stored plus descriptor proxy config; [#617](https://github.com/weaveplatform/artifactweave/issues/617)/#618 | Recording proxy/bind success, disabled proxy bypass; unavailable proxy/bind fails boundedly; changed proxy rebuilds client. |
| `socketTimeoutMillis`, `metadataRetrievalTimeoutSecs` | Stored; [#617](https://github.com/weaveplatform/artifactweave/issues/617) timers, [#620](https://github.com/weaveplatform/artifactweave/issues/620) fallback | Fake-time delayed headers/body/metadata; cancellation and timeout preserve old cache; no waiter poisons another. |
| `queryParams`, `propagateQueryParams`, `disableUrlNormalization` | Stored; [#617](https://github.com/weaveplatform/artifactweave/issues/617)/#619 | Escaped/slashed/query variants remain distinct; traversal/credential propagation rejected; signed query and source-change tests. |
| `allowAnyHostAuth`, `enableCookieManagement`, `clientTlsCertificate` | Stored; [#618](https://github.com/weaveplatform/artifactweave/issues/618) | Explicit allowed auth/mTLS/cookie flow; host/downgrade/untrusted certificate denial; cookie isolation/rotation/resource cleanup. |
| `customHttpHeaders[].name/value/sensitive` | Stored; sensitive values sealed/masked; [#618](https://github.com/weaveplatform/artifactweave/issues/618) | Header reaches permitted source; CRLF/reserved transport header rejected; sensitive values absent from redirects/logs and other repos. |
| `remoteRepoChecksumPolicyType` | Stored; [#619](https://github.com/weaveplatform/artifactweave/issues/619) integrity, [#625](https://github.com/weaveplatform/artifactweave/issues/625) sidecars | `generate-if-absent`: accept missing, reject mismatch; `fail`: reject missing/mismatch; `ignore-and-generate`: compute; `pass-thru`: retain claimed separately. Test corrupt/partial body and transaction failure. |
| `retrieveSha256FromServer` | Stored generic flag; [#621](https://github.com/weaveplatform/artifactweave/issues/621)/#619/[#1495](https://github.com/weaveplatform/artifactweave/issues/1495) | Enabled, a cold checksum request of any algorithm whose file's info has no value reads the upstream's `<file>.<alg>` without keeping it or the file; disabled, it answers 404 "Checksum not found for <file>"; mismatch never changes computed blob hash. |
| `blockMismatchingMimeTypes`, `mismatchingMimeTypesOverrideList` | Stored; [#619](https://github.com/weaveplatform/artifactweave/issues/619) with adapter admission; 7.x's block-list rule ([#1316](https://github.com/weaveplatform/artifactweave/issues/1316)) | An upstream label that is none of the requested types is refused only when it is on the block list: `text/html` and `application/xhtml+xml`, or the override list, which replaces them. On the item route the requested types are the client's `Accept` types, without parameters and lowercased, and the type of the URL asked for when the client sends no `Accept` or only `*/*` ([#1377](https://github.com/weaveplatform/artifactweave/issues/1377)); a format route requests the type of the URL asked for [I], which can differ from the path's, as a NuGet v2 download's `packages/<id>/<version>` has no type (7.x's `HttpRepo.getAcceptableHeaders` reads `NamingUtils.getMimeType` of its download URL, [#1392](https://github.com/weaveplatform/artifactweave/issues/1392)). An absent, `*/*` or `application/octet-stream` label, or a requested `application/octet-stream`, is not checked, and the body is not read for its type; an archive format's own validator reads it. On the item route and on a format route a refusal answers 409 with 7.x's message, in the route's own error envelope, `Error fetching <url>: Mismatching mime types found in request: [<types>] and response: <label>, and this repo blocks <label> on mismatch; Path: '<repository>:<path>'`, GET and HEAD, and the path answers it again without an upstream request until `missedRetrievalCachePeriodSecs` pass or the path is zapped ([#1376](https://github.com/weaveplatform/artifactweave/issues/1376)); a cached copy that has expired is served on the request that met the refusal (R12). A format route answered 502 before #1392; how each 7.x native API words the 409 to its client is [I]. Raw metadata an adapter expects as one type (`ExpectedContentType`, `ExpectedContentTypes`) is held to that type instead, body included, by the adapter's own check, which is not 7.x's block list, and a label or body outside it answers 502, not remembered. |
| `retrievalCachePeriodSecs`, `missedRetrievalCachePeriodSecs` | Shared runtime freshness policy and maintenance; [#620](https://github.com/weaveplatform/artifactweave/issues/620)/#622 | R2–R7 including exact expiry, zero missing TTL, 304, negative delete/zap; errors cannot extend freshness. |
| `hardFail`, `offline`, `assumedOfflinePeriodSecs` | Stored; [#620](https://github.com/weaveplatform/artifactweave/issues/620) | R9–R12 combinations, fake-clock recovery; 401/403/429 not converted to negative or connection outage. |
| `storeArtifactsLocally` | Stored; [#620](https://github.com/weaveplatform/artifactweave/issues/620)/#619/#621 | R13 full/range/HEAD, source fault/truncation; no new durable artifact/negative/index/blob reference; setting change fences pending fill. |
| `unusedArtifactsCleanupPeriodHours` | Persistent paged maintenance worker; [#622](https://github.com/weaveplatform/artifactweave/issues/622) | Zero/no cleanup; expired vs recently used; concurrent read/fill/delete, restart, sidecar/trash/blob/index consistency. |
| `shareConfiguration` | Implemented authenticated sanitized configuration view; [#634](https://github.com/weaveplatform/artifactweave/issues/634) discovery | Field whitelist never exposes secrets; unsupported/denied peer discovery fails explicitly. Provider deprecation alone does not exclude this compatibility surface. |
| `synchronizeProperties` | Implemented initial-only item property synchronization; [#634](https://github.com/weaveplatform/artifactweave/issues/634) initial properties, [#619](https://github.com/weaveplatform/artifactweave/issues/619) atomic storage | Enabled initial properties vs disabled; denied/property-fetch failure cannot partially publish; preserve local annotations. |
| `contentSynchronisation.enabled` | Implemented authenticated peer discovery and TTL negotiation; [#634](https://github.com/weaveplatform/artifactweave/issues/634) capability negotiation | Smart peer vs ordinary source; unsupported capability/recursive chain fails explicitly; source change invalidates negotiation. |
| `contentSynchronisation.statistics.enabled` | Implemented with bounded durable work and current-source fences; [#634](https://github.com/weaveplatform/artifactweave/issues/634) | Cached normal download reports usage when enabled; alias/offline never calls out; duplicate/retry failure cannot multiply counters. |
| `contentSynchronisation.properties.enabled` | Implemented with bounded durable work and current-source fences; [#634](https://github.com/weaveplatform/artifactweave/issues/634) | Expired normal read refreshes upstream-owned properties, disabled does not; failure keeps prior values; Docker digest pull limitation retained. |
| `contentSynchronisation.source.originAbsenceDetection` | Implemented with bounded durable work and current-source fences; [#634](https://github.com/weaveplatform/artifactweave/issues/634) | Confirmed origin deletion distinguished from outage/denial; generic limitation explicit; no destructive delete on unconfirmed absence. |
| `listRemoteFolderItems` | Implemented/default off; [#635](https://github.com/weaveplatform/artifactweave/issues/635), [#213](https://github.com/weaveplatform/artifactweave/issues/213), [#1640](https://github.com/weaveplatform/artifactweave/issues/1640) | Off causes no browse call; on exposes uncached children through bounded HTML/Smart listings without fetching binaries. Direct browsing combines cached and live names, preserving cached types and explicit folder presence after ordinary upstream failure. New cache-composition faults abort sanitized404; earlier typed source/authority answers remain. `TestListing*`, `TestSmartListing*`, `TestAccRemoteFolder*`, `TestRemoteBrowsing*` and `@remote_listing` cover filtering, ownership, presence, pagination, malformed responses, cache-only/offline and final fences. #213 adds non-Maven version-search use. |
| `handleReleases`, `handleSnapshots`, `suppressPomConsistencyChecks`, `rejectInvalidJars` | Existing local Maven checks, remote intent stored; [#625](https://github.com/weaveplatform/artifactweave/issues/625)/#619 | Allowed artifact vs disallowed release/snapshot or malformed JAR/POM; failed admission preserves cache; no upstream call for known denied kind. |
| `fetchJarsEagerly`, `fetchSourcesEagerly` | Stored; [#625](https://github.com/weaveplatform/artifactweave/issues/625)/#620 durable companions | Enabled fetches at most companion work, disabled none; failure cannot fail an already valid requested artifact or spawn retries without bound. |
| `maxUniqueSnapshots` | Implemented for local and remote Maven/NuGet by [#625](https://github.com/weaveplatform/artifactweave/issues/625)/#629, using existing durable work and shared #622 maintenance | Bound cached versions, zero unlimited; cleanup cannot delete current referenced sidecars; interrupted job resumes. |
| `snapshotVersionBehavior`, `checksumPolicyType` | Local deployment semantics already implemented; [#625](https://github.com/weaveplatform/artifactweave/issues/625)/#626 prohibit client deploy to remotes | Do not rename upstream snapshots or apply local upload checksums to fetched content; cache preserves upstream identity; P9 uses remote checksum policy. |
| `dockerApiVersion`, `blockPushingSchema1`, `dockerProjectId` | Existing local Docker rules; remote configuration stored; [#623](https://github.com/weaveplatform/artifactweave/issues/623)/#624 | V2 pull/project scope; no client remote push; challenge denial/manifest digest mismatch. Legacy V1 cannot activate a new remote protocol. |
| `maxUniqueTags`, `dockerTagRetention` | Local tag-retention settings and shared #622 maintenance; [#624](https://github.com/weaveplatform/artifactweave/issues/624) owns remote reachability/retention integration | Remote pulls do not silently apply local push retention; explicit cache deletion/cleanup preserves manifest/blob references. |
| `externalDependenciesEnabled`, `externalDependenciesPatterns` | Stored; [#624](https://github.com/weaveplatform/artifactweave/issues/624) Docker/OCI, [#630](https://github.com/weaveplatform/artifactweave/issues/630) Helm, [#633](https://github.com/weaveplatform/artifactweave/issues/633) Go seam; [Bower virtual rewrite/allowlist](../testing/bower.md) is implemented under #768; [CocoaPods HTTP/Git source and submodule policy](../testing/cocoapods.md) is #771 | Enabled matched URL fetched; disabled/unmatched/unsafe URL denied; redirect/credential leak tests. Each CocoaPods root and submodule URL is checked before network access, with current authority rechecked before cache publication. |
| `pyPIRegistryUrl`, `pyPIRepositorySuffix` | Stored; [#627](https://github.com/weaveplatform/artifactweave/issues/627) | Registry/simple/JSON/dist split with variant-correct rewriting; bad external link denied; upstream outage preserves raw metadata. |
| `feedContextPath`, `downloadContextPath`, `v3FeedUrl`, `symbolServerUrl`, `forceNugetAuthentication` | [NuGet v2/v3 and symbols](../operations/nuget-remote.md) implemented: [#628](https://github.com/weaveplatform/artifactweave/issues/628) v3, [#629](https://github.com/weaveplatform/artifactweave/issues/629) v2/symbols, existing force-auth policy reused | Discovery/restore/symbol download; anonymous force-auth denial; altered feed/signature/failed fetch cannot publish partial metadata. |
| `chartsBaseUrl` | Stored; [#630](https://github.com/weaveplatform/artifactweave/issues/630) | Relative/absolute upstream chart and provenance URLs; external allow-list rejection; retain upstream index entries for uncached charts after reindex. |
| `terraformRegistryUrl`, `terraformProvidersUrl` | Stored; [#631](https://github.com/weaveplatform/artifactweave/issues/631)/#632 | Module/provider discovery and mirror bytes/signatures; unsafe URL or wrong repo type denied; source change/expired URL recovery. `terraformType` remains disallowed on remote; `terraformbackend` remains a disallowed remote class. |
| `vcsType`, `vcsGitProvider`, `vcsGitDownloadUrl` | Bower's native HTTP(S) Git pointer path uses provider/download settings in Phase 9c LAN-07; [#633](https://github.com/weaveplatform/artifactweave/issues/633) handles the Go GOPROXY source seam; shared VCS remains separately owned | Bower registry pointer and Git refs/archive proof; Private Stash SSH locators map to configured HTTP provider endpoints under #768. Other VCS clone/ref/auth/depth/archive work retains its own owner. |
| `curated`, `passThrough` | Stored/inert; P27 Curation/PTC | Explicit policy allow/block/audit and user-context privacy tests in P27; P9 never claims scanned/approved content or forwards caller context by default. |
| `bowerRegistryUrl` | Phase 9c LAN-07 native Bower remote uses the configured registry for name-to-Git pointers and search; [Bower client evidence](../testing/bower.md) | Validated pointer origin/path, bounded Git refs/archive, permission-safe metadata, private HTTPS credentials, cache/offline and live public client proof. Private registration and virtual external rewrite/shorthand have native client evidence under #768. |
| `composerRegistryUrl`, `hexPublicKey` | Native Composer and Hex format work | See [Composer](../operations/composer.md) and [Hex](hex-client.md) client evidence. |
| `gitRegistryUrl`, `cargoAnonymousAccess`, `cargoInternalIndex`, `podsSpecsRepoUrl` | Format-specific settings | Cargo sparse retrieval is documented in [Cargo operations](../operations/cargo.md); `gitRegistryUrl` remains a legacy Git-index setting. CocoaPods uses the native CDN index; the retired Specs Git index is superseded, while Git-sourced pod content is fetched and cached independently ([client guide](../testing/cocoapods.md)). |
| `forceMavenAuthentication`, `forceP2Authentication`, `forceConanAuthentication`, `enableConanSupport` | `forceMavenAuthentication` and `forceP2Authentication`: a Maven or P2 virtual repository with its flag on answers every request without credentials to its item paths, whatever the method or query, 401 "Unauthorized" with the Basic challenge, ahead of authentication and routing, as 7.x's force-authentication filter does (`ForceAuthentication` and `Forced`, `internal/artifacts/adapters/http/itemkit/force.go`, [#1280](https://github.com/weaveplatform/artifactweave/issues/1280), [#1435](https://github.com/weaveplatform/artifactweave/issues/1435)); a P2 remote, and a Gradle, Ivy or SBT virtual repository, store their flag with no effect ([P2 guide](../testing/p2.md#anonymous-access-and-force-authentication), [research 03](../research/03-repository-configuration-model.md#per-ecosystem-summary)). `forceConanAuthentication`: the Conan protocol's `Challenge` (`internal/artifacts/ecosystem/conan/http/conan.go`), which the package route kit applies before it routes an anonymous request under `/api/conan/{repoKey}/`. `enableConanSupport`: derived from the package type as 7.x does (`RepositoryConfigurationBase.setPackageTypeConfig`, 7.161.26), so a Conan repository's v1 read reports it true whatever the create sent, every other type's reports it false, and the v2 read and the configurations list leave it out (`Full` and `Relevant`, `internal/artifacts/api/repo/views.go`, [#1440](https://github.com/weaveplatform/artifactweave/issues/1440), [#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). The v1 read gives every type the three `force*` flags of NuGet, P2 and Conan, `false` unless the repository is of the flag's type (`Full`, [#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). | `TestAccMavenForceAuthenticationOnAVirtual`, `TestAccMavenForceAuthenticationWithAnonymousAccessOff` and `TestAccMavenForceAuthenticationPassesOtherCredentialsOn` (`test/server/artifacts/maven`), `TestAccP2ForceAuthenticationOnAVirtual`, `TestAccP2ForceAuthenticationIsTheNamedVirtualRepositorys` and `TestAccP2ForceAuthenticationOnEveryMethod` (`test/server/artifacts/p2`), `TestUnitForcedIsAMavenOrP2VirtualRepositorysFlag`, `TestUnitForceAuthenticationChallengesBeforeRouting` and `TestUnitForceAuthenticationCountsAnonymousCredentialsAsNone` (`internal/artifacts/adapters/http/itemkit`); the kit's `TestAccChallenge` (`internal/artifacts/adapters/http/pkgroute/resolve_test.go`) and `TestAccConanForceAuthentication` (`test/server/artifacts/conan`) for `forceConanAuthentication`; `TestAccConanEnableConanSupportReads` (`test/server/artifacts/conan`) and `TestUnitEnableConanSupportIsTheConanTypes` (`internal/artifacts/api/repo`) for `enableConanSupport`; `TestUnitForceFlagsOnEveryClass` (`internal/artifacts/api/repo`) and `TestAccVirtualForceFlags` (`test/server/artifacts`) for the force flags of other types. |
| `calculateYumMetadata`, `yumRootDepth`, `yumGroupFileNames`, `enableFileListsIndexing` | Local, federated and virtual RPM settings: `calculateYumMetadata` and `yumRootDepth` implemented in P9c ([#759](https://github.com/weaveplatform/artifactweave/issues/759)). With `calculateYumMetadata` on, a deploy or delete of a package in a local or federated repository queues the repodata rebuild; `yumRootDepth` sets the folder depth of each `repodata/`, and a virtual repository reads its own. `yumGroupFileNames` and `enableFileListsIndexing` remain stored only: the repodata lists no group file and has no `filelists.xml` ([#1353](https://github.com/weaveplatform/artifactweave/issues/1353)) | Linux metadata/signature/index and malformed upstream tests; remote authoritative metadata is never synthesized from cached subset. |
| `debianTrivialLayout`, `ddebSupported`, `optionalIndexCompressionFormats` | Local, federated and virtual Debian settings: `debianTrivialLayout` and `ddebSupported` implemented in P9c ([#758](https://github.com/weaveplatform/artifactweave/issues/758)), `optionalIndexCompressionFormats` with [#1274](https://github.com/weaveplatform/artifactweave/issues/1274). A Debian remote stores `ddebSupported` and `debianTrivialLayout` and reads them as `false` when never set, as 7.x's does ([#1372](https://github.com/weaveplatform/artifactweave/issues/1372)), and a repository of any other type reads both as `false` (`Full`, [#1479](https://github.com/weaveplatform/artifactweave/issues/1479)); the remote schema does not declare `optionalIndexCompressionFormats`. See [research 03](../research/03-repository-configuration-model.md) | A remote Debian repository relays the indexes its upstream serves and never writes its own forms ([#1273](https://github.com/weaveplatform/artifactweave/issues/1273)). |
| `archiveBrowsingEnabled` | A download from the remote's cache names its file as 7.x does with the flag on: no `Content-Disposition`, a browser sandboxed ([#1579](https://github.com/weaveplatform/artifactweave/issues/1579)); partial existing archive APIs; P28 | Native archive inspection/indexing toggle/permission/bomb tests; [#621](https://github.com/weaveplatform/artifactweave/issues/621) fetching bytes does not complete this flag. |

Fields exclusively for virtual aggregation (`repositories`, `defaultDeploymentRepo`,
`artifactoryRequestsCanRetrieveRemoteArtifacts`, `virtualRetrievalCachePeriodSecs`,
`externalDependenciesRemoteRepo`, `pomRepositoryReferencesCleanupPolicy`, `keyPair`,
`hideUnauthorizedResources`, `resolveDockerTagsByTimestamp`,
`useNamespaces`, `debianDefaultArchitectures`, `p2Urls`) belong P10 and the relevant
format phase; `members` belongs P13, `encryptStates` to the implemented local Terraform
backend, and `forceMetadataNameVersion`/`forceNonDuplicateChart` to local Helm admission.
Their presence in a shared JSON model is not a new P9 remote capability.

## Adapter and phase handoffs

| Owner | P9 proof / receiving boundary |
|---|---|
| [#615](https://github.com/weaveplatform/artifactweave/issues/615), [#637](https://github.com/weaveplatform/artifactweave/issues/637), [#638](https://github.com/weaveplatform/artifactweave/issues/638), [#639](https://github.com/weaveplatform/artifactweave/issues/639) | Deterministic status/body/time/auth faults; provider apply/empty-plan/destroy separately from content; optional real-upstream monitoring; final native/client, security and CI sign-off. Fakes are not vendor observations. |
| [#623](https://github.com/weaveplatform/artifactweave/issues/623)/#624 Docker/OCI/Helm OCI | Challenge tokens, immutable digests, mutable tags, foreign layers, exact manifest bytes; source auth failure cannot become `MANIFEST_UNKNOWN`. |
| [#625](https://github.com/weaveplatform/artifactweave/issues/625) Maven/Gradle/Ivy/SBT; [#626](https://github.com/weaveplatform/artifactweave/issues/626) npm | Preserve full upstream version metadata; validate snapshots/POM/JARs and packument/tarball integrity. Eager companions are bounded. npm virtual external dependencies use the selected cache remote’s source policy and persisted URL bindings ([#1568](https://github.com/weaveplatform/artifactweave/issues/1568)). npm local signing is [#362](https://github.com/weaveplatform/artifactweave/issues/362); an npm remote relays its upstream's keys document ([#1318](https://github.com/weaveplatform/artifactweave/issues/1318)); npm audit proxying remains P28. |
| [#627](https://github.com/weaveplatform/artifactweave/issues/627) PyPI; [#628](https://github.com/weaveplatform/artifactweave/issues/628)/#629 NuGet | Correct HTML/JSON and v2/v3 variants, upstream signature/core-metadata integrity, no invented local-only view of remote versions; names, pages and rewritten downloads stay consistent. |
| [#630](https://github.com/weaveplatform/artifactweave/issues/630) Helm; [#631](https://github.com/weaveplatform/artifactweave/issues/631)/#632 Terraform | Preserve index/discovery lists, chart provenance, module ZIP/provider checksum/signature bytes; validate external origins. Terraform backend is a different local-only repository contract. |
| [#633](https://github.com/weaveplatform/artifactweave/issues/633) Go; P10 | P9 tests GOPROXY `.info/.mod/.zip`, list/latest source without enabling unsupported direct remote routes. P10 composes ordered sources and proves native Go; P23 delivered the checksum database (#2776); P28 VCS and P33 VCS transport remain assigned. |
| [#634](https://github.com/weaveplatform/artifactweave/issues/634)/#635/#636 and [#213](https://github.com/weaveplatform/artifactweave/issues/213) | Smart capabilities, explicit browsing, transitive AQL and upstream version search must be observable before P9 closes. They reuse identity/auth/cache bounds rather than creating unbounded alternate clients. |
| P10 | Delivered virtual resolution uses the remote member's freshness, representation identity, fetch intent and current source policy; the shared walk controls upstream steps rather than recursive cache lookup. Format-specific pass-over and lookup/content fault boundaries are recorded in the [virtual guide](../operations/virtual-repositories.md#r10-a-remote-member-keeps-its-own-policy) and [qualification ledger](../testing/phase10-signoff.md), including outstanding corrections. |
| P11 / [#487](https://github.com/weaveplatform/artifactweave/issues/487) | Project sharing/authorization and the two absent admin endpoints; single replication and general package cleanup. Replication cannot transfer freshness/credential state as portable content or confuse a rewritten view with authoritative input. |
| P12 / P27 | Full descriptor/global settings (including configurable transitive member limits); Curation/PTC enforcement/user context. Stored flags remain visible as inert until these phases deliver them. |
| P29–P33 / P35 / P37 | Additional package formats consume this contract; multi-process deduplication is P35; cross-vendor Smart/replication interoperability is P37. None is claimed by P9 fake-peer success. |

## P19 capture cases for issue 216

These [I] cases are implementation-ready decisions above, with vendor equivalence still
unverified. Track them on [#216](https://github.com/weaveplatform/artifactweave/issues/216)
under the IDs here. Each capture records target build, settings, request timing/counts,
status/headers/body hashes and cache/storage observations. P9 proceeds without a live trial.

| ID | Capture |
|---|---|
| RC-1 | Expired vs zapped metadata, immutable and non-unique binary, normal vs `-cache` GET/HEAD; change upstream bytes and delay response to distinguish synchronous refresh from background serving. Repeat zap with a fresh negative. |
| RC-2 | HEAD success/disagreement/405/501/404; conditional 304 without body; refresh 404/401/403/429/5xx, timeout and disconnect with warm/cold cache and hardFail on/off; record envelopes and stale choices. |
| RC-3 | Toggle no-store with an existing cache; normal/offline/alias HEAD/GET/Range and upstream Cache-Control (`no-cache`, `must-revalidate`, `max-age`, `private`; upstream `no-store` is kept, as settled above)/Vary; inspect negative persistence, checksum reads, truncation and downstream validators after rewrite/base-URL change. |
| RC-4 | Rotate source URL, credentials, proxy/certificate and metadata endpoints during a blocked fill; race zap/delete/recreate/restore/reindex; distinguish retained bytes from reusable normal-read state. |
| RC-5 | Cleanup eligibility after GET/range/HEAD/signed redirect/probe/failed read and restart; observe exclusions, trash and sidecar/index behavior. |
| RC-6 | Credential and sensitive-header/cookie behavior across same/cross-origin redirects with lenient auth on/off, HTTPS downgrade, metadata external URL and token realm; never use production credentials. |
| RC-7 | Actual 7.161.32 connection retry counts/delays, assumed-offline recovery/zero behavior, concurrent callers, metadata timeout0, 429 Retry-After; compare with current documentation's ten-retry statement. |
| RC-8 | Maven upstream versions with browsing disabled, non-Maven versions with browsing enabled, cache aliases, specific GAVC/downloadUri with the browse flag off/on, lossless mapped layouts and actual ambiguous-path refusal, virtual route/current membership fences; listing bounds and Smart chaining; confirm absent vs unavailable, statistics retry and property ownership/deletion. [#634](https://github.com/weaveplatform/artifactweave/issues/634) adds exact peer wire captures. |

Public documentation does not define artifactweave's internal storage schema, queue
sizes or generation mechanism. Those are deliberate engineering choices, tested locally;
only externally visible differences require parity captures or a documented deviation.

## Shared policy implementation checkpoint

The [shared cache policy](remote-cache-policy.md) implements R1–R14, bounded
concurrency and durable cooldown state. [Generic activation](../operations/remote-repositories.md)
is implemented by #621, including native curl/JFrog CLI evidence. [Cache maintenance](remote-cache-maintenance.md)
is implemented by #622: metadata-only zap, deletion/restore fencing, persistent unused
cleanup and native curl rediscovery after negative-entry deletion. Native protocol
adapters, Smart Remote synchronization, browsing and upstream search now have their
own implementation evidence; the [P9 sign-off ledger](../testing/phase9-signoff.md)
tracks their combined qualification. NuGet remote/cache reindex now rebuilds only from
validated cached archives and does not fetch upstream packages.


### Native adapter admission boundary

Native adapters retain a canonical repository path for authorization, cache records,
usage and publication. A trusted adapter may select a separate escaped upstream path
or metadata-derived absolute URL; the latter still passes the shared DNS, redirect and
credential-origin checks. Target, metadata checksum pins and expected content type
participate in the opaque cache identity. Empty hints preserve existing generic keys.

Complete-byte validators and bounded auxiliary retrieval run outside SQL, before either
cache publication or transient delivery. Metadata checksum pins are mandatory even when
the repository ignores optional upstream checksums. Validators identify their schema in
the representation variant. Current caller, source and credential checks still run at
publication and delivery; a completed auxiliary request supplies no new authority.

This boundary enables native adapters; it does not activate a protocol by itself.

### Metadata authorization and final delivery

A native adapter may authorize a metadata representation against its containing
folder with `Resource.PermissionFolder` and `PermissionPath`. This is permitted
only for metadata/version resources; artifact reads always require their exact
canonical path. Folder authorization is an admission check, not permission to
disclose every upstream version. The adapter filters metadata with the caller's
access and repository patterns, records each disclosed artifact path, and invokes
`Result.CheckRead` for those paths in its final `Revalidate` callback. `CheckRead`
cannot widen the original folder, performs no fetch, and repeats current caller,
source and credential checks. Revoking one version while another remains readable
must prevent the stale response from being delivered.

Direct folder indexes also hold an independent request-local `Authority` while
composing stored and live children. `Authority.CheckRead` and `CheckFolder` apply
the same bounded descendant checks as a successful source result; neither fetches
content. Final `Authority.Revalidate` protects cached disclosure when upstream
acquisition failed and therefore supplied no result fence. Canonical upstream child
presence can survive pattern filtering, but never grants Read on any child. The
[direct browsing audit](../research/direct-remote-folder-listings-source-audit.md)
records the source-established HTML phase and the limits of current-version claims.

Adapters may also authorize an unmodified metadata file by its exact path (for
example Maven XML); this grants that file's complete contents and does not grant
access to its referenced artifacts. Rewritten responses retain the result's
revalidation and usage callbacks but replace upstream byte-dependent validators
and headers. `pkgroute.Kit.ServeResult` performs the final fence and records usage
only after a successful GET 200/206 delivery; denied, failed, HEAD and 304 responses
do not extend artifact retention. Source metadata remains separate from indexes
computed from downloaded cache items.

## npm adapter checkpoint (#626)

The [npm remote adapter](../operations/npm-remote.md) now uses the shared policy for
raw full/abbreviated packuments and search metadata, with canonical tarball byte paths.
Version documents and dist-tags retain upstream authority; versions/search results are
permission filtered and each disclosed path is checked again immediately before delivery.
The raw cache never contains requester-specific rewritten URLs. Immutable metadata
checksum pins are checked before cache publication and cached reuse; unknown metadata
and upstream signatures survive reindex. Native npm 11/12 cold install and offline
`ci` scenarios cover both scoped and unscoped packages. Local publication is unchanged,
remote package mutation APIs answer 405, and audit never returns invented success.

The remote's `/-/npm/v1/keys` is the upstream's own keys document, fetched through this
policy and relayed byte for byte (#1318): cached at `.npm/keys.json`, where read
permission and then the remote's download policy are checked, under the remote's
credentials, retrieval cache period and offline mode. An upstream 404 answers the 404 of
a registry without keys, and a source failure answers its source error, so
`npm audit signatures` through a remote of a signing upstream verifies what it relays
(decision 0034, "Signatures"; the answers no source names are [I]).

A version's `/-/npm/v1/attestations/<name>@<version>` is the upstream's own document,
fetched the same way and relayed byte for byte (#2775). It is cached under the tarball's
path with a representation variant of its own, so one permission and one pattern cover the
two entries, and Read and the download policy are the tarball's. Only its shape is
validated: an object whose `attestations` is an array of objects. The raw packument keeps
the upstream's `dist.attestations.url`, which each response rewrites as it does
`dist.tarball` (decision 0034, "Attestations").

P10 NPM-05 serves virtual external dependency-spec rewriting through its selected
cache remote, with persisted URL/tag/digest bindings and the shared guarded source
read ([research and inferences](../research/p10-npm-external.md), #1568). The normal
remote's current permissions, cold-fill admission, offline/no-store and redirect
rules remain authoritative; a synthetic record is never fetch authority. Virtual
signature/key merging remains #1319; P28 retains audit proxying and P21 browser login.
A remote fetches each tarball from the URL its upstream's packument gives, outside the
registry's root or on another host included, as 7.x does (RTFACT-23931, 7.24.1), with no
repository field gating it: `externalDependencies*` are an npm virtual repository's
(#1574). URL safety refusals and the transport's address and credential rules still apply.
The `dist.tarball` written for such a tarball, filtering and error shapes remain
labelled [I] for P19/#216 live comparison.

## Negotiated metadata response context (#660)

Trusted adapters can provide exact `ExpectedContentTypes` alternatives with a
complete-body validator. The nonempty allowlist participates in cache identity;
no list leaves generic identity and artifact MIME rejection unchanged. JSON
headers cannot disguise HTML bytes, even when HTML is an explicit alternative.

`ValidateMetadata` receives the actual sanitized response base after redirects,
while `Validate` retains its original interface. The two hooks are exclusive and
schema `Variant` is mandatory. `RemoteCacheEntry.MetadataBaseURL` retains only
scheme, host and path; `Result.Metadata.BaseURL` carries it privately through
cached, HEAD, offline and no-store reads. Neither the base nor upstream query or
credentials may be emitted as HTTP headers or diagnostics. A changed 304 base is
admitted against complete cached bytes before the existing conditional publication
fences run. Opted adapters change `Variant` to avoid interpreting old entries with
no base; non-opted adapters retain backward-compatible cache reads.

Native adapters may additionally narrow every selected URL and redirect through
`Resource.CheckURL`. The request-scoped guard requires an explicit validation
variant, shares pooled connections without sharing callbacks, and supplements
the common DNS, redirect and credential-origin checks. It grants no credentials
and does not authorize destinations rejected by the transport.

The Terraform module adapter's `ModuleDownloadLocation` resource opt-in projects
its protocol's `204`/`X-Terraform-Get` response into private, validated JSON control
metadata. The exact location and actual response base survive cache and offline
reads; the adapter emits only a rewritten authorized download URL. This mode
requires a metadata GET, explicit validation and a distinct variant, and always
uses a complete refresh rather than conditional 304. It does not change generic
HTTP status handling or cache keys. See the [source boundary](source-boundary.md#terraform-module-download-control-metadata)
for header bounds, admission and disclosure requirements.

Additional Terraform getter metadata uses distinct `ModuleVanityDocument` and
`ModuleChecksumDocument` opt-ins: complete bounded 200 responses are projected into
private control JSON before adapter validation/admission. Header source/HTML selection
and checksum-file parsing do not relax generic HTTP success or MIME rules. Logical
vanity identities and checksum selection remain in private representation identity;
the adapter enforces its chain/acquisition bounds on warm/offline reads too. Stored
online checksum results carry a narrow current-authority-checked rejection callback
for archive failures, using the existing generation CAS rather than TTL manipulation.
The [source boundary](source-boundary.md#terraform-vanity-and-checksum-file-control-metadata-668)
records projection, validator and mutation constraints.

Remote module signatures also bind the complete normalized source decision through
a keyed descriptor digest, distinct from the immutable archive hash and common source
incarnation. A query/selector/checksum-file/depth edit invalidates older capabilities
even when it selects identical bytes. The digest is opaque to clients; private URL
parameters remain outside public claims. The adapter revalidates the current source
decision before acquiring or delivering the signed archive.

## Python remote checkpoint (#627)

The [Python remote adapter](../operations/pypi-remote.md) consumes the common source
boundary for authoritative HTML/JSON indexes, Warehouse JSON, distributions, metadata
sidecars and advertised detached signatures. It retains raw metadata, rewrites per
request, enforces current per-file disclosure permissions and validates complete bytes
before cache publication or no-store delivery. Native pip and uv install controlled
wheels and sdists cold and from the offline server cache with client caches disabled.

Negotiated metadata may opt into `ExpectedContentTypes`, a bounded list of exact
canonical MIME alternatives. It requires complete-body validation and is part of the
representation identity. Generic defaults and artifact HTML rejection remain unchanged;
a JSON media type cannot disguise HTML. P28 XML-RPC search remains explicitly assigned;
fixture success does not change ADR or vendor-capture status.

A file's provenance document (#2777) is a metadata resource of its own beside the file:
its `ExternalURL` is the link the upstream's page gives, with `NoCrossOriginAuth`, its
`PolicyPath` is the file's, and Read is asked at the project and fenced at the file. It
follows the retrieval period, negative cache and offline mode as any metadata does. See
[Provenance](../operations/pypi-remote.md#provenance).

### NuGet v2 empty feed projection

The trusted metadata adapter may opt into `Resource.NuGetEmptyFeed` only for a v2
feed/query GET with a versioned schema, complete `ValidateMetadata` callback and
an exact `application/atom+xml` expectation. NuGet's current
[`V2FeedParser`](https://github.com/NuGet/NuGet.Client/blob/dev/src/NuGet.Core/NuGet.Protocol/LegacyFeed/V2FeedParser.cs)
interprets upstream 204 as an empty feed. This opt-in projects a bodyless 204 into
one fixed empty Atom document before ordinary schema/cache admission. It rejects
nonempty length, transfer encoding, content encoding and non-XML declared MIME;
200 and error responses retain their existing paths. It is never enabled for
service/schema documents, packages or symbols.

The projection is part of representation identity. Cache-Control, Vary and the
sanitized response base survive; validators and checksums for the empty HTTP body
do not describe the projected Atom bytes and are discarded. Expiry, no-store,
authorization, source/credential fences and before-publication validation remain
the shared policy. Generic 204 handling is unchanged. Controlled tests establish
this contract; Artifactory capture remains #216 and the v2 adapter proof belongs
to #629.

### Terraform remote module adapter (#631)

The [module operations guide](../operations/terraform-remote-modules.md) records runtime
forms and bounds. `terraformRegistryUrl` drives discovery/API-prefix mapping; `url`
constrains source storage. Remote `terraformType` remains invalid. Raw versions and
validated 204-location projections stay independent from immutable archives and local
indexes. Complete archive validation precedes admission; selector resolution preserves
original package bytes. Signed URLs retain original credential references for current
scope/revocation/password/anonymous checks, in addition to source and digest binding.
P28/#668 adds bounded vanity chains, checksum files, GitHub shorthand selectors and
portable delivery for plain TAR/single compressed files; #1734 qualified its
snapshot/native matrix on Linux CI. Generic Git/Hg/SSH/cloud sources remain
unadmitted pending a credential and transport design. Provider remotes retain #632 and
virtual resolution P10. Controlled native proof does not replace #216 vendor captures.

**Smart Remote checkpoint (#634).** [Runtime and evidence](smart-remote.md) now cover
authenticated discovery, initial/TTL property ownership, bounded durable statistics
with at-most-once uncertainty and confirmed absence without deleting cached bytes.
The [operations guide](../operations/smart-remote.md) records limits and recovery;
RC-8/#216 retains exact current-version wire captures and P37 external-peer qualification.

### Terraform remote providers (#632)

The [provider adapter](../operations/terraform-remote-providers.md) resolves upstream
registry versions/platform metadata and configured Smart Remote mirror JSON independently
of local indexes. Registry delivery requires a complete verified archive/checksum/signature
bundle and retains original signer identity. Request-specific signed links bind current
credential/source/metadata/content identity; every disclosed path is checked at delivery.
Mirror hashes keep their native semantics and never imply a nonexistent GPG signer.
Incomplete private cache representations cannot advertise a complete package. No-store,
offline, refresh/rotation and redirect policy retain the shared source fences.
