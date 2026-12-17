# Maven-family remote repositories

Maven, Gradle, Ivy and SBT remotes fetch repository content through
`/artifactory/{repo}/{path}` (#625). The shared [remote operations guide](remote-repositories.md)
explains transport security, source authorization, cache aliases, no-store delivery and
cache maintenance. Virtual merging and item-route layout translation are implemented; see the virtual section below.

```sh
curl --fail --user admin "$REGISTRY/artifactory/api/repositories/maven-central" \
  --request PUT --header 'Content-Type: application/json' \
  --data '{"rclass":"remote","packageType":"maven","url":"https://repo.maven.apache.org/maven2/","rejectInvalidJars":true}'
```

Configure the native client repository URL as `$REGISTRY/artifactory/maven-central/`,
with its ordinary server credentials. Read permits an existing cached copy;
populating the file cache with cold or changed bytes also needs Deploy/Cache on
the remote's cache path (#1587). Client deployment to a remote remains refused.

## Resolution and metadata

Artifacts and POMs become cached items and enter the Maven-family package index.
Reindexing rebuilds that index from fetched content. Upstream `maven-metadata.xml`
remains a separate raw representation at both artifact and version levels: fetching
one version never replaces the upstream version list with the cached subset.
[Upstream version searches](upstream-search.md) consume validated authoritative metadata
without downloading listed binaries. Their filtered projection uses current version-folder
authority; snapshot file records additionally require exact-file authority.

A metadata-file Read grant permits the complete original XML. It does not grant any
artifact listed in it. Resolving `-SNAPSHOT`, `[RELEASE]` or `[LATEST]` checks the
original requested path before metadata I/O, checks the metadata file, and independently
checks the selected artifact. Both modern `snapshotVersions` and legacy snapshot
`timestamp`/`buildNumber` metadata are understood. Non-unique snapshot payloads refresh
on the mutable-content clock; unique snapshots and releases are immutable cache items.
Metadata-only zap preserves these binary items.

`repoLayoutRef` determines the canonical permission/cache/index path;
`remoteRepoLayoutRef` translates the upstream request through the configured layouts.
Remote translation uses a unique paired canonical projection, including Gradle's
distinct descriptor spelling; the [mapped discovery guide](mapped-remote-discovery.md)
explains descriptor aliases, coordinate preservation and layout-edit fences.
Equivalent layouts preserve metadata paths. A translation that cannot preserve all
coordinates, including metadata with no representable target layout, fails with 400
before upstream I/O, as does a layout that is not defined. A layout the database fails
to read is the server's storage fault: 500 "internal error" [I], logged once, before
upstream I/O, as [#1470](https://github.com/weaveplatform/artifactweave/issues/1470) answers
the store's failures under a remote read. Native Gradle, Ivy and SBT qualification
has the explicit owners listed below; the server layout tests cover direct
Gradle/Ivy/SBT paths and a Gradle to Maven-2 translation.

The `{repo}-cache` view performs no upstream I/O. Raw XML is available there after
fetching, independently of the requesting client's Accept header. The normal shared
freshness/stale policy governs a remote while its upstream is unavailable.

If an expired cached snapshot or raw metadata file is still complete and its
origin now answers 404, a direct GET/HEAD retains the copy, advances its validation
clock and creates no negative entry. Read alone is sufficient for this retained
copy. Existing current-source, path, pattern and permission fences still apply.
A fresh or unique immutable copy needs no origin check. Network 5xx/timeouts serve
an expired copy whatever `hardFail` says (#2515), without advancing validation time;
the stricter HTTP cache rules remain unchanged. Maven snapshot virtuals use the
same direct remote selection; a Generic virtual retains its standard member walk.
See the [primary source trace](../research/expired-remote-copy.md) for the clock
correction and the separate RC-2/RC-3 comparison limits.

## Admission, checksums and retention

`handleReleases` and `handleSnapshots` reject disallowed requests before a fetch.
POM coordinates must agree with the canonical path unless
`suppressPomConsistencyChecks` is enabled. `rejectInvalidJars=true` checks the complete
ZIP structure and entry CRCs before publication. These checks also apply to transient
`storeArtifactsLocally=false` responses. XML/POM parsing is bounded to 16 MiB; JAR
validation permits at most 10,000 entries and 512 MiB total expanded content. Rejected
bytes never become a successful cached representation.

| `remoteRepoChecksumPolicyType` | Behavior |
|---|---|
| `generate-if-absent` | Read available upstream checksum headers or SHA-1/MD5 sidecars, reject mismatches, compute missing digests |
| `fail` | Also reject an artifact with no upstream checksum |
| `ignore-and-generate` | Compute digests without sidecar lookup |
| `pass-thru` | Preserve available SHA-1, MD5, SHA-256 and SHA-512 claims for checksum delivery, even when they differ; generate any missing digest |

Checksums are bounded and syntax checked. Actual byte digests always identify blobs;
pass-thru claims remain separate, including for raw metadata and no-store responses.
A checksum request (`.md5`, `.sha1`, `.sha256` or `.sha512`) for a file the cache
holds answers from that copy. For a file the cache does not hold, on a remote that
stores artifacts locally, it resolves the file's path as a download does and answers
from the file's info, the upstream's answer to one HEAD, as 7.x does: nothing is
downloaded or kept, and no companion is scheduled. Under `pass-thru` it answers the
checksum the upstream declared in its `X-Checksum-*` header; under the other three
policies, and under `pass-thru` when the upstream declared none, it answers 404
"Checksum not found for <file>". On a remote that stores nothing, a checksum request
answers the upstream's own checksum file, `<file>.<alg>`, under every policy, after one
HEAD of the file, whose body is never asked for: the first checksum in that file, or 404
"Checksum not found for <file>" when the upstream has none, as 7.x's
`getRemoteChecksum` reads it. A successfully delivered sidecar marks its owner used;
HEAD and failed delivery do not.

`maxUniqueSnapshots` applies to fetched unique builds through the existing persistent
Maven cleanup worker, with the configured quiet period and cleanup interval. Zero
means unlimited. Deletions use the cache item path and its normal invalidation,
index and trash hooks; cleanup never generates replacement upstream XML.

## Eager companions

`fetchJarsEagerly` schedules the matching JAR after a POM read;
`fetchSourcesEagerly` schedules the sources JAR after a binary JAR read. A GET and a
HEAD read alike: a cold HEAD downloads and keeps the file, and 7.x starts the eager
fetch before every download. Background reads do not recursively spawn companions.
Disabled flags, a checksum request for a file the cache does not hold, cache-only and
no-store retrieval do not schedule new work. Eager failures do not fail an otherwise
valid foreground response.

The persistent `maven.remote-companion` work kind deduplicates by source, credential
revision, original principal reference and target. It uses two workers, a maximum of
256 pending/leased/parked operations, and a 60-second deadline per attempt. New
companions are skipped when this bound is full. Transient failures get at most three
attempts with the work queue's backoff; permanent authority/configuration refusals
park immediately. Parked rows retain their sanitized failure and emit the normal work
queue error log. Repeated foreground reads do not silently reactivate a parked job.

Jobs survive restart. Each execution reloads current repository policy, source identity,
upstream credential revision, user/token state and permissions. Persisted references
contain no password, token value, group grants or cached administrator status. Revoked
or expired credentials cannot resume an old fetch. A source or credential change
produces a different operation identity. Back up the queue with the metadata database.

## Evidence and owned client gaps

| Workflow | Proof and owner |
|---|---|
| Native Maven 3.10 | `maven_remote.feature`: release, parent/transitive dependencies, unique and non-unique snapshots from a cold remote; a second empty client cache succeeds after upstream shutdown; raw snapshot metadata is readable through the cache alias |
| Native Gradle remote resolution | Server Gradle-layout and translation tests pass; required native-client qualification remains P28, broadened by P41 |
| Native Ivy remote resolution | Server Ivy-layout tests pass; required native-client qualification remains P28, broadened by P41 |
| Native SBT remote resolution | Server SBT-layout tests pass; required native-client qualification remains P28, broadened by P41 |
| JFrog Maven extractor | `maven.feature`: `jf mvn` deploys with a build and `jf rt bp` publishes it on Maven 3.10, with extractor 2.44.1 (#523) |

Runtime tests cover admission failures, all checksum policies, source metadata versus
reindex, permission/pattern denial, bounded durable companions, restart/revocation,
layout translation and cached snapshot retention. These fake-upstream observations
prove artifactweave behavior, not a captured Artifactory response. The [research
addendum](../research/27-maven.md#12-p9-remote-implementation-evidence-625) records
current sources and the remaining #216/P19 comparison cases.

## Virtual repositories

Maven, Gradle, Ivy and sbt resolve through the virtual item URL. The virtual
merges `maven-metadata.xml`, selects version tokens and the newest eligible
snapshot across members, and retains member permissions, release/snapshot and
remote source policies. Pure format helpers own metadata merge/selection; item
routes own member delivery. Maven POM cleanup removes configured repository
references without changing upstream cached originals.

Read paths translate from the addressed virtual layout independently into each
nested/member layout. Plain files and `[RELEASE]` can retry their original path;
snapshots and metadata have no original retry. Uploads keep the exact supplied
path and use the DDR, even when its layout differs. Closed-addon and delivered
filename choices remain [I] ([MVN-06 #216 entry](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-6974481140)).

[Mixed native publication/resolution](../../test/acceptance/features/maven.feature),
[Gradle/Ivy publication and cross-layout reads](../../test/acceptance/features/system_recipes.feature)
and [sbt](../../test/acceptance/features/sbt.feature) use fresh client caches.
The [shared virtual rules](virtual-repositories.md) cover order, hiding, browsing and transfer refusals.
