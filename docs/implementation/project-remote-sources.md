# Project-scoped remote sources

Status: **Implemented** for [#487](https://github.com/weaveplatform/artifactweave/issues/487)
(P19a, 2026-12-17), on the design researched on **2026-10-21** for
[#614](https://github.com/weaveplatform/artifactweave/issues/614). P9 provided the source
extension point and P11 the durable authority foundation and direct sharing. P19a adds
the proxied sharing modes, the three remote fields, both discovery routes and the
project-scoped read, built from JFrog's published definitions and documentation; the
runtime edges no source settles keep an **[I]** mark (see
[What P19a implements](#what-p19a-implements)). The [2026-11-19 contract audit](../research/project-scoped-remotes-contract-audit.md)
holds the release and schema evidence below.

The shared retrieval contract is owned by
[#613](https://github.com/weaveplatform/artifactweave/issues/613), in
`docs/implementation/remote-retrieval-contract.md` and
[decision 0007](../research/decisions/0007-remote-repositories.md). Its cache/freshness
rules apply unless this document adds a stricter project authorization boundary.
[Decision 0013](../research/decisions/0013-projects-and-environments.md) owns projects;
the [capability roadmap](capability-roadmap.md) preserves the P9 design / P11 foundation / P19a completion split.

## Evidence and version boundary

**[D]** means primary documentation; **[S]** means the current artifactweave source;
**[I]** marks our proposed behavior where the public contract does not settle it.
No live Artifactory instance was used. The ordinary compatibility baseline remains
7.161.32; this newer feature must not be presented as observed in that release.

| Primary source, refreshed 2026-11-19 | Contract established |
|---|---|
| [Remote repositories](https://docs.jfrog.com/artifactory/docs/remote-repositories) | **[D]** HTTP upstreams and same-platform project repository upstreams are distinct. The internal selector requires a compatible package type and a project-aware share. Native clients cannot deploy artifacts to a remote repository. |
| [Sharing guide](https://docs.jfrog.com/projects/docs/share-repositories-across-multiple-projects) | **[D]** Internal requests retain user and receiving-project identity. Direct receiving-project reads of the producer key are refused. Share ceilings, project actions and platform permissions all constrain access. Read-only consumers use existing cache; filling a shared remote from its external upstream requires Write and a writable share. Shared local deployment is unavailable through an internal remote. All-project sharing is supported; the owner project and All Projects administrative context cannot create the connection. Source deletion breaks connections. |
| [Create repository](https://docs.jfrog.com/artifactory/reference/createrepository) and [update repository](https://docs.jfrog.com/artifactory/reference/updaterepositoryconfiguration) | **[D]** `projectScopedReadUpstream: true` selects `upstreamRepoKey`; `url` is then optional. A source absent from the connectable list is a 400. Switching back requires `projectScopedReadUpstream: false` and a URL. |
| [Connectable repositories](https://docs.jfrog.com/artifactory/reference/getconnectablerepositories) | **[D]** `GET /artifactory/api/admin/projects/{projectKey}/connectableRepos` requires that project's admin or a platform admin. Filters are `targetPackageType`, `keySearch`, `limit`. Documented responses: 200/400/401/403/500/503. |
| [Project-scoped consumers](https://docs.jfrog.com/artifactory/reference/getprojectscopedconsumers) | **[D]** `GET /artifactory/api/admin/repositories/{repoKey}/projectScopedConsumers` requires a platform admin, or a project admin when `projectKey` is supplied. That query filters consumers; `limit` bounds results. Documented responses: 200/400/401/403/500/503. |
| [Unsharing](https://docs.jfrog.com/projects/docs/unshare-repositories-across-projects) | **[D]** Unsharing denies connected internal remote requests. The consumer repository remains until deleted or reconfigured. |
| [Target share API](https://docs.jfrog.com/projects/reference/sharerepositorywithtargetproject), [all-project share API](https://docs.jfrog.com/projects/reference/sharerepositorywithallprojects) and [ownership changes](https://docs.jfrog.com/projects/docs/change-repository-ownership-from-project-to-project) | **[D]** Sharing requires platform administration and does not transfer ownership. Since 7.174.0 both share APIs take `mode` (`READ_WRITE`, `READ_ONLY`, `READ_ONLY_PROXIED`, `READ_WRITE_PROXIED`) and the status reports `share_permissions`; the proxied modes are the project-aware sharing (#487; #2275 added the parameter). Ownership can be reassigned. |

The [SaaS release notes](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71734-saas)
announce gradual rollout beginning with 7.173.4 (2026-10-08). The
[self-managed release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71738-self-managed)
include the feature in 7.173.8 (2026-10-26), enabled by
`artifactory.project.context.repo.sharing.mode=true`. These establish the documented
introduction, not a live tenant's activation or wire responses. An operation's historical
`Since` version is not the introduction date of its new fields. The sharing-mode mutation
API is `mode` on both share PUTs and `share_permissions` on the status (definitions of
2026-12-01); the self-managed property has no counterpart here: the modes are always
available (owner decision 2, #487) [I].

<a id="what-p19a-implements"></a>

## What P19a implements

| Area | Behaviour |
|---|---|
| Share modes | Both share PUTs accept the proxied modes (204). A proxied share grants the receiving project no direct permission (`authz.sharedProject` skips it). A share in another mode than the repository's existing target shares is refused with 400 (decision 6) [I]; the all-project share still re-shares among `READ_WRITE` and the proxied modes and refuses only a switch to or from `READ_ONLY`. The status reports the stored mode. Access migration 0011 stores the mode and each share's time. |
| Remote fields | `projectScopedReadUpstream`, `upstreamRepoKey` and `upstreamProjectKey` on every create, update, read and batch shape. A project-scoped remote needs a project and an `upstreamRepoKey` that is connectable for it, else 400; `url` is not required, and a `url`, user name, password, proxy, client certificate or custom headers sent with it are cleared (decision 4) [I]. `upstreamProjectKey` is derived from the shared repository's current owner on every read; a different one on input is 400 (decision 3) [I]. Reads write `url: ""`; the project-scoped remote's list row carries `upstreamRepoKey`, and every other row leaves it out: the list definition's prose calls it `null` there, but its example omits it, and 7.161.26's REST `JsonProvider` writes no null field (`NON_NULL`). The XML descriptor holds none of the three (decision 10) [I]. |
| Discovery | `connectableRepos` lists the local and remote repositories another project shares with the path project in a proxied mode, by name or with every project; `targetPackageType`, `keySearch` (case-insensitive substring) and `limit` (first in key order) filter it [I]. `projectScopedConsumers` lists the connected project-scoped remotes of the path repository, `created` being the share time and `stages` the remote's environments (decision 7) [I]. A missing project or repository is 400 [I]. |
| Reads | The remote reads the shared repository's own route on this server in process, as its caller, with a decider that allows on the shared repository only what the caller may do on the remote at the same path (decision 1). No token, credential or socket is used. A read-only share, or a caller without Write on the remote, reaches only what the shared repository stores or has cached. |
| Revocation | Every read, warm or cold, rechecks the share before lookup, before delivery and before a fill is kept: an unshared, re-owned or deleted source answers 403 (decision 5) [I]; a cold read-only miss is 404. The shared repository's and the projects' incarnations, along the whole chain, are part of the remote's settings revision, so the remote fetches again from a source deleted and created again. The remote's cache holds files of one origin, those same incarnations: once the origin is another, what the old one left is withheld and removed in the background before the cache takes a file of the new one ([recreated sources](p19a-qualification.md#recreated-sources)). Every other route to a cached copy (the cache alias, archive entries, folder listings, storage API, searches, AQL, copy and move, virtual repositories) asks the permission decision, which grants Read on a disconnected remote's files to no one, administrators included; deleting them and repairing the remote keep working ([routes and answers](p19a-qualification.md#revocation-on-every-route)). |
| Cycles and redirects | A save that would make a remote read itself through other project-scoped remotes, or a chain longer than 8, is refused with 400, batch updates included; a read checks the chain it came through again (decision 12) [I]. The shared repository is asked to stream, never to redirect (decision 9). |
| Metadata | A project-scoped remote's metadata is cached per caller, since the shared repository filters it by the caller's rights; a miss the shared repository answered without fetching is not remembered for others [I]. |
| Coverage | npm, Maven and generic natively (acceptance `project_scoped_remotes.feature`); Docker at the service level (decision 11); every adapter in the virtual conformance set through the share (`TestAccProjectScopedAdapterConformance`). JFrog names no package type a project-scoped remote cannot have, so every type with a remote class can have one [I]; see [Package types](#package-types). |

### Package types

The published sources set no limit by type: sharing a repository across projects is
described for every repository, and a remote's internal option needs only a shared
repository of the same package type with project-aware download requests enabled
(remote-repositories.md, share-repositories-across-multiple-projects.md,
createrepository.md). JFrog's Terraform provider has no field for the option, and the
7.161.26 source predates it. So no type is refused beyond those that have no remote
class (Terraform backend, Vagrant, machine learning, release bundles, skills, agent
plugins and agent packages), and the rules below are [I].

A project-scoped remote keeps no URL. Wherever a request or a source read takes its
configuration, `remote.SourceConfig` gives it the URL a remote pointing at another
Artifactory would have, on the reserved host `project-source.invalid` that only the
in-process transport answers, plus the other upstream settings its type reads:

| Package types | Upstream root of shared repository `K` |
|---|---|
| npm, PyPI, NuGet, Go, Helm, Gems, Composer, Conan, Conda, Terraform, Bower, Chef, Puppet, Pub, Swift, Hex, Ansible, Bazel modules, LuaRocks, Nix, VCS, Hugging Face, JetBrains plugins, NIM | `/artifactory/api/<type>/K` |
| Docker, OCI, Helm OCI | `/artifactory/api/docker/K` |
| Cargo | `/artifactory/api/cargo/K/index` |
| CocoaPods | `/artifactory/api/pods/K`, with `K`'s own archives allowed as external dependencies |
| Git LFS | `/artifactory/api/lfs/K` |
| AI editor extensions | `/artifactory/api/aieditorextensions/K/_apis/public/gallery` |
| Maven family, generic, Debian, RPM, Alpine, opkg, P2, CRAN | `/artifactory/K` |

PyPI also gets `simple` as its suffix; NuGet `K`'s V3 index and an empty feed context
with `Download` downloads; Composer, Terraform and Bower their registry URLs; Bower and
VCS the Artifactory provider. The transport sends GET and HEAD, plus two POSTs that only
read: Git LFS's `objects/batch` and the gallery's `extensionquery`, at `K`'s root and up
to 1 MiB; any other method is refused before the router runs. A local shared repository
is never given the Write a fill needs [I].

Three adapters read what a shared repository on this server writes differently from a
public registry, each only for a project-scoped remote [I]: Bower names `K` in its refs
and binary paths, which `K` answers only for its own key; Puppet joins a `file_uri` that
starts at `/v3/` to `K`'s Forge root, as Puppet's clients do; Nix reads `K`'s archive
name `nar/<hash>/<file>` as `nar/<file>` and fetches it at the nested name. A Hex remote
verifies with `K`'s public key (`/artifactory/api/hex/K/public_key`), which its
configuration must carry, as for any Hex remote over Artifactory.

Edges that do not work through the share [I]: a remote Go repository answers no Go
client route itself, so only a local Go repository can be shared to a project-scoped Go
remote; CocoaPods sources in Git and Nix channels lead to hosts outside the shared
repository and are refused by the source check; VCS owners containing `/` (GitLab
subgroups) are refused as for any VCS remote over Artifactory; a NIM read is answered by
`K` with the caller's rights, so an anonymous caller is refused there.

## Current implementation and P9 boundary

The [fresh source audit](../research/project-scoped-remotes-contract-audit.md#what-exists-at-the-audited-project-commit)
records main `621523d38`. The P11 authority foundation preserves these activation gates:

- **[S]** At P9 [repo.Config](../../internal/artifacts/api/repo/repo.go) had none of the
  three fields and [validation](../../internal/artifacts/api/repo/validate.go) required `url`
  for every remote; P19a added them (see [What P19a implements](#what-p19a-implements)). The
  [descriptor parser](../../internal/configuration/core/descriptor/parse.go) still rejects
  unknown repository fields, and the descriptor carries none of the three.
- **[S]** [parity-baseline.json](../../api/parity-baseline.json) no longer lists the three
  fields or the two admin operations.
- **[S]** [ProjectStore](../../internal/access/core/port/projects.go) keeps the
  project/assignment value shapes with separate lifetime and policy/share authority
  records, which fence changes and grant nothing. P19a adds the share mode and share times
  to the assignment.
- **[S]** [Repository creation](../../internal/artifacts/adapters/sql/content.go) already
  allocates durable source lifetimes for every repository class, including local sources.
  [Source requests](../../internal/artifacts/adapters/http/pkgroute/source.go) derive the
  receiving project from repository configuration. Existing production revalidation uses
  [current identity and a fresh permission decider](../../internal/artifacts/core/remote/authority.go),
  which P19a extends with current project/share authority. Ordinary item and Docker
  routes keep their distinct delivery seams under the same source policy.

P9 registers only the external HTTP implementation. Neither a loopback URL nor an unknown
JSON field selects a project source. A future explicit `ProjectRepository` source with no
registered resolver must fail as unsupported before any cache or network access, never
fall back to HTTP. P9 does not expose the new fields, loosen the URL validation, add share
administration, remove parity exceptions, or close #487. This preserves current runtime
behavior while making the planned source representable.

### Durable authority foundation

P11 keeps existing project and assignment value shapes separate from their internal authority.
Project creation allocates a new lifetime; project/global role, environment and membership
changes rotate policy revisions. Assignment changes, environment renames and incoming
share removal rotate sharing revisions in the same transaction. Reattaching a repository
or recreating a project cannot reuse its previous authority. Existing repository lifetimes
already cover every repository class.

The access migration stream adds the authority fields and a permanent snapshot guard.
The bounded startup backfill fills missing values and preserves allocated values on retry
or reopen. Transactional SQL reads and mutations take that guard first, including creation
while a global policy changes. This deliberately serializes short project snapshots on
PostgreSQL, matching the existing in-memory gate and SQLite immediate transactions.
Standalone reads retain their existing value contract; a coherent combined snapshot
requires one caller transaction. No transaction may span upstream I/O or streaming.

Project-aware publication must acquire the project guard before artifact repository/source
and cache/item locks. P19a composes that order into the existing publication checks;
the current external-only source does not acquire project authority. The foundation does
not resolve the missing sharing-mode wire API or discharge the completion matrix below.

## Source and request contract for #616

These are semantic records and call boundaries for implementation, not new public Go APIs
or JFrog wire fields. #616 may adapt their spelling to the existing `pkgroute.Source`
interface. They must live below protocol routing and must not embed `http.Request` or
`http.ResponseWriter` in format contracts.

| Record | Required contents and invariants |
|---|---|
| `RepositoryIncarnation` | Opaque durable identity allocated on creation. Reusing a repository key after deletion allocates a different identity. A key or configuration hash alone is insufficient. |
| `SourceIdentity` | Kind `ExternalHTTP` or `ProjectRepository`, consuming repository incarnation, opaque source identifier and `SourceGeneration`. The HTTP source identifier refers to the configured origin/authentication boundary; the project identifier binds the producer repository incarnation and owner-project incarnation. It is not a URL in disguise. |
| `SourceGeneration` | Monotonic revision or unique durable token changed on effective source/configuration changes. Credential rotation and changed proxy/certificate/header behavior participate even when their repository field names stay unchanged. Never include raw credentials in identifiers, logs or metric labels. |
| `ReadContext` | Authenticated subject/token scope, receiving repository and project identities, request resource, method/conditions, and a visited-incarnation chain. Derive project identity from the configured consuming repository; client headers/query strings cannot select it. Preserve the original receiving project through nested resolution. |
| `RetrievalIntent` | `CacheOnly` or `MayFetch`, derived by authorization and request routing. A cache alias forces `CacheOnly`: inspect that consumer's own cache without invoking any source. `MayFetch` allows source resolution subject to the separate network capability below. A caller cannot promote either capability. |
| `ReadPermit` | Request-bound authorization result: subject/scope identity, source identity, grant/policy revision, resolved resource, permitted intent, `UpstreamNetworkAllowed` and representation partition. It is not a persistent credential or a substitute for revalidation. |
| `SourceResult` | Persisted cached item or owned stream plus safe response metadata, actual source identity/generation, and representation identity. No-store responses need not manufacture an item. The consumer closes the stream on success, cancellation and errors. |

The narrow service boundary is:

```text
Resolve(config snapshot, repository incarnation) -> SourceIdentity, Source
Authorize(ReadContext, SourceIdentity)           -> ReadPermit | denied
Read(Source, ReadPermit, resource)               -> SourceResult | typed failure
Revalidate(ReadPermit, current state)           -> valid | denied | generation changed
PublishCache(SourceResult, expected generation) -> committed | superseded
```

`Resolve` must not perform network I/O or authorize a user. `Authorize` precedes all
positive/negative cache lookups and source operations. `Read` may cross a transport
boundary only when its permit allows it; an internal source calls repository services
with the permit, not the HTTP listener using an administrator token. `Revalidate` runs
after waits and before response admission, redirect signing and cache publication.
`PublishCache` is a conditional short transaction; no SQL transaction covers HTTP I/O,
waiting for a flight, or streaming bytes. Denials cannot become misses, offline state,
negative entries or stale-cache fallback.

The two capabilities are necessary: an explicit consumer cache alias may not consult
the producer, but a normal read-only internal request may use bytes already stored at
the producer. That normal request has `MayFetch` for internal resolution and
`UpstreamNetworkAllowed=false`. On reaching an external remote producer, the latter
becomes `CacheOnly` for that producer. Neither a nested source nor a virtual member may
turn it back on. Ordinary external remotes retain #616's Read-authorized system fill;
the extra Write/share ceiling applies to project-aware traversal.

HTTP credentials belong exclusively to the external source. The internal adapter accepts
no caller-supplied upstream URL or credential and never forwards a client Authorization
header to the producer's external server. A producer that is an external remote uses its
own configured credentials after the internal permission decision allows that fetch.
The request's audit record retains the initiating subject, receiving project, consumer
repository and producer; it never presents the fetch as an administrator's read.

<a id="p11-configuration-and-authorization"></a>

## P19a configuration and authorization

**[I] Proposed validation**, except where the evidence table gives an explicit contract:

| Configuration case | Planned result |
|---|---|
| Ordinary HTTP remote | Existing URL and external-credential validation; internal source fields must not silently select another path. |
| Internal remote | Require `rclass=remote`, a real consumer project and a different producer project, `projectScopedReadUpstream=true`, and a source of the same package type returned by the connectability policy. Bind `upstreamRepoKey` to the current producer incarnation. |
| `upstreamProjectKey` | Derive the producer owner from authoritative assignment. If supplied, require agreement; do not trust it to grant access. Capture the exact input/output/default behavior before publishing the schema. |
| Conflicting HTTP/internal settings | Accept a URL and HTTP credentials, proxy, headers or certificate sent with an internal source and clear them in the same save (owner decision 4, #487) [I]; converting back requires `projectScopedReadUpstream: false` and a URL. |
| Source class | Initially local or remote, matching the sharing API's documented classes. A virtual/federated source must remain an explicit #487/P19a contract question, not an accidental consequence of recursive lookup. |
| Self-reference or cycle | Refuse before commit, including a cycle introduced by a batch update. Runtime resolution also checks the visited-incarnation chain and a bounded depth, so stale/imported graphs cannot recurse indefinitely. |
| Consumer project change | As implemented, the connection is checked when it is made or its `upstreamRepoKey` or package type changes; a later project change or the loss of its project (a detach or the project's deletion), unshare or source deletion leaves the remote saved and editable, with every read of it refused with 403 until it is repaired [I]. Existing cache/grants cannot move implicitly with the key. |

P19a extends the assignment model with a repository-wide sharing mode (`Direct` or
`ProjectAware`, on the wire the direct `READ_WRITE`/`READ_ONLY` and the proxied
`READ_ONLY_PROXIED`/`READ_WRITE_PROXIED`), a share permission ceiling and a durable revision. Keep the set of
receiving projects, including all-project shares, distinct from the producer owner.
Do not infer the new mode from `SharedReadOnly`: direct read-only sharing already exists
as a separate concept. The wire field is `mode` and the status property
`share_permissions` (7.174.0), which `project.ParseShareMode` resolves; the stored mode
is the assignment's `ShareMode`. No connection table exists: `projectScopedConsumers`
finds the connected remotes by their `upstreamRepoKey`, and the remote's settings
revision binds the shared repository's and the projects' incarnations [I]. The remote's source state (`remote_sources`) records in `cache_origin` which
of them its cached files came from. A remote given a URL owes the work
`remote.cache-leaving` until what it read through the share is gone, and that
work item, not `cache_origin`, is the mark.

For each request, the P19a source authorizer performs these checks in order:

1. Resolve the consuming repository incarnation, project and source binding; authenticate
   the caller. Apply repository availability, include/exclude patterns and consumer Read
   rights under its project roles, platform permissions and token scope.
2. Resolve the current producer incarnation and owner. Require a current project-aware
   share to the consuming project. Apply the share ceiling and source path restrictions;
   an unrelated producer-wide user grant must not bypass receiving-project restrictions.
   The existing evaluator needs a project/share-aware extension, not an admin `Decider`.
3. Compute both capabilities. **[I]** An explicit cache-only request stops at the consumer
   cache. A normal internal read may resolve a readable local producer's stored bytes or
   a remote producer's existing cache. External network access additionally requires
   effective consumer Write and a writable share. Every nested share may narrow that
   capability. The permission permits system cache population only; PUT/deploy remains
   disallowed through the internal remote.
4. Apply later receiving-project governance hooks (P26/P27) before disclosing cached or
   fetched content. Their absence remains visible; P19a does not claim scanning or Curation
   complete. Preserve the receiving context needed for usage attribution and P40 services.

These rules also apply to HEAD, conditional 304 responses, range reads, native metadata
and version queries, cache aliases, listing/search/storage views, and signed download
URLs. **[I]** A receiving-project direct read of the producer key is denied even when the
user can read its consumer remote. Producer-owner reads remain ordinary authorized reads;
the rule must not blanket-disable the producer for its own project.

## Cache identity, invalidation and revocation

**[I]** Retain the public `<consumer>-cache` alias and cached-item model. The logical cache
entry, negative result, validator, rewrite output and in-flight fetch additionally bind:

```text
consumer repository incarnation
+ SourceIdentity kind / identifier / SourceGeneration
+ canonical format resource (path or query, response variant)
+ authorization representation partition where content is permission-filtered
```

The blob store may deduplicate identical bytes across projects, but a checksum is not an
authorization grant. Raw origin metadata and rewritten client metadata have distinct
identities. Bind rewritten URLs to the consumer/base-URL variant; never return a producer
URL that lets the client bypass project checks. Permission-filtered metadata must either
be filtered after reading a common raw entry or partitioned by a stable authorization
fingerprint. Never share a successful body merely because two requests named one path.

Positive and negative entries from one source generation cannot satisfy a normal read
from another. Cached old-source content may remain physically present for cleanup, but
the internal connection's authorization still gates even explicit cache-only reads.
Invalidate negative entries and validators on reconnection/source changes; an old miss
cannot hide newly authorized content. Zap follows #613 and never substitutes for grant
revocation. A `CacheOnly` request cannot join a `MayFetch` flight or acquire that flight's
newly fetched result without a fresh authorization decision. Include the network
capability in internal flight compatibility too: a read-only caller cannot piggyback
on a concurrent caller's authorized external fill.

| State change | Required effect, including warm caches |
|---|---|
| Unshare or switch from project-aware to direct sharing | Invalidate the connection grant revision. Deny subsequent consumer/cache-alias responses; retain the remote configuration for repair. No stale/offline fallback. |
| User/group/project role or token restriction changes | Re-evaluate the caller before admission; a cache hit never carries the rights of whoever filled it. A Read-to-no-Read change denies; Write-to-Read narrows subsequent fetch intent. |
| Producer deleted and recreated under the same key | The old connection remains disconnected. New incarnation requires explicit validation/rebinding and a new source generation; no automatic resurrection of shares or cached visibility. |
| Producer ownership changes or either project is deleted/recreated | Treat the bound project identity as changed, invalidate authorization and require connection revalidation. A same-spelled project is not the old project. |
| Consumer source or project changes | Conditionally publish only against the old expected generation; old fills/refreshes cannot overwrite the new connection's cache. |
| Producer item removed but repository/share survives | Distinct from revocation: normal freshness rules determine cached-content reuse. Source item absence alone does not grant new rights or erase consumer cache. Capture exact vendor behavior under #487. |

Revocation is a database state change, not a best-effort purge job. P19a updates the
share/connection revision in the same transaction as the mutation. Revalidation reads
that revision and current authorization; background jobs and flight waiters must not
reuse an old permit. Cache commit uses a conditional generation/revision check. If a
source binding changed, discard the staged result and release its temporary references.

On the remote's own routes the response admission point is the final authorization check
before headers or a signed URL are handed to the client. A revocation committed before that
point denies the request; bytes already delivered cannot be recalled. The routes that answer
from stored items (the cache alias, storage API, searches and AQL) decide once, when the
request first reads the remote's configuration: a revocation committed after that denies
the next request, not the one under way. Deciding again at admission would repeat every read
of the decision, five for each link of the chain and one for the cache's origin. Do not hold a database transaction while
streaming. **[I]** Internal project reads must stream through the registry initially:
ordinary object-store/CDN bearer URLs cannot enforce later unsharing. A future redirect
needs a capability that rechecks the connection and policy on every redemption, and must
remain tracked under #487 until that proof exists.

<a id="p11-completion-matrix-for-487"></a>

## P19a completion matrix for #487

Use producer project `alpha`, consumer project `beta`, a same-format producer repository,
and `beta-source` as the internal remote. A second consumer with different permissions
must not inherit either the first consumer's cache identity or grant. Prove each row in
store/service tests and native client acceptance where applicable; fake tests do not
settle undocumented Artifactory statuses. The [P19a qualification record](p19a-qualification.md)
holds the proof of each row.

| Case | Required proof |
|---|---|
| Share, connect and read | Both discovery endpoints report the correct permitted rows; the three fields round-trip through all CRUD/batch/list shapes; native reads resolve through `beta-source` and retain beta attribution. |
| Read-only share or member | Warm consumer/source cache succeeds. A cold external object gives not-found without network I/O. Granting Write on only one side still cannot fetch; granting it on both permits system fill but no client deploy. |
| Unshare after cache fill | GET, HEAD, range, conditional, metadata, version query, direct cache alias and discovery/search/storage paths disclose no content or metadata to beta after revocation. Offline/hardFail/stale behavior cannot override denial. Alpha's own authorized read still works. |
| Revocation while work is blocked | Pause upstream or a flight waiter, revoke, then release. No response is admitted under the old grant and no cache entry is committed into a new generation. Cancellation closes streams; no transaction spans the block. |
| Source/consumer/project mutation | Delete/recreate the producer or either project; change producer ownership, consumer project or source. Old cache, negative entries, validators and delayed jobs cannot bind to the successor. |
| Invalid connection | Wrong type/project, direct-share-only source, missing source, self-reference and multi-repository/batch cycles fail atomically. Runtime traversal catches malformed graphs. |
| Admin boundaries | Project admin can query only its documented scope; a consumer-list query without project scope requires platform admin. Unauthorized filters reveal no other project's repositories. |
| Credentials and representation | No loopback/admin credential, producer credential leakage or rewritten producer URL. Narrow and broad principals cannot share filtered metadata incorrectly. |
| Native and virtual paths | At least two native ecosystems plus a generic download prove warm/cold/revoked behavior; P10 virtual membership uses the same permit and visited chain. P9 must not enable unfinished virtual behavior accidentally. |
| Parity closure | Remove only gaps whose fields/routes and effective behavior pass; run generation/parity/status/principal checks. #487 closes only with the P19a matrix, not this design. |

## Answers no source settles

JFrog's published definitions supply the wire evidence; the runtime edges no source
settles keep an **[I]** mark and are listed in the PR and the research audit. They need
no #216 entry. They are: the 403 after an unshare (also for a warm cache, and for an
administrator) and on a re-owned or deleted source; clearing a URL or HTTP settings sent with a project-scoped
remote; the 400 for a different `upstreamProjectKey` and for a share in another mode;
the wording of the refusals; the discovery filters' matching and order and their 400 for
a missing project or repository; `stages`; the cycle check and the chain bound of 8;
incarnation rebinding; per-caller metadata; unremembered misses; streaming instead of
redirects; the descriptor's lack of the three fields; that no package type is refused;
and each type's upstream root, read-only POSTs and adapter readings in
[Package types](#package-types). A deliberately stronger boundary is
documented as a deviation; revocation is never weakened to mimic a vendor cache bypass.

The immediate P9 exit is narrower: #616 can register an HTTP source behind the tagged
identity, pass authorization-derived intent/context, fence cache publication by source
generation, and reject an unsupported project kind. It must not depend on a project-mode
wire contract or project administration being implemented early.

Implementation ownership stays explicit: #616 defines and tests the injectable source
boundary without enabling production HTTP retrieval; #617/#618 provide transport and
credential isolation; #619 owns durable repository/source identities and conditional
cache publication; #620 supplies cache policy; #621 enables the generic remote route.
Until those pieces are connected, existing runtime class gates remain. P10 alone enables
virtual traversal, and P11 supplies authority foundations; P19a composes them into project-aware source enforcement.

The implemented P9 injection API and its activation gates are documented in
[Remote source read boundary](source-boundary.md).
