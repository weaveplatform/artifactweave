# Phase 18 qualification evidence

Working record from [#2336](https://github.com/weaveplatform/artifactweave/issues/2336), baseline `286ced7a4`.
The qualifying commit has not been selected. Request deadlines, health and metrics,
recovery drills and release image tests have landed. Qualification remains open.

## Tasks

| Task | Issue | Merged PR | Merge commit | Executable evidence |
|---|---|---|---|---|
| ADR-01 | [#2344](https://github.com/weaveplatform/artifactweave/issues/2344) | [#2405](https://github.com/weaveplatform/artifactweave/pull/2405) | [`e61a6ed5c`](https://github.com/weaveplatform/artifactweave/commit/e61a6ed5c58208fdcc53db26dc0f25d410ea5c04) | `docs/research/decisions/0001-mirror-the-jfrog-api-surface.md` |
| ADR-02 | [#2345](https://github.com/weaveplatform/artifactweave/issues/2345) | [#2429](https://github.com/weaveplatform/artifactweave/pull/2429) | [`4e42f52e0`](https://github.com/weaveplatform/artifactweave/commit/4e42f52e011812bb89a2a0aaba139f6505e0b41b) | `docs/research/decisions/0005-authentication-and-tokens.md` |
| ADR-03 | [#2346](https://github.com/weaveplatform/artifactweave/issues/2346) | [#2428](https://github.com/weaveplatform/artifactweave/pull/2428) | [`5fc4ade1d`](https://github.com/weaveplatform/artifactweave/commit/5fc4ade1df65c31fc65b702b21fc6a0ce2397503) | `docs/research/decisions/0007-remote-repositories.md` |
| ADR-04a | [#2347](https://github.com/weaveplatform/artifactweave/issues/2347) | [#2462](https://github.com/weaveplatform/artifactweave/pull/2462) | [`eb4e97ec2`](https://github.com/weaveplatform/artifactweave/commit/eb4e97ec2b026497e087acb09503f56325359c87) | `docs/research/decisions/0031-docker-oci-registry.md` |
| ADR-04b | [#2348](https://github.com/weaveplatform/artifactweave/issues/2348) | [#2463](https://github.com/weaveplatform/artifactweave/pull/2463) | [`d315ad2b7`](https://github.com/weaveplatform/artifactweave/commit/d315ad2b75818ece123665e9d5629d394149e2ab) | `docs/research/decisions/0037-pypi.md` |
| ADR-05 | [#2375](https://github.com/weaveplatform/artifactweave/issues/2375) | Pending | Pending | `docs/research/decisions/0043-api-reliability.md` |
| ADR-06 | [#2376](https://github.com/weaveplatform/artifactweave/issues/2376) | Pending | Pending | `docs/research/decisions/0026-workers-runtime.md` |
| OBS-01 | [#2349](https://github.com/weaveplatform/artifactweave/issues/2349) | [#2384](https://github.com/weaveplatform/artifactweave/pull/2384) | [`a05ea6f75`](https://github.com/weaveplatform/artifactweave/commit/a05ea6f7555ab62089884eea9e0bf8a65c5a8408) | `docs/research/41-open-metrics-7x.md` |
| OBS-02 | [#2350](https://github.com/weaveplatform/artifactweave/issues/2350) | [#2397](https://github.com/weaveplatform/artifactweave/pull/2397) | [`34b4ff126`](https://github.com/weaveplatform/artifactweave/commit/34b4ff12632d21e48f1497015995b5854b81ef05) | `TestUnitMetricsConfig` |
| OBS-03 | [#2351](https://github.com/weaveplatform/artifactweave/issues/2351) | [#2424](https://github.com/weaveplatform/artifactweave/pull/2424) | [`a4efc68e1`](https://github.com/weaveplatform/artifactweave/commit/a4efc68e1512163df045f219c5371c5aa821b296) | `TestAccMetricsServed` |
| OBS-04 | [#2352](https://github.com/weaveplatform/artifactweave/issues/2352) | [#2466](https://github.com/weaveplatform/artifactweave/pull/2466) | [`b87cd141f`](https://github.com/weaveplatform/artifactweave/commit/b87cd141faec4f8fbb6837f195665d615b8247d5) | `TestAccMetricsStorage` |
| OBS-05 | [#2353](https://github.com/weaveplatform/artifactweave/issues/2353) | [#2469](https://github.com/weaveplatform/artifactweave/pull/2469) | [`446f7de8b`](https://github.com/weaveplatform/artifactweave/commit/446f7de8b9d78389ad891d6d6e818094eb8e32a1) | `TestAccMetricsRemoteRead` |
| OBS-06 | [#2354](https://github.com/weaveplatform/artifactweave/issues/2354) | [#2468](https://github.com/weaveplatform/artifactweave/pull/2468) | [`6f63a561b`](https://github.com/weaveplatform/artifactweave/commit/6f63a561b8275cb3ef2794fb147b828cb29e358b) | `TestAccMetricsBeforeAction` |
| OBS-07 | [#2371](https://github.com/weaveplatform/artifactweave/issues/2371) | [#2480](https://github.com/weaveplatform/artifactweave/pull/2480) | [`15da5c2dd`](https://github.com/weaveplatform/artifactweave/commit/15da5c2dd4e0c29a020ea175e72ab9b93f4c6d88) | `TestAccDistributionMetricsServed` |
| OBS-08 | [#2355](https://github.com/weaveplatform/artifactweave/issues/2355) | [#2398](https://github.com/weaveplatform/artifactweave/pull/2398) | [`b16b09408`](https://github.com/weaveplatform/artifactweave/commit/b16b094083095725d52ce57ca9bf285f6df7b32f) | `docs/implementation/capability-roadmap.md` |
| QUA-01 | [#2378](https://github.com/weaveplatform/artifactweave/issues/2378) | Pending | Pending | `This record` |
| QUA-02 | [#2379](https://github.com/weaveplatform/artifactweave/issues/2379) | Pending | Pending | `See Release, added by QUA-02` |
| REC-01 | [#2356](https://github.com/weaveplatform/artifactweave/issues/2356) | [#2406](https://github.com/weaveplatform/artifactweave/pull/2406) | [`c75fa5043`](https://github.com/weaveplatform/artifactweave/commit/c75fa5043f3b9513edc825ffc71f377729df0562) | `docs/research/recovery-point-rules.md` |
| REC-02 | [#2357](https://github.com/weaveplatform/artifactweave/issues/2357) | [#2423](https://github.com/weaveplatform/artifactweave/pull/2423) | [`295378e4f`](https://github.com/weaveplatform/artifactweave/commit/295378e4f26dd48981ddb3f952ae628b34fbc822) | `test/acceptance/features/restore_drill.feature` |
| REC-03 | [#2372](https://github.com/weaveplatform/artifactweave/issues/2372) | [#2480](https://github.com/weaveplatform/artifactweave/pull/2480) | [`15da5c2dd`](https://github.com/weaveplatform/artifactweave/commit/15da5c2dd4e0c29a020ea175e72ab9b93f4c6d88) | `docs/operations/backup-restore.md` |
| REC-04 | [#2358](https://github.com/weaveplatform/artifactweave/issues/2358) | [#2454](https://github.com/weaveplatform/artifactweave/pull/2454) | [`4270966fe`](https://github.com/weaveplatform/artifactweave/commit/4270966fedc2844d6e16293ce2b0f434fd9b79c2) | `TestUnitRestoredSenderIsRefused` |
| REL-01 | [#2359](https://github.com/weaveplatform/artifactweave/issues/2359) | [#2385](https://github.com/weaveplatform/artifactweave/pull/2385) | [`1b59404d9`](https://github.com/weaveplatform/artifactweave/commit/1b59404d976f71a209fb8b72f852132e9315a60c) | `TestUnitReleaseImageInputsSelectFull` |
| REL-02 | [#2360](https://github.com/weaveplatform/artifactweave/issues/2360) | [#2399](https://github.com/weaveplatform/artifactweave/pull/2399) | [`cf1a5b1c6`](https://github.com/weaveplatform/artifactweave/commit/cf1a5b1c62fb61e874c89e77ecdcb22d46f94021) | `TestAccImageFixtureDefaultModeBuildsCoverBinary` |
| REL-03 | [#2361](https://github.com/weaveplatform/artifactweave/issues/2361) | [#2400](https://github.com/weaveplatform/artifactweave/pull/2400) | [`496677f79`](https://github.com/weaveplatform/artifactweave/commit/496677f794c12a6693a303fbae22f2a6dd45803a) | `docs/operations/install.md` |
| REL-04 | [#2377](https://github.com/weaveplatform/artifactweave/issues/2377) | Pending | Pending | `docs/operations/monitoring.md` |
| RUN-01 | [#2362](https://github.com/weaveplatform/artifactweave/issues/2362) | [#2421](https://github.com/weaveplatform/artifactweave/pull/2421) | [`851b2e715`](https://github.com/weaveplatform/artifactweave/commit/851b2e715fa8096a9f0fad5a7a32a62e4b1be064) | `TestUnitServerConfig` |
| RUN-02 | [#2363](https://github.com/weaveplatform/artifactweave/issues/2363) | [#2480](https://github.com/weaveplatform/artifactweave/pull/2480) | [`15da5c2dd`](https://github.com/weaveplatform/artifactweave/commit/15da5c2dd4e0c29a020ea175e72ab9b93f4c6d88) | `TestAccEveryBodyRouteIsBounded` |
| RUN-03 | [#2364](https://github.com/weaveplatform/artifactweave/issues/2364) | [#2480](https://github.com/weaveplatform/artifactweave/pull/2480) | [`15da5c2dd`](https://github.com/weaveplatform/artifactweave/commit/15da5c2dd4e0c29a020ea175e72ab9b93f4c6d88) | `TestAccRunStaysReadyToServeDuringTheDelay` |
| RUN-04 | [#2373](https://github.com/weaveplatform/artifactweave/issues/2373) | Pending | Pending | `TestAccOverloadAnswersWhilePermitsAreHeld` |
| RUN-05 | [#2365](https://github.com/weaveplatform/artifactweave/issues/2365) | [#2483](https://github.com/weaveplatform/artifactweave/pull/2483) | [`6bd9ad4c3`](https://github.com/weaveplatform/artifactweave/commit/6bd9ad4c39ce97c628e08a86b2228fcd4a2723d1) | `TestAccStalledBodyIsEnded` |
| SEC-01 | [#2366](https://github.com/weaveplatform/artifactweave/issues/2366) | [#2401](https://github.com/weaveplatform/artifactweave/pull/2401) | [`79a92d2c3`](https://github.com/weaveplatform/artifactweave/commit/79a92d2c3c411aa80e1ac364e35ef0bac9b8631e) | `FuzzAQLParse` |
| SEC-02 | [#2367](https://github.com/weaveplatform/artifactweave/issues/2367) | [#2464](https://github.com/weaveplatform/artifactweave/pull/2464) | [`83db95b0b`](https://github.com/weaveplatform/artifactweave/commit/83db95b0b8380785a8a727025485ca912a978c25) | `FuzzReadFrame` |
| SEC-03 | [#2368](https://github.com/weaveplatform/artifactweave/issues/2368) | [#2402](https://github.com/weaveplatform/artifactweave/pull/2402) | [`40b8962be`](https://github.com/weaveplatform/artifactweave/commit/40b8962be1b0e2fa136c7d8f146716eeb080bf94) | `docs/security/threat-model.md` |
| SEC-04 | [#2369](https://github.com/weaveplatform/artifactweave/issues/2369) | [#2413](https://github.com/weaveplatform/artifactweave/pull/2413) | [`055ab5040`](https://github.com/weaveplatform/artifactweave/commit/055ab5040de9aba4f573d2a67107f479dba5230a) | `docs/security/threat-model.md` |
| SEC-05 | [#2374](https://github.com/weaveplatform/artifactweave/issues/2374) | Pending | Pending | `docs/security/threat-model.md` |
| SEC-06 | [#2370](https://github.com/weaveplatform/artifactweave/issues/2370) | [#2465](https://github.com/weaveplatform/artifactweave/pull/2465) | [`3276cf2db`](https://github.com/weaveplatform/artifactweave/commit/3276cf2db4795d72390686356b5365365b5ce833) | `TestAccRevocationConfigured` |

## Defects

See the [fuzz campaign results](../security/fuzz-campaigns.md). Reconcile the defect
list against the qualifying commit before signoff.

## Exit criteria

| Criterion | Evidence |
|---|---|
| Release tagged | pending QUA-02 |
| Fresh-instance Terraform apply | Await all 19 scenarios on the qualifying commit |
| Container smoke list | Await the release-image job on the same commit |

## Epic acceptance

Open until each epic has evidence on the selected commit.

## Merged-main gate

The hosted dispatch and local `GOWORK=off make gate` must use the same commit.

## Earlier phases

The following successful manual workflow runs were verified against GitHub.
All three commits are ancestors of `6bd9ad4c`.

| Phase | Run | Commit |
|---|---|---|
| P9b | [39969844281](https://github.com/weaveplatform/artifactweave/actions/runs/39969844281) | `0b2dd230` |
| P10 | [45191301585](https://github.com/weaveplatform/artifactweave/actions/runs/45191301585) | `425ce4de` |
| P15 | [47310122778](https://github.com/weaveplatform/artifactweave/actions/runs/47310122778) | `fd143e71` |

The [P11 local gate](https://github.com/weaveplatform/artifactweave/issues/1765#issuecomment-7105100500)
passed on `425ce4de9` with 95.1% coverage. Running
`git merge-base --is-ancestor <commit> 425ce4de9` returned 0 for P9b
(`0b2dd2303`) and the P10 revisions `f5b47d778`, `070e6e1b0` and `17a4f306e`.
The P9b real-client job 120469528442 and P10 native-client and Linux package
jobs 137750675673 and 137750675845 succeeded.

The [P16 local gate](p16-qualification.md) passed on `04582babf` with 95.0%
coverage. `git merge-base --is-ancestor fd143e71e 04582babf` returned 0.
The P15 multi-instance peers job 144964103208 succeeded.

The [P17 record](p17-qualification.md#merged-main-gate) records the successful
local gate and [hosted run 48281292907](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907).

## Tag blockers

| Item | Issue or pull request | State | Usable by a non-administrator | Tag blocker |
|---|---|---|---|---|
| T-WRK-02 | [#2408](https://github.com/weaveplatform/artifactweave/issues/2408) | Open | Yes | Yes |

## Inferred answers

Reconcile the [P19 comparison](https://github.com/weaveplatform/artifactweave/issues/216) with the final record.

## Receiving phases

P19 owns live comparison. P19a owns observation-dependent changes.
P36 owns backup commands and completeness scanning. P38 owns support bundles
and application-specific metrics.
