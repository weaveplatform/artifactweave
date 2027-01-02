# 0004: Storage: SQL metadata, item model and content-addressed blobs

Status: Proposed

Implementation status (2026-12-10): **implemented in P2 and P3 (Done 2026-10-13)** ([Build status](../../implementation/plan.md#build-status)). P2 delivered the store contracts, SQL metadata and blob stores, and P3 delivered the item and storage routes. P18 enforces SQLite startup exclusivity ([#2392](https://github.com/weaveplatform/artifactweave/issues/2392)), P34 owns MySQL, and P35 owns multi-node qualification.
The 2026-12-10 review retained Proposed status and tracked the SQLite startup guarantee in #2392.

Checked against: Artifactory 7.161.32; audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378))

## Context

The server must run as one static binary with no external dependencies and must also run
against shared services (PostgreSQL, S3-compatible object storage) when operators want
durability beyond one disk. hostweave's decision 0006 established `database/sql` behind a
dialect layer with one contract suite on every backend.

Artifactory's storage API exposes items with a `path` that has a leading slash, AQL
exposes the same items with a parent `path` of `.` for the root and a separate `name`,
checksum deploy looks up existing binaries by sha1 or sha256, Maven clients PUT `.sha1`
and `.md5` files beside artifacts, the JFrog CLI downloads with `Range` requests, and
`downloadRedirect` means a 302 to a signed object-store URL or, when the store has one, a CDN
([0029](0029-cdn-delivery-and-download-redirect.md)). Large uploads arrive as Docker
chunks and as the CLI's multipart protocol.

## Decision

**Metadata.** Store contracts with narrow interfaces per concern (repos, items, properties,
stats, package index, users, groups, permissions, tokens, policies, webhooks, projects,
builds), each in the `core/port` package of the module that owns the concern, over one unit
of work (`Tx`). The SQL stores run on `internal/platform/sql/dialect`, which follows
hostweave's `sqlcommon` pattern with two dialects: SQLite (`modernc.org/sqlite`, CGO-free,
WAL with one writer at a time, the default) and PostgreSQL (`pgx/v5/stdlib`). Embedded
migrations per dialect. An in-memory store exists for unit tests.

**Error texts.** A text column that records why something failed holds the error's text
with each NUL and each invalid UTF-8 sequence replaced by U+FFFD (`kernel.StoredErrorText`).
PostgreSQL refuses both, so the record of the failure would otherwise fail too. The store
adapters do this as they write the row, the in-memory and SQLite ones included, so the text
reads back the same from each. The work queue is the one exception: it cleans the text itself
before it calls `WorkQueue.Fail`, whose adapters store what they are given. A text that is
also cut to a length is cut afterwards, between two characters. Other stored content stays as
it was given, and JSON kept as text needs nothing, since the encoding escapes both (#2898).

**Item canonical form.** The items table stores `repo_key`, `path` (the parent directory,
`.` for the root), `name`, `depth`, `type`, `cached`, `size`, `mime_type`, timestamps and
actors, `actual_md5`, `actual_sha1`, `actual_sha256`, `original_md5`, `original_sha1`. The
item table also keeps `sha512` and `original_sha512` (below), which AQL does not name.
The storage API layer prefixes `/` on `path` and joins `path` and `name`; AQL reads the
columns as they are. Properties are an entity-attribute-value table keyed by item.

**Repository root.** Properties can be set on a repository itself, with an empty item path
([setitemproperties](https://docs.jfrog.com/artifactory/reference/setitemproperties.md):
"file, folder, repository, or Release Bundle v2"; **[S]** the Terraform provider's
`TestAccItemProperties_repo_only`, run against live Artifactory). The first write that sets
one gives the root a row of its own in the items table, keyed by item like any other: a
folder whose `path` and `name` are both `.` and whose `depth` is 0, which is how AQL reports
a repository root (jfrog-client-go skips folders named `.` in AQL results). A remote
repository's cache has its own. AQL and the property search find the row by its properties.
Listings, usage totals and the result of a delete leave it out. Deleting a repository's
content keeps it, because the root is the repository itself **[I]**; deleting the
repository removes it ([#388](https://github.com/weaveplatform/artifactweave/issues/388)).
A root without the row has no properties, and AQL does not return it.

**Property keys and values.** JFrog's documentation limits property keys to 255 characters
and values to 2400 ("JFrog Properties"). A value is kept to 2400 UTF-16 code units, and a
build or module property value to 2048, the limit of Artifactory 6.20's `BuildsDao` and
`BuildModulesDao`, which neither the documentation nor the 7.x release notes cover. As 6.20
does (`PropertiesDao`), the stores cut a longer value on write rather than refusing it, but
never inside a surrogate pair. 7.x cuts too:
- [RTFACT-26495](https://jfrog.atlassian.net/browse/RTFACT-26495) (affects 7.27.0, fix
  version 7.35.1) logs "Trimming property value to 900 characters" on MSSQL. A user on the issue
  reports the cut at 2400 characters on PostgreSQL, in 7.21.3 and in the cloud version.
  JFrog's reply states that "Properties defined as an index are trimmed automatically by
  Artifactory". The 7.35 fix moved Cargo's long metadata out of properties and left the cut
  in place.
- The 7.28.9 Cloud notes limit `node_props.prop_value` on MySQL to 2400 bytes, "aligned with
  an existing limitation in PostgreSQL"
  ([legacy release notes](https://releases.jfrog.io/artifactory/legacydocs/Artifactory-Self-Managed-Release-Notes-End-of-Life.pdf)).

How 7.x counts the 2400 (characters, UTF-16 code units or bytes) and the 2048 build limit
stay unconfirmed (#216). A key longer than 255 characters is refused with 400 on every
route that sets properties, and the stores refuse it too
([DV-059](../../implementation/deviations.md#api-behaviour), #340). On PostgreSQL no
index holds a whole value, because a B-tree entry is at most 2704 bytes: the property
tables are unique on `md5(value)`, and value lookups use an index on the first 255
characters, which AQL narrows on before it compares whole values (migration 0013, #338).
The property limits were checked against Artifactory 7.161.32 (2026-10-17), and the cut
against Jira and the legacy release notes (2026-10-18, #378).

**Overwrites.** A file overwritten with other content is a new file at the old path
([#518](https://github.com/weaveplatform/artifactweave/issues/518)):
- Its properties and download statistics go, unless the path is a Maven non-unique
  snapshot, which every build overwrites. 7.161.26's `DbStoringRepoMixin.clearOldFileData`
  resets both when the SHA-1 changes, as 6.20's does;
  [RTFACT-16387](https://jfrog.atlassian.net/browse/RTFACT-16387) shows the properties
  "completely gone" from a user's side. Otherwise a build's, a package's or a user's
  properties would go on describing content they were never set on.
- 7.161.26 keeps the download statistics all the same: `DbMutableFile.doUpdateNode` writes
  a file's statistics only on an import's forced update, so the reset that
  `clearOldFileData` asks for never reaches the database when an existing file is
  replaced. That is a fault in its code, against what the code means to do, so here the
  statistics go as `clearOldFileData` intends. Following the intent is not a deviation.
- A deploy's matrix parameters then replace the file's properties, over the same content
  too, as 7.161.26's `DbStoringRepoMixin.saveProperties` sets them with `setProperties`,
  which clears first. Properties a format adds to a deploy, such as Maven's plugin mark,
  join the file's. The matrix parameters are set only for a caller who may annotate the
  file, and 7.161.26 drops them for anyone else with a log line and no refusal
  (`UploadServiceUtils.populateAndValidateItemPropertiesFromRequest`,
  `UploadServiceImpl.createDirectory`). Their keys must then meet `PropertyNameValidator`,
  or the deploy answers 400 naming the key
  ([#2496](https://github.com/weaveplatform/artifactweave/issues/2496)). The properties
  API holds keys to no such rule in 7.x, so neither does it here, and keys already stored
  stay as they are.
- A copy or move onto a file replaces it whole: the target has the source's properties and
  none of its own, and no download statistics, neither its own nor the source's. 7.161.26's
  mover deletes the target before it writes the source
  (`MoveCopyHelper.overrideTargetFileIfExist`), and copies the source's info and
  properties alone (`BaseRepoPathMover.copyVfsFile`, which `moveFile` uses too); the flat
  mover the trash restore uses builds the target's row with properties and no statistics
  (`BulkProvider.getItemInfoRow`). Before #2496 a move here kept the source's statistics.
  That holds for the move API and build promotion, which use that mover. A format's own
  moves (CRAN's archive migration, npm's work folders, Docker's retained tags and
  promotions) run on 7.x code that is closed, so they keep the source's statistics as
  before (`item.Transfer.ResetStats`).

**Blobs.** `internal/platform/blob` is a content-addressed store keyed by sha256. Every
upload computes four checksums in one pass: SHA-256, SHA-512, SHA-1 and MD5. The other three
are recorded in the blob and item index, so checksum deploy, checksum search and checksum
files work from the database. SHA-1 and MD5 are looked up by checksum deploy and the
checksum searches, so they are indexed. SHA-512 is never a lookup key, because whatever
holds one also holds the SHA-256, so it is stored but not indexed.
Backends: `fs` (temp-then-rename into a two-level hex tree), `s3` (aws-sdk-go-v2,
multipart upload for large objects, no rename), and `gcs` and `azure` as decided in
[0027](0027-cloud-blob-backends.md) (compose of temporary parts; staged blocks). The
contract:

- `BeginUpload` and `ResumeUpload` return an `Upload` session with an ID and `Append`,
  `Commit` and `Abort` methods. The fs backend keeps a temp directory per upload ID. The
  s3 backend persists the multipart upload ID in the store so a Docker chunked upload
  or a CLI multipart upload can resume across requests.
- `Open` returns an `io.ReadSeekCloser` and blob information so handlers can serve `206` with
  `http.ServeContent`; the s3 backend passes `Range` through.
- The `Signer` interface provides `Signs(via)` and `SignURL(ctx, digest, opts)` for
  redirected downloads to the object store or to a CDN in front of it, with the filename
  and media type as response overrides. `Signs` is fixed at construction, so the server knows without trying whether a
  store can sign ([0029](0029-cdn-delivery-and-download-redirect.md)).
- `Delete`, `Exists`, `Stat`.

**Checksum sidecars.** Recognized `.sha1`, `.md5`, `.sha256` and `.sha512` sidecars are
represented in the artifact's metadata. If the format does not claim sidecars and there
is no corresponding artifact, a file with one of these suffixes is stored as an ordinary item.
Artifactory's file info names only `sha1`, `md5` and `sha256`, so SHA-512 reaches clients
as a `.sha512` file and nowhere else in the REST API.
GET and HEAD serve them from item metadata, choosing the value as Artifactory's
`LocalRepoChecksumPolicy.getChecksum` does (**[S]** 6.20). Under `client-checksums` a sidecar
serves the client's checksum (`original_*`), and answers 404 "Checksum not found for
<path>" while the client has sent none. Under `server-generated-checksums`, for a file named
`maven-metadata.xml` in any repository, and in a remote cache, it serves the computed one.

A sidecar answers as 7.x's download answers a checksum on every repository class
(`DownloadServiceImpl.respond` and `RequestResponseHelper`, **[S]** 7.161.26):
- an `If-None-Match` line that names its file's SHA-1 (or its MD5, when
  `X-Artifactory-If-None-Match-MD5` is true), or an `If-Modified-Since` its file has not
  changed since, answers 304 with the file's headers (`ETag`, `X-Checksum-*`,
  `X-Artifactory-Filename`, `Last-Modified`); `*` and a list on one line match nothing;
- `If-Match` and `If-Unmodified-Since` are never read;
- a HEAD answers 200 with the checksum's type and length and the file's headers, whatever
  `Range` it sends;
- the file's headers name it as its file's download does: `X-Artifactory-Filename`
  query-encoded, and the item route's `Content-Disposition` by the flag of the repository that
  holds the file, none where it allows content browsing ([#1578](https://github.com/weaveplatform/artifactweave/issues/1578),
  [#1579](https://github.com/weaveplatform/artifactweave/issues/1579), decision
  [0032](0032-package-format-handlers.md));
- a GET sends the checksum alone, dated the time of the response, and applies `Range`
  whatever `If-Range` says, with a 416 that has no body ([#1436](https://github.com/weaveplatform/artifactweave/issues/1436),
  [#1362](https://github.com/weaveplatform/artifactweave/issues/1362)); a browser's GET of
  a `.sha1` or `.md5` from a repository that allows content browsing is `text/plain` with
  `Content-Security-Policy: sandbox`, by the flag of the repository the request names, as
  `sendBodyResponseForChecksum` reads it (**[S]** 7.161.26).

The file itself answers `If-None-Match` and `If-Modified-Since` as its sidecar does, local,
virtual, redirected or remote, from the cache or the upstream's stream: one `If-None-Match`
line at a time, less a `W/` prefix and its quotes, against its SHA-1 (or its MD5 when asked),
so `*` and a list on one line match nothing and a second line can
(`ArtifactoryRequestBase.isNoneMatch`, **[S]** 7.161.26). A range past its end answers 416
with `Content-Range` alone and no body, as `RequestResponseHelper.sendBodyResponse` does
([#1469](https://github.com/weaveplatform/artifactweave/issues/1469)). A remote file served
from the upstream's stream ignores `If-Match` and `If-Unmodified-Since` as its cached copy
does ([#1468](https://github.com/weaveplatform/artifactweave/issues/1468)).

PUT validates the client value against the
artifact per the repository's `checksumPolicyType`: `client-checksums` rejects a mismatch
and records the client value as `original_*`; `server-generated-checksums` records and
ignores. Mismatches feed the bad-checksum search. A PUT of the right value is how a client
fixes a missing checksum, after which the sidecar answers 200.
Every deploy records the SHA-256 as the client's when the client declared none, so a
`.sha256` file is always served. A checksum deploy records every checksum of the content it
reuses as the client's, as 6.20 trusts them (`UploadServiceUtils.setFileInfoChecksums`).
So does a file the server writes itself, with no other client to send its checksums: a
build-info document, a registry's finished upload, manifest and linked layers, and Maven
metadata. 6.20 trusts the server's checksums on its own writes
(`InternalArtifactoryRequest.isTrustServerChecksums`). An npm publish records the
tarball's `dist.shasum` and the `dist.integrity` hashes it checks as the client's, as 7.x
does since 7.31.10 (**[J]** RTFACT-14280).
Serving and checking `.sha512` files is an artifactweave extension, a deviation registered
by #378. No 7.x page or release note documents SHA-512 for generic or Maven files, and an
open request asks JFrog to add it for generic files
(**[J]** [RTFACT-30948](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-30948)). How
7.x treats an uploaded `.sha512` file is on
[#216](https://github.com/weaveplatform/artifactweave/issues/216).

**Garbage collection.** Items reference blobs; deleting an item moves it to the trash can
and the blob stays referenced until the trash entry is purged. GC runs as a task behind
`POST /api/system/storage/gc` and removes unreferenced blobs, feeding the `storageinfo`
numbers.

**Deployment boundary.** SQLite means one server process. PostgreSQL is supported as a
database, but multi-node availability is not yet qualified. Persistent work/GC leases and
object-store upload sessions already provide part of the foundation; local multipart
staging, in-memory authentication throttling and node coordination still need the P35
HA work. P35 must prove upload failover, job ownership, consistent configuration and
rolling upgrades rather than treating shared storage alone as HA. P34 adds MySQL and
database portability under the same store contracts; neither phase changes the current
supported configuration until implemented. See the
[capability roadmap](../../implementation/capability-roadmap.md).

## Rationale

Matching hostweave keeps the pattern, the contract suite habits and the reviewers shared.
sha256 content addressing with sha512, sha1 and md5 recorded gives every client what it
asks for: the JFrog CLI sends sha1, sha256 and md5 on upload, Maven wants sha1 and md5,
Docker wants sha256, npm's `dist.integrity` is a SHA-512, Gradle uploads `.sha512` files
and Maven Resolver 2 can verify them, and NuGet (P8) uses `.nupkg.sha512`.
An explicit upload-session contract is the only way Docker chunked uploads, S3 multipart
and the CLI's multipart protocol can share one implementation.
The CLI's multipart protocol (#70) stages out-of-order parts locally and appends them to
one such session; see [research 09](../09-jfrog-cli-compatibility.md#multipart-upload).

**Alternatives considered:**
- *sha1-keyed filestore like Artifactory*: sha1 is deprecated for integrity and sha256 is
  what Docker and the CLI check; indexing all three costs one table.
- *SHA-3 as well*: no package client and no Artifactory API asks for it, so it would
  cost CPU on every upload for a digest nothing reads (maintainer decision, 2026-10-16).
  The checksum set is defined in one place (`internal/platform/blob.Hasher` and
  `kernel.Checksums`), so another algorithm can be added when required. A newly identified
  checksum requirement is assigned to its format phase in the capability roadmap; this
  is not a permanent exclusion of algorithms required by the expanded ecosystems.
- *Storing sidecar files as items*: simpler, but then a sidecar can disagree with its
  artifact and `badChecksum` has nothing to compare.
- *MySQL in the initial store phase*: scheduled for P34, including migration and contract
  parity; it is currently unsupported, not excluded.
- *Keeping 4000 characters of a value*: Artifactory 6.20 keeps 4000 on most databases and
  2400 on PostgreSQL (`db.postgres.property.value.max.size`), but 7.x documents 2400, so
  every store keeps 2400 and a value reads back the same whichever database holds it.
- *bun, ent, gorm*: heavier abstractions and harder to test to 95%.

## Artifactory 7.x check

The decision stands against 7.161.32. A checksum deploy reuses stored content only when the
caller can read an existing artifact with that checksum, and answers 404 otherwise, the same
404 as for content the server lacks
([deployartifactbychecksum](https://docs.jfrog.com/artifactory/reference/deployartifactbychecksum.md);
[#379](https://github.com/weaveplatform/artifactweave/issues/379)). Content-addressed storage
makes that check necessary: one blob serves every file with its checksum, so the blob is
reused only through a file the caller may read. The checksum deploy that ends a multipart
upload finds no such file, because the upload indexed the content with no item. The status
poll's `checksumToken`, sent back as `X-Checksum-Deploy-Token` (**[S]** jfrog-client-go
`upload.go`), stands in for it, for the user who made the upload and that content only. How
7.x checks the token is not published (**[I]**). Artifactory 6.20 skips the read check for an
administrator (`ChecksumDeployPermissionValidator.hasReadPermission`), which 7.x does not
document (**[I]**). Here an administrator passes it as a reader of every file, so content
that no file holds, such as a trashed file's, is uploaded again. Replacing a file with its
own content needs deploy alone, as on 7.x: a deploy or checksum deploy that declares the
stored file's SHA-1 or SHA-256 needs no Delete/Overwrite, unless
`enforce.permission.check.on.identical.checksum.deploy=true` turns the check back on
([known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues),
7.26.3, RTDEV-24969); here that is
`deploy.enforce_permission_check_on_identical_checksum_deploy`
([#400](https://github.com/weaveplatform/artifactweave/issues/400)). The setting covers every
deploy that declares checksums, not checksum deploys alone: 7.161.26's
`DbStoringRepoMixin.isFileOverwrite` applies it whenever the request carries a SHA-1 or
SHA-256, which `UploadServiceImpl` takes from a plain upload's `X-Checksum-Sha1` and
`X-Checksum-Sha256` as from a checksum deploy's, and a deploy that declares none over an
existing file always needs Delete/Overwrite
([#2496](https://github.com/weaveplatform/artifactweave/issues/2496)). The setting's
default in that source is off (`ConstantValues.enforcePermissionCheckOnIdenticalChecksumDeploy`),
as here. Content addressing
makes the check cheap and exact: the item service compares the SHA-256 of the content it
stores with the file's, so a declaration that the bytes do not bear out replaces nothing.
Checksum files follow the repository's policy as 7.x serves them
([#399](https://github.com/weaveplatform/artifactweave/issues/399)). Under `client-checksums`
a `.sha1` or `.md5` file serves the client's checksum, and "if a checksum is not provided,
and you do not address the problem by using 'Fix Checksum,' ... Artifactory will return a
404" (**[KB]** [Understanding Artifactory Checksum Policies](https://jfrog.com/help/r/what-are-client-checksum-server-checksum-and-checksum-policy-in-local-repositories/what-are-client-checksum-server-checksum-and-checksum-policy-in-local-repositories),
modified 2026-10-11; **[D]** [local-repositories](https://docs.jfrog.com/artifactory/docs/local-repositories.md)).
Every deploy records the SHA-256 as an original checksum, "even if you did not explicitly
send checksum on file deployment" (**[KB]** the same article), so the `.sha256` file is
always there. Since
[7.161.15](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed)
(RTDEV-80481) a checksum deploy that sends only a SHA-256 no longer reports "Client did not
publish a checksum value"; here a checksum deploy records all the content's checksums. Fix
Checksum is an action of the web UI (**[KB]** the same article), and no REST operation for
it is documented; a PUT of the checksum file fixes a missing checksum here. Six points are
**[I]**:
- the 404 message, which is 6.20's;
- that a `.sha512` file follows the same rule as `.sha1` (DV-073);
- that the original SHA-256 is the declared one when a client declared a different one
  under `server-generated-checksums`;
- that 7.x still records the computed checksums as the originals of the files it writes
  itself, as 6.20 does;
- that 7.x records an npm tarball's `dist.integrity` SHA-512 as well as its SHA-1;
- that an exploded archive's entries have only the SHA-256 as an original.

## Constraints

- Every query is written for two dialects; the contract suite is the guard.
- SQLite supports one server process per local database file. The server
  acquires ownership before opening the database, holds it through shutdown
  and refuses a second process that opens the same file through any path.
  [#2392](https://github.com/weaveplatform/artifactweave/issues/2392)
- S3 multipart requires parts of at least 5 MiB; the s3 backend buffers to that size.
- The items table is the hot path; indexes on `(repo_key, path, name)`, `actual_sha1`,
  `actual_sha256` and the EAV property table are part of the migrations.

## SQLite filesystem paths

`database.dsn` is a filesystem path, with the optional `file:` prefix removed by
configuration; it is not an arbitrary SQLite URI. The platform driver encodes
that path before adding its fixed pragma/transaction query (#1693). Literal URI
delimiters and percent sequences therefore identify the requested file, rather
than another database. Leading path slashes cannot introduce URI authority.
Private `:memory:` databases, ordinary relative/absolute paths and all connection
settings retain their existing contracts; paths are not normalized here.

The [SQLite URI specification](https://www.sqlite.org/uri.html) establishes path
percent-decoding, ignored fragments and authority handling. The original path audit
used the modernc [v1.62.0 connection code](https://gitlab.com/cznic/sqlite/-/blob/v1.62.0/conn.go),
which passes `file:` names through with `SQLITE_OPEN_URI`. Driver and application tests
establish Artifactweave file location and isolation. Native
Windows checks use that runner's filesystem paths; round-trip encoding tests alone
do not establish Windows drive or UNC file-location behavior. OS-invalid names
are excluded from native filesystem cases. No new URI-query configuration is
introduced.

## Verification

- `internal/app/storetest` and `internal/platform/blob/blobtest` contract suites run against
  the in-memory store, SQLite, PostgreSQL (testcontainers) and MinIO (testcontainers) on
  Linux CI and skip cleanly where Docker is absent.
- Upload-session tests resume across simulated process boundaries on both blob backends.
- Ranged download and checksum-sidecar tests in the item handler package.
- Migration up, down, up tests per dialect. `TestAccMigrationsUpDownUp` checks SQLite
  directly. PostgreSQL's `TestAccSchemaGolden` opens the migrated store, rolls all
  module streams back and reapplies them through the test store's `Reset`, then checks
  the rebuilt schema against the golden file.

## References

- [02-artifactory-core-api-inventory](../02-artifactory-core-api-inventory.md), Artifacts
  and Storage section
- [09-jfrog-cli-compatibility](../09-jfrog-cli-compatibility.md), upload and download rows
- `weaveplatform/hostweave@main`, `docs/research/decisions/0006-sql-storage-backends.md`
- <https://pkg.go.dev/modernc.org/sqlite>
- <https://pkg.go.dev/github.com/jackc/pgx/v5/stdlib>
- <https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3>
