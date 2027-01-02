# 0036: Maven, Gradle, Ivy and SBT

Status: Accepted

Checked against: **Artifactory 7.161.32** on 2026-10-17 ([research 27 section 13](../27-maven.md#13-artifactory-7x-check), [#341](https://github.com/weaveplatform/artifactweave/issues/341)); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

## Context

P7 serves Maven local repositories to `mvn` and `jf mvn`, and Gradle, Ivy and SBT
repositories through the same format with their own layouts. Nothing writes
`maven-metadata.xml` today, `calculateMetadata` and `generatePom` answer 501, and the package
index orders the Maven family with `CompareMaven` rather than Artifactory's Mercury order.
[Research 27](../27-maven.md) records what Artifactory 6.20 does, what Maven and the JFrog
CLI send, and what no source confirms. Decision [0032](0032-package-format-handlers.md) gives
formats the hooks this decision uses (`Inspect`, `Admit`, `Resolve`, `Reindexer`, `Derive`
and `Enqueue`), and decision [0033](0033-persistent-work-queue.md) the work queue.

## Decision

**Scope.** The Maven format serves the `maven`, `gradle`, `ivy` and `sbt` package types: the
POM checks, metadata and `calculateMetadata` apply to all four, as Artifactory's Maven group
does without `p2` (research 27 section 1.3). Snapshot renaming, sidecar mapping and
`-SNAPSHOT` download resolution apply only where the repository's layout equals
`maven-2-default` by value, as in Artifactory.

**The package index** (decision [0018](0018-package-index.md)):
- **Package:** `groupId:artifactId` per repository, from the layout's `[org]` or `[orgPath]`
  (with dots) and `[module]`.
- **Version:** the version folder's name: `[baseRev]`, followed by `-[folderItegRev]` when the
  layout has one, such as `1.0-SNAPSHOT`. A unique build is not a version of its own.
- **Files:** every file the layout places in that version: the POM or Ivy descriptor, the
  artifacts and classifiers, and every unique build. Derived `maven-metadata.xml` files are
  not version files.
- **Order:** `model.CompareMercury` for all four types, which `model.ComparatorFor` returns
  instead of `CompareMaven`.
- **Per-version metadata:** what `Inspect` reads from the POM before the write transaction:
  `packaging` and `name`, for plugin metadata.

**Deploys** (`Admit`, inside the upload's transaction):
- **Release and snapshot policy.** `handleReleases` and `handleSnapshots` refuse with 409 and
  Artifactory's message, on deploy and on download (research 27 section 5). Both check it
  between the blacked-out check and the patterns, as 7.161.26's `RealRepoBase.assertValidPath`
  does for a deploy and, through `DbLocalRepo` and `RemoteRepoBase`
  `checkDownloadIsAllowed`, for a download **[S]**: a download path the patterns also refuse
  answers the policy's 409, not their 404 (amended 2026-12-16,
  [#2500](https://github.com/weaveplatform/artifactweave/issues/2500)). A download checks
  the policy in `Resolve`, on the resolved path; when the patterns refuse the path, the
  item download asks `Resolve` again before answering their 404 (`itemkit.policyFirst`),
  for a local repository, a remote and its cache. Through a virtual repository a member
  either refuses is passed over, so the order does not show.
- **Unique snapshots** (amended 2026-10-18, #280). In a local repository, a `-SNAPSHOT` file
  of its folder's version becomes `<baseRev>-<yyyyMMdd.HHmmss>-<buildNumber>` in UTC, on a
  deploy, a checksum deploy and an archive entry alike. The response reports the stored path.
  The build number is assigned at upload from the snapshot folder's unique files, read in the
  upload's own transaction, never from metadata and never by waiting on the queue:
  - with a `build.timestamp` matrix parameter (milliseconds since the epoch), the build that
    already has that timestamp, or else the next number; a value that is not a number is
    ignored;
  - a checksum upload: the newest build of its own file (the sidecars below);
  - otherwise Artifactory's rules (research 27 section 2.2): a main artifact takes the next
    number; a classifier artifact takes the current one; a POM takes the current one unless
    that build already has a POM, as when its main artifact arrived first;
  - "current" is the highest build number of any unique file in the folder (DV-063), and the
    timestamp is that build's, or now for a new build.

  A name that is already unique, a release, metadata and any file the layout does not read
  as a snapshot of its folder's version are stored as sent. Replacing a file at the stored
  path needs Delete there, as at the path sent.
- **Non-unique and deployer.** Non-unique renames a unique build of the folder's version back
  to `-SNAPSHOT`, sidecars included, so each build replaces the last; deployer stores what is
  sent.
- **POM checks.** `Inspect` parses the POM in the encoding its XML declaration names, as
  7.x reads an ISO-8859-1 POM on upload and copy (RTDEV-56287, research 27 section 6); an
  encoding neither the IANA nor the WHATWG names know makes it no POM. `Admit` applies
  Artifactory's rules (research 27 section 6) and refuses with 409 and its message unless
  `suppressPomConsistencyChecks` is set. A copy or move of a POM is checked against the target and refused with 400. A POM
  with `maven-plugin` packaging gets `artifactory.maven.mavenPlugin=true`.
- **Defaults.** `suppressPomConsistencyChecks` defaults to `false` for `maven` and `true` for
  `gradle`, `ivy` and `sbt`, as the Terraform provider and Artifactory's UI do.
  `internal/artifacts/api/repo/defaults.go` sets them so, locally and remotely (#278).

**Uploaded metadata and checksums:**
- **Snapshot level.** Under `unique` and `non-unique`, in a repository with the Maven
  layout, a PUT of `maven-metadata.xml` in a snapshot folder is read and dropped with 202, as
  in Artifactory (`uploadFile` checks it only under `isMavenRepo`). Under `deployer`, or
  another layout, it is stored. Under another layout that folder never gets derived
  metadata, nor does it under `deployer` (below).
- **Artifact level** (the client's `groupId/artifactId/maven-metadata.xml`). The PUT is stored
  with 201 and queues the package's metadata in the same transaction. The run replaces the
  file with derived metadata whenever the package has a version with a POM, so a read always
  returns the server's metadata; with no such version the client's file stays.
- **Deployer** (amended 2026-10-19, #418, and 2027-01-01). In a repository whose
  `snapshotVersionBehavior` is `deployer`, a deploy or a delete of a version's files queues
  the package's metadata, and the run writes its artifact level. JFrog documents "Metadata
  will not be generated when selecting the Deployer option" (`local-repositories`), but
  7.184.0 was captured deriving that level after a deploy, so `latest`, `release` and a
  version range resolve there without a client's own file. A client's file is stored and
  stands until a version next changes: the work still owed for earlier changes runs before
  the file is stored (`format.Settler`). On another member of a federation the file arrives
  inside the stream's transaction, where no work can run, so work that member still owes may
  replace it there. A snapshot folder's metadata is the client's alone:
  7.184.0 writes none after a deploy or a delete. A deploy of a POM, or a delete of a plugin's,
  queues the group's plugin metadata [I], in a run of its own. JFrog's Evgeny Karasik
  states the delete side on [RTFACT-26651](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-26651):
  "If the file is not deleted, but only the other files (jars,etc.), the re-calculation
  should be done properly on our end", and 7.27.3 fixed that recalculation emptying the file
  ([RTFACT-26126](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-26126)). A delete of a
  `maven-metadata.xml` itself touches no version and queues nothing.
- **Metadata checksums.** A checksum PUT for `maven-metadata.xml` answers 200 and is
  ignored; a metadata file's checksums are always the server's, so the client's later
  `.sha1` never fails under `client-checksums`.
- **Sidecars.** `.md5`, `.sha1`, `.sha256` and `.sha512` uploads are checked under
  `checksumPolicyType` (decision 0032, #296) with Artifactory's answers: 409 for a body over
  1024 bytes, 409 "Checksum error for ..." for a mismatch under `client-checksums`, 201
  otherwise, and 404 when the target file does not exist. A 201 names the file the checksum
  was recorded on in `Location`, in every repository, as Artifactory's
  `sendUploadedChecksumResponse` does. Under `unique`, a `-SNAPSHOT` sidecar applies to the
  newest unique build whose name, with `-SNAPSHOT` for its build, is the sidecar's file; with
  none it answers 404 naming the path sent (DV-064).

**Derived work, through the work queue** (as agreed, decisions 0032 and 0033):
- **Kinds.** Three, each keyed by repository:
  - a package's metadata, keyed by `groupId:artifactId`: its artifact-level file, the file
    of each snapshot folder, and its group's plugin metadata;
  - a group's plugin metadata, keyed by `groupId`;
  - a package's `maxUniqueSnapshots` cleanup, keyed by `groupId:artifactId`, which runs on a
    timer rather than as soon as it is due (below).
- **Enqueueing.** The format's hooks call `Env.Enqueue` inside the write's or delete's own
  transaction, so no work is lost and none is queued for a rolled-back write. A deploy,
  delete, copy, move or restore in a package queues its metadata; a POM with
  `maven-plugin` packaging also queues its group's plugin metadata; a build the cleanup
  counts, in a local repository with `maxUniqueSnapshots` above 0, marks the package for its
  cleanup, under every snapshot behaviour.
- **Runs** read the package index, not the folder tree, and write through `Derive`, so they
  do not re-enter the hooks and the files carry server checksums. They remove through
  `Underive`. A derived file records `_system_` as its creator and modifier, which is how a run
  tells it from a client's artifact-level file (#279).
- **Plugin metadata** is rebuilt by every package's metadata run, and written only when it
  changes, so a run for a package with no plugin leaves it as it was. Artifactory has
  recalculated plugin metadata only when the file deployed or deleted is a Maven plugin since
  7.10.1 and 6.23.0 ([RTFACT-20623](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-20623),
  research 27 section 3.2), so the stored result is the same. The legacy 7.10.1 note,
  "calculated for every deploy or delete actions"
  ([legacy notes](https://releases.jfrog.io/artifactory/legacydocs/Artifactory-Self-Managed-Release-Notes-End-of-Life.pdf)),
  is the weaker source. A group's own item, keyed by `groupId`, is queued when a POM marked
  `artifactory.maven.mavenPlugin` is deployed or deleted, or a POM gains or loses the mark, so
  a read of the group's metadata waits for it (#279).
- **Reads.** A GET or HEAD of a `maven-metadata.xml`, or of its sidecar, whose package or
  group has pending work calls `EnsureFresh` first, so a client never reads stale metadata.
  A parked item answers 500 in the error envelope.

**What the metadata says.** Artifactory's rules (research 27 sections 3.3 to 3.6), with two
departures:
- **Snapshot level,** for each snapshot folder with a POM: `groupId`, `artifactId`,
  `lastUpdated`, `snapshot` and `snapshotVersions` as Artifactory writes them under each
  behaviour. `<version>` is the folder's base version, such as `1.0-beta-SNAPSHOT`, where
  Artifactory writes the part before the first hyphen.
- **Artifact level,** for each package with a version that holds a POM: `versions` in Mercury
  order, `latest` and `version` the highest of them, `release` the highest release, and
  `lastUpdated`. Metadata is removed when no POM is left (#279). Captured on JFrog 7.184.0:
  with `2.0-SNAPSHOT`, `2.0-alpha` and `2.0-rc1` stored, `latest` and `release` are both
  `2.0-rc1`, as the Mercury order gives here.
- **Plugin level,** for each group with a plugin POM: one `plugin` per artifactId, with
  `prefix` from the artifactId and `name` from the POM of its highest version, where
  Artifactory takes whichever POM its search returns first. It is removed only when the group
  has no plugin left; Artifactory also removes it whenever that folder is recalculated, until
  its queued plugin calculation writes it back.

**`maxUniqueSnapshots`** (amended 2026-10-19, #283). As in 7.x, a deploy marks the package
and a periodic job deletes the builds over the limit ([KB], research 27 section 7):
- **The mark** is the package's item in the persistent work queue, written in the deploy's
  transaction, so it survives a restart. Further deploys coalesce into it.
- **The job** runs on each node every `maven.snapshot_cleanup_interval`, five minutes by
  default as in 7.x, and takes every marked package then due (`work.Queue.HandleEvery`);
  the queue's leases keep two nodes from running one package at once. A package marked
  again while its cleanup runs waits for the next tick.
- **The rule** is Artifactory's: the files the cleanup counts are grouped by base revision
  and file revision into builds, each dated by its earliest file; per classifier, while more
  builds hold a file of it than the limit, the oldest build's files of that classifier are
  deleted. Builds of one moment go in build-number order.
- **The limit** is read when the job runs, so a limit set back to 0 since the deploy deletes
  nothing (RTDEV-93991). It is never below two: "Artifactory requires that you store a
  minimum of 2 unique snapshots" ([KB]), so a limit of 1 keeps two builds.
- **The deletes** go through the item service in one transaction, into the trash can when it
  is on, recorded as `_system_`'s, so the index and the metadata queue see them. The folders
  they empty are pruned.

**Version tokens** (`Resolve`, GET and HEAD, #281; checked against Artifactory 7.161.32):
`[RELEASE]`, `[INTEGRATION]` and `-SNAPSHOT` resolve in local repositories and remote
repositories' caches, and in a virtual repository through its members, the repositories
JFrog's Retrieve Artifact documents (research 27 section 8). A candidate has the path's
coordinates and matches the request's matrix parameters, and resolution reads the files,
never `maven-metadata.xml`.
- **Under the Maven layout,** a `-SNAPSHOT` name resolves to its folder's newest unique build
  and `[RELEASE]` to the highest release in the Mercury order, with Artifactory 6.20's rules,
  which 7.x documents no differently. `[INTEGRATION]` is left as it is.
- **Under any other layout,** `[RELEASE]` and `[INTEGRATION]` resolve to the alphabetically
  last release, or integration revision of the path's base revision, as the 7.x
  documentation says. Artifactory 6.20's code ordered them by the Mercury order and by
  creation date; 7.x wins (research README), and #216 asks which a live 7.x does.
- **Under a layout without both `[folderItegRev]` and `[fileItegRev]`,** such as
  `maven-1-default` or `sbt-default`, the tokens resolve nothing and the path is looked up
  as it is: "Both [folderItegRev] and [fileItegRev] have to be defined in the repository
  layout" (Retrieve Artifact, research 27 section 8).
- **A token names the newest file whatever the patterns say** (amended 2027-01-01, replacing
  #1251's rule). Captured on JFrog 7.184.0: `[RELEASE]` whose newest release is excluded
  answers 404 with the pattern refusal naming that release, and never an older one. `Resolve`
  asks the patterns of the path it resolved, since the route asked them of the token's path;
  a release the caller may not read is left to the read check, so its name is not told.
  `[INTEGRATION]` follows the same rule [I]. A `-SNAPSHOT` name still resolves only among
  the files the patterns accept; a capture of that case is missing.
- **A remote repository's `maven-metadata.xml` that its own blackout or patterns refuse
  counts as absent** when it would resolve a path against the upstream (#1251). A
  non-unique snapshot name or a token is fetched as asked, and the file's own check decides.
  6.20's `RemoteLatestMavenVersionResolver` takes any answer but 200 as no metadata
  (`tryDownloadingMavenMetadata`); #216 asks what 7.x does. The metadata itself stays
  refused. Metadata the upstream lacks still answers 404 for a token without that fetch,
  where 6.20 asks the upstream: the download policy does not decide that difference.

**`calculateMetadata`** (`POST /api/maven/calculateMetadata/{repoKey}/{folderPath}`, amended
2026-10-19, #282):
- 404 "Could not find path '...'" for a missing path or repository; 404 "Unable to find local
  repository '...'." for a repository that is not local; 400 "Repository '...' is not a
  maven repository." for a type outside the four.
- **Permission:** Deploy on the folder, without Read too, as captured on JFrog 7.184.0
  (research 27 section 9; amended 2027-01-02, [#2878](https://github.com/weaveplatform/artifactweave/issues/2878)).
  Every other action together is not enough.
- **Behaviour:** in one transaction, brings the package index of the files under the folder
  back in line with the item tree, as a reindex would, then queues the metadata of every
  package with files there and of the package and group each `maven-metadata.xml` there
  describes, or of the folder's own files and metadata alone with `noneRecursive=true`. It
  answers 200 with an empty body once the work is queued, as Artifactory does.

**`generatePom`** (`POST /api/maven/generatePom/{repoKey}/{jarFilePath}`, amended
2026-10-19, #282):
- The same 404 and 400 answers; 404 "Could not find path '...'" when the jar is missing, and
  400 for a folder or a file the layout reads no coordinates from, or a POM **[I]**.
- **Permission:** Read on the jar, whose content the POM may come from, and Deploy on the
  POM's path, which is what writing the POM by hand would take **[I]**.
- **Behaviour:** the POM goes at the descriptor path of the jar's main artifact in the
  repository's layout: its classifier is dropped, and a unique build keeps its build. Under a
  layout whose descriptor is no POM, such as `gradle-default`'s Ivy file, it goes at the
  jar's own path with the extension `pom`. An existing POM is left as it is, with 200.
  Otherwise the content is the jar's `META-INF/maven/<groupId>/<artifactId>/pom.xml` for the
  jar's own coordinates, or, without one, a default POM: `modelVersion` 4.0.0, the
  coordinates from the path, `packaging` from the jar's extension, and the description
  "Artifactory auto generated POM". It is written through the item service, so the POM
  checks (409 for a mismatch), the index and the metadata queue apply. 200 with an empty
  body.

**Gradle, Ivy and SBT for M2.** They are covered by layout tests (#277): coordinates, the
index, the policy checks and metadata through their layouts. No Ivy or SBT client runs in
acceptance, and Gradle's run does not gate M2 (decision
[0015](0015-testing-and-acceptance.md)).

## Rationale

- **Build numbers from the folder's files.** Artifactory reads the current build number from
  the snapshot folder's metadata, the newest unique POM's, which is why it must recalculate
  that metadata synchronously on every unique upload. Reading the folder's files in the
  upload's own transaction lets every metadata level go through the queue, and the highest
  build any file has is never reused: Artifactory's number repeats build 1 in a folder with no
  POM, and sends a classifier deployed before its build's POM to the previous build (DV-063).
- **The sidecar that matches no build** answers 404 for the path the client sent. Artifactory
  names a path built from build 0 and the current time in milliseconds, which the client
  never sent and cannot find (DV-064).
- **The queue and rebuild on read.** Recalculating inside the write transaction contends on
  PostgreSQL and blocks SQLite's single writer (decision 0033). Artifactory calculates
  artifact-level metadata after the commit and serves whatever is stored meanwhile. Rebuilding
  on read keeps the write path just as short and never serves metadata that lags a completed
  deploy (DV-054).
- **Mercury order** is the order Artifactory's metadata, its `[RELEASE]` resolution and the
  P5 version searches already use, so the index, the metadata and the searches agree.
  Maven defines `latest` and `release` as the last added; Artifactory's highest-version rule
  is kept because clients compare against Artifactory.
- **The client's artifact-level metadata** is stored rather than refused because `mvn deploy`
  fails on a refused upload, and Artifactory stores it. Recomputing over it means a read
  never depends on which of the client and the queue wrote last.
- **The snapshot `<version>`.** Maven defines it as the base version ending in `-SNAPSHOT`;
  Artifactory's truncation at the first hyphen is wrong for qualified versions. Maven
  resolves snapshots from `<snapshot>` and `<snapshotVersions>`, so the change affects only
  tools that read `<version>` (DV-050).
- **Plugin metadata** is not wiped, even briefly, by recalculating its group folder;
  Artifactory's own source questions that removal (DV-051).
- **`calculateMetadata` needs what JFrog 7.184.0 asks for:** Deploy on the folder. It derives
  the metadata again from the stored files, as the deploy that the caller may make does
  anyway. In 6.20 any authenticated user could recalculate any folder, and JFrog's REST
  reference has named Manage, Delete/Overwrite, Deploy/Cache, Annotate and Read since 4.8,
  which 7.184.0 does not ask for.
- **`generatePom`** picks the embedded POM for the jar's own coordinates, where 6.20's helper
  takes the first `pom.xml` it meets: a shaded jar carries its dependencies' POMs too.
- **`maxUniqueSnapshots`** kept its pending folders in memory in Artifactory 6.20, so a
  restart forgot them until the next deploy to that folder. The queue persists the marks, and
  its coalescing replaces the 60-second quiet period (DV-053). The timer is 7.x's, so a
  client sees builds go when it would on Artifactory. A limit of 1 keeps two builds rather
  than being refused, since no source says 7.x refuses it, and refusing would fail a
  configuration that 7.x may accept.
- **POM reading.** The check reads only the coordinates it compares, where Artifactory's
  strict Maven reader also refuses elements outside the POM model; a POM a newer model or a
  tool extends is still a POM to every client (DV-060).
- **`suppressPomConsistencyChecks` per type.** The Terraform provider and Artifactory's UI
  both default Gradle, Ivy and SBT to suppressed and Maven to checked, so a repository
  created either way matches. What a REST create without the field gets on 7.x is on #216.

## Artifactory 7.x check

The decision stands against 7.161.32. The 7.x documentation and release notes add four points
([research 27 section 13](../27-maven.md#13-artifactory-7x-check)):
- **POM parsing** accepts a POM that starts with an empty line, holds UTF-8 non-breaking
  spaces or declares ISO-8859-1 (7.125.4, SaaS 7.110.5). A failed check answers 409 ([#278](https://github.com/weaveplatform/artifactweave/issues/278)).
- **Version tokens** resolve on 7.x in remote caches and virtual repositories as well as local
  ones, and a path cannot mix `[RELEASE]` with `[INTEGRATION]`. P7 resolves in local
  repositories ([#281](https://github.com/weaveplatform/artifactweave/issues/281)); P9 and P10 extend it.
- **`calculateMetadata`** answers 403 on 7.x to a caller without the permission it needs, as
  it does here.
- **`maxUniqueSnapshots` of 0** turns the cleanup off (SaaS 7.164.0).

The audit against KB, Jira and client sources ([#378](https://github.com/weaveplatform/artifactweave/issues/378)) adds the following:
- **Plugin metadata** is calculated only for plugin files since 7.10.1 ([J] RTFACT-20623);
  the derived-work rule above stores the same result.
- An ISO-8859-1 POM is accepted on upload and on copy ([D] SaaS 7.110.5, RTDEV-56287), and
  the POM checks above read a POM in its declared encoding.
- Version tokens resolve only under a layout that defines both `[folderItegRev]` and
  `[fileItegRev]` ([D] retrieveartifact), as the version tokens above do.
- Under `deployer`, a delete of other files recalculates the metadata ([J] RTFACT-26651,
  JFrog's staff; RTFACT-26126, fixed in 7.27.3), as the deployer rule above does.
- **Checksum files** follow the policy: under `client-checksums` a GET of a sidecar the
  client never sent answers 404 ([D] local-repositories), and `mvn deploy` sends a `.sha1`
  and a `.md5` after each file. `maven-metadata.xml`'s sidecars serve the computed checksums
  under either policy, as 6.20's `LocalRepoChecksumPolicy` does ([S]; research 27 section 4,
  [#399](https://github.com/weaveplatform/artifactweave/issues/399)).
- **Layout of a new repository.** A create without `repoLayoutRef` gets `sbt-default` for sbt
  ([D] sbt-repositories), `ivy-default` for Ivy **[I]** and `maven-2-default` for Maven, Gradle
  and every other type ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- `maxUniqueSnapshots` keeps at least two builds and is applied every five minutes ([KB],
  research 27 section 7), as the rule above does
  ([#283](https://github.com/weaveplatform/artifactweave/issues/283)).
- `calculateMetadata` needed Manage, Delete/Overwrite, Deploy/Cache, Annotate and Read in
  JFrog's REST reference from 4.8 ([D], an Internet Archive copy, research 27 section 9,
  [#282](https://github.com/weaveplatform/artifactweave/issues/282)). The capture of 7.184.0
  overrides it in the permission above.

## P9 shared retrieval contract

Remote implementation follows the [shared retrieval contract](../../implementation/remote-retrieval-contract.md)
(#613): metadata-only zap, cache aliases with no upstream traffic, bounded synchronous
refresh, typed source errors and transient no-store responses. Retain raw upstream
metadata independently of local indexes, rewrite only the client representation and
preserve signed bytes. Its adapter/field matrix assigns this format's P9 tickets and
P10/later handoffs. #625 implements native remote Maven-family retrieval, raw metadata,
layout translation, admission/checksum policies, durable bounded companions and cached
snapshot retention. See the [remote operations guide](../../operations/maven-remote-repositories.md)
for current behavior, native Maven proof and the per-workflow Gradle/Ivy/SBT client gaps.
The local behavior in this ADR is unchanged.

## Constraints

- The points in research 27 section 11 are unconfirmed until the live comparison (P19,
  #216). The snapshot `<version>`, the client's artifact-level PUT, the metadata upload
  statuses, a `maxUniqueSnapshots` limit of 1, `generatePom` and the `calculateMetadata`
  permission are the ones that would change this decision.
- The deploy rules (#278) were checked against Artifactory 7.161.32: the current local
  repository docs and the 7.x release notes confirm the policy on deploys, the POM check's
  409 and the checksum policy's 409, and change none of them. The download side of the
  policy, the messages, the metadata and checksum upload answers and the strict POM reader
  come from 6.20 only and are on #216.
- Without the 60-second quiet period, a job that falls while a build is being deployed counts
  the files of it already stored; the floor of two keeps the build before it.
- Remote retrieval is implemented by #625; P10 MVN-02 adds cross-member Maven snapshot/token resolution below (decision [0008](0008-virtual-repositories.md)).

## Owned follow-up

P28 owns required native Gradle, Ivy and SBT qualification. The JFrog Maven
extractor 2.44.1, which `jf` 2.131.0 downloads, starts on Maven 3.10, so `jf mvn`
runs there (#523). Current Maven 3.10/3.9 native and JFrog Maven 3.10 results remain
valid; informational Gradle or REST layout tests do not establish the other client
exits. P9/P10 supply remote/virtual semantics, and
P41 broadens the client/platform matrix.

The [capability roadmap](../../implementation/capability-roadmap.md) records the
phase boundaries under decision [0042](0042-capability-scope-and-supersession.md).
These assignments describe planned work, not current runtime support.

## Verification

- P9 `maven_remote.feature` resolves release, parent/transitive and both snapshot forms
  on native Maven 3.10 from a cold remote, then from a fresh client cache while the
  upstream is offline. Runtime tests cover raw metadata/index separation, policies,
  layout/permission denials, durable companion restart/revocation and cached retention.

- Index, deploy-rule and metadata tests in `internal/artifacts/ecosystem/maven` against
  the `formattest` contract on every store (#276, #278, #279), with golden XML for each
  level.
- Snapshot naming with Maven's and the JFrog extractor's upload orders: two snapshot deploys
  give `buildNumber` 2 and correct `snapshotVersions` (#280).
- Token resolution tables and download scenarios (#281); `calculateMetadata` and
  `generatePom` status and permission rows (#282); `maxUniqueSnapshots` with a limit of 2
  (#283).
- Layout tables from real Gradle, Ivy and SBT publication paths (#277).
- `mvn deploy` and resolution, snapshots included, in acceptance (#270, #284), on Maven
  3.10 and 3.9. `jf mvn` runs on Maven 3.10 with the JFrog extractor 2.44.1, the first
  that starts there ([#523](https://github.com/weaveplatform/artifactweave/issues/523)).

## References

- [27-maven](../27-maven.md), [24-package-format-handlers](../24-package-format-handlers.md),
  [03-repository-configuration-model](../03-repository-configuration-model.md)
- [0018-package-index](0018-package-index.md), [0032-package-format-handlers](0032-package-format-handlers.md),
  [0033-persistent-work-queue](0033-persistent-work-queue.md)
- Artifactory OSS 6.20, `knottnhupfer/artifactory-oss` at `b99e5649bcad`
- Maven repository metadata model,
  <https://maven.apache.org/ref/3-LATEST/maven-repository-metadata/repository-metadata.html>
- [Deviations register](../../implementation/deviations.md): DV-050, DV-051, DV-053, DV-054,
  DV-060, DV-063, DV-064

## P10 virtual POM cleanup (MVN-03)

A Maven, Gradle, Ivy, sbt or generic virtual runs `maven.CleanPOM` after the
serving member's read permission and download policy. The virtual's
`pomRepositoryReferencesCleanupPolicy` controls cleanup; generic uses
`discard_active_reference`. `nothing` preserves the member's representation.
Top-level repositories and plugin repositories are removed; the default also
removes them from profiles whose `activeByDefault` text is case-insensitively
`true` without trimming. `discard_any_reference` covers every profile. An
unchanged or unparsable POM keeps its exact input bytes.

**[S]** Artifactory OSS 7.161.26 `PomInterceptor.onBeforeReturn`,
`PomTransformer.transform`, `XmlUtils.outputString` and
`ArtifactoryVirtualDownloadStrategy.getInfoInternal` establish this path and the
stored-copy behavior. JDOM2's [raw format](https://hunterhacker.github.io/jdom/jdom2/apidocs/org/jdom2/output/Format.html)
and [2.0.6 output processor](https://github.com/hunterhacker/jdom/blob/JDOM-2.0.6/core/src/java/org/jdom2/output/support/AbstractXMLOutputProcessor.java)
establish UTF-8 declaration, CRLF text line separators, double-quoted attributes,
` />` empty elements, entity escaping and retained comments/CDATA. The fixtures
in `ecosystem/maven/testdata/pom-cleanup` were generated with JDOM 2.0.6 and are
compared byte for byte. **[I]** The precise JDOM dependency version bundled with
7.161.26 was not established; 2.0.6 is the ticket's specified fallback for #216.

Changed POMs are durable virtual-owned copies at the original path, with transform
time for Created/Last-Modified and checksums and length of the actual UTF-8 bytes.
The new `virtual.CopyStore` keeps metadata in `virtual_copies` and content in the
existing blob store. Shared store logic owns one blob reference per copy,
atomically releases replacements/deletions, and rolls back failed writes.
Copies are reused while their local member's file is unchanged and not newer;
remote members are inspected again under their own cache and upstream rules.
Policy, member identity and source digest also fence reuse. Member bytes stay
unchanged. HEAD, ranges, conditionals and sidecars describe the resulting copy;
remote authority and usage hooks survive the transformation.

**[I], #216/P19:** stored copies are hidden from storage listings and searches;
the storage API continues to resolve members. A sidecar requested before its POM
transforms the owner first, so its checksum matches the POM a later read receives.
The local unchanged-POM parse optimization (12 hours / 100,000 entries in 7.x)
is omitted; it changes no response. Native Maven qualification remains MVN-04.

The same router probes ran against main `dcd46bf91` and this implementation,
using controlled members and no live Artifactory instance:

| Probe | Main | MVN-03 |
|---|---|---|
| Default Maven policy | All references kept | Top-level and active-default removed; optional profile kept |
| `discard_any_reference` | All references kept | All profile references removed |
| `nothing` | Original bytes/checksums | Same original bytes/checksums |
| Generic virtual | All references kept | Default cleanup |
| npm virtual / JAR | Original bytes | Same original bytes |
| Sidecar first / checksum headers | Match member bytes | Match cleaned bytes |
| Changed POM Last-Modified | Member time (2020-01-01 fixture) | Transform time, stable on repeated local reads |

Unit fixtures, real-router tests, SQLite/PostgreSQL store contracts, restart and
fault rollback checks cover these changes. A remote POM with consistency checks
suppressed exercises unparsable pass-through without changing the member's own
validation rules.

## P10 merged virtual metadata (MVN-01)

A request through any virtual repository for `maven-metadata.xml` (or its
SHA1, MD5 or SHA256 sidecar) now walks the flattened members in package order.
Remote members are read once through their source policy, including its metadata
cache and offline rules. Origin restrictions retain cache-only reads. Snapshot
metadata skips members with `handleSnapshots=false`. A successful priority member
limits the merge to the priority group. Permission refusals fall through; with
no successful document the first refusal determines the virtual 401/403/hidden
404. Other missing metadata answers `Maven metadata not found for '<path>'.`.
Malformed documents are logged with the member key and skipped. `.index/` and
direct local/remote item responses retain their existing paths.

The pure merger keeps the first document's coordinates and `modelVersion`,
unions versions and plugin prefixes (first plugin wins), applies non-older
`lastUpdated`, then sorts versions in Mercury order and derives latest/release.
One member is still parsed and serialized, without sorting its versions.
Snapshot build number wins independently of document modification time.
SnapshotVersions are retained only on snapshot metadata for an M3-capable client
while `maven.metadata_version3_enabled` is enabled (default true). A later member
can replace an existing classifier/extension pair with a higher build; it does
not append new pairs to a nonempty list. An empty list adopts the later list.
The member documents remain unchanged. There is no merged Maven cache.

**[S]** Artifactory OSS 7.161.26 `MavenMetadataInterceptor`,
`MergeableMavenMetadata`, `BuildNumberSnapshotComparator`,
`MavenModelUtils` and `RequestResponseHelper.clientSupportsM3SnapshotVersions`
establish the walk, merge, raw-ampersand tolerance and legacy-client gate.
The [Maven 3.9.0 metadata model](https://github.com/apache/maven/blob/maven-3.9.0/maven-repository-metadata/src/main/mdo/metadata.mdo)
establishes the fallback base merge of versions, plugin prefixes and timestamps.
The precise bundled dependency version could not be established from the OSS
parent POM; 3.9.0 is the ticket's 3.9.x fallback **[I], #216/P19**.

**[I], #216/P19:** the explicit interceptor rules and ticket's intended behavior
control snapshot merging: a higher build remains authoritative even when its
lastUpdated is older, and new classifier/extension pairs are not appended to a
nonempty list. This avoids the conflicting incidental snapshotVersions union in
the fallback Maven model. Raw ampersands are escaped without double-escaping
valid XML references. The existing bounded metadata writer supplies the virtual
serialization, retaining its established field order; exact bundled writer bytes
remain an inference. Go's sorter cannot throw Java's comparator-contract
exception; a contradictory sorted order falls back to lexical order.

Metadata errors retain their phase (#1686). A genuine item/configuration lookup
or member-source authority failure already marked `kernel.ErrStore` or
`format.ErrStorageFault` aborts through the router's sanitized 500 handling,
even if another member supplied metadata. True missing items and source/policy
pass-overs remain unchanged. The marker is attached at those lookup/authority
boundaries, rather than inferred from every error returned by the content reader.
A remote cached-content open has a narrow `ContentOpenError` origin marker;
its ordinary direct-source error text, cause and HTTP classification stay the
same. Only this interceptor excludes that content origin from lookup tagging.
[#1692](https://github.com/weaveplatform/artifactweave/issues/1692) preserves
an existing trusted `kernel.ErrStore` through shared source sanitization, so a
source-identity/cache-entry statement failure reaches this lookup boundary intact.
It does not reconstruct a lost store cause from an arbitrary gateway response;
the interceptor's independent content-phase exclusion remains in force.

Content acquisition and reads deliberately retain their tolerant merge behavior:
a failed member contributes nothing, allowing a partial merge from healthy
members or the normal no-usable-member answer, including any retained denial.
This includes a content reader's typed storage cause. The verified 7.161.26
`MavenMetadataInterceptor` catches content `IOException`/`StorageException` and
closes the handle; its initial resource lookup is outside that catch. A real
deleted-blob fixture is retained as an unchanged Artifactweave control, because
the external vendor missing-binary exception hierarchy is unavailable. Current
7.173.21 public documentation supplies no newer content-error rule. **[I], #216:**
exact modern status, layout-config details, sidecars and authority behavior remain
qualified in [the source audit](../virtual-metadata-faults-source-audit.md). No
trial/live Artifactory capture was used.

Merged GET, HEAD and sidecars use the serialized bytes' length, checksum headers,
bare SHA1 ETag and maximum member Last-Modified. Conditional delivery and remote
authority/use hooks go through the existing item stream helper. Native Maven
qualification and cross-member snapshot/token resolution remain MVN-04/MVN-02.

The same controlled route probe ran on main `7a200365c` and MVN-01, without a
live Artifactory instance:

| Probe | Main | MVN-01 |
|---|---|---|
| Maven virtual, two locals plus remote | Only first member's 1.0 | Merged 1.0, 2.0, 3.0 |
| Generic virtual, same members | Only first member's 1.0 | Merged 1.0, 2.0, 3.0 |

`TestAccMavenVirtualMetadataMergeAndSidecars` fails on main and passes here;
its passing continuation verifies HEAD, conditional GET, checksum headers and
all three merged sidecars. Additional unit and route checks cover timestamps,
plugins, snapshot gates, malformed members, priority, indexer bypass, exact
misses, permission fall-through and hidden denials.


## P10 cross-member snapshot and token selection (MVN-02)

The item lookup asks the requested format for a `VirtualSelection` before choosing
a member result. Maven, Gradle, Ivy and sbt share Maven's policy. Ordinary paths
retain the existing first-hit walk; the storage API still reads paths as given.
The engine owns permission/pattern checks, member resolution, first-denial memory,
remote retrieval and stream lifetimes. Maven owns the comparison and trace reasons.
Unused transient bodies close immediately, including on later lookup/comparison
errors; only delivery records a download.

The original virtual layout decides the rule, exactly as 7.161.26's
`ArtifactoryVirtualDownloadStrategy.getInfoFromSearchableRepositories` (157–193):
`integration || (!valid && (MavenSnapshot || INTEGRATION))` selects snapshots;
otherwise a `[RELEASE]` path selects the release rule. A valid non-integration
module keeps first-hit behavior even if its path contains `[INTEGRATION]`.
`RepoBase.getItemModuleInfo` uses ordinary module parsing, without the version-token
parser used by each member's resolver. Thus the no-match fallback matters for mixed
layouts; it must not be replaced by a blanket token or `-SNAPSHOT` check.

Snapshot selection skips members that do not handle snapshots and bypasses standalone
remote cache steps. The remote's own policy
chooses its cached, refreshed or transient result. Originated requests retain their R7 restriction: no upstream steps. Standalone
remote caches remain excluded by the snapshot rule, leaving only local candidates. A unique exact snapshot ends the walk;
otherwise the first candidate, the first exact match over a non-exact candidate,
or a strictly later last-modified time becomes the winner. A newer non-exact
candidate can replace an exact candidate. Ties retain the current winner.

Release selection skips release-disabled members when the original module info is
valid, then chooses the first candidate, the first exact match, or a higher
`baseRev`/`fileItegRev` under the existing Mercury comparator. Both rules stop at
the first non-priority member once a priority member supplied the winner. Per-member
`Resolve`, source policy, headers, checksums and filename contracts remain in force.
A trace records the actual walk and comparison decisions.

No candidate returns the first member's denial (including hidden/anonymous forms),
or a snapshot 404 `Artifact not found: <path>` and the existing release 404
`Could not find resource`, each with the requested virtual path suffix.
**[I], #216/P19:** the source's cached-miss date suffix has no corresponding resource
in the shared negative cache and is omitted. In 7.161.26's snapshot loop, `latestRes`
is assigned only a found resource, so the later non-found suffix condition is also
unreachable in that implementation. No trial/live Artifactory capture was used.

Primary evidence is the verified official
[7.161.26 OSS source archive](https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz),
SHA-256 `b867422f3137c542b402c38a2ca2584396ef431b691ca70f038ff5cc3768802c`:
`ArtifactoryVirtualDownloadStrategy` (274–422), `RepoBase` (132–167),
`ModuleInfoUtils` (76–94), and the existing `LocalLatestVersionResolver.compareLatest`.

The same router probe on main `dbd75b7f7` and MVN-02 produces:

| Request over two members | Main | MVN-02 |
|---|---|---|
| `[RELEASE]`, first 1.0 / second 2.0 | 200, first 1.0 | 200, second 2.0 |
| Non-unique snapshot, second modified later | 200, first build | 200, second build |
| Unique snapshot held only in second | 200, second build | Same 200 and bytes |
| `[INTEGRATION]`, original layout does not match | 200, first build | 200, second/later-modified build |
| Missing snapshot | 404, `Could not find resource` | 404, `Artifact not found: <path>` |
| Missing release token | 404, `Could not find resource` | Same 404 and reason |
| Plain release held in both | 200, first member | Same 200 and bytes |

Unit and controlled-upstream server tests cover numeric Mercury ordering, exact vs
newer choices, ties, priority boundaries, member release/snapshot policies, mixed
virtual/member layouts, denials, both remote storage modes, remote metadata,
origin restrictions, GET/HEAD/checksums, trace decisions and losing-stream cleanup.
MVN-06 adds independent root-to-member read translation to these selections;
MVN-04 supplies native Maven/Gradle qualification.

### P10 MVN-04 native evidence

Virtual recipes now publish through a configured deployment target as well as
resolve across local and remote members. Pinned Maven and Maven 3.9 consumers use
fresh artifact caches and strict checksums for local release/snapshot deployment,
a remote-only dependency, merged version-range metadata, the newer cross-member
snapshot and POM repository-reference cleanup. Native Ivy, direct Gradle and sbt
publish through the virtual, verify the concrete target and resolve back from
fresh dependency caches. JFrog Maven/Gradle configuration and build publication
are exercised with virtual targets where their pinned integrations accept them;
the existing Gradle integration remains its separately recorded informational
lane. Research 27 records source rationale and intended client controls.


## P10 virtual item-read layout translation (MVN-06)

Item downloads now use `layout.TranslateRead`, independently rebuilding the original
virtual path for nested pattern checks and each real member. The root's patterns see
the original; real-member authorization, policy and source identity see each actual
attempt. Standard and latest-release walks retry the original path after any
unfound translated result, including policy/Read/property refusals and expiry.
Each attempt independently checks its policy and Read; only the final attempt
contributes that member's denial and forbidden trace. Virtual member policy remains
before Read, the documented exception to DV-057; direct reads retain Read-first. Snapshots and the Maven metadata item interceptor do not retry.
Selection still uses the original virtual mode and each authorized member result;
a translated unique snapshot remains exact in that member's query namespace.

`item.Service.ReadSession` shares one lazy layout snapshot, including errors, across
translation, selection and resolution. A descriptor change during a request cannot
split those decisions; a later request reads the new definition. Ordinary services,
writes and lossless copy/move operations retain their existing lifetime and rules.
Native protocol and storage walks do not opt into conversion. The filename of a raw
member response follows that member's request, as a direct read does, including
transient remote descriptors; existing virtual POM cleanup semantics remain.

Primary source details and explicit **[I]** choices for the closed Layouts addon,
native protocol handlers and filename headers are in
[research 27](../27-maven.md#p10-mvn-06-virtual-item-read-layout-translation-2026-11-18)
and recorded on #216. Vendor helper tables, request snapshot/replacement tests,
SQLite/PostgreSQL server cases and the pinned Maven-to-Gradle native scenario
qualify this rule. The pre-existing cross-kind metadata storage-fault classification
is separately tracked in [#1686](https://github.com/weaveplatform/artifactweave/issues/1686).
