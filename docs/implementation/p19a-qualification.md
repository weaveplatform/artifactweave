# Phase 19a qualification evidence

Qualification record for [#1771](https://github.com/weaveplatform/artifactweave/issues/1771) (OBS-06), epic
[#1743](https://github.com/weaveplatform/artifactweave/issues/1743).
The evidence tree is `main` at `9868c4dc4` plus the tests the #1771 pull request adds.
**P19a is not yet qualified:** the full merged-main run has not been recorded (see
[Merged-main gate](#merged-main-gate)). Every criterion has the proof named below.

This record audits the code as it is now. The issues were written against an older tree, and expected live
captures. They were later changed to allow JFrog's published source and documentation instead. **No live
Artifactory capture exists for P19a.** See [Evidence and its versions](#evidence-and-its-versions).

## Tasks

The seven product tickets were delivered by
[#2521](https://github.com/weaveplatform/artifactweave/pull/2521), merged on 2026-12-18 as
[`741ac93aa`](https://github.com/weaveplatform/artifactweave/commit/741ac93aa45469488df6136f4722af6486fceb22).

| Task | Issue | Executable evidence |
|---|---|---|
| Project-scoped remotes | [#487](https://github.com/weaveplatform/artifactweave/issues/487) | `TestAccProjectScopedRemote*`, `TestAccProjectScopedDockerRemotePullsThroughTheShare`, `TestAccProjectScopedAdapterConformance`, `project_scoped_remotes.feature` |
| OBS-01 | [#1766](https://github.com/weaveplatform/artifactweave/issues/1766) | 11 fixtures in `internal/notifications/core/delivery/deliverytest/testdata`; `TestUnitFixturesAreComplete`, `TestUnitDeliveryPayloadsMatchTheDocumentedFixtures` |
| OBS-02 | [#1767](https://github.com/weaveplatform/artifactweave/issues/1767) | `TestAccWebhookDeliveryOverStores`, `TestAccWebhookDeliverySurvivesRestart`, `internal/notifications/core/delivery` unit tests |
| OBS-03 | [#1768](https://github.com/weaveplatform/artifactweave/issues/1768) | `TestAccWebhookTestEndpoint`, `TestAccWebhookTroubleshooting*` |
| OBS-04 | [#1769](https://github.com/weaveplatform/artifactweave/issues/1769) | `TestAccWebhookProducersOverServer`, `TestAccWebhookRemainingEventsOverServer`, `TestAccWebhookIsolationOverServer`, `TestAccWebhookRelease*`, `webhooks.feature` |
| OBS-05 | [#1770](https://github.com/weaveplatform/artifactweave/issues/1770) | `TestAccPackageCleanupFolderPath*`, `TestAccCleanupFolderPathRuns*` |
| ARC-01 | [#2231](https://github.com/weaveplatform/artifactweave/issues/2231) | `TestAccSmartArchivePackageSearchAndRestore`, `TestAccArchiveRestore*` |
| OBS-06 | [#1771](https://github.com/weaveplatform/artifactweave/issues/1771) | This record, and the tests marked **new** below |

P20 was skipped on 2026-12-21 ([#2605](https://github.com/weaveplatform/artifactweave/pull/2605),
[#2609](https://github.com/weaveplatform/artifactweave/pull/2609)), so where the issues say that P20 consumes this
baseline, the expanded lanes from P21 onward do.

## Evidence and its versions

| Contract | Source | Version |
|---|---|---|
| Webhook payloads | `deliverytest/testdata/*.json`, from `docs.jfrog.com/integrations/docs/webhook-event-types.md` | Page updated 2026-07-22. Each file lists under `inferred` the values the page does not settle |
| Webhook signature | HMAC-SHA256 of the body, checked against a value OpenSSL computed | Documentation; the header in signed mode is inferred |
| Cleanup folder paths and default age | `PackagePolicySearchCriteria` in JFrog's published source: `includedFolderPaths`, `excludedFolderPaths`, two-year default ages | 7.161.26 |
| Smart package search and restore | [Archive compatibility research](../research/p16-jfrog-archive-compatibility.md) | 7.161.26 source and the current documentation |
| Project-scoped remotes | [Contract audit](../research/project-scoped-remotes-contract-audit.md), [design](project-remote-sources.md) | Current documentation. The 7.161.26 source predates the feature |

The comparison baseline is 7.161.32. Answers no public source settles are marked [I] in the code or the design.
[#216](https://github.com/weaveplatform/artifactweave/issues/216) keeps the live comparison.

## CI jobs

Job names used in the tables. "Seen" is what the log of
[run 52010070916](https://github.com/weaveplatform/artifactweave/actions/runs/52010070916) shows: a full run on `main` at
`f82fcaede`, 2026-12-26, which passed. It is older than this record and is supporting evidence only. Except
in the peer protocol job, the hosted log names packages and not tests, so a test is proven by its package passing.

| Short name | Job | Seen |
|---|---|---|
| unit | [Go unit tests (ubuntu-latest)](https://github.com/weaveplatform/artifactweave/actions/runs/52010070916/job/160810934704) | `internal/notifications`, `internal/retention` and `internal/artifacts/core` packages `ok` |
| packages | [Go acceptance tests (Linux packages)](https://github.com/weaveplatform/artifactweave/actions/runs/52010070916/job/160810934811) | `internal/app`, `internal/notifications/adapters/http`, `test/server/{access,artifacts,notifications,retention}` `ok` |
| peers | [Go acceptance (Linux, peer protocol and distribution)](https://github.com/weaveplatform/artifactweave/actions/runs/52010070916/job/160810935155) | `TestAccWebhookReleaseEventsSQLite` and `TestAccWebhookReleaseEventsPostgres` `PASS` |
| clients | [Go acceptance (Linux, native clients)](https://github.com/weaveplatform/artifactweave/actions/runs/52010070916/job/160810935186) | 331 scenarios, 331 passed |
| Terraform | [Terraform provider conformance](https://github.com/weaveplatform/artifactweave/actions/runs/52010070916/job/160810935191) | All 24 required webhook configurations present; job passed |

Tests marked **new** come with this record. They have not run in CI at the time of writing, so nothing here
claims they passed. The merged-main run must include them.

## Exit criteria

### Project-scoped remotes (#487)

| Criterion | Proof | Job | Verdict |
|---|---|---|---|
| Configuration, sharing modes, both discovery routes and retrieval | `TestAccProjectRepositorySharingModes`, `TestAccProjectScopedRemoteReadsThroughTheShare`, `project_scoped_remotes.feature` | packages, clients | Proved |
| Warm revocation through the remote's own routes | `TestAccProjectScopedRemoteReadsThroughTheShare`, the feature, and **new** `TestAccProjectScopedRemoteRefusesEveryReadOnceRevoked` (GET, HEAD, range, conditional, checksum file) | packages, clients | Proved; new rows await CI |
| Warm revocation through every other route to the cached copy | **New** `TestAccProjectScopedRemoteWithholdsItsCacheOnceRevoked` and `TestAccProjectScopedRemoteWithholdsItsCacheWhenTheSourceChanges`. See [Revocation on every route](#revocation-on-every-route) | packages, unit | Enforced; new tests await CI |
| In-flight revocation | `TestAccProjectScopedRemoteNetworkFollowsTheMode` | packages | Proved |
| Source and project delete and recreate | `TestAccProjectRepositoryBindingsSharesAndRecreation` (a recreated repository inherits no share); **new** `TestAccProjectScopedRemoteForgetsARecreatedSource` deletes, recreates and shares again the repository, its project and the reading project: no route gives a file cached before, and the new source's file is served; **new** `TestAccProjectScopedRemoteForgetsARecreatedSourcesDocuments` does so for cached metadata alone. See [Recreated sources](#recreated-sources). Also **new** `TestAccProjectScopedRemoteRefusesEveryReadOnceRevoked` and `TestAccProjectScopedRemoteOutlivesItsProject` | packages, unit | That a recreated repository inherits no share is proved; the cache rows are enforced, and their new tests await CI |
| Cycles | `TestAccProjectScopedRemoteRefusesCycles`, `TestUnitProjectReadContextChainAndPartition` | packages, unit | Proved |
| Metadata isolation | `TestUnitProjectReadContextChainAndPartition`, `internal/artifacts/core/projectsource` unit tests; **new** `TestAccProjectScopedRemoteFiltersMetadataForEachCaller` has two callers read one npm package, in both orders | unit, packages | Proved; new test awaits CI |
| Native delivery | npm, Maven and generic in the feature; Docker and every adapter in `TestAccProjectScopedDockerRemotePullsThroughTheShare` and `TestAccProjectScopedAdapterConformance` | clients, packages | Proved |

### Webhook contract (#1766)

| Criterion | Proof | Job | Verdict |
|---|---|---|---|
| Each wire decision links to a version-qualified case | Every fixture names its page and update date; `TestUnitFixturesAreComplete`, `TestUnitFixturesRefuseBrokenFiles` | unit | Proved, superseded from capture to documentation |
| Exact payload and signature relation | `TestUnitDeliveryPayloadsMatchTheDocumentedFixtures`, `TestUnitDeliverySignMatchesOpenSSL` | unit | Proved |
| Standard, custom, signed and unsigned are separate; actor and project context | `TestUnitDeliveryPredefinedAuthHeader`, `TestUnitDeliveryCustomTemplates`, `TestUnitDeliveryFactsValues`. The documented payloads carry no project field, so none is sent | unit | Proved |
| Missing evidence stays named | The `inferred` list of each fixture, and #216 | unit | Proved |
| Replay is deterministic, without credentials or private hosts | `TestUnitFixturesAreComplete`; identifiers in the fixtures are zeroed | unit | Proved |
| Fixtures are the input of OBS-02 and OBS-03 | The delivery, server and peer tests all compare with them | unit, packages, peers | Proved |

### Webhook delivery (#1767)

| Criterion | Proof | Job | Verdict |
|---|---|---|---|
| A receiver gets the bytes, headers and authentication of both handler types | `TestAccWebhookDeliveryOverStores`, `webhooks.feature` | packages, clients | Proved |
| Two events of one artifact are two deliveries with history | `TestAccWebhookDeliveryOverStores`, `TestUnitDeliveryOwesAnEventOnce` | packages, unit | Proved |
| A failing receiver is retried and blocks no other subscription | `TestUnitDeliveryRetriesThenGivesUp`; **new** `TestAccWebhookIsolationOverServer` holds one receiver open while another is served | unit, packages | Proved; new test awaits CI |
| Restart or a lost lease loses nothing and overwrites nothing | `TestAccWebhookDeliverySurvivesRestart`, `TestUnitDeliveryLostLeaseWritesNothing` | packages, unit | Proved |
| Disable, delete or change stops a later try; a new secret is used | `TestUnitDeliveryDropsWhatTheSubscriptionNoLongerWants`; **new** `TestAccWebhookIsolationOverServer` replaces the secret between tries | unit, packages | Proved; new test awaits CI |
| Records expose no secret | `TestUnitDeliveryPredefinedAuthHeader` and `TestUnitDeliveryCustomTemplates` check the masking; **new** `TestAccWebhookIsolationOverServer` | unit, packages | Proved; new test awaits CI |

### Test and troubleshooting (#1768)

| Criterion | Proof | Job | Verdict |
|---|---|---|---|
| The test endpoint sends a real request and gives the contracted answer | `TestAccWebhookTestEndpoint`, `webhooks.feature` | packages, clients | Proved |
| A refused caller causes no contact and no side effect | `TestUnitWebhookAdministrationTest`; **new** `TestAccWebhookIsolationOverServer` | unit, packages | Proved; new test awaits CI |
| The list holds the real attempts for the allowed scope and filters | `TestAccWebhookTroubleshootingFetch`, `TestAccWebhookTroubleshootingThroughGeneratedClient` | packages | Proved |
| A guessed filter shows no other project's history | `TestUnitWebhookAdministrationRecords`; **new** `TestAccWebhookIsolationOverServer` | unit, packages | Proved; new test awaits CI |
| Cancelled streams and long histories end cleanly | `TestAccWebhookTroubleshootingStreamsLive`, `TestUnitWebhookTroubleshootingHeadEnds`, `TestUnitDeliveryTrimKeepsTheNewest` | packages, unit | Proved |
| Secrets are redacted | The same masking tests; **new** `TestAccWebhookIsolationOverServer` reads the records back over HTTP | unit, packages | Proved; new test awaits CI |

### Producers (#1769)

| Criterion | Proof | Job | Verdict |
|---|---|---|---|
| Each supported mutation reaches its receiver with payload and signature | `TestAccWebhookProducersOverServer`, `TestAccWebhookReleaseEvents*`, `TestUnitEveryTopicDeliversAnAcceptedPair`; **new** `TestAccWebhookRemainingEventsOverServer` (copy, cache fill, property, Docker and build deletion) and `TestAccWebhookReleaseFailureEvents*` (distribution failed and aborted, remote deletion failed) | packages, peers, unit | Proved; new tests await CI |
| A failed mutation sends nothing; a foreign subscription gets nothing | **New** `TestAccWebhookIsolationOverServer` | packages | Awaits CI |
| Retry and restart evidence is truthful | `TestAccWebhookDeliverySurvivesRestart`, `webhooks.feature` | packages, clients | Proved |
| Signed, unsigned, standard and custom are checked separately | `webhooks.feature`, `TestAccWebhookDeliveryOverStores` | clients, packages | Proved |
| The 24 provider cases stay green | `TestAccWebhookSubscription*`; the provider conformance job | packages, Terraform | Proved |
| Deferred producers have owners | [Receiving phases](#receiving-phases) | | Recorded |

### Cleanup (#1770)

| Criterion | Proof | Job | Verdict |
|---|---|---|---|
| The observed field round-trips; a guessed spelling is not its equal | `TestAccPackageCleanupFolderPathRoutes`, `TestAccPackageCleanupFolderPathSQLSelection`, with a **new** check that other spellings are neither stored nor echoed | packages | Proved; new check awaits CI |
| Combined criteria select the expected packages | `TestUnitCleanupVersionSelectionAppliesFolderPaths`, `TestUnitPackageCleanupFolderPathSelection`, `TestUnitCleanupVersionSelectionExclusionsWin` | unit | Proved |
| Dry run, actual run and report agree; deletion rechecks authority | `TestAccCleanupExecutorLifecycleSQL`, `TestAccCleanupRefusalRechecksCurrentAuthorityBeforeReporting`; **new** `TestAccCleanupFolderPathRunsReference` and `TestAccCleanupFolderPathRunsSQL` compare the dry run, the run, the summary and the CSV | packages | Proved; new tests await CI |
| Older policies behave as before | The lists are absent from older documents and an absent list selects everything; `TestUnitPolicyAvailabilityDoesNotRewriteStoredCriteria`, `TestAccPackageCleanupFolderPathRoutes` | unit, packages | Proved by these parts. No test loads a policy document written by an older release |
| Foreign project paths never appear | `TestAccCleanupReportProjectHistorySQL` | packages | Proved |
| Evidence-backed, no invented schema | The 7.161.26 source names, in [research 07](../research/07-webhooks-retention-projects.md) | | Proved |

### Smart Archive (#2231)

| Criterion | Proof | Job | Verdict |
|---|---|---|---|
| Search to whole-package restore through both public routes | `TestAccSmartArchivePackageSearchAndRestore` (bytes, SQLite and PostgreSQL); `TestAccArchiveRestoreUnit` and the `TestAccArchiveRestoreBoundary*` tests (properties and package index) | packages | Proved. Properties and index are not read back over HTTP in the end-to-end test |
| Foreign, tampered, expired and recreated copies select nothing | `TestUnitArchivedPackagesFilterAndGroupCopiesAcrossPages`, `TestUnitSmartRestoreRuleAdmitsWithinProjectScope`, `TestUnitRefreshCallerKeepsProjectLifetime`, `TestAccArchiveRestorePlanResolvesManifests` | unit, packages | Proved below the HTTP layer |
| File limit, no partial unit, restart, occupied destination | `TestUnitSmartRestoreRuleOverLimitFailsTheRun`, `TestAccArchiveRestorePlanChecksSelectionAndExpansion`, `TestAccArchiveRestoreBoundary*` | unit, packages | Proved with the superseded limit. The boundary is tested with small limits, not with 10,000 files |
| The restore identifier gives a truthful report; older routes still work | `TestAccSmartArchivePackageSearchAndRestore`, `TestAccLegacyArchiveRestoreRoutes` | packages | Proved |

## Revocation on every route

Once a project loses the share, what its project-scoped remote has cached is as unreadable as the source. Lost
means unshared, shared directly instead, or the shared repository re-owned or deleted. A remote that reads
through another project-scoped remote loses it with that one.

**Where it is enforced.** The permission decision, which every read of a stored item already asks. A
repository's configuration says whether its share is gone, every permission question carries that, and the
evaluator then grants Read on its files to no one. No route has a check of its own, so a new route is covered
too. A guard in `internal/layout` keeps permission questions built from the configuration.

| Route | After the share is gone |
|---|---|
| The remote's own GET, HEAD, range, conditional, checksum file and metadata | 403 |
| `<remote>-cache/<path>`, a checksum file there, an entry inside an archive, a folder listing | 403 |
| Storage info, file list, statistics, last modified | 403 |
| Item properties | 404, the answer to any caller without Read |
| Name, property, checksum, dates, creation, usage, pattern and coordinate searches, and AQL | The files are left out |
| Version and latest version searches | 404 when no other repository has the module |
| AQL `items.delete` and `properties.update` | Find none of the files, because both ask for Read |
| Copy or move out of the cache | 403 |
| A virtual repository over the remote | Passes the member over, or 403 when the caller may read no other |
| Evidence about the files | Not shown |

- **Administrators** get the same answers. The remote's own route already answered an administrator 403, and the
  other routes follow it.
- **Only reading is taken away.** Deleting the cached files and editing or repairing the remote keep working, and
  so do cleanup, garbage collection and federation. Sharing again makes the files readable again.
- **Offline and stale settings** never give a file back.
- **The remote detached from the reading project,** which the project's deletion asks for first. The remote is kept
  without a project, and its files are refused, before and after the project is deleted. Attached to a project again,
  it reads through a share that project has.
- **The shared repository detached from the owning project,** as before that project's deletion. It keeps its shares
  but connects no remote while it has no project. Attached to a project again, it connects them once more. To end a
  share, unshare the repository.
- **Cost.** Nothing for a repository that never was a project-scoped remote. For one that is, each link of its chain
  costs five reads by key (the share, the shared repository, its incarnation and both projects'), and the remote one
  more for its cache's origin, once per request and never per item. A remote that was project-scoped and now has a URL
  costs two: the work it may owe and its cache's origin. So does a remote that an earlier version saved with an explicit
  `projectScopedReadUpstream: false`. This version no longer keeps that `false` on a remote that never was
  project-scoped.
- **When it is decided.** The remote's own route checks the share before the lookup and again before it answers. Every
  other route decides once, when the request first reads the remote's configuration, and keeps that answer to its
  end, so a request already running when the share goes may still answer. The next request is refused. A second
  decision before the answer would repeat all the reads above, not one. A write, such as a copy, decides again inside its
  transaction.

Tests: `TestAccProjectScopedRemoteWithholdsItsCacheOnceRevoked` takes each route for a generic, a Maven and an npm
remote over SQLite and PostgreSQL, as a reader and as an administrator, while shared, after the unshare and once
shared again. `TestAccProjectScopedRemoteWithholdsItsCacheWhenTheSourceChanges` covers the other ways to lose the
share, and the offline and expired settings. Evidence, chains, the cost and a failing share read have unit tests.

### Recreated sources

A shared repository or a project deleted and created again under the same key is another one, and sharing it does
not give back what was cached from the one before. Each route answers as it does in the table above, or as it does
for a file that does not exist.

- **How.** A remote records which source its cache as a whole was read from: the incarnations of the shared
  repository and of both projects, and of each further link of a chain. The first file binds an empty cache. While
  the recorded source is not the current one, the decision above withholds the files, and no file of the new source
  joins them. An upstream document, such as a `maven-metadata.xml`, counts as a file here, so a cache that holds
  nothing else is withheld too.
- **Removal.** Background work removes the old files in batches of 128 and binds the cache to the new source in the
  transaction that removes the last one, so a crash in between leaves them withheld. Evidence that users wrote about the
  files stays, as in any cache cleanup.
- **The first read** of the remote waits up to five seconds for that work, and then fetches the new source's file. A
  cache that takes longer keeps the whole remote refused until it is empty. Deleting the cache by hand ends it too.
  The five seconds are one limit for the whole request, however many remotes it reads. Only a caller who may read
  something in the remote waits, and nobody waits for work that has failed and is due to be tried again.
- **Merged documents.** A virtual repository keeps its merged documents, such as an npm packument, in memory for its
  retrieval period. The key of each names the current source of every project-scoped member, so a document merged
  from the old source is never found again, as a stale fallback neither.
- **Unsharing and sharing again** is not a new source. The cache stays and is readable again at once.
- **Another source, or a URL.** A remote set to read another repository drops the old files the same way. The update
  that gives a remote a URL of its own queues the emptying of its cache in the same transaction. Until that work has
  ended the cache is withheld, whether or not its source was ever recorded.
  The work names the repository it was queued for, so a remote created later under the same key keeps its cache.
- **Mixed versions.** A node of an older version can drop the recorded source when it writes the remote's state. A
  project-scoped remote's cache is then withheld and emptied. A remote that was given a URL is withheld by the queued
  work, for as long as its configuration says that it was project-scoped. An update through a node of an older version
  that leaves `projectScopedReadUpstream` out removes that mark. The cache is then readable until the queued work has
  emptied it. If the work failed for good, each start and the hourly scan of a node of this
  version ask for it again. Finish a rolling upgrade before giving a project-scoped remote a URL, or empty the cache
  by hand.
- **Upgrade.** No schema change. A project-scoped remote from an earlier version has no recorded source, and nothing
  can tell where its files came from. Its cache is withheld and emptied after the first start, and then fills again.
  A remote that an earlier version gave a URL looks like any other remote, so this version cannot find it. An
  administrator empties its cache once with `DELETE /artifactory/<remote>-cache/`. The same holds for a remote given a
  URL through a node of the earlier version during a rolling upgrade.

Each other copy made from a member, and why it cannot give back an old source's content:

| Copy | Why |
|---|---|
| Merged documents and parts of them, in memory | The key names each project-scoped member's current source |
| npm search pages from a member's upstream, in memory | The same key, and the member's settings revision, which holds the incarnations. The source is checked again before the page is used |
| A virtual repository's rewritten POM and similar copies, stored | Found by the digest of the member's current file, and given only once the member has been admitted |
| Docker tag and catalog lists of cached images, searches, AQL | Read from the items on each request, which withholds them |
| Docker tag lists from an upstream, in memory | Kept by the SHA-256 of a document the request has just read |
| Docker digest locations, in memory | Name the member to ask first. That member is then read and checked as always |
| Docker descriptors and Hugging Face Xet records, in memory | Kept by source identity and credential revision, or by the item, and used after a successful read |
| Remembered MIME refusals, in memory | Hold no content. A path refused for the old source may stay refused for the missed retrieval period |
| Package indexes of the cache, stored | Made of its items, and removed with them |
| Debian snapshots | Files an administrator or publisher made in another repository, which are that repository's own |

`TestAccProjectScopedRemoteForgetsARecreatedSource` takes each of the three changes with a generic, a Maven and an npm
remote over SQLite and PostgreSQL. It reads every cache route after the new share and before any fetch, then every
route for the new file, the npm virtual repository's packument included, then the routes of a file only the old source
had, and unshares and shares once more. `TestAccProjectScopedRemoteForgetsARecreatedSourcesDocuments` covers a Maven
cache that holds `maven-metadata.xml` alone, through the cache alias and offline.
`TestAccProjectScopedRemoteForgetsItsSourceWhenGivenAURL` covers the URL, with a recorded source and without one.
Chains, large caches, the wait, mixed versions, merged documents and failures have unit tests.

## Criterion status

| #1771 criterion | Status |
|---|---|
| #487's full source, native and revocation matrix | Met: [project-scoped remotes](#project-scoped-remotes-487). New tests await CI |
| OBS-04 delivery and OBS-05 cleanup evidence | Met against documentation and source, not a capture. New tests await CI |
| Every contract implemented, qualified or superseded; no invented field | Met. See [Differences from the issue text](#differences-from-the-issue-text) |
| Exact merged-main full CI with both coverage floors | **Pending**: [Merged-main gate](#merged-main-gate) |
| Roadmap, decisions and runtime ownership match | Met with this record's corrections |
| No P11 task reopened or blocked | Met |
| Before and after table for changed public answers | In the pull request |

## Epic acceptance

| #1743 criterion | Status |
|---|---|
| Package manifest handoff and restore summary restore a whole package byte-identically | Met: [Smart Archive](#smart-archive-2231) |
| #487 revocation, recreate, metadata, cycle and delivery cases | Met: [project-scoped remotes](#project-scoped-remotes-487). New tests await CI |
| Producers reach a receiver for both handler types, with retry, restart and actor | Met: [delivery](#webhook-delivery-1767), [producers](#producers-1769) |
| Test and troubleshooting isolation and secrets; 24 resources green | Met: [test and troubleshooting](#test-and-troubleshooting-1768) |
| Cleanup dry run, run and report agree; older policies keep their behaviour | Met, with the limit stated under [Cleanup](#cleanup-1770) |
| Merged-main full CI with both floors | **Pending** |
| Child delivery and integrated acceptance recorded separately | Met by [Tasks](#tasks) and this table |

## Merged-main gate

**PENDING. To be filled in from the full `quality-gate.yml` run on `main` after the #1771 pull request merges.**

| Item | Value |
|---|---|
| Run number and link | PENDING |
| Head commit | PENDING |
| Aggregate coverage (floor 95%) | PENDING |
| Lowest package coverage (floor 90%) | PENDING |
| Required jobs passed and skipped | PENDING |

For comparison only, run 52010070916 above measured 95.2% in total (150412 of 158062 statements) and passed the
90% package floor.

## Differences from the issue text

| Issue text | Delivered | Evidence |
|---|---|---|
| Captured payloads, signatures and criteria | Documentation and 7.161.26 source | The issues were changed to allow it; the live comparison stays on #216 |
| 30,000 files restore and 30,001 are refused | A Smart restore takes 10,000 files; a larger one is a run that has already failed. The legacy restore keeps 30,000 | `retention.v2.warm.restore.artifact.limit` in the source, and the documentation |
| A redirect from a receiver | Never followed | DV-219 in the [deviations register](deviations.md#api-behaviour) |
| P20 consumes the baseline | P21 onward does | P20 was skipped |

## Receiving phases

The provider's 24 resources can subscribe to events that no feature here produces yet. Each has an owner:

| Domain or capability | Owner |
|---|---|
| Artifact lifecycle events | P28 |
| Release bundle v2 and promotion events | P24 |
| AppTrust events | P25 |
| Xray scan status events | P26 |
| Curation events and the workload-state worker action | P27 |
| Statistics replication | P37 |
| Estate and pipeline events | P40 |
| Expanded live capture | P41, with #216 |

## What stays with the maintainer

- Accepting the merged-main run.
- Ticking the boxes of the child issues, and closing #1771 and the epic.
