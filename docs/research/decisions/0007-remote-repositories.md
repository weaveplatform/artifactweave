# 0007: Remote repositories: proxy and cache

Status: Accepted (2026-12-10)

Implementation status (2026-12-10): **implemented in P9 (Done 2026-10-22)** ([P9 sign-off](../../testing/phase9-signoff.md)).
P9 delivers upstream retrieval, cache maintenance, browsing and Smart Remote search and synchronization.
P19a delivered project-scoped remotes, P27 owns Curation, P28 and P29–P33 own the remaining adapter and format work, P35 owns multi-process coordination, and P37 owns advanced replication and external-peer interoperability.
P19 owns the Artifactory comparisons on [#216](https://github.com/weaveplatform/artifactweave/issues/216).

Checked against: **Artifactory 7.161.32** on 2026-10-17 ([research 03](../03-repository-configuration-model.md#artifactory-7x-check), [#341](https://github.com/weaveplatform/artifactweave/issues/341)).

## Context

A remote repository proxies an upstream registry and caches what it fetches. Artifactory
exposes the cache as `<repo>-cache` in storage and search responses, lets clients delete
and zap cache entries, and drives behaviour from a long list of per-repository settings:
`retrievalCachePeriodSecs`, `missedRetrievalCachePeriodSecs`, `assumedOfflinePeriodSecs`,
`storeArtifactsLocally`, `hardFail`, `offline`, `bypassHeadRequests`, `socketTimeoutMillis`,
`blockMismatchingMimeTypes`, `enableTokenAuthentication`, `clientTlsCertificate`,
`customHttpHeaders`, proxies and credentials. Each package format rewrites upstream
metadata so that clients keep talking to the proxy.

## Decision

**P9 clarification (2026-10-21, [#613](https://github.com/weaveplatform/artifactweave/issues/613)).**
The [remote retrieval contract](../../implementation/remote-retrieval-contract.md) is the
normative implementation table, field/ticket allocation and capture list. The original
7.161.32 research date is unchanged. Current public
sources were rechecked; they are not live observations of that target.

`internal/artifacts/core/remote` owns the cache policy and
`internal/artifacts/adapters/upstream` the external HTTP transport. Format adapters
classify content; they do not each invent their own retry/cache policy.

**Settled (P19a, [#487](https://github.com/weaveplatform/artifactweave/issues/487), 2026-12-17).** The sharing-mode contract is the published `mode` parameter; a project-scoped remote reads the shared repository's own route in process as its caller, and every read rechecks the share ([design](../../implementation/project-remote-sources.md#what-p19a-implements)).
The source boundary also accommodates internal project repositories without URL-only
identity or admin loopback ([#614](https://github.com/weaveplatform/artifactweave/issues/614)).

| Item kind / mode | Retrieval decision |
|---|---|
| Unique binary or digest-addressed representation | Cache after complete validation; no TTL expiry and **no zap invalidation**. Explicit deletion or source-generation change permits a new fetch. |
| Mutable upstream metadata | Cache raw content separately from rewritten responses; expiry performs a bounded synchronous conditional refresh. A valid 304 advances validation time. |
| Explicitly zapped metadata | Expired, not deleted; next normal request attempts refresh first. Unavailable upstream may fall back to usable stale bytes unless a stricter security/HTTP rule forbids it; `hardFail` forbids it only for a document 7.x keeps in memory [I] ([#2515](https://github.com/weaveplatform/artifactweave/issues/2515)). |
| Locally derived metadata | Rebuild from authoritative inputs; never replace a remote version list with only the binaries cached locally. |
| Confirmed upstream 404 | Retain a currently complete cached file and unexpire it without a new negative; otherwise a negative entry with its own expiry. Non-file documents keep their existing handling. Other statuses, timeouts and denial are never cached as absence. [Source trace and clock correction](../expired-remote-copy.md). |
| Cache alias or explicit offline | Serve existing complete cache content or 404; **zero upstream calls**, including refresh/probes/Smart side effects. |
| `storeArtifactsLocally=false` | Normal online reads use transient streaming; no new durable item, blob reference, index or negative cache. |
| Connection failure / hardFail | Bounded ten-attempt connection recovery and shared assumed-offline state; permitted stale fallback differs from hard failure. With `hardFail`, a file read with an expired copy is served that copy, and one with none answers 500 (below). Exact scheduling/status choices remain [I] for #216. |

The public [Zap Cache reference](https://docs.jfrog.com/artifactory/reference/zapCache)
explicitly preserves immutable binaries. This replaces the original “delete or zap”
binary-refetch rule. The pinned provider describes waiting for metadata retrieval before
fallback; neither source establishes blanket asynchronous stale-while-refresh behavior.
The contract's R1–R14 and HTTP table define the precise precedence, including explicit
offline versus assumed-offline and denial versus temporary source failure.

HEAD precedes GET unless `bypassHeadRequests`; 405/501 preflight may fall back to GET,
whose complete body is authoritative. A HEAD alone never publishes a complete artifact.
Singleflight is scoped by repository incarnation, source/config generation, path,
representation, query and authorized intent. Atomic publication checks those identities
and the path invalidation epoch after I/O. Cache-only callers cannot join an upstream fill.
Reads eligible for remote Workers make their own upstream exchanges
([0026](0026-workers-runtime.md), [#2265](https://github.com/weaveplatform/artifactweave/issues/2265)).

Each completed cache read increments `artifactweave_remote_cache_reads_total` once with
`hit`, `negative_hit`, `miss`, `stale` or `error`, and committed circuit changes increment
`artifactweave_remote_offline_transitions_total` with `to` set to `offline` or `online`.

**Cache naming.** Cache entries are items with `cached = true` under the real repository
key. `repo.ResolveKey` maps `<repo>-cache` to (`<repo>`, cached) on the way in.
`Item.ReportedRepoKey` renders `<repo>-cache` on the way out.

- AQL, storage info, file lists and search results show `<repo>-cache`;
- `GET`/`HEAD` on `/<repo>-cache/<path>` read cache only; `DELETE` and
  `api/zap` may target the alias, with distinct delete versus metadata-expiry effects;
- repository listings and configuration CRUD never see `-cache`, and `ANY REMOTE` and a
  remote's own grants cover its cache; a permission target may name `<remote>-cache`,
  which 7.161.26 treats as the remote itself, so it covers both (decision 0006);
- deleting the remote deletes its cache;
- properties can be set on cache items.

**Format adapters.** Each format handler implements the upstream rewrite for its metadata
(npm tarball URLs, PyPI hrefs, Helm `urls`, NuGet `@id` values, Terraform download URLs,
Docker Hub token authentication and foreign layers) through the base-URL resolver.
Upstream validators belong to raw content; downstream validators describe emitted bytes.
Signed content is preserved. The contract maps each adapter to #623–#633 and assigns
remaining formats, Curation, replication and virtual composition to their named phases.

**Implemented source security (#618).** The shared resolver now loads sealed Basic/
Bearer credentials, sensitive headers, per-source cookies, client certificates and
HTTP(S) Basic proxies. It checks and pins destinations for redirects and metadata URLs,
with exact configured-private authority grants and unconditional known-metadata denial.
Cross-origin credentials require `allowAnyHostAuth` and HTTPS. These deliberate security
restrictions and the DNS-named HTTP proxy CONNECT requirement are recorded in the
[transport contract](../../implementation/remote-http-transport.md#resolved-source-security-618);
RC-6/#216 still owns observed Artifactory comparisons. P12/#1835 adds NTLMv2
proxy domain/workstation authentication through the shared platform outbound CONNECT
helper, preserving this source boundary and sealed revision rotation. Its explicit
protocol/CONNECT limits and independent native proof are in the transport contract.
P12 #1836 adds one challenged Basic proxy-credential retry at an explicitly listed
redirected hostname and the configured proxy port, independently of repository
Authorization, TLS client identity, cookies and destination grants; with a proxy
domain the retry uses the NT principal name `DOMAIN\user`. Source/bytecode
registration and local restrictions are recorded in
[research 06](../06-system-configuration-and-descriptor.md#proxy-redirect-credential-contract).
P12 #1848 applies the NTLMv2 helper to single-replication push and accepts its valid
redirected-host lists without changing its own endpoint or redirect rules.
Proxy service strings from the descriptor/provider and historical stored lists
share one read decoder. String separators follow the pinned Artifactory source;
explicit selection and platform-default `jfrt` filtering retain their existing
rules. The [transport contract](../../implementation/remote-http-transport.md#resolved-source-security-618)
records the accepted forms and unchanged storage boundary.
This is a shared foundation, not evidence that the native adapters or cache policy are
complete. Source HMAC revisions exclude retrieval policy, so TTL/offline changes do not
invalidate immutable bytes; publication separately fences current policy and credentials.

## Maintenance implementation checkpoint (#622)

[Remote cache maintenance](../../implementation/remote-cache-maintenance.md) records the
transactional zap/delete/restore fences and persistent unused-cleanup worker. Zap now
expires durable raw metadata and negatives without changing unique or mutable binary
items. Cleanup uses successful item downloads and retrieval-entry usage, protects
newer publications and recently used sidecars, preserves durable epoch tombstones,
and resumes bounded scan pages after restart. The hourly cadence and exact activity
clock are explicit implementation choices [I] for #216/P19. Raw upstream metadata,
derived views and package-index hooks remain separate. Native remote-format exits are
recorded per adapter in the [P9 sign-off](../../testing/phase9-signoff.md).

P23 ([#2783](https://github.com/weaveplatform/artifactweave/issues/2783)) keeps evidence
about cached files in the cache, below `.evidence/`. That folder is the server's: it is
never read from the upstream, never fetched or removed by pull replication, and passed
over by the unused cleanup. What the cache removes on its own keeps the evidence about
it; a client's deletion of the path, or of the repository, removes it [I]
([research 46](../46-evidence.md), "Remote repository" rows).

## Registry authentication implementation checkpoint (#623)

The [registry client](../../implementation/remote-registry-authentication.md) now provides
resolved Basic credentials, v2 probing, scoped Bearer exchange/reuse/expiry, bounded
401 retry and token-realm destination checks. Tokens remain isolated by source identity,
credential revision, image, service and scope, and never forward to CDN or other-image
redirects. Docker Hub has an exact documented realm credential exception; other
cross-origin realms remain anonymous unless explicitly enabled. The native remote pulls
that use this client have their own evidence in [#624](https://github.com/weaveplatform/artifactweave/issues/624).
The strict realm, project-prefix, retry/expiry and cookie policies remain [I] for #216/P19.

## Cache fill permission and the assumed-offline miss (2026-11-16)

**Filling the cache needs Deploy/Cache ([#1587](https://github.com/weaveplatform/artifactweave/issues/1587)).**
Read on a remote serves only what its cache holds. Fetching a file the cache does not
hold, or a copy the upstream has changed since it expired, also needs Deploy/Cache on
`<remote>-cache:<path>`, at the path 7.x keeps the file (an npm package document's
`.npm/<name>/package.json`, a PyPI page's `.pypi/<name>.html`), or Annotate for a
`<file>:<metadata>` path. The same right at the path artifactweave keeps the file also
fills the cache, since a permission target names that path [I]. JFrog's
[Permissions](https://docs.jfrog.com/administration/docs/permissions) page: Read on a
remote "only allows downloading from the remote cache", and "the Deploy/ Cache Permission
allows caching artifacts from the upstream". In 7.161.26, `RemoteRepoBase.getInfo` asks
the upstream for the file's info first, and `downloadAndSave` calls
`RepositoryServiceImpl.assertValidDeployPathAndPermissions` (2817-2870) on the cache path
before it downloads (846-855); a KB article shows the reason for a PyPI page, "User
developer is not permitted to deploy '.pypi/npm.html' into
'pypi-nexus-remote-cache:.pypi/npm.html'." The policy therefore asks the upstream with a
HEAD for such a caller, answers its miss, serves and refreshes a copy it has not changed,
and refuses a file it would send. The item route answers the refusal as
`DownloadServiceImpl.respondFoundResource` does (1006-1022): 403 `Rejected artifact
download request: User <user> is not permitted to deploy '<path>' into
'<remote>-cache:<path>'.`, or the 401 challenge for an anonymous caller. A format route's
answer to a request to the remote itself was captured on JFrog 7.184.0 for a caller with
Read and no Deploy/Cache and a file the cache does not hold
([#2878](https://github.com/weaveplatform/artifactweave/issues/2878)):

- 403 with the same reason: a package file (an npm tarball, a PyPI wheel, a NuGet `.nupkg`,
  a Composer archive, a Maven `.pom` or `.jar`, a Cargo crate), Maven's
  `maven-metadata.xml`, Helm's `index.yaml`, a Cargo index file and a Docker manifest by
  tag. This overrides JFrog's KB, where installing packages without Deploy "will result in a
  404 error - even if the artifact exists in the upstream repository". For a PyPI file the
  reason names the path the cache keeps it at, or the path of the request while the project
  page that gives the first is not cached either [I].
- 404 without the reason: the npm package document, the PyPI project page
  ([RTFACT-30824](https://jfrog.atlassian.net/browse/RTFACT-30824) shows it too), NuGet's v3
  service index and registration, and Conda's `repodata.json`.
- 200: Cargo's `config.json`, which the server writes itself and artifactweave serves too,
  and Composer's `packages.json` and `p2` documents and Docker's `tags/list`. JFrog fetches
  and caches those last three on that caller's own request. artifactweave asks Deploy/Cache
  before any caller's request writes the cache, so it answers the Composer documents 403 and
  the tag list 404. This is the stricter rule, and a difference kept on purpose.

What was not captured follows the nearest of these [I]. A file found through an index that
is not cached either is named itself, not its index, although the right the caller lacks may
be the one on the index: the client never asked for that document. 404: NuGet's other v3
documents; Conda's other spellings of its index; PyPI's project list and JSON document;
npm's signing keys and attestations; PyPI's provenance; a registry's referrers list; and
Bower's package document and tag list, while its archive answers 403. Any other package
document answers 403, except where the client is served or answered without it, as when the
upstream lacks it: Conda's shard index, without which the channel is read from its plain
repodata; Terraform's discovery document for modules and for providers, without which the
default path is asked; a Terraform provider's platform document, without which a version
that names no platforms, or a mirror's archive, is left out; and one of Composer's two
package documents, when the other lists a version. A package list or search leaves out a
Bower package whose tag list it may not fetch. A caller who may not read a Composer or
CocoaPods archive gets 404, not the missing right, and one who may not read a Bower archive
the plain 403 of a missing Read. An anonymous caller gets the 401 challenge for NuGet's v3
documents, not the 404, since its client sends credentials only after one; conda and mamba
send theirs with the first request, so Conda's index stays 404. Docker answers an anonymous
caller 403 too, as it does for want of Read.

A virtual repository passes over the member, and answers its own 404 when no member serves
the file. JFrog 7.184.0 answers the remote's 403 through a virtual repository, captured for
a Go module's `.info`, `.mod`, `.zip` and `@latest`, and 404 for its `@v/list`;
artifactweave keeps its 404 for all of them, since the member is passed over like any other
that does not serve the file. The go command (captured with go 1.27.3) stops at a 403 in a
comma-separated `GOPROXY` and tries the next entry only after `|`, while a 404 lets it go on
after either, so with artifactweave both forms fall back. A Go remote is reached only
through a virtual repository: a direct request is refused to every caller, with 400 by JFrog
and with 501 by artifactweave. The checksum database's paths are the exception, and keep
their 403 through a virtual repository ([decision
0035](0035-go-modules.md#the-checksum-database)).

A remote that stores nothing, a checksum request, a folder listing and a search's metadata
read keep Read alone, since 7.x saves nothing for them. The seeded **Anything** permission
gives the readers group Read only, and **Any Remote** grants no one anything, as 7.x has
shipped them since 7.84.3, so a new user or anonymous fills no remote cache until an
administrator grants Deploy/Cache.

**A cache fill at the storage quota is refused ([#2497](https://github.com/weaveplatform/artifactweave/issues/2497)).**
The deploy check that `downloadAndSave` runs on the cache path ends with
`RepositoryServiceImpl.assertStorageQuota`, global first and then the project's, so at
either quota's limit 7.161.26 refuses the fill and `DownloadServiceImpl` answers the
`RepoRejectException`: 413 `Rejected artifact download request: Datastore disk usage is
too high. ...`, or the project quota's message, with no challenge. The file is not
served, since the fall back to an expired copy catches only `IOException`. artifactweave
answers the same on the item route, through a virtual repository too (decision 0008, R3),
and a format route answers the quota's own 413 [I]. It checks the quota when the fill
commits rather than before the download, which the client cannot tell apart. A copy the
cache holds is still served, a remote that stores nothing still streams, and an enabled
quota that cannot measure its volume, which 7.x lacks, still serves the fill without
keeping it.

**An assumed-offline remote answers its miss 404 ([#1601](https://github.com/weaveplatform/artifactweave/issues/1601)).**
While the circuit holds the upstream assumed offline, a read asks it nothing and serves
the copy the cache holds, however old, whatever `hardFail` or its Cache-Control says, as
`RemoteRepoBase.internalGetInfo` does while `isOffline` holds. Without a copy the item
route answers 404 `<key>: is assumed offline, '<key>:<path>' is not found at '<path>'.;
Path: '<key>:<path>'` and a format route its own miss [I], where both answered 502.

**`hardFail` serves an expired cached file ([#2515](https://github.com/weaveplatform/artifactweave/issues/2515)).**
When a file read's refresh times out, cannot connect, or meets a 429 or 5xx, an expired
copy in the cache is served whatever `hardFail` says: 7.161.26's `RemoteRepoBase.handleGenericException` throws only when no expired copy is cached, and `internalGetInfo` returns the expired copy for any unfound upstream answer **[S]**.
JFrog's docs describe `hardFail` as failing immediately on a network error; the docs and the source disagree, and artifactweave follows the source. With no copy, `hardFail` turns a connection failure or timeout into 500
`Could not process download request: <key>: Error in getting information for '<path>'.`,
which stops a virtual repository's walk ([decision 0008](0008-virtual-repositories.md), R3). A
document 7.x keeps in memory (a folder listing, a search's metadata, a POST query) has no
such copy, so `hardFail` still refuses its stale bytes [I].

## Rationale

A decision table makes the cache semantics testable one row at a time and gives the
acceptance features their structure. Storing cache entries as flagged items rather than as
a second repository keeps one item model while reproducing every place Artifactory shows
or hides the `-cache` name.

**Alternatives considered:**
- *A real `<repo>-cache` repository row*: leaks into listings and lets clients create or
  mutate it.
- *A separate cache store*: duplicates the item model and breaks AQL over cached items.

## Artifactory 7.x check

The 7.161.32 review established these retrieval and compatibility rules:
- **Zap.** Zapping a remote cache needs Manage or Delete ([7.104.12](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-710412-self-managed)), as artifactweave's
  `api/zap` already checks.
- **Remote folder listing** is off by default ([7.98.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7987-self-managed)).
  #635 implements opt-in nonrecursive HTML and authenticated Smart Folder Info
  browsing, with bounded pagination, current per-child Read checks and no binary
  prefetch or synthetic item rows. Storage API and cache-alias browsing remain
  cache-only. Parser limits and failure details remain [I] RC-8/#216.
  [Version search](https://docs.jfrog.com/artifactory/reference/searchVersions) consults
  Maven metadata for `remote=1`; non-Maven layout listing requires this flag. #213
  implements upstream searches using #672's permission-safe differing-layout discovery.
- **Go and npm.** Go remotes serve only through a virtual repository (go-modules), and npm
  audit is on by default for npm remotes that support it (7.124.0).
- **Offline detection.** The "assumed offline" state was fixed repeatedly
  ([7.117.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71175-self-managed), SaaS 7.174.0).
- **Version tokens** resolve in remote caches ([research 27 section 13](../27-maven.md#13-artifactory-7x-check)).

## Constraints

- Go remote repositories resolve only through a virtual repository, as in Artifactory.
- [Smart Remote synchronization](../../implementation/smart-remote.md) now implements
  authenticated discovery, initial/TTL properties, durable statistics and confirmed
  origin absence. Exact current-version wire details remain [I] under #216.
  Transitive lookup uses authenticated Smart discovery, and P37 owns broader
  cross-vendor interoperability qualification.
- Singleflight is per process; two processes may fetch the same miss twice.

## Owned follow-up

P27 owns Curation and pass-through policy enforcement. P28 supplies missing adapters
within the existing ecosystems, and P29–P33 own the remaining format work. Their remote
exits use this transport and cache contract. P37 owns advanced replication and
external-peer interoperability, and P35 owns multi-process coordination.

The [capability roadmap](../../implementation/capability-roadmap.md) records the
phase boundaries under decision [0042](0042-capability-scope-and-supersession.md).
These assignments describe planned work, not current runtime support.

## Verification

- Every retrieval-contract row has fake-time/request-count, denial and fault coverage
  under #615/#620; every field has a concrete owner and required evidence. The captures
  RC-1–RC-8 remain [I] on #216/P19; fake upstreams do not establish vendor parity.
- Cache-key tests over every endpoint family that may see the alias, using
  `repo.ResolveKey` for incoming keys and `Item.ReportedRepoKey` for results.
- Acceptance features resolve each format through a remote against the fakes; nightly
  runs of [Public upstream conformance](../../../.github/workflows/upstream-conformance.yml)
  hit real public registries for the P9 matrix.

## References

- [03-repository-configuration-model](../03-repository-configuration-model.md), remote fields
- [04-package-protocols](../04-package-protocols.md), per-format upstream notes
- <https://docs.jfrog.com/artifactory/docs/remote-repositories>
