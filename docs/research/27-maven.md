# Maven, Gradle, Ivy and SBT

Research baseline: **2026-10-16**.

Checked against: **Artifactory 7.161.32** (self-managed; SaaS 7.174.0) on 2026-10-17, by [#341](https://github.com/weaveplatform/artifactweave/issues/341); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)); [section 13](#13-artifactory-7x-check) records the check.

Phase P7 serves Maven local repositories, and Gradle, Ivy and SBT repositories through the
same handler with their own layouts. [Research 03](03-repository-configuration-model.md)
holds the repository fields and the layout patterns, and
[research 04](04-package-protocols.md#maven-gradle-ivy-and-sbt) sketched the protocol. This
report collects what Artifactory does where those leave a point open: when and how it
writes `maven-metadata.xml`, how it names snapshots, which uploads it checks or discards, and
what its two Maven REST operations do. Decision [0036](decisions/0036-maven.md) records the
choices; decision [0032](decisions/0032-package-format-handlers.md) sets the hooks they use.

**Roadmap ownership (2026-10-21).** P28 owns the remaining native Gradle, Ivy and SBT
qualification; P41 expands the client/platform matrix. P9 remote Maven resolution is
implemented; virtual metadata remains P10. See
decision [0036](decisions/0036-maven.md#owned-follow-up); a missing client proof does
not itself establish a server defect or supersession.

Each claim is labelled:

| Label | Means |
|---|---|
| **[D]** | documented at the cited place, read on 2026-10-16 |
| **[S]** | seen in source code at the cited commit |
| **[KB]** | stated in the cited JFrog KB article, read on 2026-10-18 |
| **[J]** | recorded in JFrog's public Jira, in the cited issue, read on 2026-10-18 |
| **[I]** | inferred from the documented facts; not stated by any source |

Sources:
- **Artifactory OSS 6.20.0**, as mirrored at `github.com/knottnhupfer/artifactory-oss`
  `b99e5649bcad` (the mirror research 22 and 24 use). Paths below are relative to its root;
  the classes are:
  - upload: `backend/core/src/main/java/org/artifactory/engine/UploadServiceImpl.java` and
    `backend/core/src/main/java/org/artifactory/util/UploadServiceUtils.java`;
  - metadata: `backend/core/src/main/java/org/artifactory/maven/` (`MavenMetadataCalculator`,
    `MavenPluginsMetadataCalculator`, `MavenMetadataServiceImpl`, `MavenMetaDataInfo`,
    `versioning/MavenVersionComparator`, `snapshot/BuildNumberSnapshotComparator`) and
    `base/api/src/main/java/org/artifactory/api/maven/MavenMetadataService.java`;
  - interceptors: `backend/core/src/main/java/org/artifactory/repo/interceptor/`
    (`MavenMetadataCalculationInterceptor`, `MavenPomInterceptor`,
    `IntegrationCleanerInterceptor`);
  - snapshots: `backend/core/src/main/java/org/artifactory/repo/snapshot/`
    (`SnapshotVersionAdapterBase`, `UniqueSnapshotVersionAdapter`,
    `NonUniqueSnapshotVersionAdapter`, `DeployerSnapshotVersionAdapter`,
    `SnapshotVersionsRetriever`, `LatestVersionResolver`, `LocalLatestVersionResolver`) and
    `backend/core/src/main/java/org/artifactory/repo/cleanup/IntegrationCleanupServiceImpl.java`;
  - policy: `backend/core/src/main/java/org/artifactory/repo/RealRepoBase.java`,
    `base/api/src/main/java/org/artifactory/api/repo/exception/SnapshotPolicyException.java`,
    `base/common/src/main/java/org/artifactory/maven/PomTargetPathValidator.java` and
    `storage/common/src/main/java/org/artifactory/io/checksum/policy/LocalRepoChecksumPolicy.java`;
  - naming, layouts and models: `base/config/src/main/java/org/artifactory/mime/MavenNaming.java`,
    `base/config/src/main/java/org/artifactory/mime/NamingUtils.java`,
    `base/config/src/main/java/org/artifactory/util/RepoLayoutUtils.java`,
    `base/common/src/main/java/org/artifactory/maven/MavenModelUtils.java` and
    `base/common/src/main/java/org/artifactory/maven/MavenPomBuilder.java`;
  - configuration: `base/config/src/main/java/org/artifactory/common/ConstantValues.java`,
    `base/config/src/main/java/org/artifactory/descriptor/repo/` (`RepoType`,
    `RepoBaseDescriptor`, `LocalRepoDescriptor`, `RealRepoDescriptor`),
    `base/common/src/main/java/org/artifactory/repo/config/RepoConfigDefaultValues.java` and
    `base/common/src/main/java/org/artifactory/repo/LocalRepositoryConfigurationImpl.java`;
  - REST: `web/rest/src/main/java/org/artifactory/rest/resource/maven/MavenResource.java`.
- **JFrog's documentation** under `https://docs.jfrog.com/artifactory/docs/` (read with `.md`
  appended): `local-repositories` (the Maven settings), `maven-repositories` and
  `repository-layouts`; and the cached definitions
  `.specoracle/artifactory-package-type-specific-apis/{calculatemavenmetadata,generatemavenpomfile}.json`.
- **The JFrog Terraform provider** `jfrog/terraform-provider-artifactory` at `990e8dfdb64e`:
  `pkg/artifactory/resource/repository/local/java.go`,
  `pkg/artifactory/provider/framework.go` and
  `pkg/artifactory/resource/repository/{repository,default_repo_layout_map}.go`.
- **The JFrog CLI and its Maven extractor:** jfrog-cli-core `b47892ded3a0` (the commit
  `jf` 2.126.0 pins; `common/build/buildinfoproperties.go`, `common/build/buildutils.go`) and
  `github.com/jfrog/build-info` `4f0d5407279e`
  (`build-info-extractor-maven3/.../BuildInfoRecorder.java`,
  `build-info-extractor/.../clientConfiguration/ClientProperties.java`).
- **Maven's documentation:** the repository metadata model
  (`https://maven.apache.org/ref/3-LATEST/maven-repository-metadata/repository-metadata.html`,
  Maven 3.10.0) and Maven Resolver's configuration
  (`https://maven.apache.org/resolver/configuration.html`).
- **Gradle's documentation:** the 6.0 release notes
  (`https://docs.gradle.org/6.0/release-notes.html`).

Artifactory 6.20 is the last open-source release. Where 7.x may differ, and where no source
shows the behaviour, the claim is **[I]** and is on the live-comparison list for P19
([#216](https://github.com/weaveplatform/artifactweave/issues/216)). Section 13 checks the claims against
the 7.x documentation and release notes; an **[S]** claim it does not confirm is unconfirmed
for 7.x and stays on that list.

## 1. Layouts and coordinates

### 1.1 Layouts

- **[D]** A layout is five values: `artifactPathPattern`, `distinctiveDescriptorPathPattern`,
  `descriptorPathPattern`, `folderIntegrationRevisionRegExp` and
  `fileIntegrationRevisionRegExp` (`repository-layouts`). Research 03 lists the Maven 2
  patterns ([research 03](03-repository-configuration-model.md#other-enumerations)).
- **[S]** The built-in layouts (`RepoLayoutUtils`):

  | Layout | Artifact pattern | Descriptor | Integration revisions (folder, file) |
  |---|---|---|---|
  | `maven-2-default` | `[orgPath]/[module]/[baseRev](-[folderItegRev])/[module]-[baseRev](-[fileItegRev])(-[classifier]).[ext]` | same with `.pom` | `SNAPSHOT`; `SNAPSHOT\|(?:(?:[0-9]{8}.[0-9]{6})-(?:[0-9]+))` |
  | `ivy-default` | `[org]/[module]/[baseRev](-[folderItegRev])/[type]s/[module](-[classifier])-[baseRev](-[fileItegRev]).[ext]` | `.../[type]s/ivy-[baseRev](-[fileItegRev]).xml` | `\d{14}`; `\d{14}` |
  | `gradle-default` | `[org]/[module]/[baseRev](-[folderItegRev])/[module]-[baseRev](-[fileItegRev])(-[classifier]).[ext]` | `[org]/[module]/ivy-[baseRev](-[fileItegRev]).xml` | `\d{14}`; `\d{14}` |
  | `maven-1-default` | `[org]/[type]s/[module]-[baseRev](-[fileItegRev])(-[classifier]).[ext]` | `.pom` | `.+`; `.+` |

  `sbt-default` is not defined in that class but in the default descriptor
  (`artifactory.config.xml:172-179`), which #277 checked artifactweave's copy against
  ([research 03](03-repository-configuration-model.md#bundled-definitions)).
- **[I]** 7.x adds `sbt-ivy-default`, which the two newest exported 7.x descriptors define
  as `[orgPath]/[module]/[baseRev](-[folderItegRev])/[module]-[baseRev](-[fileItegRev])(-[classifier]).[ext]`
  with the Ivy descriptor `ivy-[baseRev](-[fileItegRev])(-[classifier]).xml` in the revision
  folder ([research 03](03-repository-configuration-model.md#exported-7x-descriptors));
  `pkg/layout` bundles it so.
- **[S]** The Terraform provider gives each type a default `repoLayoutRef`: `maven-2-default`
  for Maven and Gradle, `ivy-default` for Ivy and `sbt-default` for SBT
  (`default_repo_layout_map.go`).
- **[D]** JFrog's Create Repository reference gives `repoLayoutRef` as "Default
  `maven-2-default` where applicable"
  ([createrepository](https://docs.jfrog.com/artifactory/reference/createrepository.md)), and
  its sbt page says `sbt-default` "is automatically applied when creating a repository without
  specifying a layout" ([sbt-repositories](https://docs.jfrog.com/artifactory/docs/sbt-repositories.md),
  updated 2026-01-05). Research 24's fact 2.13 records artifactweave's own default and is no
  source for Artifactory's.

### 1.2 Tokens

- **[S]** The token names are `org`, `orgPath`, `module`, `baseRev`, `folderItegRev`,
  `fileItegRev`, `classifier`, `ext`, `type` and `RELEASE` (`RepoLayoutUtils.TOKENS`).
  `[orgPath]` has a filter that turns the dots of the organisation into slashes
  (`TOKEN_FILTERS`); a custom token is written `[name<regex>]`; a parenthesised part is
  optional.
- **[D]** `[folderItegRev]` and `[fileItegRev]` match the layout's two integration-revision
  expressions; a path that matches either is an integration (snapshot) version
  (`repository-layouts`).

### 1.3 Which repositories are "Maven"

Artifactory uses two different tests:
- **[S] The Maven group:** `RepoType.isMavenGroup()` is true for `maven`, `gradle`, `ivy`,
  `sbt` and `p2`. It gates metadata calculation, POM checks and `calculateMetadata`
  (`MavenMetadataCalculationInterceptor`, `MavenPomInterceptor`, `MavenResource`).
  Metadata calculation also runs on a repository of any other type whose layout is
  `maven-2-default` (`MavenMetadataServiceImpl.calculateMavenMetadata`).
- **[S] The Maven layout:** `RepoBaseDescriptor.isMavenRepoLayout()` compares the
  repository's layout with `maven-2-default` by value (`RepoLayoutUtils.isDefaultM2`). Only
  then does the upload rewrite snapshot names and sidecar paths
  (`UploadServiceUtils.isMavenRepo`), and only then does a download of a `-SNAPSHOT` name
  resolve to a unique build (`LatestVersionResolver`).

Force Authentication uses neither: 7.161.26's `OssForceAuthenticationFilter` tests the
virtual repository's own type, so only a `maven` virtual repository's
`forceMavenAuthentication` asks a client for credentials, and JFrog's virtual repository
settings say the field "is relevant for Maven virtual repositories only" (**[D]**
[virtual-repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories#additional-settings-for-mavengradleivysbt-virtual-repositories)).
With it on, every request without credentials under `/artifactory/<key>/`, whatever its
method or query, answers 401 "Unauthorized" with the Basic challenge before the request
reaches the repository ([research 03](03-repository-configuration-model.md#per-ecosystem-summary)
has the sources; [#1435](https://github.com/weaveplatform/artifactweave/issues/1435)). That a
Gradle, Ivy or SBT virtual repository stores the flag with no effect is inferred (section 11).

### 1.4 Coordinates and version order

- **[S]** In a version-container folder, the version of each child is the name of the folder
  that holds its POM (`MavenMetaDataInfo.getVersion`).
- **[S]** Versions in `maven-metadata.xml`, and the `[RELEASE]` and `-SNAPSHOT` download
  resolution, are ordered by `MavenVersionComparator`, which wraps versions-maven-plugin's
  `mercury` comparator (`VersionComparators.getVersionComparator("mercury")`).
  `mvn.metadataVersionsComparatorFqn` and `mvn.metadataSnapshotComparatorFqn` can replace the
  version and snapshot comparators (`ConstantValues`).
- **[S]** artifactweave has the Mercury order as `model.CompareMercury`
  (`internal/artifacts/core/model/version.go`) and uses it for the P5 version searches, but `model.ComparatorFor` gives the Maven family
  `CompareMaven`, Maven's `ComparableVersion` (research 24, fact 2.9).

## 2. Snapshots

### 2.1 The three behaviours

- **[D]** `snapshotVersionBehavior` is `unique` ("a unique, time-based version number"),
  `non-unique` ("the default self-overriding naming pattern:
  `artifactID-version-SNAPSHOT.type`") or `deployer` ("the format sent by the deployer as
  is"). "Metadata will not be generated when selecting the Deployer option." Maven 3 dropped
  non-unique snapshots (`local-repositories`).
- **[S]** The behaviour picks an adapter (`SnapshotVersionAdapterBase.getByType`). An adapter
  never touches metadata paths, files whose module info is not an integration version, or
  paths that are not valid in the layout (`isApplicableOn`), and the upload applies it only
  under the Maven layout (1.3). The deployer adapter is never applicable.

### 2.2 Unique names

- **[S]** A unique name replaces `SNAPSHOT` in the file name with `<timestamp>-<buildNumber>`,
  where the timestamp is `yyyyMMdd.HHmmss` in UTC (`MavenModelUtils.UNIQUE_SNAPSHOT_FORMATTER`)
  and the whole name matches `^((.+)-(.+))-(([0-9]{8}.[0-9]{6})-([0-9]+))[\.-].+$`
  (`MavenNaming`). A name that is already unique is kept as sent.
- **[S] The build number** (`UniqueSnapshotVersionAdapter.adjustUsingServerData`) starts from
  the `buildNumber` in the snapshot folder's own `maven-metadata.xml`, or 0 without one:
  - a main artifact takes the next number;
  - a classifier artifact, or a POM's checksum, takes the current one, "always deployed after
    the pom (which triggers the maven-metadata.xml calculation)";
  - a POM takes the current number when no file has the next one yet and no POM has the
    current one, which covers a main artifact deployed before its POM;
  - the timestamp is the one already used by a file of that build, or now.

  Because the number is read from the metadata file, Artifactory recalculates snapshot-level
  metadata synchronously when a unique file or a snapshot POM arrives (3.2).
- **[S] `build.timestamp`.** When the upload carries a `build.timestamp` matrix parameter
  (milliseconds since the epoch), that time names the build: a file with the same timestamp
  supplies its build number, otherwise the next number is taken
  (`UploadServiceUtils.adjustMavenSnapshotPath`, `adjustUsingClientTimestamp`). A value that
  is not a number is logged and ignored (`MavenSnapshotVersionAdapterContext.setTimestamp`).
- **[S] Sidecars.** A `-SNAPSHOT` checksum upload is mapped to the newest unique file of the
  folder, by build number, whose non-unique form matches the sidecar's target
  (`adjustChecksum`). With no match it builds a name that cannot exist, so the upload fails
  with 404 (section 4).

### 2.3 Non-unique and deployer

- **[S]** Non-unique renames a unique name back to `-SNAPSHOT` when its base version matches
  the folder (`NonUniqueSnapshotVersionAdapter`), so every build overwrites the last.
- **[S]** Deployer stores what is sent (`DeployerSnapshotVersionAdapter`) and skips the
  metadata calculation for snapshot files (`MavenMetadataCalculationInterceptor`).

### 2.4 What the clients send

- **[D] Maven 3** deploys unique snapshots only (`local-repositories`). Maven Resolver
  generates and uploads SHA-1 and MD5 sidecars by default
  (`aether.checksums.algorithms`, default `SHA-1,MD5`) and also supports SHA-256 and SHA-512
  (Resolver configuration).
- **[I] Maven 3's deploy order** is: the artifact, the POM and attached artifacts with their
  sidecars, then the snapshot-level and artifact-level `maven-metadata.xml` with their
  sidecars, each computed by the client from metadata it downloaded first.
- **[S] The JFrog Maven extractor** (`jf mvn`) deploys the module's artifacts and POM itself,
  at `-SNAPSHOT` paths from `Artifact.getVersion()`, and no `maven-metadata.xml`
  (`BuildInfoRecorder.addDeployableArtifact`, `getDeploymentPath`). It adds the publisher's
  matrix parameters (`deploy.` prefix, `ClientProperties.PROP_DEPLOY_PARAM_PROP_PREFIX`);
  the CLI maps its `build.timestamp` to `deploy.build.timestamp`
  (`buildinfoproperties.go`), and `jf rt u` with a build name sends
  `build.name=...;build.number=...;build.timestamp=<ms>` (`buildutils.go`
  `CreateBuildProperties`). So one `jf mvn` build's files share one unique timestamp.
- **[D] Gradle** 6.0 and later upload SHA-256 and SHA-512 files beside MD5 and SHA-1 with
  `maven-publish` and `ivy-publish` (6.0 release notes).

## 3. maven-metadata.xml

### 3.1 What Maven defines

- **[D]** A `maven-metadata.xml` describes a directory that is a `groupId` (plugins), a
  `groupId/artifactId` (versions) or a `groupId/artifactId/version` (a snapshot)
  (repository metadata model). In particular:
  - `version`: "The base version (ie. ending in -SNAPSHOT)" of a snapshot directory;
  - `latest`: "the last version added to the directory ... including both releases and
    snapshots"; `release`: the same "for the releases only";
  - `lastUpdated`: UTC `yyyyMMddHHmmss`; a snapshot's `timestamp`: UTC `yyyyMMdd.HHmmss`;
  - `snapshotVersions`: "only the most recent SNAPSHOT for each unique extension/classifier
    combination", with `classifier`, `extension`, `value` and `updated`;
  - `plugins`: `name`, `prefix` and `artifactId` for each plugin in a group.

### 3.2 When Artifactory recalculates

- **Captured on JFrog 7.184.0** (2027-01-01) **under `deployer`:** a deploy of releases and a
  snapshot, and a later delete, both write the artifact-level `maven-metadata.xml`
  (`latest` the snapshot, `release` the highest release). The snapshot folder's own is never
  written: it answers 404 after the deploy, after the delete of a release and after the
  delete of a snapshot's file. A client's own artifact-level file replaces the server's until
  the next change. So 2.1's "Metadata will not be generated" holds for the snapshot level only.
- **[S] After a file is created** in a local repository of the Maven group, or one with the
  Maven layout, whose path is a valid Maven artifact path, unless it is a snapshot under
  `deployer` (`MavenMetadataCalculationInterceptor.afterCreate`):
  - a unique snapshot file, or a POM in a snapshot folder, recalculates the parent folder
    **synchronously**, because "unique snapshots require instant metadata calculation since
    it is used to calculate future snapshots";
  - any POM queues the grandparent (`groupId/artifactId`) **asynchronously**.
- **[S] After a delete,** the parent is queued, and for a POM the grandparent too, unless
  `mvn.metadata.calculation.skip.delete.event` is set (`afterDelete`). Unlike `afterCreate`,
  it does not skip `deployer` repositories.
- **[J] 7.x under `deployer`** recalculates after a delete of other files: JFrog's Evgeny
  Karasik on [RTFACT-26651](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-26651)
  (open, affects 7.27.10): "in case of Deployer strategy, we do expect this file not to be
  deleted). If the file is not deleted, but only the other files (jars,etc.), the
  re-calculation should be done properly on our end." [7.27.3](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-26126)
  fixed that recalculation: "the maven-metadata.xml of this repository was emptied, when
  deleting a snapshot from the Maven local repository if the Maven snapshot version was set
  to deployer" (RTFACT-26126, expecting "metadata related to other snapshots in that
  repository" to remain). 6.20's snapshot level under `deployer` has `buildNumber` 1 with
  no unique POM and an empty `snapshot` with one (3.3), which may be what emptied it.
- **[S] The queue.** `calculateMavenMetadataAsync` and `calculateMavenPluginsMetadataAsync`
  are `@Async(delayUntilAfterCommit = true, workQueue = true)`: they run after the commit, on
  work queues of 8 and 2 workers (`mvn.metadata.calculation.workers`,
  `mvn.metadata.plugin.calculation.workers`). Every calculation, synchronous or not, then
  queues the plugin metadata of the whole repository (`MavenMetadataServiceImpl`).
- **[J] 7.x** calculates plugin metadata only when the file deployed or deleted is a Maven
  plugin, since 7.10.1 and 6.23.0
  ([RTFACT-20623](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-20623): "Today we
  calculate the plugins metadata on every deploy/delete, we need to do so only if the file
  deployed/deleted is a maven plugin file"). The legacy 7.10.1 note, "Maven plugin metadata is
  now calculated for every deploy or delete actions"
  ([legacy notes](https://releases.jfrog.io/artifactory/legacydocs/Artifactory-Self-Managed-Release-Notes-End-of-Life.pdf)),
  reads the other way; the Jira issue fixed in that release is the more precise source.
- **[S] Calculations** are not recursive unless asked; `calculateMetadata` asks by default
  (section 9).

### 3.3 Snapshot level

For a folder whose path is a snapshot version and that holds at least one POM
(`createSnapshotsMetadata`):
- **[S]** `groupId`, `artifactId` and `modelVersion` from the first POM's path.
- **[S]** `version` is `substringBefore(version, "-") + "-SNAPSHOT"`: the part of the
  version before its first hyphen. `1.0-SNAPSHOT` gives `1.0-SNAPSHOT`, but
  `1.0-beta-SNAPSHOT` gives `1.0-SNAPSHOT`, which is not the folder's base version (3.1).
- **[S]** `lastUpdated` is the time of the calculation.
- **[S]** `snapshot`: under `non-unique`, or `deployer` with no unique POM, `buildNumber` 1
  and no timestamp. Under `unique`, the `buildNumber` and `timestamp` of the newest unique
  POM by build number (`BuildNumberSnapshotComparator`).
- **[S]** `snapshotVersions`, under `unique` and with `mvn.metadata.version3.enabled` (default
  true): one entry per (extension, classifier) for the newest unique file of that pair, with
  `value` `<baseRev>-<timestamp>-<buildNumber>` and `updated` the timestamp without its dot.

### 3.4 Artifact level

For a folder with POMs exactly two levels below it, found by an AQL query on depth
(`getSubFoldersContainingPoms`, `createVersionsMetadata`):
- **[S]** `versions`: the distinct version folders, in the version order of 1.4.
- **[S]** `latest`: the last of them, snapshot or release; `version` is set to the same
  value.
- **[S]** `release`: the last version that is not a snapshot.
- **[S]** `lastUpdated`: the time of the calculation.

Maven defines `latest` and `release` as the last version *added* (3.1); Artifactory takes the
highest in version order, whatever the upload order.

- **[D] 7.x** rewrites the artifact level, `<latest>` included, on each deployment: [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed)
  ([SaaS 7.123.0](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71230-saas), RTDEV-59252) fixed `<latest>` not being updated "upon deployment".

### 3.5 Plugin level

- **[S]** A POM with `<packaging>maven-plugin</packaging>` gets the property
  `artifactory.maven.mavenPlugin=true` when it is stored (`MavenPomInterceptor`,
  `PropertiesService.MAVEN_PLUGIN_PROPERTY_NAME`).
- **[S]** The plugin calculation searches the repository for that property, groups the POMs
  by their great-grandparent folder (the `groupId`), and writes one `plugin` per artifactId:
  `artifactId` from the POM, `prefix` from `PluginDescriptor.getGoalPrefixFromArtifactId`,
  and `name` from the POM, or `Unnamed - <id>`. It saves only when the set of plugins
  changed (`MavenPluginsMetadataCalculator`). It does not read the goal prefix from the
  plugin's `plugin.xml`.

### 3.6 Removal

- **[S]** A calculated folder that qualifies for neither level loses its
  `maven-metadata.xml` (`removeMetadataIfExist`). Two consequences:
  - a group folder's plugin metadata is removed by a calculation of that folder, as the
    source's own comment notes ("this will also remove plugins metadata"), until the plugin
    calculation that every calculation queues (3.2) writes it again;
  - metadata that has `snapshotVersions` is kept outside a snapshot folder, for a Maven 2
    client bug (RTFACT-6242).

### 3.7 Metadata the client uploads

- **[S] Snapshot level.** Under `unique` and `non-unique`, a PUT of `maven-metadata.xml` in a
  snapshot folder is read and dropped with 202 Accepted, "use the metadata calculated after
  the pom is deployed" (`UploadServiceImpl.uploadFile`, `consumeContentAndRespondAccepted`).
  Under `deployer` it is stored.
- **[S] Artifact level.** A PUT of `groupId/artifactId/maven-metadata.xml` is not snapshot
  metadata, so it is stored as an ordinary file (`uploadFile`).
- **[I]** It triggers no calculation, since its path is not a Maven artifact path (3.2).
  The asynchronous calculation that the POM queued runs after its commit, so whether
  the stored file is the client's or Artifactory's depends on which lands last; the next
  POM, delete or `calculateMetadata` replaces the client's copy.
- **[S] Metadata checksums.** A checksum PUT for `maven-metadata.xml` is read and answered
  200 with no body, "we maintain our self-calculated checksums for metadata"
  (`validateAndUploadChecksum`). A metadata file's checksum is always the actual one,
  whatever the policy (`LocalRepoChecksumPolicy.getChecksum`).

## 4. Checksums

- **[D] The policies** (`local-repositories`): under "Verify against client checksums" (the
  default, `client-checksums`) a missing client checksum answers 404 to a client asking for
  it, and one that conflicts with the server's answers 409 "until a valid checksum is
  deployed"; under "Trust server generated checksums" client checksums are not verified.
- **[S] Checksum uploads** (`UploadServiceImpl.validateAndUploadChecksum`,
  `validatePathAndUploadChecksum`):
  - a body over 1024 bytes answers 409 "Suspicious checksum file, content length of ...
    bytes is bigger than allowed.";
  - under the Maven layout the target path is adapted as for its artifact (2.2);
  - the value is recorded as the target's client checksum; a match answers 201 with a
    `Location` of the target file;
  - a mismatch answers 409 "Checksum error for '<path>': received '<value>' but actual is
    '<actual>'" under `client-checksums`, and 201 under `server-generated-checksums`;
  - a missing target answers 404 "Target file to set checksum on doesn't exist: ..."; a
    folder answers 409.
- **[S]** Checksum headers sent with the file (`X-Checksum-Sha1`, `-Sha256`, `-Md5`) are
  recorded as client checksums; a mismatch fails the upload only under `client-checksums`
  (`UploadServiceUtils.setFileInfoChecksums`, `LocalRepoChecksumPolicy.verify`).
- **[D] Checksum downloads.** Under `client-checksums` a GET of `<file>.sha1` or `.md5`
  serves the client's checksum, and answers 404 while the client has sent none
  (`local-repositories`; [KB] [Understanding Artifactory Checksum Policies](https://jfrog.com/help/r/what-are-client-checksum-server-checksum-and-checksum-policy-in-local-repositories/what-are-client-checksum-server-checksum-and-checksum-policy-in-local-repositories),
  modified 2026-10-11). `mvn deploy` sends a `.sha1` and a `.md5` after each file, so its
  files have both. The SHA-256 is recorded as the client's on every deploy, "even if you did
  not explicitly send checksum on file deployment" ([KB] the same article), so `.sha256` is
  always served. **[S]** Under `server-generated-checksums`, and for `maven-metadata.xml`
  under either policy, the computed checksum is served (`LocalRepoChecksumPolicy.getChecksum`).
  artifactweave serves sidecars this way, `.sha512` included
  ([#399](https://github.com/weaveplatform/artifactweave/issues/399)).
- **[S]** 6.20 knows SHA-1, MD5 and SHA-256 only (`ChecksumType`); a `.sha512` upload is an
  ordinary file there. No 7.x page or release note documents SHA-512 for Maven files, and
  **[J]** [RTFACT-30948](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-30948) is an open
  request to add it for generic files. artifactweave stores SHA-512 for all content and checks
  `.sha512` uploads like the others (#296, decision 0032), as its own extension (a deviation
  registered by #378).

## 5. Release and snapshot policy

- **[D]** `handleReleases` and `handleSnapshots` allow deploying releases and snapshots
  (`local-repositories`); both default to true (research 03).
- **[S]** `RealRepoBase.handlesReleaseSnapshot` decides by the layout's module info: a path
  is a snapshot when it is an integration version or contains `[INTEGRATION]`. Metadata,
  checksum and system paths, and paths that are not valid in the layout, are exempt.
- **[S]** A refusal is `SnapshotPolicyException`, 409 "The repository '<key>' rejected the
  resolution of an artifact '<path>' due to conflict in the snapshot release handling
  policy." `assertValidPath` applies it to deploys and downloads alike; include and exclude
  patterns answer 404 on download and 409 on deploy.
- **[S]** 7.161.26 confirms the order for downloads: `DbLocalRepo.checkDownloadIsAllowed` and
  `RemoteRepoBase` call `assertValidPath` with `downloadRequest` set, which checks the
  blackout, then this policy, then the patterns, so a download path both refuse answers 409
  (#2500, decision 0036).

## 6. POM consistency checks

- **[D]** Artifactory checks that a POM's `groupId:artifactId:version` matches its deployed
  path and rejects a mismatch unless "Suppress POM Consistency" is set
  (`local-repositories`); the Terraform provider's description names the status, 409
  Conflict (`java.go`, `suppress_pom_consistency_checks`).
- **[S] The check** (`PomTargetPathValidator.validate`), for a POM stored in a repository of
  the Maven group (`MavenPomInterceptor.afterCreate`):
  - `groupId` and `version` may come from `<parent>`; a POM with no `groupId` is not checked;
  - a missing version is refused: "The Pom version of '<path>' does not exists...";
  - the expected prefix is `groupId/as/dirs/artifactId/version`, or
    `groupId/as/dirs/artifactId/` when the path is a snapshot but the POM's version is not a
    `-SNAPSHOT` version; it is compared case-insensitively, and a prefix containing `${` is
    not checked;
  - an unparseable POM is refused: "Failed to read POM for '<path>': ...";
  - with suppression on, each failure is logged and the POM is kept.
- **[S] Copy and move** into a Maven-group repository run the same check on a POM, unless the
  target suppresses it, and answer 400 "Failed to validate target path of pom: ..."
  (`isCopyOrMoveAllowed`).
- **[S] Defaults differ by surface:**

  | Surface | `suppressPomConsistencyChecks` |
  |---|---|
  | 6.20 descriptor (`RealRepoDescriptor`) | `true` |
  | 6.20 UI defaults (`RepoConfigDefaultValues`) | `true`, and `false` for Maven (`DEFAULT_SUPPRESS_POM_CHECKS_MAVEN`) |
  | 6.20 REST model (`LocalRepositoryConfigurationImpl`) | `false` |
  | Terraform provider | `false` for `maven`; `true` for `gradle`, `ivy` and `sbt` (`framework.go`, `PackageTypesLikeGradle` with `NewJavaLocalRepositoryResource(packageType, true)`) |

  At the research baseline artifactweave set `false` for every type (`pkg/repo/defaults.go`,
  `localDefaults` and `remoteDefaults`); #278 sets the provider's per-type defaults.
- **[D] 7.x parsing.** A POM that starts with an empty line or holds UTF-8 non-breaking
  spaces is accepted: refusing it with 409 was a bug fixed in [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed) (RTDEV-62985,
  [SaaS 7.124.1](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71241-saas)). An ISO-8859-1 POM is accepted on upload and copy ([SaaS 7.110.5](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71105-saas),
  RTDEV-56287), so the parser honours the XML declaration's encoding.
- **[D] 7.x status.** That bug report shows a POM the check cannot read answered with 409,
  which settles section 11 item 7.
- **[D] 7.x logging.** [7.146.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed) logs a POM path mismatch as a warning instead of an
  error, "while still reporting incorrect POM metadata"; the deployment is still refused
  ([local-repositories](https://docs.jfrog.com/artifactory/docs/local-repositories.md)).

## 7. maxUniqueSnapshots

- **[D]** The maximum number of unique snapshots of an artifact to keep; when it is
  exceeded the oldest are removed. 0, the default, keeps all (`local-repositories`).
- **[S] Trigger.** After any file is created in a local repository with a limit above 0,
  whose module info is a valid integration version, its folder is noted with the time
  (`IntegrationCleanerInterceptor`). The notes are kept in memory.
- **[S] Schedule.** A job every 300 s (`integrationCleanup.intervalSecs`) cleans each noted
  folder that has been quiet for 60 s (`integrationCleanup.quietPeriodSecs`)
  (`IntegrationCleanupServiceImpl`).
- **[S] What it removes.** For the folder's `org`, `module` and `baseRev`, the integration
  files are grouped by their file integration revision (one unique build), each group dated
  by its earliest-created file, and then split by classifier. While a classifier has more
  builds than the limit, its oldest build's files are undeployed, and their folders pruned
  (`conditionalCleanup`, `performCleanup`, `SnapshotVersionsRetriever`). Non-unique
  `-SNAPSHOT` files are not candidates under the Maven layout, whose folder and file
  revision expressions differ.
- **[S]** The cleanup applies to any layout, not only Maven's, and nothing in 6.20's code
  sets a floor: a limit of 1 keeps one build there.
- **[KB] 7.x floor and schedule.** "Artifactory requires that you store a minimum of 2 unique
  snapshots". Each deploy of a snapshot checks the limit and marks the builds over it for
  deletion, and "every 5 minutes, Artifactory runs a background process" that deletes them,
  oldest first ([KB] [how the max unique snapshots parameter works](https://jfrog.com/help/r/artifactory-how-does-the-max-unique-snapshots-parameter-work-in-artifactory/how-does-this-feature-work),
  modified 2025-05-15). The article does not say what a limit of 1 does, or whether 6.20's
  60 s quiet period remains **[I]**. It names Maven, NuGet, Gradle, Ivy, SBT and Docker (as
  "Max Unique Tags").
- **artifactweave** (decision 0036, [#283](https://github.com/weaveplatform/artifactweave/issues/283)):
  in a Maven, Gradle, Ivy or SBT repository, a deploy marks the package in the persistent work
  queue, in the deploy's transaction, and a job every `maven.snapshot_cleanup_interval` (five
  minutes by default) on each node runs the marked packages with 6.20's rule above. It reads
  the limit when it runs, keeps at least two builds, and keeps no quiet period. Whether a limit of 1 answers 400 on 7.x, rather than
  keeping two, is on #216.
- **[D] 7.x.** A blank limit keeps every build ([local-repositories](https://docs.jfrog.com/artifactory/docs/local-repositories.md)). Setting it back to
  0 turns the cleanup off: [SaaS 7.164.0](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71640-saas) (RTDEV-93991) fixed a reset to 0 that deleted
  "queued snapshots" instead, which also shows that 7.x queues the cleanup.
- **[D] 7.x.** [7.90.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7905-self-managed) synchronises `deploymentDate` across federation members because it
  matters to the Max Unique Snapshots policy; whether 7.x orders builds by deployment date
  rather than by creation is **[I]**.
- **[D] 7.x.** A known issue (RTDEV-45622, from 7.35.4, [known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues)) records that the
  limit can be set on npm repositories and deletes artifacts there: the cleanup is not
  confined to the Maven group, as in 6.20.

## 8. Version tokens

- **Captured on JFrog 7.184.0** (2027-01-01): with `2.0` excluded by the local repository's
  `excludesPattern`, a GET of `[RELEASE]` answers 404 "Rejected artifact download request:
  The repository '<repo>' rejected the artifact '<repo>:<path of 2.0>' due to its
  include/exclude pattern settings." It does not step down to `1.0`, and
  `maven-metadata.xml` still lists both.
- **[S]** Download paths are rewritten before resolution, in local repositories, unless
  `request.disableVersionTokens` is set (`LatestVersionResolver.getDynamicVersionContext`,
  `LocalLatestVersionResolver`):
  - **`[RELEASE]`** resolves to the highest release with the path's `org`, `module`,
    `classifier` and `ext`, in the Mercury order, among files whose properties match the
    request's matrix parameters; with `request.searchLatestReleaseByDateCreated` it is the
    newest by creation date instead.
  - **`[INTEGRATION]`** resolves to the newest integration file by creation date with the same
    `org`, `module`, `classifier`, `ext` and `baseRev` (`areModuleInfosTheSame`). Under the
    Maven layout it is not processed: only `-SNAPSHOT` names and `[RELEASE]` are.
  - **A `-SNAPSHOT` name** under the Maven layout resolves to the newest unique file in its
    folder by `<baseRev>-<fileItegRev>` in Mercury order, or by last modified under
    `deployer`. Under `non-unique` it is served as it is.
  - When several candidates have the same version, the one whose path contains the
    translated request path wins; otherwise the first.
- **[D]** JFrog's current Retrieve Artifact reference
  (https://docs.jfrog.com/artifactory/reference/retrieveartifact, read 2026-10-17 for
  Artifactory 7.161.32) says: `SNAPSHOT` and `[RELEASE]` give "the latest Maven integration
  or release artifact"; for other layouts `[INTEGRATION]` and `[RELEASE]` give the latest
  "based on alphabetical sorting"; "Only local, cache and virtual repositories will be used";
  `artifactory.request.searchLatestReleaseByDateCreated=true` orders by created date; both
  `[folderItegRev]` and `[fileItegRev]` must be in the layout; the two tokens "cannot be mixed
  together"; and properties take part in resolution. It gives no order for Maven.
- **[D]** The self-managed release notes from 7.84 to 7.161.32 change none of this. The one
  item on it, RTDEV-47968 (7.90.13 and 7.98.7), fixes a 404 when retrieving the latest
  artifact after an upgrade to 7.90.9. Notes before 7.84 are only in JFrog's legacy PDF
  archive and were not read.
- **[I]** The alphabetical order for other layouts is older than 6.20, whose code used the
  Mercury order and creation dates instead; artifactweave follows the 7.x documentation
  (decision 0036), and #216 asks which a live 7.x does.
- **[J]** Older Jira contradicts the rule that both integration revisions must be in the
  layout: on [RTFACT-17515](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-17515)
  (fixed in 6.12.0) JFrog's assignee resolved `{generic_repo}/org/pkg/[RELEASE]/pkg-[RELEASE].tgz`
  to 2.0.0 under `[orgPath]/[module]/[baseRev]/[module]-[baseRev].[ext]`, which has neither.
  The 7.x page is the newer and first source, so artifactweave follows it; #216 asks which a
  live 7.x does.
- **[D]** The same page says latest version resolution needs Artifactory Pro.

## 9. calculateMetadata and generatePom

- **[D] calculateMetadata:** `POST /api/maven/calculateMetadata/{repoKey}/{folderPath}`
  "Calculates Maven metadata on the specified path (for local repositories only). A POM file
  must exist in the repository for the calculation to succeed." `noneRecursive` is optional,
  default false; 200 is `text/plain` (`calculatemavenmetadata`).
- **[S] calculateMetadata in 6.20** (`MavenResource.calculateMetadata`):
  - the class allows the `admin` and `user` roles; the method checks no repository
    permission;
  - a missing path answers 404 "Could not find path '<path>'";
  - a repository that is not local answers 404 "Unable to find local repository '<key>'.";
  - a repository outside the Maven group answers 400 "Repository '<key>' is not a maven
    repository.";
  - otherwise it queues a calculation, recursive unless `noneRecursive=true`, and answers
    200 with no body.
- **[D] generatePom:** `POST /api/maven/generatePom/{repoKey}/{jarFilePath}` "Generates a
  Maven POM file from an internal Jar or a default POM file." 200, no body
  (`generatemavenpomfile`).
- **[S]** 6.20 has no generatePom endpoint. Its building blocks are the first
  `META-INF/maven/**/pom.xml` entry of a jar (`MavenModelUtils.getPomFileAsStringFromJar`)
  and a default POM with `modelVersion` 4.0.0, the coordinates, the packaging and the
  description "Artifactory auto generated POM" (`MavenPomBuilder`).
- **[D] 7.x** documents 401, 403 "Permission Denied" and 500 for both operations
  ([calculatemavenmetadata](https://docs.jfrog.com/artifactory/reference/calculatemavenmetadata.md), [generatemavenpomfile](https://docs.jfrog.com/artifactory/reference/generatemavenpomfile.md)), so 7.x checks a permission,
  where 6.20 checked none. The current pages name none. JFrog's REST reference named
  calculateMetadata's from 4.8: it "requires the following permissions: Manage,
  Delete/Overwrite, Deploy/Cache, Annotate, and Read", and before 4.8 an administrator ([D] the
  [Internet Archive copy](http://web.archive.org/web/20260216142936/https://jfrog.com/help/r/jfrog-rest-apis/calculate-maven-metadata)
  of 2026-02-16). No source names generatePom's **[I]**.
- **Captured on JFrog 7.184.0** (2027-01-01): `calculateMetadata` needs Deploy on the folder
  alone, whatever the reference says. It answers 200 to a user with Deploy, without Read too;
  403 to one with no right, Read alone, Manage alone, or Read and Annotate; and 401 to an
  anonymous caller ([#2878](https://github.com/weaveplatform/artifactweave/issues/2878)).
- **artifactweave** serves both ([#282](https://github.com/weaveplatform/artifactweave/issues/282),
  decision 0036). `calculateMetadata` needs Deploy on the folder and answers 200
  with an empty body, "Empty." in its specification (`api/src/artifactory/paths-packagetypes.yaml`).
  `generatePom` needs Read on the jar and Deploy where the POM goes, and takes the embedded POM
  for the jar's own coordinates, where 6.20's helper takes the first it meets.

## 10. Corrections to research 03 and 04

- **`snapshotVersionBehavior`.** Research 03 gives `unique` "since 7.41". 6.20 is consistent
  with that: its descriptor defaults to `unique` (`LocalRepoDescriptor`,
  `RepoConfigDefaultValues.DEFAULT_SNAPSHOT_BEHAVIOR`), its REST model to `non-unique`
  (`LocalRepositoryConfigurationImpl`), and the Terraform provider sends `unique`. Research 03
  now notes this.
- **`suppressPomConsistencyChecks`.** Research 03's `false` holds for Maven only (section 6).
  Research 03 now gives the default per type.
- **Research 04's Maven section** said nothing in it was unverified. Its claims about the
  minimum of `maxUniqueSnapshots` and the cleanup interval are covered by section 7, and its
  unverified points now point here.

## 11. Inferred and undocumented

These go to the live-comparison list ([#216](https://github.com/weaveplatform/artifactweave/issues/216)):

1. Whether Artifactory 7 still writes a snapshot `<version>` from the part before the first
   hyphen (`1.0-beta-SNAPSHOT` as `1.0-SNAPSHOT`) (3.3).
2. What a GET of `groupId/artifactId/maven-metadata.xml` returns straight after `mvn deploy`:
   the client's upload or Artifactory's calculation (3.7).
3. The status of a snapshot-level `maven-metadata.xml` PUT (202 in 6.20) and of a metadata
   checksum PUT (200 in 6.20) on 7.x (3.7).
4. Whether 7.x checks `.sha512` and `.sha256` uploads under `client-checksums`, and with which
   statuses (section 4).
5. `maxUniqueSnapshots`: whether 7.x answers 400 to a limit of 1, or keeps two builds as
   artifactweave does, and whether 6.20's 60 s quiet period still applies. The floor of two
   and the five-minute job are 7.x's ([KB], section 7).
6. The default `suppressPomConsistencyChecks` of a Gradle, Ivy or SBT repository created over
   REST without the field (section 6).
7. Settled by the 7.x check: a POM check failure answers 409 (section 6).
8. **Answered** on 7.184.0: `calculateMetadata` needs Deploy on the folder alone, not the five
   actions JFrog's REST reference named from 4.8 (section 9).
9. `generatePom` on 7.x: the permission it needs (artifactweave: Read on the jar and Deploy on
   the POM's path), its answer when the POM exists (200 here), when the jar is missing (404),
   is a folder or has no coordinates in the layout (400), or has no embedded POM (a default
   POM here), whether it takes a shaded jar's own POM, where a classifier jar's POM goes, and
   its answer for a repository that is not Maven (400) (section 9).
10. Whether 7.x writes plugin-level metadata with the 6.20 rules, and whether a calculation of
    a group folder still removes it (3.5, 3.6).
11. The status `calculateMetadata` answers for a remote or virtual repository on 7.x (404 in
    6.20).
12. The `[INTEGRATION]` token in a repository with the Maven layout: ignored, as in 6.20
    (section 8). The 7.x documentation names only `SNAPSHOT` and `[RELEASE]` for Maven.
13. The order of `[RELEASE]` and `[INTEGRATION]` outside the Maven layout on 7.x:
    alphabetical, as documented, or Mercury order and creation date, as 6.20's code did
    (section 8).
14. Whether 7.x still resolves `-SNAPSHOT` and Maven `[RELEASE]` with 6.20's rules: Mercury
    order of base and file revision, the last modified build under `deployer`, the caller's
    view of the folder, and the candidate whose path holds the request first (section 8).
15. What 7.x answers for a path that mixes `[RELEASE]` and `[INTEGRATION]` (section 8).
16. Whether 7.x orders `maxUniqueSnapshots` builds by deployment date (section 7).
17. Whether 7.x still numbers `-SNAPSHOT` uploads with 6.20's rules (2.2): from the snapshot
    folder's metadata, with `build.timestamp`, and with a sidecar mapped to the newest build
    of its file. The 7.x documentation says only that unique names are "time-based".
18. Whether 7.x renames the snapshot files of an exploded archive, as artifactweave does
    for every entry it stores; 6.20's archive deploy was not read.
19. Whether 7.x still serves the computed checksum of `maven-metadata.xml` under
    `client-checksums`, as 6.20 does, and the message of the 404 for a checksum the client
    never sent (section 4).
20. Whether 7.x resolves `[RELEASE]` and `[INTEGRATION]` under a layout without both
    integration revisions, as RTFACT-17515 did in 6.12, or looks the path up as it is, as
    its documentation says (section 8).
21. What 7.x recalculates under `deployer` after a delete: **answered** on 7.184.0, the
    artifact level alone (3.2).
22. How 7.x reads a POM whose declaration names an encoding other than ISO-8859-1 or UTF-8,
    one it does not know, and one with non-UTF-8 bytes and no declaration (section 6).
23. Whether 7.x's commercial filter (`MavenForceAuthenticationFilter`, not public) applies
    `forceMavenAuthentication` to Gradle, Ivy and SBT virtual repositories. artifactweave
    does not, as the open source filter tests the Maven type alone and
    [RTFACT-29829](https://jfrog.atlassian.net/browse/RTFACT-29829), a request for it on Gradle,
    was closed undone (1.3).
24. Whether a forced Maven virtual repository read as a member of another virtual repository
    asks for credentials. artifactweave does not, as the filter reads the key from the
    request's path (1.3).

## Native client verification

The current `maven.feature` runs native publish and restore checks on Maven 3.10 and 3.9.
The `jf mvn` build-info check runs on the runner's Maven 3.10 with the JFrog Maven
extractor 2.44.1 that `jf` 2.131.0 downloads. Earlier extractors failed to start on 3.10
with `NoSuchMethodError`, so the check ran on Maven 3.9 until that release
([#523](https://github.com/weaveplatform/artifactweave/issues/523)).
The runner details are in [testing/ci.md](../testing/ci.md#package-clients-in-acceptance).

## 12. Versions at the research baseline

| Component | Version |
|---|---|
| Artifactory open source edition (mirror) | 6.20.0, `b99e5649bcad` |
| `jfrog/terraform-provider-artifactory` | `990e8dfdb64e` |
| jfrog-cli-core | `b47892ded3a0` (pinned by `jf` 2.126.0) |
| jfrog/build-info | `4f0d5407279e` |
| Maven repository metadata model | Maven 3.10.0 reference, 2026-10-16 |
| Maven Resolver configuration | read 2026-10-16 |
| Gradle | 6.0 release notes |

## 13. Artifactory 7.x check

Checked against Artifactory 7.161.32 on 2026-10-17 ([#341](https://github.com/weaveplatform/artifactweave/issues/341)); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

**Sources.** JFrog's current documentation, read on 2026-10-17 (the pages named below), and the Artifactory release notes: self-managed 7.84.3 to 7.161.32 ([self-managed releases](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases)), SaaS 7.80.0 to 7.174.0 ([SaaS releases](https://docs.jfrog.com/releases/docs/artifactory-saas-releases)), the [known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues) and the [deprecations](https://docs.jfrog.com/releases/docs/artifactory-deprecations). JFrog no longer publishes the notes for 7.0 to 7.83 (the [end-of-life page](https://docs.jfrog.com/releases/docs/artifactory-end-of-life) keeps only their dates), so a change in that range shows only through the current documentation. The Maven pages read are [local-repositories](https://docs.jfrog.com/artifactory/docs/local-repositories.md), [maven-repositories](https://docs.jfrog.com/artifactory/docs/maven-repositories.md),
[repository-layouts](https://docs.jfrog.com/artifactory/docs/repository-layouts.md), [retrieveartifact](https://docs.jfrog.com/artifactory/reference/retrieveartifact.md), [calculatemavenmetadata](https://docs.jfrog.com/artifactory/reference/calculatemavenmetadata.md) and
[generatemavenpomfile](https://docs.jfrog.com/artifactory/reference/generatemavenpomfile.md).

**Confirmed for 7.x:**
- The three snapshot behaviours, and no snapshot-level metadata under `deployer` (2.1, 3.2).
- The two checksum policies and their 404 and 409 (section 4). Under `client-checksums` a
  GET of a sidecar the client never sent answers 404 ([D]
  [local-repositories](https://docs.jfrog.com/artifactory/docs/local-repositories.md):
  "Artifactory will return a 404 (not found) error to a client trying to access that
  checksum"), and artifactweave now does the same
  ([#399](https://github.com/weaveplatform/artifactweave/issues/399)).
- `handleReleases`, `handleSnapshots` and the POM consistency refusal (sections 5 and 6), now
  with its status, 409 (7.125.4).
- `<latest>` rewritten on each deployment (3.4, 7.125.4).
- `maxUniqueSnapshots`: blank or 0 keeps every build, the cleanup also runs outside the
  Maven group, and it runs every five minutes with a floor of two builds (section 7).
- The version tokens and `searchLatestReleaseByDateCreated` (section 8).

**Changed or added in 7.x:**
- POM parsing tolerates a leading empty line, non-breaking spaces and ISO-8859-1 (section 6;
  posted on [#278](https://github.com/weaveplatform/artifactweave/issues/278)).
- Tokens resolve in remote caches and virtual repositories too, cannot be mixed, and need
  both integration revisions in the layout (section 8; posted on [#281](https://github.com/weaveplatform/artifactweave/issues/281)).
- `calculateMetadata` and `generatePom` answer 403 without the right permission (section 9).
- A reset of `maxUniqueSnapshots` to 0 turns the cleanup off, and the cleanup is queued
  (section 7).
- Plugin metadata is calculated only when the file deployed or deleted is a Maven plugin,
  since 7.10.1 ([J] RTFACT-20623, section 3.2). Decision 0036 now says so.

The audit ([#378](https://github.com/weaveplatform/artifactweave/issues/378)) settled three
more points, and decision 0036 follows each:
- An ISO-8859-1 POM is accepted on upload and on copy ([D]
  [SaaS 7.110.5](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71105-saas),
  RTDEV-56287, section 6), so a POM is read in the encoding its XML declaration names.
- `[RELEASE]` and `[INTEGRATION]` resolve only under a layout that defines both
  `[folderItegRev]` and `[fileItegRev]`, so under `maven-1-default` or `sbt-default` the path
  is looked up as it is ([D] [retrieveartifact](https://docs.jfrog.com/artifactory/reference/retrieveartifact.md):
  "Both [folderItegRev] and [fileItegRev] have to be defined in the repository layout",
  section 8).
- Under `deployer`, a delete of other files recalculates `maven-metadata.xml` rather than
  leaving it (section 3.2).

**Settled since the audit:** a repository created without `repoLayoutRef` gets `sbt-default` for
sbt ([D] [sbt-repositories](https://docs.jfrog.com/artifactory/docs/sbt-repositories.md), section
1.1), `ivy-default` for Ivy, as the provider's map has it **[I]**, and `maven-2-default` for Maven,
Gradle ([D] [gradle-repositories](https://docs.jfrog.com/artifactory/docs/gradle-repositories.md))
and every other type ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).

**Settled by [#282](https://github.com/weaveplatform/artifactweave/issues/282) and [#283](https://github.com/weaveplatform/artifactweave/issues/283)**, from evidence the audit found:
- `maxUniqueSnapshots` keeps at least two unique builds, a deploy marks the builds over the
  limit, and a background process deletes them every five minutes ([KB] [how the max unique
  snapshots parameter works](https://jfrog.com/help/r/artifactory-how-does-the-max-unique-snapshots-parameter-work-in-artifactory/how-does-this-feature-work),
  modified 2025-05-15). artifactweave keeps the marks in the persistent work queue and runs
  them every `maven.snapshot_cleanup_interval`, five minutes by default (section 7).
- `calculateMetadata` needed Manage, Delete/Overwrite, Deploy/Cache, Annotate and Read in
  JFrog's REST reference from 4.8 ([D] the
  [Internet Archive copy](http://web.archive.org/web/20260216142936/https://jfrog.com/help/r/jfrog-rest-apis/calculate-maven-metadata)
  of 2026-02-16; the current page names no permission). JFrog 7.184.0 asks for Deploy alone,
  and so does artifactweave (section 9).

**Unconfirmed for 7.x:** every other **[S]** claim, which the 6.20 source alone supports:
- the snapshot adapters and build numbering (2.2, 2.3);
- when and how metadata is calculated (3.2 to 3.7);
- the checksum upload statuses (section 4);
- the computed checksum served for `maven-metadata.xml` under `client-checksums` (section 4);
- the snapshot policy message (section 5);
- the POM check's rules and the defaults table (section 6);
- which builds the cleanup counts and how it groups them (section 7);
- token tie-breaks (section 8);
- the 6.20 behaviour of `calculateMetadata` (section 9).

They stay on [#216](https://github.com/weaveplatform/artifactweave/issues/216) for P19, with items 15 and 16 of section 11 added, items 17 and 18 from #280, item 19 from #399, and items 20 to 22 from #418.

## 12. P9 remote implementation evidence (#625)

Current primary sources checked **2026-10-21**, independently of the older local
Artifactory source study:

- **[D]** Apache Maven's [repository metadata](https://maven.apache.org/repositories/metadata.html)
  distinguishes artifact-level version discovery from version-level snapshot selection.
  The [metadata model](https://maven.apache.org/components/ref/3-LATEST/maven-repository-metadata/repository-metadata.html)
  defines `latest`, `release`, `snapshot`, and `snapshotVersions` including classifiers
  and extensions. #625 retains the original upstream XML and uses those fields for resolution.
- **[D]** Maven Resolver's [expected checksums](https://maven.apache.org/resolver/expected-checksums.html)
  describe checksums associated with downloaded content, including external checksum files.
- **[D]** JFrog's current [remote repository settings](https://docs.jfrog.com/artifactory/docs/remote-repositories)
  document the four remote checksum policies, eager JAR/sources flags, JAR rejection,
  POM consistency, release/snapshot handling, layout settings and snapshot retention.

`maven_remote.feature` proves native Maven **3.10** cold resolution of a release,
parent/transitive dependency and unique/non-unique snapshots, followed by a new client
cache during upstream outage. Unit/runtime tests prove our metadata/index separation,
checksum and malformed-content refusals, layout mapping, denied-request zero-I/O,
snapshot cleanup and durable companion restart/revocation behavior. Fake-upstream
request counts are implementation evidence, never **[O]** vendor observations.

The following **[I]** compatibility cases remain owned by **#216/P19**:

| Case | Capture obligation |
|---|---|
| M9-1 | Compare checksum sidecar lookup order, malformed/missing responses and pass-thru claims on metadata/no-store paths against current Artifactory |
| M9-2 | Compare exact status/envelope for invalid remote POM/JAR/XML and unrepresentable cross-layout metadata; our implementation fails admission without publishing bytes |
| M9-3 | Compare eager timing, deduplication, shutdown recovery, queue saturation and retry behavior; our bounded durable schedule is two workers, 256 operations, 60 seconds and three transient attempts |
| M9-4 | Compare cached snapshot cleanup timing, zero/unlimited semantics, deletion/invalidation and authoritative metadata preservation |
| M9-5 | Compare legacy/current snapshot metadata selection and release/latest token resolution with partial permissions and equivalent/cross-layout configurations |

The 16 MiB XML/POM, 10,000 JAR entries and 512 MiB expanded-JAR bounds are explicit
implementation admission limits, not vendor size-limit claims. Required native Gradle,
Ivy and SBT remote-client exits remain individually owned by **P28**, with the wider
platform matrix in **P41**. `jf mvn` runs on Maven 3.10 since the JFrog extractor
2.44.1 (#523).

### P10 MVN-04 native virtual qualification (2026-11-18)

The [Maven guide](https://docs.jfrog.com/artifactory/docs/maven-repositories) and
[Gradle guide](https://docs.jfrog.com/artifactory/docs/gradle-repositories) describe
resolution through virtual repositories; the [deployment guide](https://docs.jfrog.com/artifactory/docs/deploy-artifacts)
maps virtual publication to a configured local deployment target. The verified
7.161.26 OSS `UploadServiceUtils.getTargetRepository` (lines 248–261) supplies
the shared local/federated mapping already implemented by ENG-09. The native
fixtures consume the existing MVN-01/02/03 contracts rather than adding new
server policy or inferred response shapes. No trial/live capture was used.

MVN-04 separates controlled origins: Ivy/Gradle descriptors are local and their
initial exact JAR bytes remote; Maven resolves a remote-only dependency, a range
merged across members, and the newer of two unique snapshot builds. Its strict
checksum consumer also verifies that an active-by-default profile's repository
reference is absent from the downloaded POM and never contacted, while its
transitive dependency still resolves through the virtual. Release and unique
snapshot deploys go to the local deployment target; a targetless deploy retains
405 and `Allow: GET`. JFrog Maven build publication uses a virtual target too.

Real client controls retain intended behavior: Maven metadata PUT queues work
with 202, and sbt refuses overwriting an existing release by default, so the
virtual sbt proof publishes a new 1.1.0 coordinate. Client bootstrap graphs stay
separate from fresh controlled dependency caches. The shared recipe runner's
forced amd64 architecture is tracked separately for VCS in #1680; JVM invocations
use the configured image architecture while retaining the existing three-minute
context deadline. Other clients' explicit platform behavior is unchanged.


## P10 MVN-06: virtual item-read layout translation (2026-11-18)

Primary evidence is the current [Repository Layouts documentation](https://docs.jfrog.com/artifactory/docs/repository-layouts#configure-a-virtual-repository-layout), checked before implementation, and the verified official [7.161.26 source archive](https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz) (SHA-256 `b867422f3137c542b402c38a2ca2584396ef431b691ca70f038ff5cc3768802c`). Searches of current official release notes/KB and public RTFACT-4329 references did not settle the three closed-code questions below; no trial or live Artifactory capture was used.

- **[D]** Item resolution through a configured virtual layout projects module values independently into each nested repository's layout. Missing layouts or unrepresentable module information preserve the request path. A remote member's own remote-layout mapping is a subsequent step.
- **[S]** `PathTranslationHelper.translatePath` (base API, lines 45–94), `ChecksumTranslatorFilter`, `MetadataTranslatorFilter` and their shipped tests define the read projection. Checksum and legacy properties/statistics suffixes survive. A distinctive descriptor is tried first, then the artifact pattern when descriptor values are invalid. Organization, module and base revision must be nonempty. The target descriptor is used except when exactly one layout is the complete bundled Maven 2 definition (`RepoLayoutUtils.isDefaultM2` and `RepoLayout.equals`); that case builds an artifact. Missing target values preserve the original path; a target need not parse its projected result. This read rule is separate from the lossless copy/move `Translate` contract.
- **[S]** `ArtifactoryVirtualDownloadStrategy.getInfo` (lines 449–466) translates from the addressed virtual directly to each real member and retries the original after every unfound translated result, citing RTFACT-4329. `UnfoundRepoResource` (policy, Read and property refusals included) and `ExpiredRepoResource` both report `isFound=false`. Only the final result reaches the strategy's `checkIfForbidden`. `processSnapshot` (lines 357–366) and `MavenMetadataInterceptor` (lines 115–117) only attempt the translated path. `VirtualResolverRequestFilter.comparePaths` (lines 111–128) applies each nested virtual's patterns to a projection from the original virtual, retaining the decision for that request.
- **[I], #216** `LayoutsCoreAddon.translateArtifactPath` is a no-op in OSS; delegation by the closed Layouts addon to its shipped `PathTranslationHelper` remains inferred. Implement the documented conversion using that helper's rules, without importing its no-op or vendor defects.
- **[I], #216** Native package protocol handlers' use of layout conversion remains unsettled. Translation is activated only for item routes and the item-route Maven metadata interceptor. Storage and native package-handler walks keep their existing paths; writes retain the given request path even when the deployment member has another layout.
- **[I], #216** An untranslated response's established file/header behavior is retained for the found translated member, including transient remote streams. POM cleanup retains its established virtual-owned representation. No primary source settles different filename-header behavior.

Implementation keeps the root virtual's policy on the original path, checks each nested virtual at its own projected path, and applies each real member's Read and policy to the path actually attempted there. Virtual member policy precedes Read, preserving the documented member-walk exception to DV-057; direct addressed reads keep their existing Read-first gate. Exact Read is checked on the resolved item or upstream request, without requiring Read on an unresolved version token. A standard/release walk retries the original after any unfound translated result, including policy/Read/property refusal and expiry; each spelling independently applies its actual path policy and permissions. Only the final attempt supplies that member's denial and the corresponding forbidden trace. Genuine infrastructure faults remain terminal. Snapshot selection compares actual member results and still stops at an exact unique snapshot. One request-local `item.Service.ReadSession` shares compiled layout definitions and cached errors across translation, selection and resolution; the next request sees descriptor changes.

[#1686](https://github.com/weaveplatform/artifactweave/issues/1686) corrects baseline
item-lookup failures swallowed by the metadata interceptor on Maven, Generic,
npm and NuGet item routes. Actual SQLite/PostgreSQL statement failures now abort
instead of returning metadata absence or partial success. The initial broader
blob-500 assumption was corrected after the primary-source audit: member content
acquisition/read exceptions are deliberately omitted in OSS 7.161.26, even when
another member can supply a partial response. Existing retained denials, source
failures, malformed documents and stream closure remain in force. See the
[phase-based audit](virtual-metadata-faults-source-audit.md) for exact exception
scope, missing-binary uncertainty and current-version limits. This is compatible
content tolerance, not an additional product bug. A separate verified source
normalization defect, [#1692](https://github.com/weaveplatform/artifactweave/issues/1692),
is resolved by preserving trusted `kernel.ErrStore` from source/cache lookups
before sanitization. Actual failed statements now reach the interceptor's terminal
lookup-fault branch rather than an upstream-style 502/partial response. Content
omission, true misses and existing upstream/refusal rules remain separate.

The controlled remote lookup verified that a translated upstream 404,403 or503 may
be an unfound result, followed by an independently authorized original-path 200.
The fixture's failed translated HEAD does not impose a repository-wide backoff on
the original path. Offline/origin/cache policy still controls each attempted read;
no retry can override those source fences. The precise mapping of every remote
failure in current closed 7.x remains **[I]** on #216; terminal local storage and
cache-publication faults retain their existing handling.
