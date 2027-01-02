# Generic remote repositories

Generic remote repositories now fetch HTTP(S) artifacts through their ordinary
repository key. Native remote adapters have separate guides for
[Maven-family](maven-remote-repositories.md), [Docker/OCI/Helm OCI](registry-remote.md),
[npm](npm-remote.md), [Python](pypi-remote.md), [NuGet v2/v3 and symbols](nuget-remote.md),
[classic Helm](helm-remote.md), [Terraform modules](terraform-remote-modules.md)
and [Terraform providers](terraform-remote-providers.md). Virtual item fetching and native Go aggregation are implemented below; project-scoped sources remain owned by P11; see the
[capability roadmap](../implementation/capability-roadmap.md). The generic endpoint
does not substitute for a native package protocol.

Create a remote using the existing repository API, for example:

```sh
curl --fail --user admin "$REGISTRY/artifactory/api/repositories/vendor" \
  --request PUT --header 'Content-Type: application/json' \
  --data '{"rclass":"remote","packageType":"generic","url":"https://packages.example/releases/"}'
curl --fail --user reader "$REGISTRY/artifactory/vendor/tool.bin" --output tool.bin
```

A caller needs Read on the remote and requested path to read what its cache holds,
and Deploy/Cache on that path as well to fill the cache with new or changed bytes,
as Artifactory 7.x requires ([#1587](https://github.com/weaveplatform/artifactweave/issues/1587)).
A caller with Read alone gets 403 with the missing right for a file the cache does not
hold yet, from a package client too. Some index documents answer 404 instead: the npm
package document, the PyPI project page, NuGet's v3 index and registration, Conda's
`repodata.json`, a Docker tag list and Bower's package document. So does a virtual
repository that has no other member to serve the file, which lets a comma-separated
`GOPROXY` go on to its next entry. [Decision 0007](../research/decisions/0007-remote-repositories.md)
has the full list. Repository blackout and include/exclude rules still apply. Requests
recheck current user/token state, permissions, source identity, configuration and
upstream credential revisions before publication and delivery. Uploads to remotes
and cache aliases remain refused.

When a mutable repository file expires and its origin answers 404, GET/HEAD can
serve its complete current cached copy, refresh its validation clock and record
no new negative. Read alone permits retaining these admitted bytes. Fresh or
immutable copies need no origin check. This file rule does not replace native
API endpoints' own missing-document behavior. A network failure, 429 or 5xx serves an
expired cached file whatever `hardFail` says, as Artifactory 7.x's source does
(its documentation says `hardFail` fails immediately), keeps the HTTP cache
restrictions and does not advance the validation clock. With no cached copy,
`hardFail` answers a connection failure or timeout with 500 and a virtual
repository stops at that member. See the [source trace and file/API boundary](../research/expired-remote-copy.md).

The first GET validates a complete upstream representation before publishing it.
A cold range therefore fetches and checks the full artifact, then serves the requested
range. A cold HEAD does the same as a GET: it fetches, checks and publishes the
artifact, then answers with the published file's type, length and checksums, as
Artifactory downloads a file on a HEAD when the remote stores artifacts locally. Its
download is not counted as a download. A HEAD of a checksum file (`.sha1` and the
like) downloads nothing, as in Artifactory, and with `storeArtifactsLocally` false a
HEAD sends the upstream a HEAD only and keeps nothing. Warm GET/HEAD,
Range and conditional responses use the existing artifact delivery path. Configured
signed storage/CDN redirects occur after publication, so the first and subsequent
redirects refer to the same validated bytes. Transient no-store bodies support ranges
and conditions but do not create items, cache entries or blob references.

`vendor-cache` is a read view, never a second repository. Its misses do not make
upstream GET or HEAD requests. Storage information, file lists and AQL report fetched
items under this cache name; repository listings and permission targets still use
`vendor`. AQL-backed `jf rt dl` discovers cached items. Use the supported
`jf rt direct-download vendor/path destination/` command when fetching an exact cold
path with the pinned JFrog CLI. A warm immutable artifact remains readable during an
upstream outage; freshness, stale fallback, negative caching and no-store behavior
follow the [retrieval contract](../implementation/remote-retrieval-contract.md).

Checksums of cached artifacts are served from their recorded digests. A cold
`.md5`, `.sha1`, `.sha256` or `.sha512` request sends the upstream one HEAD of the file
and keeps nothing. On a remote that stores artifacts locally under `pass-thru`, the
file's declared `X-Checksum-*` value answers.
Otherwise, when `retrieveSha256FromServer` is enabled, the upstream's own checksum file
(`<file>.sha1` for a `.sha1` request, and so on) is read, bounded to 4096 bytes, and its
first token answers. With no value the request answers 404 "Checksum not found for
<file>", as Artifactory 7.x does. Existing cached folder and archive browsing remains
available.

Matrix parameters on a remote file's GET or HEAD
(`/artifactory/vendor/path/file;key=value`) go to the upstream after the path, as
Artifactory appends them to the remote request URL, and the file is cached at its bare
path. A `/`, `?`, `#` or space in a key or value reaches the upstream as `%2F`, `%3F`,
`%23` or `%20`, and a backslash, NUL or line break as `%5C`, `%00`, `%0D` or `%0A`, as
Artifactory sends it. A string whose decoded form holds a `.` or `..` segment, alone or
before a `;`, `?` or `#`, is left off and the bare path asked for. A copy the cache already holds is matched against the
parameters first, without asking the upstream: a mandatory key (`;key+=value`) the copy
does not carry, or a key it carries with another value, answers 404. The upstream's
own answer is served as it comes, whether the repository stores it or streams it, and a
copy stored that way carries no properties until some are set on it. Checksum files a
Maven remote reads beside an artifact are asked for at their own paths, without the
parameters.

## Remote folder browsing

Set `listRemoteFolderItems` to `true` to browse an upstream folder through
`GET /artifactory/vendor/` or `GET /artifactory/vendor/path/`. The default is false;
with it disabled, these endpoints continue to list only cached items. HEAD performs
the same permission checks and metadata lookup as GET, without returning a body.

An enabled direct remote index combines its cached children with the upstream's
immediate children. A cached name keeps its file or folder type when the upstream
lists the same name; names appear once in case-sensitive order. With an unavailable
upstream, an existing cached folder still lists its readable children. This includes
an explicitly empty cached folder and the initialized root of a storing remote.
An absent subfolder returns 404 instead of an invented empty index. A remote with
`storeArtifactsLocally=false` contributes no cached folder or children. Valid
upstream entries hidden by repository patterns can establish folder presence
without disclosing those entries.

The cache and origin use the remote's current Read and include/exclude checks.
Source, credential or permission changes during acquisition prevent cached
disclosure. Ordinary origin transport/status failures can leave the cached index;
security, malformed-index and current-authority failures keep their established
error responses. A failure enumerating the cache aborts the whole direct index with
a sanitized 404 and one server log containing the original cause. This HTML-phase
answer follows the inspected 7.161.26 browse service; existing earlier source-store
failures retain their sanitized 500. The [source audit](../research/direct-remote-folder-listings-source-audit.md)
distinguishes those phases and the unobserved current-version details.

Plain HTTP remotes use directory-index HTML. With `contentSynchronisation.enabled`,
browsing uses authenticated Smart Remote discovery and the peer's Storage Folder
Info API. This is a nonrecursive lookup: links to readable immediate children appear
under the local repository URL. It neither fetches those children's bytes nor creates
synthetic item rows. `/api/storage/vendor` and `vendor-cache/` remain cache-only views
even when browsing is enabled, so an uncached listed child still has no Storage API
item record.

A virtual repository's folder index (`GET /artifactory/virtual/` or
`GET /artifactory/virtual/path/`) lists every member's children the caller may read,
as Artifactory 7.x merges them: a local member's, a remote member's cached children
and, when that remote lists remote folder items, its upstream's. The member's and the
virtual repository's include and exclude patterns filter them, and a name several
members hold shows once. A member whose upstream fails to list leaves only its own
upstream children out; the rest of the index still answers. The Storage API through
a virtual repository stays cache-only, as for the remote itself
([#1537](https://github.com/weaveplatform/artifactweave/issues/1537)).
The known suppression of trusted source lookup/revalidation failures in that
virtual listing is tracked separately in [#1723](https://github.com/weaveplatform/artifactweave/issues/1723).

The parser omits parent/traversal links, foreign origins, credentials and unsafe
paths. The returned HTML escapes names and does not expose upstream query strings.
Repository patterns and current Read permission filter every file and folder; source,
credential and permission checks run again before disclosure. Raw listing metadata
uses the normal cache freshness, offline and no-store policies. A warm offline listing
can be served from retained metadata; a cold offline miss cannot reach upstream.

Each operation is bounded to 100 pages, 10,000 input links/children and 64 MiB per
document. HTML pagination follows only an explicit `rel=next` link on the same origin
and folder path. Conflicting, cyclic or exhausted pagination fails as a whole, rather
than returning a partial listing. A response that provides no supported index returns
501; malformed or oversized indexes fail with 502. These parser/error details are
implementation inferences retained under RC-8/#216 for live Artifactory comparison.
The [version-search contract](../implementation/remote-retrieval-contract.md)
records #213's upstream search and #672's permission-safe layout mapping.

`?trace` follows the download on a remote of every type, including a permitted cold
fetch, which it keeps where the download keeps it, but serves no artifact bytes, issues
no signed URL and records no download, as 7.x's trace runs the download itself
([#1576](https://github.com/weaveplatform/artifactweave/issues/1576)).
Trace output omits upstream URLs and credentials. Origin metadata retains only the
final upstream URL's scheme, authority and path, with userinfo, query and fragment
removed. Upstream errors retain approved statuses in the established error envelope;
upstream bodies, cookies and authentication challenges are not relayed.

A successful GET, range or signed URL issuance updates cache usage. HEAD, 304,
lookup-only requests and failed bodies do not. `skipUpdateStats=true` suppresses the
download counter; it does not make successfully delivered content unused. Repository
deletion removes its durable source/cache state. [Cache maintenance](../implementation/remote-cache-maintenance.md)
is implemented: zap expires raw metadata and clears misses while preserving complete
binaries; path deletion and restore fence older pending fetches. A positive
`unusedArtifactsCleanupPeriodHours` enables hourly scheduling of persistent cleanup
pages, with current usage rechecked before deletion. Zero disables it, including queued
work. Native adapters retain their own format-specific maintenance proofs.

With a configured master key, internal cache/credential identity keys are derived from
it. The default unencrypted installation instead generates a private random key in its
metadata database, preserving cache identity across restarts. This internal setting is
not exposed by configuration APIs. Protect and back up that database as described in
[backup and restore](backup-restore.md); it already contains the installation's
unencrypted authentication signing material when no master key is configured.

`test/acceptance/features/generic_remote.feature` runs real curl and pinned JFrog CLI
commands with isolated client/output directories, a Read-only user, cold and warm
paths, an upstream outage, cache-alias search/download and repository deletion. Its
request counts describe artifactweave, not a captured Artifactory response. Inferred
compatibility behavior retains the retrieval contract's RC-2/P19 comparison obligation.

[Smart Remote synchronization](smart-remote.md) adds authenticated peer discovery,
initial/TTL user-property synchronization, durable cached-download counts and
confirmed source absence under their individual flags. Its operational bounds and
current-version qualification limits are documented separately.

## Virtual repositories

Generic item downloads walk local/federated members, remote caches and remote
upstreams in effective priority order. The selected real member owns the bytes
and permissions. PUT targets a local/federated DDR; DELETE and transfer operations
retain the [shared virtual rules](virtual-repositories.md)' refusals. A cache alias never fetches upstream.

[Native curl/JF scenarios](../../test/acceptance/features/generic_remote.feature)
cover cold fetch, offline reuse, member-only grants, browsing and origin markers;
[item publication](../../test/acceptance/features/artifacts.feature) covers the DDR.

### Go virtual repositories

Use the virtual Go proxy endpoint for ordinary `go` resolution. Version lists
union member versions; `.info`, `.mod` and `.zip` retain the first eligible
member's content and current source policy. `jf go` publishes through the DDR;
Go/JF [mixed resolution/publication scenarios](../../test/acceptance/features/go.feature)
use a local module plus a private remote dependency. No R8 merged-document TTL
is applied. Closed Go refusal/merge choices remain [I] in the
[read entry](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-6946764751)
and [publication entry](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-6948049781).

The same endpoint relays the checksum database `sum.golang.org` through the first remote
member the caller may read, so a client needs no other way out to verify modules
([decision 0035](../research/decisions/0035-go-modules.md#the-checksum-database)). A lookup
sends the module's path and version to the database: set `GONOSUMDB` for private modules.
A lookup the cache does not hold needs Deploy/Cache on the remote, like any other download
that fills it; without it the go command stops with a 403.
`go.sumdb.enabled` and `go.sumdb.url` ([configuration reference](configuration-reference.md))
turn it off or name a mirror. The database is relayed, not judged: it is not evidence
([evidence guide](evidence.md)).
