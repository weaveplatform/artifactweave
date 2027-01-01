# Implementation plan

This plan orders the work that turns the [research](../research/README.md) and the
[decision records](../research/decisions/README.md) into a working registry. Decision
records describe *what* and *why*. This file describes the *order*, the *tasks* and the
*exit criteria* that must hold before a phase counts as done.

Every phase is also subject to the [definition of done](definition-of-done.md). The
target package tree is in [repo-layout.md](repo-layout.md). Research baseline:
2026-10-12. Implementation status reviewed against merged `main` on 2026-10-21, after
the P8 exit PR #609. Format scope was expanded on 2026-10-22 in P9b; that planning
change is not an implementation claim. P9c completion was reconciled on 2026-11-04 against its retained merged-main and release qualification.

**Scope direction (2026-10-21):** only features superseded by newer capabilities may be
excluded. The former "cut from v1" items now have owners in P21 to P41; the
[capability roadmap](capability-roadmap.md) accounts for the gaps and the evidence needed
for any supersession. This expands planned scope, not current implementation status.

## Build status

Updated as phases land. "Done" means the exit criteria hold, the gate (95% merged total,
90% per package) passes and lint is clean.

| Phase | Status | Notes |
|---|---|---|
| P0 Foundations | Done (2026-10-12) | Docs set, config model, layouts, strict config, server with system endpoints, OpenAPI pipeline, Linux acceptance job, parity oracle (635 JFrog operations cached, 6 matched, 629 baseline gaps). Gate 97.2% merged; `jf rt ping` and the provider configure step verified |
| P1 Data model and API schemas | Done (2026-10-13) | Derived from the 637 cached JFrog blocks; full in-scope OpenAPI surface authored with our own field descriptions; parity baseline shrinks accordingly |
| P1b Enterprise products: specs and model | Done (2026-10-13) | 574 of 635 JFrog operations at parity, 0 divergent; the 61 in the baseline are Mission Control, MyJFrog, bridges and JFConnect only. Seven services; research 16, decisions 0021 to 0026; 27 new tables in research 15 |
| P2 Stores | Done (2026-10-13) | Store contracts for every entity in research 15 (27 concerns), in-memory reference store, SQLite and PostgreSQL stores over one dialect layer with 71 tables in five migrations, the `storetest` contract suite (62 subtests) passing on all four backends, `migrate up/down/version`, `keys rotate` with versioned master keys, durable S3 upload sessions; merged coverage 97.7%. Stale-upload reaping moves to the P3 GC task; build-info tables to P5 |
| P2b Cloud blob storage and mirroring | Done (2026-10-13) | GCS and Azure blob backends (epic #21) and mirroring blobs across clouds and regions (epic #22); design in research 18 and decisions 0027 and 0028. The mirror's storage administration (#18) landed after P3's storage endpoints (#48) |
| P3 Repositories, generic artifacts, CLI AQL shape | Done (2026-10-13) | Epic #52, issues #42 to #51. The `jf` round trip and the status-code table pass. The Terraform apply criterion moved to P4 (#69): the provider authenticates only with the Bearer tokens P4 issues, and its fixture validates in CI meanwhile |
| P4 Identity and authorization | Done (2026-10-14) | **M1**. Epic #86. Access tokens, the native permission evaluator, the legacy security and Access v2 identity APIs, roles, environments, key pairs and the permission APIs, checked by the route and principal matrix (#84), the JFrog CLI identity commands and the Terraform identity scenario (#85). OIDC token exchange (#83) is also implemented; the Docker token endpoint landed in P6 |
| P4b Reference deployments and CDN delivery | Done (2026-10-16) | Epics #113 (CDN delivery and download redirect), #189 (consistent reference deployments, contract v2) and #114 (reference deployments) done; decisions 0029 and 0030. `single-bucket`, `multi-region`, `geo-replicated` and `cdn` on AWS, GCP and Azure, plus `multicloud/mirror`, each proven on its real cloud; `azure/cdn` proves with the `test` lifecycle alone, for Front Door Premium's hourly fee. The `gcp/cdn` proof settled decision 0029's open fact: Cloud CDN passes the response overrides on a cache fill |
| P5 Full AQL, searches, build-info | Done (2026-10-16) | Epic #160; decisions 0012 and 0014, research 22. AQL over `items`, `builds` and `build.promotions` with the secondary domains, `$msp` and the `items.delete` and `properties.update` actions, compiled for SQLite and PostgreSQL; the GET searches; build-info publish, append, rename, delete, promotion and retention. The shared AQL cases give identical ordered rows on the reference evaluator and all three stores, and the JFrog CLI's build commands pass. `remote=1` upstream discovery is implemented by P9 #213; see [upstream searches](../operations/upstream-search.md) |
| P6 Docker/OCI | Done (2026-10-16) | Epic #217; research 23 and decision 0031. Repository-path routing on `/v2` and Artifactory's prefix with the subdomain option; the Bearer challenge and short-lived registry tokens (#221, #248); blobs with resumable uploads and cross-repository mount; manifests in Artifactory's storage layout; manifest lists and indexes with `subject` and the referrers API; tags, catalogs and deletes; Docker tags in the package index with tag retention; promote and parent manifest lists. The OCI distribution-spec v1.1.1 suite passes all four categories (73 pass, 6 skipped by design, decision 0031), and `docker`, `crane`, `oras`, `cosign`, `jf docker push/pull`, `jf rt build-docker-create` and `jf rt docker-promote` round-trip in acceptance (#229). With P7, milestone M2 |
| P7 npm, Go, Maven locals | Done (2026-10-19) | **M2** reached, with P6. Epic #261; research 24 to 27 and decisions 0032 to 0036. Format framework v2 with the `formattest` contract and the persistent work queue; npm packuments, publish, dist-tags, deprecate, unpublish, search, legacy login and logout, `api/npm/auth`, reindex and the strict-layout conversion; the GOPROXY reads and `jf go-publish`; Maven deploy rules, metadata at three levels, `snapshotVersionBehavior`, version tokens, `calculateMetadata`, `generatePom` and `maxUniqueSnapshots`, with the Gradle, Ivy and SBT layouts. npm 11 and 12, the `go` command, Maven 3.10 and 3.9, `jf npm`, `jf go-publish` and `jf mvn` round-trip in acceptance and the Terraform scenario applies the four repository types (#275, #284, #294, #295); `jf gradle` runs informationally. Web login (#262) and package signatures (#362) remain separately tracked follow-ups outside the completed P7 milestone |
| P8 PyPI, NuGet, Helm, Terraform locals | Done (2026-10-21) | Epic #526; research 28 to 32 and decisions 0037 to 0041. PyPI, NuGet v2/v3 with PDB symbol serving, classic/OCI Helm, Terraform module/provider registries and the remote state backend round-trip with their native clients. Shared REST deploy, copy, delete, trash restore and completed reindexes preserve format reads; JFrog's Terraform providers manage all seven P8 repository types (#560). Browser approval (`login.v1`) remains #262; pasted-token Terraform login is verified |
| P9 Remote repositories | Done (2026-10-22) | Shared source/HTTP/security/cache foundation, generic and native-format retrieval, [cache maintenance](remote-cache-maintenance.md), [Smart Remote synchronization](smart-remote.md), browsing, permission-safe upstream search (#213/#672), NuGet v2/symbols (#629), cached-package reindex (#700) and transitive AQL (#636) are implemented. The [all-15 public-upstream run](https://github.com/weaveplatform/artifactweave/actions/runs/39807833314) and [#708 merged-main full gate](https://github.com/weaveplatform/artifactweave/actions/runs/39810238539) passed. #487's runtime sharing completion belongs to P19a; P11 supplies project foundations |
| P9b Newly identified Artifactory formats | Done (2026-10-23) | [Run 39969844281](https://github.com/weaveplatform/artifactweave/actions/runs/39969844281) · #693. LuaRocks, NVIDIA NIM, Skills, Agent Plugins and Agent Packages have their documented repository classes and native paths. NIM's documented NGC model API and separate Docker pull are implemented; target runtime wire parity remains #216 |
| P9c Native package catalog coverage | Done (2026-11-04) | All 28 format tasks and #789/#791/#843/#844/#852/#853 follow-ups are merged. The [class/client matrix](package-format-matrix.md), [CI evidence](../testing/phase9c-ci-signoff.md) and [combined qualification ledger](../testing/phase9c-signoff.md) retain #810/#792's passing final merged-main and current-release gates. P29 to P33 must not count these implementations again |
| P9d Modular-monolith migration | Done (2026-11-11) | Behaviour-preserving move to the layout of [decision 0044](../research/decisions/0044-modular-monolith-migration.md); code was staged under `migration/` and promoted to `internal/`, and [p9d-path-map.json](p9d-path-map.json) maps each legacy path to its final one. The [Phase 9d qualification record](../testing/phase9d-signoff.md) holds [PRO-05](https://github.com/weaveplatform/artifactweave/issues/1104)'s merged-main, real-cloud and release evidence. |
| P10 Virtual repositories | Qualified on merged main | **M3**. [Run 45191301585](https://github.com/weaveplatform/artifactweave/actions/runs/45191301585) on `425ce4de9a68`. See [qualification and epic closeout](../testing/phase10-signoff.md), qualification evidence for [EPIC-QUA #1528](https://github.com/weaveplatform/artifactweave/issues/1528) |
| P11 Projects, events, cleanup and single replication | Done (2026-11-23) | Project APIs/authorization/sharing/quotas, typed events and durable consumers, 24 webhook subscription resources, package cleanup, single push/pull execution/status (#1763) and native/provider qualification (#1764) are merged. #1765 qualified merged main `425ce4de9a68`: the no-input [full workflow 45191301585](https://github.com/weaveplatform/artifactweave/actions/runs/45191301585) passed at 95.2% total coverage and literal `make gate` passed at 95.1%. Epic #1742 closure is the maintainer's; P19a owns observation-dependent completion |
| P12 Descriptor export, system configuration, LDAP | Done (2026-11-23) | XML export, base URL/reverse proxy/nginx, temporary loggers, baseline security and global hiding, GC/trash can, global quota, backups/mail/system message, LDAP connections/bind/group synchronization, NTLM and redirected proxy credentials and the seven provider resources are merged (#1825 to #1837, #1848, #1902, #1903). #1838 qualified merged main `b910ea869b65`: the no-input [full workflow 45277781762](https://github.com/weaveplatform/artifactweave/actions/runs/45277781762) passed at 95.2% total coverage and literal `make gate` passed at 95.1%, two load timeouts rerun once. #1905 (#1912) then made the XML `security` element follow 7.161.26's `SecurityType`, so the deprecated `artifactory_ldap_group_setting` no longer reads back, as on 7.x from 7.57.1; `artifactory_ldap_group_setting_v2` remains qualified. Epic closure is the maintainer's; #1908, #1873 and #1901 are open follow-ups; P36 owns XML POST and backup execution |
| P13 Peer trust and federated repositories | Qualified on merged main | Every PEER, FED and QUA task is merged; the [P13 qualification record](#p13-qualification-record) holds the final full workflow on `5c596519`; the passing literal `make gate` for P13 is the [P14 record](#p14-qualification-record)'s on `689f7bd1`, which contains all of P13; epic closure is the maintainer's |
| P14 Platform federation and topology | Qualified on merged main | Every AFED, TOPO and QUA task is merged ([#1999](https://github.com/weaveplatform/artifactweave/issues/1999)): Access Federation of users, groups, permissions, tokens, projects and environments on the `access` stream with its seven target operations; pfed followers and federations; Grid JPDs, topology and monitoring; and topology-linked federated repositories. The [P14 qualification record](#p14-qualification-record) holds the final full workflow and literal `make gate` on `689f7bd1`; epic closure is the maintainer's |
| P15 Release bundles v1 and Distribution | Qualified on merged main | [Qualification record](#p15-qualification-record) and backlog [#2074](https://github.com/weaveplatform/artifactweave/issues/2074) |
| P16 Cold storage archive and retention | Qualified on merged main | [P16 qualification record](p16-qualification.md) · [Operator guide](../operations/cold-storage.md) |
| P17 Workers | Qualified on merged main | **M4**. [P17 qualification record](p17-qualification.md) · [Workers guide](../operations/workers.md) · backlog [#2239](https://github.com/weaveplatform/artifactweave/issues/2239). Epic closure and M4 signoff are the maintainer's |
| P18 Hardening and release | Qualified on merged main | [Gate evidence](p18-qualification.md) · [v0.6.0](https://github.com/weaveplatform/artifactweave/releases/tag/v0.6.0) published and [verified](p18-qualification.md#release). Maintainer closeout in [QUA-02](https://github.com/weaveplatform/artifactweave/issues/2379). Epic closure remains with the maintainer |
| P19 Live Artifactory comparison and tidy-up | Not started | After P18. Observes Artifactory 7.x on a closed list of questions that affect security, stored data or a client, and changes artifactweave where it differs (#216) |
| P19a Observation-dependent compatibility | Implemented; qualification recorded, merged-main gate pending | [Qualification record](p19a-qualification.md). Project-scoped remotes #487, webhook delivery, test and troubleshooting #1766-#1769, cleanup path criteria and default ages #1770, the bundle v1 archive flag #2146 and Smart Archive search and restore #2230/#2231, built from the 7.161.26 source and docs with the remaining live items [I] on #216 |
| P20 Contract coverage | Skipped (2026-12-21) | No further work is planned. Merged before the skip: OpenAPI 3.1.0 specs with oapi-codegen v2.9.0 clients, every flat operation driven through its generated client, and five product fixes; the capability inventory was built and then removed (#2607) |
| P21 Browser and enterprise authentication | Qualified on merged main | Every ID, SAML, OAUTH, CRWD, HSSO and QUA task is merged. [Qualification record](p21-qualification.md) · [run 51380579662](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662) on `main` at `06899ba6f`, accepted by the maintainer in place of the local `make gate` |
| P22 SCIM and identity lifecycle | Implemented | Every task but QUA-03 is merged: the sixteen SCIM operations, group reconciliation, deactivation and revocation, and the scripted Okta and Entra clients and the Terraform resources that prove them. The maintainer dropped QUA-03, so there is no qualification record or dispatched full run. [Operator guide](../operations/scim.md) · baseline [#2679](https://github.com/weaveplatform/artifactweave/issues/2679) |
| P23 Evidence and provenance | Implemented | Every task is delivered: the nine Evidence operations for files, packages, builds and entities, verification against trusted keys and against Sigstore trust roots and signer rules, the evidence queries over GraphQL, a repository's key pair operations, npm attestations, the Go checksum database and PyPI provenance, and evidence kept with its subject through copy, move, deletion, archive and federation. The owner planned no qualification record (decision 65): each task carries its proof in CI. [Operator guide](../operations/evidence.md) · baseline [#2754](https://github.com/weaveplatform/artifactweave/issues/2754) |
| P24 Lifecycle and release bundles v2 | Not started | Stages, immutable releases, promotion, v2 distribution and cleanup |
| P25 AppTrust and policy governance | Not started | Applications, versions, binding, approvals and Unified Policy |
| P26 Security scanning and intelligence | Not started | Xray, SBOM, vulnerability/license analysis, Catalog/OneModel and reports |
| P27 Advanced Security and Curation | Not started | Contextual analysis, admission policies, PTC and package rerouting |
| P28 Existing ecosystem and core API completion | Not started | #362, #523; protocol/client/search/build gaps from P5 to P8 |
| P29 Linux package repositories | Delivery accelerated to P9c | Alpine, Debian, RPM and Opkg requirements are owned by #757 to #760; P29 must not double-count their delivery |
| P30 Language package repositories | Delivery accelerated to P9c | Cargo, Composer, Gems, Pub, Swift, Hex and Bower requirements are owned by #762 to #768 |
| P31 Native build and plugin repositories | Delivery accelerated to P9c | Conan, CocoaPods, Bazel modules, P2, JetBrains and AI editor extensions requirements are owned by #770 to #775 |
| P32 Data and model repositories | Delivery accelerated to P9c | Conda, CRAN, Hugging Face ML and Machine Learning requirements are owned by #777 to #780 and #789 |
| P33 Automation and source repositories | Delivery accelerated to P9c | Ansible, Chef, Puppet, Vagrant, VCS, Git LFS and Nix requirements are owned by #782 to #788 |
| P34 Database portability | Not started | MySQL, dialect/migration equivalence and supported-engine inventory |
| P35 High availability | Not started | Shared sessions, distributed work, failover and rolling upgrades |
| P36 Migration, backup and recovery | Not started | Artifactory/Access import/export, XML POST and coordinated recovery |
| P37 Advanced replication and interoperability | Not started | Multi-push, event/checksum replication, statistics synchronisation with its `BEFORE_STATISTICS_REPLICATION` call site, and cross-vendor contracts |
| P38 Operations and external integrations | Not started | IAM, Vault, logs, metrics, support, key administration and queued-work controls |
| P39 Web console | Not started | Repository, identity, governance and operations workflows |
| P40 Estate and hosted-service integrations | Not started | Mission Control, MyJFrog, JFConnect, bridges and Pipelines replacement/integration |
| P41 Expanded platform qualification | Not started | Full capability, security, migration, HA and live-comparison sign-off |

## Remaining follow-ups after P8

All P8 tasks and its milestone are complete. The following open issues describe real
remaining work; completion of P8 does not close them. This is the backlog disposition as
of 2026-10-21, separate from the dated exit evidence above.

| Issue | Current state and next dependency |
|---|---|
| [#213: upstream version searches](https://github.com/weaveplatform/artifactweave/issues/213) | P9 task 5 implemented: authoritative Maven metadata and bounded layout listings, cache-only aliases, current visibility and failure policy; [behavior and live-capture obligations](../operations/upstream-search.md) |
| [#487: project-scoped remotes](https://github.com/weaveplatform/artifactweave/issues/487) | P9 source design and merged P11 authority/role foundations are delivered; P11 owns documented project administration and standard sharing, while P19a delivered project-aware connection, discovery and retrieval ([record](p19a-qualification.md)) |
| [#362: npm package signatures](https://github.com/weaveplatform/artifactweave/issues/362) | P28 owns local ECDSA signing, key discovery and native `npm audit signatures` acceptance; it can be pulled forward independently of P9 |
| [#262: browser approval login](https://github.com/weaveplatform/artifactweave/issues/262) | P21 owns shared npm web login and Terraform `login.v1` with PKCE. P7 legacy npm login and P8 Terraform pasted-token login are implemented |
| [#303: anonymous registry acceptance](https://github.com/weaveplatform/artifactweave/issues/303) | The `security.anonAccessEnabled` prerequisite is implemented. Native Docker/crane acceptance uses fresh credentials and explicit anonymous Read, including push refusal and grant revocation; required Linux CI qualifies the scenarios. Shared request cancellation #1816 is a separate actionable fix, not a dependency on completing the P18 wave |
| [#523: JFrog Maven 3.10 acceptance](https://github.com/weaveplatform/artifactweave/issues/523) | Delivered: `jf mvn` runs on the runner's Maven 3.10 with the JFrog Maven extractor 2.44.1 that `jf` 2.131.0 downloads, the first release that starts there |
| [#216: live Artifactory comparison](https://github.com/weaveplatform/artifactweave/issues/216) | P19, after P1 to P18. Its sub-issues hold the questions; its comments are background |

## Milestones

| Milestone | Reached after | Demonstrable outcome |
|---|---|---|
| M1 walking skeleton | P4 | `jf rt ping/u/dl/s/del/cp/mv/sp` against generic repos, and `artifactory_local_generic_repository`, `artifactory_user`, `artifactory_group`, `artifactory_scoped_token`, `platform_permission` apply, plan clean, destroy. SQLite and local disk only |
| M2 first ecosystems | P7 | Docker (repository-path method, OCI conformance green), npm, Go and Maven local repositories work with their native clients |
| M3 proxy and virtual | P9b and P10 | The original eight format families resolve through remote and virtual repositories; P9b's five new types pass their documented class and native-client exits, including LuaRocks virtual resolution |
| M4 peer services and distribution | P17 | Federated repositories converge across three artifactweave peers; users and permissions federate; a release bundle is signed, distributed to an edge peer and verified; an archive policy moves packages to the cold tier and restores them; TypeScript Workers run on download and create events |
| Release hardening | P18 | Everything above plus the delivered P11 project/event/subscription-administration/cleanup/single-replication scope, build-info, hardening, signed binaries and a container image; P19a owns observation-dependent completion |
| M5 enterprise identity | P22 | Browser/native login and external authentication work; SCIM provisioning/deactivation changes effective access |
| M6 supply-chain governance | P27 | Evidence, releases, applications, security findings and admission decisions compose into a verified release workflow |
| M7 ecosystem coverage | P33 | Every inventoried package type has native-client proof for its supported repository classes |
| M8 operational resilience | P38 | Database portability, HA, recovery, replication and operator integrations have failure/recovery evidence |
| M9 platform workflows | P40 | Console and estate/integration workflows produce real, authorized outcomes |
| M10 expanded qualification | P41 | Every capability on the [roadmap](capability-roadmap.md) is implemented or has evidenced supersession and migration; no unowned gaps remain |

The original P18 target was named `v0.1.0-rc`. Release automation and packaging landed
earlier, and [v0.1.0](https://github.com/weaveplatform/artifactweave/releases/tag/v0.1.0)
was published on 2026-10-19. That tag does not imply P18 completion; the release version
for the hardening milestone must be selected when it is reached.

The hardening milestone shipped as [v0.6.0](https://github.com/weaveplatform/artifactweave/releases/tag/v0.6.0) on 2026-12-16.

## Sequence at a glance

```mermaid
flowchart LR
  P0[P0 Foundations] --> P1[P1 Data model + API schemas]
  P1 --> P2[P2 Stores]
  P2 --> P3[P3 Repos + generic + CLI AQL]
  P3 --> P4[P4 Identity + authz]
  P4 --> P5[P5 Full AQL + build-info]
  P4 --> P6[P6 Docker/OCI]
  P4 --> P7[P7 npm, Go, Maven]
  P4 --> P8[P8 PyPI, NuGet, Helm, Terraform]
  P4 --> P4b[P4b Reference deployments + CDN]
  P6 --> P9[P9 Remote]
  P7 --> P9
  P8 --> P9
  P9 --> P9d[P9d Modular-monolith migration]
  P9d --> P10[P10 Virtual]
  P5 --> P11[P11 Projects, events, cleanup, single replication]
  P10 --> P11
  P11 --> P12[P12 Descriptor, system config, LDAP]
  P11 --> P13[P13 Peer trust + federated repos]
  P4 --> P14[P14 Platform federation + topology]
  P13 --> P14
  P13 --> P15[P15 Release bundles + Distribution]
  P11 --> P16[P16 Cold storage]
  P11 --> P17[P17 Workers]
  P12 --> P18[P18 Hardening + release]
  P14 --> P18
  P15 --> P18
  P16 --> P18
  P17 --> P18
  P4b --> P18
  P18 --> P19[P19 Live Artifactory comparison]
  P19 --> P19a[P19a Observation-dependent compatibility]
```

**Critical path:** P0 → P1 → P1b → P2 → P3 → P4 → P6 → P9 → P9d → P10 → P11 → P13 → P15 → P18 → P19 → P19a.

**Parallel lanes:** P16 and P17 run beside P13 to P15 once P11 has landed; P12 runs
beside all of them. P5 runs beside P6 to P8. P6, P7 and P8 are independent of each other
once P4 has landed (publishing needs credentials). P9 can start as soon as one format
exists. P4b runs beside P5 to P8 once P4 has landed: its CDN work builds on the blob
backends of P2b, and its scenarios on the Terraform job from P4.

## Expanded scope and sequencing

The former "cut from v1" list is replaced by the
[capability ownership table](capability-roadmap.md#p21-onward-capability-ownership).
SAML, SCIM, Crowd, HTTP-SSO, Lifecycle, release bundles v2, Evidence, AppTrust, Xray,
additional package ecosystems, UI, HA, databases and integrations are in scope.
Only a documented replacement and migration can justify excluding an older interface.
API-key creation is such a narrow case; an entire capability is not removed merely
because one implementation or protocol is old.

P9 to P19 keep their delivery order with the revised independently completable P11 scope. P19a follows P19 for the deferred observation-dependent implementation. P20 was skipped on 2026-12-21, so the expanded
lanes start after P19a. P21/P22, P23 to P27, P28 to P33 and P34 to P38 are
separate lanes once their named prerequisites hold; the numbering is not a requirement
to serialize independent work. P39/P40 integrate the services and P41 qualifies the
complete expanded scope. Earlier implementation of an independent gap is welcome,
provided its phase and issue keep the evidence and dependencies.

```mermaid
flowchart LR
  P19 --> P19a[Observation-dependent compatibility]
  P19a --> P21[Enterprise authentication] --> P22[SCIM]
  P19a --> P23[Evidence] --> P24[Lifecycle and RBv2] --> P25[AppTrust]
  P19a --> P26[Security intelligence] --> P27[Advanced Security and Curation]
  P23 --> P26
  P25 --> P27
  P19a --> P28[Existing ecosystem gaps]
  P19a --> Formats[P29-P33 Additional ecosystems]
  P19a --> P34[Database portability] --> P35[HA]
  P19a --> P36[Migration and recovery] --> P37[Advanced replication]
  P35 --> P37
  P19a --> P38[Operations and integrations]
  P22 --> P39[Web console]
  P25 --> P39
  P38 --> P39
  P37 --> P40[Estate and hosted integrations]
  P38 --> P40
  P39 --> P41[Expanded qualification]
  P40 --> P41
  P27 --> P41
  Formats --> P41
```

The diagram shows the major work streams; each phase below names its full prerequisites
and integration dependencies. This is a planning baseline, not a claim of effort estimates. Each phase is split into
research/contracts, implementation, native acceptance and sign-off PRs. A family whose
initial scope proves too large is split into more phases; splitting a phase cannot discard
its capabilities. [Decision 0042](../research/decisions/0042-capability-scope-and-supersession.md)
and the [definition of done](definition-of-done.md) govern changes to this scope.

---

## P0: Foundations

Decisions: [0001](../research/decisions/0001-mirror-the-jfrog-api-surface.md),
[0002](../research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md),
[0003](../research/decisions/0003-repository-model.md),
[0015](../research/decisions/0015-testing-and-acceptance.md).

**Tasks**
1. `make init NAME=artifactweave`; this documentation set; `CODEOWNERS`.
2. `internal/artifacts/api/repo`: the `Config` model with every field in [research 03](../research/03-repository-configuration-model.md), JSON round-trip that accepts the string-typed booleans JFrog documents per rclass and writes booleans, validation (key syntax, rclass and packageType sets, virtual members exist, `defaultDeploymentRepo` is a member, `projectKey` implies `environments`).
3. `internal/artifacts/core/layout`: pattern engine for `repoLayoutRef` tokens with the bundled layouts and the Maven-2 integration-revision regexes.
4. `internal/app/config`: strict app YAML, flag > env > file precedence, unknown keys rejected, `config validate`.
5. `internal/app/router.go`: chi router, request id, slog access log, recovery, body limits, the per-surface errors table, the base-URL resolver middleware, content-type normalisation for `+json` vendor types and `application/yaml`.
6. `api/*.openapi.yaml` skeletons with `GET /artifactory/api/system/{ping,version,license}`, `GET /artifactory/api/v1/system/{readiness,liveness}`, `GET /access/api/v1/system/{ping,version}`, `GET /router/api/v1/system/health`, `POST /artifactory/api/system/usage`, `POST /jfconnect/api/v1/backoffice/metrics/log`; `make generate` and the drift check; `TestAccOpenAPIFieldDescriptions`; `TestAccHandwrittenRoutesNotGenerated`.
7. `internal/layout` import-tier test.
8. `test/acceptance` skeleton: godog, `-cover` binary, pinned tool binaries (`jf`, `terraform`), the Linux `acceptance` job added to the coverage and gate `needs`; `test/terraform` with a pre-populated provider mirror.
9. `docs/security/threat-model.md` skeleton (done), `docs/operations/*` skeletons (done).
10. Parity oracle: `internal/devtools/specoracle` and `tools/specoracle` cache JFrog's embedded OpenAPI blocks under the gitignored `.specoracle/`, compare them with `api/*.openapi.yaml`, and `TestAccSpecParity` holds `api/parity-baseline.json` as the accepted-gap list; the `parity` CI job runs it ([research 01](../research/01-jfrog-api-landscape.md#parity-oracle)).

**Exit criteria**
- `make gate` green on the three OS runners plus the Linux acceptance job.
- `jf rt ping` returns `OK` with the pinned JFrog CLI (verified 2026-10-12 with jf 2.126.0).
- `terraform plan` with `provider "artifactory"` configured and a `data "artifactory_repositories"` block gets through the provider's configure step: the server log shows `GET /artifactory/api/system/version` and `POST /artifactory/api/system/usage` answered 200 before the data read fails with the Artifactory 404 envelope (verified 2026-10-12 with provider 12.11.14; the provider sends the path with a trailing slash, and the read itself waits for P4's access tokens, #69).
- The layout test fails when a forbidden import is added deliberately.

## P1: Data model and API schemas

Decisions: [0001](../research/decisions/0001-mirror-the-jfrog-api-surface.md),
[0002](../research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md),
[0020](../research/decisions/0020-domain-model.md).

The user's direction after P0: do not build a database before the data model is clear,
and the crawl gives us that model. This phase turns the 637 cached JFrog operation
blocks into (a) a documented domain model and (b) the complete in-scope REST API
schema with our own field descriptions, so the field semantics shape the server
features before any store is written.

**Tasks**
1. `specoracle inventory`: a generated inventory of every named schema, field, enum,
   parameter and operation in the cache (`api/oracle-inventory.json`,
   [research 14](../research/14-data-model-inventory.md)). Facts only; no JFrog prose.
2. [Research 15, data model](../research/15-data-model.md) and
   [decision 0020](../research/decisions/0020-domain-model.md): wire entities per
   family, identity and mutability, server-owned fields, relationships, and the derived
   storage model that P2 implements. Contradictions with `internal/artifacts/api/repo` are fixed in
   `internal/artifacts/api/repo`.
3. Spec tooling: `specoracle scaffold` (draft fragments from the cache with
   `TODO(author)` descriptions and `x-oracle-source` links), `openapi-bundle`
   (per-family fragments under `api/src/<service>/` merged into the three bundled
   specs), `stubgen` (every generated strict interface method answers 501 until
   implemented), all wired into `make generate` and the drift check.
4. Author the full in-scope surface family by family (tiers in
   [research 10](../research/10-scope-and-tiers.md)): repositories, artifacts and
   storage, searches, replication, trash, package-type APIs, legacy security, Access
   users/groups/permissions/tokens/roles/environments/OIDC, projects, webhooks, cleanup
   policies, system and configuration, build-info. Every field and parameter gets a
   description per [api-description-conventions](api-description-conventions.md) that
   states presence, defaults, server ownership and create/update rules; these are the
   behavioural contract the handlers implement. Families outside P1's initial schema
   boundary received only 501/404 stubs; their delivery is now owned by P13 to P41.
5. ~~Domain types with `x-go-type` bindings for every entity~~ **Moved to P2 task 1
   (correction, 2026-10-13).** Binding every wire schema to a domain type contradicts
   [decision 0020](../research/decisions/0020-domain-model.md), which keeps one internal
   representation per entity with converters to the legacy, Access and YAML wire
   forms. Binding is right only where the wire and internal shapes coincide, which is
   the repository configuration (`RepositoryConfiguration` is bound to `repo.Config`).
   The generated wire models in `internal/platform/gen` and `pkg/client` are the P1
   deliverable; the internal domain types are designed with the store contracts at the
   start of P2, before any SQL, so the model still precedes the database.

**Exit criteria**
- `make parity` reports zero *missing* and zero *divergent* operations for every
  family in P1's initial scope; the baseline lists families assigned beyond P1, and `TestAccSpecParity`
  is promoted to a required check.
- `TestAccOpenAPIFieldDescriptions` passes with no `TODO(author)` left in a bundled spec.
- `make generate` compiles with the 501 stubs; the acceptance suite still passes; the
  gate stays green.
- Research 15 reviewed against the inventory: every entity the specs reference has a
  row, and the storage model section names every table P2 will create.

**Outcome (2026-10-13): done.**
- Parity: 407 of 635 JFrog operations matched, **0 divergent, 0 missing in scope**.
  The 228 operations in the baseline at that date belonged to products beyond P1's scope: Distribution
  and release bundles v1 (75), cold storage archive and retention (30), federated
  repositories (22), platform federation and topology (25), Mission Control (19),
  MyJFrog (19), bridges (17), Workers (15), JFConnect (6). `TestAccSpecParity` is in the
  gate's `needs`.
- Specs: 16 authored fragments under `api/src/`, bundled into three documents with
  211 Artifactory paths plus the Access and Event surfaces; every field and parameter
  described per the conventions; no `TODO(author)` or `x-draft` left. Unverified
  semantics carry `x-unverified: true` for capture against a live Artifactory.
- Generated: strict chi servers and clients for all three services; every
  unimplemented generated operation answers 501 (`TestAccUnimplementedOperationsAnswer501`),
  and every hand-written operation without a handler answers 501 from the embedded
  spec, never 404.
- Gate: lint 0 issues, unit and acceptance green, merged coverage 96.6%.
- Corrections made while closing the phase: the parity comparator now merges JFrog
  pages that document variants of one route (deploy, deploy by checksum and deploy
  from archive; replication update and bulk enable/disable), which had made the
  report nondeterministic; the spec models those as one route each, with the
  `/checksum` documentation alias marked `x-not-routed`; item routes exclude the
  reserved repository key `api`; union-typed query parameters are typed as strings
  because the generator cannot bind them; `internal/artifacts/api/repo` gained `UnmarshalJSON`, the
  federated `priorityResolution` boolean, and class checks for `terraformType` and
  proxy fields; research 15 gained the `leases` and `vault_configs` tables; task 5
  moved to P2 (above).

## P1b: Enterprise products, specs and model

Decisions: [0021](../research/decisions/0021-peer-trust-and-sync-protocol.md) to
[0026](../research/decisions/0026-workers-runtime.md); research
[16](../research/16-enterprise-products.md).

On 2026-10-13 the user brought five products into scope: Distribution and release bundles
v1 (75 operations), cold-storage archive and retention (30), platform federation and
topology (25), federated repositories (22) and Workers (15). Following the rule set in P1
(no database before the model is clear), their specs and data model are completed before
P2 so the stores create their tables from the start. Decisions taken with the user:
artifactweave-to-artifactweave peers only (management APIs stay JFrog-compatible, the
instance-to-instance protocol is ours); Workers run TypeScript through esbuild and goja
in-process; cold storage is a second blob tier in the same instance; all of it ships in
v0.1.

**Tasks**
1. Tooling for any number of services: the service list is derived from
   `api/src/<service>/info.yaml` in the oracle tool, the Makefile and the embedded spec
   package; new services `distribution`, `worker`, `pfed` and `grid` with their own error
   envelopes (`apierror.ProfileJFrogDistribution`, `apierror.Flat`); the blanket prefix stubs for
   those products are replaced by per-operation routes.
2. Research 16 and decisions 0021 to 0026; amendments to 0001, 0003, 0017 and 0020;
   research 10, 12 and 15 updated.
3. Specs for the 167 operations, same workflow and conventions as P1.

**Exit criteria**
- `make parity` reports 0 divergent and exactly 61 missing operations, all Mission
  Control, MyJFrog, bridges and JFConnect.
- Description, 501 and hand-written route tests pass across all seven specs; the gate
  stays green.
- Research 15 section 4 names every table P2 creates for these products.

**Outcome (2026-10-13): done.**
- Parity: 574 of 635 operations matched, 0 divergent, 61 missing (MyJFrog 19, Mission
  Control 19, bridges 17, JFConnect 6). Generated: 557 operations across seven services,
  every one answering 501 in its product's documented envelope until implemented
  (`TestAccUnimplementedOperationsAnswer501` compares each body with the envelope table).
- New envelopes: `apierror.ProfileJFrogDistribution`, `apierror.Flat` (pfed, grid) and
  `apierror.ProfileArtifactoryLegacy` (cold storage retention, import and export).
- Every spec-sweeping test, the parity test and the generated-mux check now derive the
  service list from the bundled specs, and a guard fails when a new service is missing
  from the mux check.
- Gate: lint 0 issues, unit and acceptance green, merged coverage 97.1%, generation
  reproducible.
- Carried forward: decision 0021 defines artifactweave's own peer API under
  `/artifactweave/peer/v1/`; it gets its own `api/src/peer/` spec as P13's first task.
  Several shapes JFrog leaves undocumented carry `x-unverified` (release bundle creation
  body, distribution status lists, worker test body, archive search criteria) for capture
  against a live instance.

## P2: Stores

Decisions: [0004](../research/decisions/0004-storage-sql-metadata-and-blobs.md),
[0017](../research/decisions/0017-sealed-columns-and-master-key.md).

**Tasks**
0. Domain types (each module's `core/model`): the internal domain types for every entity
   in [research 15](../research/15-data-model.md) section 2, with converters to and from
   the generated wire models (`internal/platform/gen`) and table-driven round-trip tests
   per wire form (legacy, Access, YAML descriptor). Written and reviewed before task 1
   so the store contracts are expressed in these types.
1. Store contracts in each module's `core/port` (`Repos`, `Items`, `Properties`, `Stats`, `Principals`, `Groups`, `Permissions`, `Tokens`, `Projects`, `Webhooks`, `Policies`, `Runs`, `Packages`) with `Tx`, sentinel errors and keyset cursors; `internal/app/adapters/inmem`.
2. `internal/app/adapters/sql` dialect layer; `sqlite` (modernc, WAL, single writer) and `postgres` (pgx stdlib); embedded migrations; `artifactweave migrate up|down|version`.
3. `internal/platform/blob` contract: `BeginUpload / Append / Commit(digest) / Abort`, `Open` returning `io.ReadSeekCloser`, `PresignGet`, `Delete`, `Stat`; `fs` backend (temp dir per upload id, rename on commit) and `s3` backend (multipart upload id persisted through the store, path-style option for MinIO); checksum index by sha256, sha1 and md5.
4. `internal/platform/crypt`: keyring, sealed columns with purpose and row AAD, `artifactweave keys rotate`.
5. `storetest` and `blobtest` contract suites.

**Exit criteria**
- Contract suites pass on inmem, SQLite (memory and file), PostgreSQL and on fs and MinIO in the Linux jobs, and skip cleanly on macOS and Windows.
- Migration tests apply up, down, up per dialect.
- A sealed value round-trips and is unreadable with the wrong key.

**Outcome (2026-10-13): done.**
- Store contracts (each module's `core/port`): one interface per concern (content, identity,
  operations, peers and federation, enterprise products) over the domain types (each module's
  `core/model`), with `Tx`, `AfterCommit`, sentinel errors and keyset cursors; `kernel.Normalise`
  defines what a stored value reads back as (UTC microseconds, millisecond durations).
- `internal/app/adapters/inmem` (reference), `internal/app/adapters/sql` with `sqlite` (modernc, WAL,
  immediate transactions; file and in-memory) and `postgres` (pgx); 71 tables, identical in both
  dialects. Differences from research 15's table list are recorded in its section 4.1.
- `internal/app/storetest`: 62 contract subtests passing on inmem, SQLite file, SQLite memory and
  PostgreSQL 17 (testcontainers, skipped without Docker), plus SQLite fault-injection tests per
  group. Every PostgreSQL contract run rolls all migrations back and applies them again.
- Sealed columns: one registry drives `Store.Reseal`; `artifactweave keys rotate` re-seals under
  the newest key version (`master_key` with a `vN:` prefix, `master_key_previous` during the
  rotation), verified over a populated store on both dialects, and a test fails when a store seals
  a purpose the registry misses.
- `artifactweave migrate up|down [--to N]|version`; `s3.StoreStates` persists S3 multipart
  sessions in the `uploads` table.
- The MinIO contract run now uses Chainguard's MinIO image pinned by digest: `minio/minio` is no
  longer published on Docker Hub, so the suite had never run.
- Dependency bumps for govulncheck: `golang.org/x/text` v0.41.0, `golang.org/x/crypto` v0.56.0,
  `github.com/moby/go-archive` v0.3.0. The remaining findings are in the Go 1.27.1 standard
  library and clear with Go 1.27.2, which CI installs.
- Moved on: stale upload reaping (the store side, `UploadStore.Stale`, exists) goes to the P3 GC
  task; the build-info tables go to P5 with a new migration once a live capture fixes their shape.

## P2b: Cloud blob storage and mirroring

Decisions: [0027](../research/decisions/0027-cloud-blob-backends.md),
[0028](../research/decisions/0028-blob-mirroring.md); research
[18](../research/18-cloud-blob-storage.md).

Requested on 2026-10-13: Google Cloud Storage and Azure Blob Storage beside S3 with the
same resumable multipart uploads, and an option to mirror every blob into several stores
across clouds and regions in parallel. The work is tracked as GitHub issues, one PR each:

- Epic #21, cloud backends:
  - research and decision (#7);
  - a shared upload-session layer with per-instance upload rows (#8);
  - `internal/platform/blob/gcs` (#9);
  - `internal/platform/blob/azure` (#10);
  - configuration (#11);
  - an opt-in real-cloud conformance workflow (#12).
- Epic #22, mirroring:
  - decision (#13);
  - named stores and mirror configuration (#14);
  - the `blob_replicas` index (#15);
  - `internal/platform/blob/mirror` with quorum writes and failover reads (#16);
  - the repair worker (#17);
  - per-member administration once P3 serves the storage endpoints (#18);
  - a cross-cloud scenario on Linux CI (#19).

**Exit criteria**
- `blobtest.Run` passes on each backend's fake everywhere and on its emulator on Linux.
- The mirror keeps accepting uploads with one member down and repairs the missing copy.
- Coverage is at least 95% total and 90% per package.

## P3: Repositories, generic artifacts, CLI AQL shape

Decisions: [0003](../research/decisions/0003-repository-model.md),
[0004](../research/decisions/0004-storage-sql-metadata-and-blobs.md),
[0012](../research/decisions/0012-search-and-aql.md),
[0018](../research/decisions/0018-package-index.md).

**Tasks**
1. Repositories API ([research 02](../research/02-artifactory-core-api-inventory.md) A1) including batch endpoints, `existence`, `configurations`, v2 reads, exact status codes.
2. Items: deploy with checksum headers and matrix properties, checksum deploy, explode archive, folder create, download with `Range` and `Accept-Ranges`, delete, file and folder info, `?list`, `?stats`, `?lastModified`, `?properties`, `?permissions`, set, delete and PATCH properties, copy and move with `dry` and `suppressLayouts`, archive entry download, folder archive download, `zap`, `storageinfo`, trash can and restore, GC (including reaping stale upload sessions found through `UploadStore.Stale`, deferred from P2), `.sha1/.md5/.sha256` sidecars served from metadata and validated per `checksumPolicyType`, matrix-param resolution on GET.
3. `GET /api/v1/uploads/config`. It answered `{"supported":false}` until the JFrog CLI multipart protocol landed (#91) and now answers `true`.
4. Package-index skeleton and the `generic` format handler.
5. `internal/artifacts/core/aql` limited to the CLI's query shape (`items.find` with `$or`/`$and`, `$match`, `$ne`, `@prop`, `type`, `include`, `sort`, `offset`, `transitive`, `limit`), with fixtures captured from `jf rt s/dl/del/cp/mv/sp` and run on both dialects.
6. Minimal admin Basic auth and the seeded `admin`, `anonymous`, `readers`, `Anything`, `Any Remote` principals and targets; `artifactory-build-info` repo.
7. YAML descriptor PATCH for `localRepositories`, `remoteRepositories`, `virtualRepositories`, `federatedRepositories`, `proxies`, `propertySets`, `repoLayouts` with null deletes; `artifactweave config apply`.

**Tracking.** Epic #52 holds one GitHub issue per PR:
1. Open the metadata store and blob store in `serve` (#42).
2. Basic auth and the seeded principals (#43).
3. Repositories API (#44).
4. Deploy and download generic artifacts (#45).
5. Storage API: item info, listings and properties (#46).
6. Copy, move and archives (#47).
7. Trash can, garbage collection, storage summary and zap (#48), then the mirror's storage administration (#18).
8. AQL for the JFrog CLI's query shape (#49).
9. Descriptor PATCH and `artifactweave config apply` (#50).
10. The exit checks: the JFrog CLI round trip and the Terraform job (#51).

**Exit criteria**
- `jf rt u/dl/s/cp/mv/del/sp` round-trip a tree, including a checksum-deploy hit for a file over 10 KiB and a split download. Met: `round_trip.feature` (#51).
- Moved to P4 (#69): `artifactory_local_generic_repository` and `artifactory_item_properties` apply, plan clean, destroy. The provider authenticates only with a Bearer access token, which P4 issues. Met in P4 (#69).
- The status-code table test covers every route in this phase. Met: the guard in `internal/app/status_test.go` fails while an implemented route has no row.

## P4: Identity and authorization

Decisions: [0005](../research/decisions/0005-authentication-and-tokens.md),
[0006](../research/decisions/0006-authorization-native-permission-model.md),
[0019](../research/decisions/0019-human-authentication-tiers.md).

**Tasks**
1. Legacy security shims: `/api/security/users|groups|permissions`, `/api/v2/security/permissions` (POST create 201, PUT replace 200, HEAD), `lockedUsers`, `unlockUsers` in both forms, `userLockPolicy`, `passwordExpirationPolicy` with real JSON types, `encryptedPassword`, keypairs (POST 201) and the per-repo key assignment, certificates, legacy token create/list/revoke, API-key shims.
2. Access v2 users, groups, permissions with cursors; tokens v1 (create 200 with `token_id`, list, get, revoke by id and by value, default expiry); roles; environments; `basic_authentication_enabled`; password policy (204).
3. JWT access tokens with the RawStdEncoding-safe payload, reference tokens, refresh tokens, Docker token endpoint.
4. Native evaluator: admin, permission targets in the three wire formats over one internal shape, `ANY` targets, Ant patterns, groups, token scope narrowing, anonymous.
5. Route × principal matrix tests including `anonymous`.
6. OIDC token exchange for CI workload identity (#83, decision 0019, research 21):
   providers, identity mappings and `POST /access/api/v1/oidc/token`. Outside the exit
   criteria. Done: `oidc.feature` with the real `jf eot`, and
   `deploy/artifactweave/terraform/oidc` in the `terraform` job.

**Exit criteria**
- `artifactory_user`, `artifactory_managed_user`, `artifactory_group`, `platform_permission`, `artifactory_permission_target`, `artifactory_scoped_token`, `artifactory_keypair`, `platform_group` apply, plan clean, destroy. Met: `deploy/artifactweave/terraform/identity` in the `terraform` job (#85). `artifactory_permission_target` is a stub in provider 12.11.14 that fails every operation with "deprecated. Use platform_permission instead", so the scenario reads the permission back through its data source.
- `jf rt user-create`, `group-create`, `permission-target-create`, `access-token-create` and `jf c add` with the created token work. Met: `identity_exit.feature` (#85), with `security.feature`, `permissions.feature` and `tokens.feature`.
- A token scoped to one repository cannot read another. **M1.** Met: `identity_exit.feature` (#85), where the token's `jf rt dl` from the other repository fails and its GET answers 403.
- Moved from P3 (#69): the `terraform` CI job mints an admin access token and runs `make terraform TERRAFORM_MODE=apply`. `artifactory_local_generic_repository` and `artifactory_item_properties` apply, `terraform plan` is empty, then destroy, and the job's coverage joins the gate. Met: the `terraform` job (#69), after the repository API started writing its flags as JSON booleans and listing no environments as `[]`.

## P4b: Reference deployments and CDN delivery

Decisions: [0029](../research/decisions/0029-cdn-delivery-and-download-redirect.md),
[0030](../research/decisions/0030-reference-deployments.md); research
[19](../research/19-cdn-and-download-redirect.md) and
[20](../research/20-reference-deployments.md).

Requested on 2026-10-14, after the Terraform apply job (#109) showed that the
`downloadRedirect` and `cdnRedirect` flags were stored but barely used:
- CDN delivery on all three clouds, on self-hosted instances;
- every Terraform root the Makefile uses moved under `deploy/`, as documented reference
  deployments per cloud and scenario that artifactweave is tested against by manual
  dispatch.

The phase number places it after P4 because its scenarios use P4's access tokens and
Terraform job. It runs beside P5 to P8.

**Tracking.** One GitHub issue per PR:
- Epic #113, CDN delivery and download redirect, done:
  - the download-redirect fixes: HEAD, conditional requests, counts, mirror health (#117, done);
  - research 19 and decision 0029 (#118);
  - the redirect policy, signing capability and redirect settings (#119);
  - `cdnRedirect` with CloudFront signed URLs and a fake edge (#120);
  - Cloud CDN signed URLs (#121);
  - Azure Front Door with SAS passthrough (#122).
- Epic #114, reference deployments, done 2026-10-16:
  - research 20 and decision 0030 (#123);
  - static checks and mocked tests for deployment Terraform (#124);
  - the acceptance roots moved to `deploy/platform/terraform` (#125);
  - per-cloud bootstrap roots for CI trust, remote state, DNS and budgets (#126);
  - app-layer references in `deploy/artifactweave` (#127);
  - AWS bootstrap, `aws/single-bucket` and real S3 conformance (#128);
  - the scenario workflow and the `test/platform` suite (#129);
  - multi-region mirror scenarios (#130);
  - geo-replicated scenarios with native replication (#131);
  - then epic #189, consistent reference deployments (below, done);
  - then `aws/cdn` (#132), `gcp/cdn` (#133) and `azure/cdn` (#134), on contract v2, done;
    `azure/cdn` proves with the `test` lifecycle alone;
  - the multicloud mirror scenario (#135), on contract v2, done.
- Epic #189, consistent reference deployments, done 2026-10-16: every scenario written once
  as both the acceptance test and the consumer documentation of its deployment path,
  composing per-cloud modules under a linted contract (decision 0030, contract v2). Every
  scenario's proof run is linked from decision 0030's Verification:
  - decision 0030 amended into the scenario contract v2, with the README templates (#178);
  - prove only the scenarios a pull request changes (#179);
  - the bootstraps and the lab harness moved to `deploy/ci` (#180), after #179;
  - the contract linter (#181) and the local runner for any scenario (#182), after #180;
  - storage modules v2 with the multi-region scenarios on them (#183), and the app-layer
    references aligned (#187), after #181;
  - AWS (#184), GCP (#185) and Azure (#186) single-bucket and geo-replicated as module
    compositions, in parallel, after #182 and #183;
  - closing the work (#188), last: the linter strict everywhere, with no list of exempt
    roots.
- Alongside, outside both epics: the deviations register (#115, done) and the stale
  references it found (#116).

**Exit criteria**
- `jf rt dl` downloads files above and below 5 MiB from a `downloadRedirect` repository on
  every backend that signs; HEAD and conditional requests are answered locally; redirected
  downloads are counted.
- `cdnRedirect` redirects to CloudFront, Cloud CDN and Front Door URLs, verified against
  the fake edge in acceptance and against the real edges in the CDN scenarios.
- `X-JFrog-Download-Redirect-To` with `None`, `S3` and `CF` is honoured.
- Every Terraform root the Makefile uses lives under `deploy/`; `test/terraform` keeps only
  its driver.
- `single-bucket`, `multi-region`, `geo-replicated` and `cdn` exist for AWS, GCP and
  Azure, plus `multicloud/mirror`, each documented with inputs, outputs, costs and a
  rendered `artifactweave.yaml`.
- Every pull request runs fmt, validate, tflint, trivy, mocked `terraform test` and the
  docs drift check over them.
- Each scenario has a recorded `platform-scenarios` run that applied, passed
  `test/platform` and destroyed.
- Every scenario composes per-cloud modules, keeps lab values and harness-only outputs out of
  its consumer Terraform, and has a README that follows the scenario template with a tested
  `artifactweave.yaml` example; `deploy/platform` holds only consumer references, and the
  contract linter in `make deploy-check` is strict.

## P5: Full AQL, searches, build-info

Decisions: [0012](../research/decisions/0012-search-and-aql.md),
[0014](../research/decisions/0014-build-info.md); research
[22](../research/22-aql-searches-build-info.md).

**Tasks**
1. Full AQL grammar for `items`, `properties`, `builds` and the secondary domains, `.delete()`, `properties.update()`, dialect-specific compilation with the traps named in 0012. The `item.infos` domain answers 400 as unsupported (#410), and so did `releases` and `release_artifacts` until P15 served them (#2090); includes of a related row's properties and statistics nest them (#494).
2. GET searches: quick, GAVC, property, checksum, bad checksum, usage, dates, creation, pattern, versions, latest version (text), latest by properties.
3. Build-info: the `builds`, `build_artifacts`, `build_dependencies` and `build_promotions` tables (a new migration and a `BuildStore` contract, deferred from P2), `PUT/GET /api/build`, build runs, build artifacts, delete, retention (204), rename, promotion with the vendor content type, `build.name`/`build.number` properties on upload.

**Tracking.** Epic #160 holds one GitHub issue per PR:
1. Research 22 and amendments to decisions 0012 and 0014 (#161).
2. The Builds API in the spec oracle and the OpenAPI sources (#162).
3. The AQL items domain: properties, statistics, `$msp`, output rules and limits (#163).
4. The build-info store: migration, `BuildStore` contract and storetest (#164).
5. The build-info API: publish, read, append, rename, delete and build artifacts (#165).
6. Build promotion and retention (#166).
7. AQL builds and the build secondary domains (#167).
8. AQL actions: `items.delete` and `properties.update` (#168).
9. GET searches: quick, property, checksum, bad checksum, usage, dates, creation and pattern (#169).
10. GET searches: GAVC, versions, latest version, latest by properties, dependency and build artifacts (#170).
11. A remote repository's key matching its cached items in AQL (#68).
12. The versions searches ordered as Artifactory orders them, in Mercury order (#214).
13. The versions, latest version and build artifacts searches answering as Artifactory's do (#215).
14. The exit checks: AQL fixtures on both dialects and the JFrog CLI build commands (#171).

**Exit criteria**
- AQL fixtures (CLI-captured plus hand-written per operator) produce identical ordered output on SQLite and PostgreSQL. Met: the cases in `internal/artifacts/core/aql/aqltest` run on the reference evaluator (`internal/artifacts/core/aql/cases_test.go`) and through `storetest` on the in-memory store, SQLite and PostgreSQL, comparing ordered rows (#171). The CLI-captured fixtures come from jf 2.126.0 through `make capture-aql`, now including `jf rt s --build` and `jf rt dl --build`; the hand-written cases cover every operator on `items`, `builds` and `build.promotions`, the relation paths, `$msp`, the include rules, the actions and the result cap.
- `jf rt u --build-name --build-number`, `jf rt bp` and `jf rt build-promote` work. Met: `builds.feature` (#165, #166, #171) runs them with the real `jf`, with `bp --overwrite`, `s --build`, `dl --build`, `bpr` with copy, status, properties and a move, `bdi`, and `ba` followed by `bp`. The promotion is read back through AQL `build.promotions`.

## P6: Docker/OCI

Decisions: [0003](../research/decisions/0003-repository-model.md),
[0005](../research/decisions/0005-authentication-and-tokens.md),
[0015](../research/decisions/0015-testing-and-acceptance.md),
[0018](../research/decisions/0018-package-index.md),
[0029](../research/decisions/0029-cdn-delivery-and-download-redirect.md),
[0031](../research/decisions/0031-docker-oci-registry.md); research
[23](../research/23-docker-oci-registry.md).

**Tasks**
1. `/v2/{repo}/...` repository-path routing, `/artifactory/api/docker/{repo}/v2/...`, optional subdomain match.
2. Token challenge and issuance with the values from [research 17](../research/17-undocumented-shapes.md).
3. Blobs, chunked and monolithic uploads with resumable `Range`, cross-repo mount, manifests (single, index, `subject` with `OCI-Subject`), referrers API, tags list with Link pagination, `_catalog`, delete, `promote`, `parentManifests`, multi-arch delete.
4. Artifactory storage layout (`manifest.json`, `list.manifest.json`, `sha256__` layers, digest folders, the manifest properties, labels as properties) and tag retention through the package index.
5. The `conformance` CI job.

**Tracking.** Epic #217 holds one GitHub issue per PR, all done (2026-10-16):
1. Research 23 and decision amendments for Docker and OCI (#218).
2. Docker REST operations in the OpenAPI sources: promote and the listings (#219).
3. Registry routing: `/v2`, `/artifactory/api/docker/{repo}/v2` and the subdomain option (#220).
4. Docker token challenge and issuance (#221).
5. Blobs: pull, monolithic and chunked uploads, resumable sessions and cross-repository mount (#222).
6. Image manifests in Artifactory's storage layout (#223).
7. OCI conformance CI job (#224).
8. Manifest lists and OCI indexes, subject and the referrers API (#225).
9. Tags list, catalogs and deletes, with the multi-architecture delete (#226).
10. Docker tags in the package index and tag retention (#227).
11. Docker promote and parent manifest lists (#228).
12. P6 exit checks: `docker`, `crane`, `oras`, `cosign` and `jf rt docker-promote` (#229).
13. Registry tokens for OIDC-exchanged users that are not stored (#248).

**Exit criteria**
- OCI conformance suite green for push, pull, discovery and management.
- `crane`, `oras` and `cosign sign` round-trip; `docker push/pull` through the tool-binary path; `jf rt docker-promote`.

## P7: npm, Go, Maven locals

Decisions: [0003](../research/decisions/0003-repository-model.md),
[0015](../research/decisions/0015-testing-and-acceptance.md),
[0018](../research/decisions/0018-package-index.md),
[0032](../research/decisions/0032-package-format-handlers.md),
[0033](../research/decisions/0033-persistent-work-queue.md); research
[24](../research/24-package-format-handlers.md).

**Tasks**
1. npm: packuments (full and abbreviated), scoped names, publish with attachments and conflict handling, unpublish, deprecate, dist-tags, search, legacy `adduser`, `ping`, reindex, strict layout conversion. Web login and the `done` poll are deferred to #262.
2. Go: `@v/list`, `.info`, `.mod`, `.zip`, `@latest`, case encoding, `go-publish` PUTs with matrix params and `X-Checksum-Sha256` in the response.
3. Maven: layouts for Maven, Gradle, Ivy and SBT; artifact and snapshot-level `maven-metadata.xml`, `snapshotVersionBehavior`, `maxUniqueSnapshots` through the index, `calculateMetadata`, `generatePom`, version tokens `[RELEASE]`/`[INTEGRATION]`/`SNAPSHOT`.

**Tracking.** Epic #261 holds one GitHub issue per PR:
- **Prework, done (2026-10-16):**
  1. SHA-512 as a first-class checksum of stored content (#296).
  2. Persistent work queue for asynchronous derived work (#297).
- **Research:**
  1. Research 24 and decision 0032: package format handlers (#263).
  2. npm research and decision (#264).
  3. Go modules research and decision (#265).
  4. Maven, Gradle, Ivy and SBT research and decision (#266).
- **Groundwork:**
  1. Format framework v2: hook environment, optional interfaces and format errors (#267).
  2. Format contract suite and shared helpers (#268).
  3. Package protocol router kit and per-format test tables (#269).
  4. Acceptance clients for npm, Go and Maven (#270).
  5. Terraform: local npm, Go, Maven and Gradle repositories (#271).
- **Go:**
  1. Go format handler and package index (#272).
  2. GOPROXY read endpoints under `/artifactory/api/go/{repo}` (#273).
  3. `jf go-publish` uploads to Go repositories (#274).
  4. P7 Go exit checks (#275).
- **Maven:**
  1. Maven format handler, coordinates and package index (#276).
  2. Verify the Gradle, Ivy, SBT and Maven 1 layouts (#277).
  3. Maven deploy rules: release and snapshot policy, POM checks, metadata and checksum uploads (#278).
  4. `maven-metadata.xml` at the snapshot, artifact and plugin levels (#279).
  5. `snapshotVersionBehavior`: unique, non-unique and deployer (#280).
  6. Version tokens `[RELEASE]`, `[INTEGRATION]` and `SNAPSHOT` download resolution (#281).
  7. `calculateMetadata` and `generatePom` (#282).
  8. `maxUniqueSnapshots` (#283).
  9. P7 Maven exit checks (#284).
- **npm:**
  1. npm REST operations in the OpenAPI sources (#285).
  2. npm format: tarball inspection, canonical paths, properties and the package index (#286).
  3. npm read path: packuments, version manifests, tarballs, ping and whoami (#287).
  4. npm publish (#288).
  5. npm dist-tags and deprecate (#289).
  6. npm unpublish (#290).
  7. npm search (#291).
  8. npm authentication: legacy login, logout and `api/npm/auth` (#292).
  9. npm reindex and strict-layout conversion (#293).
  10. P7 npm exit checks (#294).
- **Exit:** P7 exit checks: npm, Go and Maven with their native clients, M2 (#295).

**Exit criteria**
- `npm publish/install/dist-tag/unpublish`, `go mod download` plus `jf go-publish`, `mvn deploy` and resolve including snapshots pass in the acceptance containers. **M2.** Met (2026-10-19, #295):
  - npm: `npm.feature` and `npm_search_auth.feature` run each client scenario with npm 11 (Node 24 LTS) and npm 12: publish, unscoped and scoped, with the lockfile's `resolved` and `integrity` checked against the served tarball; the republish refused with 403; `dist-tag`, `deprecate`, `unpublish`, `search`, `ping`, `whoami`, legacy `login` and `logout`; reindex and the strict-layout conversion. `jf npm publish`, with `--tag` and in native mode, and `jf npm install` with a build, then `jf rt bp` (#294).
  - Go: `go.feature`, with `go mod download`, `go list -m` and `go build` against what `jf go-publish` published with a build and `jf rt bp` (#275).
  - Maven: `maven.feature` with Maven 3.10 and 3.9: a release and two snapshot deploys resolved by a build with strict checksums, a non-unique repository, `maxUniqueSnapshots`, 409 when `handleSnapshots` is off, a tampered `.sha1` under each checksum policy, `calculateMetadata` and `generatePom`; `maven_versions.feature` for `[RELEASE]` and `[INTEGRATION]`. `jf mvn` with a build, then `jf rt bp`, runs Maven 3.9, because the JFrog Maven extractor cannot start on Maven 3.10. `jf gradle` runs in an informational step (#284).
  - Across formats: `package_wiring.feature` shows a deploy, copy, delete and trash-can restore driving the npm, Go and Maven reads, and the npm reindex and `calculateMetadata` keeping them; the `formattest` contract rebuilds every format's index from an empty one. The Terraform job applies, plans clean and destroys the local npm, Go, Maven and Gradle repositories (#271).

## P8: PyPI, NuGet, Helm, Terraform locals

Decisions: [0003](../research/decisions/0003-repository-model.md),
[0015](../research/decisions/0015-testing-and-acceptance.md),
[0017](../research/decisions/0017-sealed-columns-and-master-key.md),
[0018](../research/decisions/0018-package-index.md),
[0031](../research/decisions/0031-docker-oci-registry.md),
[0032](../research/decisions/0032-package-format-handlers.md),
[0033](../research/decisions/0033-persistent-work-queue.md),
[0037](../research/decisions/0037-pypi.md), [0038](../research/decisions/0038-nuget.md),
[0039](../research/decisions/0039-helm.md), [0040](../research/decisions/0040-terraform.md),
and [0041](../research/decisions/0041-terraform-backend.md); research
[04](../research/04-package-protocols.md), [24](../research/24-package-format-handlers.md),
and 28 to 32.

**Tasks**
1. PyPI: PEP 503 HTML and PEP 691 JSON (api-version 1.1, behind the global opt-in 7.x has),
   PEP 658 metadata files, the simple-index redirects for unnormalised names, twine, uv and
   poetry uploads at the repository root (a folder answers 405, as 7.x), the global enforce
   layout and name normalisation settings with 7.x's 403 messages, `yanked`, the JSON API
   (`/pypi/<pkg>/json`), reindex with `?async=`.
2. NuGet: v3 service index with the required resources, flat container, registration pages,
   search and autocomplete, push with `X-NuGet-ApiKey` (201; duplicate normalised versions
   answer 409, including for administrators), hard delete and no-op relist, symbol-package
   publishing and PDB reads, force authentication,
   the v2 OData subset `NuGet.Protocol` uses for restore, reindex.
3. Helm: `index.yaml` as derived work on the queue with 7.x's relative-URL default, `.prov`
   sidecars, the `forceNonDuplicateChart` and `forceMetadataNameVersion` fields with their
   403 messages, reindex and partial reindex; `helmoci` through the Docker handler from P6
   with what charts still need (media types, tag retention, `jf helm push`).
4. Terraform registry: host-root `.well-known/terraform.json`, module and provider registry
   protocols with the `__` and `-rt-ns-` namespace encodings and the repository-scoped form,
   network mirror, GPG key pair signing keys and `SHA256SUMS` verification, `jf terraform
   publish`, bearer tokens, reindex. The browser approval flow (`login.v1`) waits for #262;
   the backend supplies Terraform's interim pasted-token login and account check.
5. Terraform backend: `terraformbackend` repositories serving Terraform's `remote` backend
   through the TFE-shaped API under `/api/terraform/remote/v2/` (organisations, workspaces,
   state versions, locking), state encrypted under the master key when `encryptStates` is
   on, and no state size limit of its own: 7.x's 20 MB limit was a bug, fixed in 7.68.11
   (decision 0041).

**Tracking.** Epic #526 holds one GitHub issue per PR:
- **Research:**
  1. Research 28 and decision 0037: PyPI (#527).
  2. Research 29 and decision 0038: NuGet (#528).
  3. Research 30 and decision 0039: Helm classic and Helm OCI (#529).
  4. Research 31 and decision 0040: Terraform modules and providers (#530).
  5. Research 32 and decision 0041: Terraform backend (#531).
- **Groundwork:**
  1. Router kit: host-root routes, encoded repository keys, multipart uploads and the NuGet API key (#532).
  2. Reindex: Manage and a queued run for every package type (#516).
  3. Format contract suite: per-repository work, sidecars and the P8 test flips (#533).
  4. Acceptance clients for pip, twine, uv, dotnet, helm and terraform (#534).
  5. Terraform: the P8 local repositories and a GPG key pair in the fixture (#535).
  6. P8 REST operations in the OpenAPI sources (#536).
- **PyPI:** the format handler (#537), the simple index (#538), upload (#539), the JSON API
  and reindex (#540), exit checks (#541).
- **NuGet:** the format handler (#542), the v3 index, flat container and registration (#543),
  search (#544), push, delete, relist and symbols (#545), v2 OData (#546), PDB symbol serving
  (#571), exit checks (#547).
- **Helm:** the format handler (#548), `index.yaml` and downloads (#549), Helm OCI through
  the registry (#550), exit checks (#551).
- **Terraform registry:** the format handler (#552), discovery and modules (#553), providers,
  mirror and signing (#554), `jf terraform publish` and tokens (#555), exit checks (#556).
- **Terraform backend:** storage and locking (#557), the TFE-shaped API (#558), exit checks
  (#559).
- **Exit:** P8 exit checks across the four formats (#560).

**Decisions (2026-10-19).** Follow JFrog's intended behaviour, never its known bugs, and
register no deviation for that. The Terraform backend is in scope. The `login.v1` browser
approval flow is deferred to #262; pasted-token login uses the backend's `tfe.v2` service.
Helm OCI stays on the Docker handler. Remote and virtual repositories of
these types answer 501 until P9 and P10.

**Exit criteria**
- `pip install` and `twine upload`, `dotnet nuget push/restore`, classic Helm REST upload
  and native `helm pull`, OCI `helm push/pull`, `terraform init` with a private provider and
  module, and `terraform apply` with the `remote` backend against a `terraformbackend`
  repository pass in the acceptance suite. **Met (2026-10-21, #560 / PR #609)**, with the
  evidence and pinned-client boundaries below.

**Exit evidence (#560).** All prerequisite implementations and native exit checks are merged,
including the PDB symbol server (#571 / PR #610). The combined implementation passed the
[full quality gate](https://github.com/weaveplatform/artifactweave/actions/runs/39587717027)
with 97.1% total coverage and a 748-second acceptance job inside the 900-second budget.
PR #609 adds the shared wiring checks and records the phase completion; its quality gate
validates the final merged base.

| Track | Permanent evidence | Scope and client boundary |
|---|---|---|
| PyPI (#541, PR #604) | `pypi_reads.feature`, `pypi_uploads.feature`, `pypi_clients.feature`, `pypi_layout.feature` | pip installs wheels and source distributions with hashes; twine, uv and Poetry publish; yanking, permissions and JFrog build-info are checked. Twine 7 rejects `--skip-existing` for private URLs before HTTP; JFrog Poetry's build proof uses publishing because its pinned install source rewriting fails |
| NuGet (#546, #547; PRs #603, #606) | `nuget_v3.feature`, `nuget_v2.feature`, `nuget_search.feature`, `nuget_publish.feature`, `nuget_exit.feature` | Both pinned .NET SDKs restore freshly pushed packages through v3 and v2, with archive and lockfile checks, duplicate refusal, delete/re-push, symbols, forced authentication, snapshots and JFrog build-info. The SDK images have no nuget.exe/Mono, so `nuget.exe list` and `jf nuget restore` are not claimed; explicit v2 configuration proves the actual v2 route |
| NuGet PDB serving (#571, PR #610) | `nuget_publish.feature`, `TestAccNuGetSymbolServerLifecycle`, `TestAccSymbolsOppositeMovesOnPostgres` | Both pinned SDKs produce PDBs that resolve by symbol key with identical bytes and return 404 after deletion; shared owners, queued reindex and PostgreSQL opposite-direction moves have regression coverage |
| Helm (#551, PR #597, merged) | `helm_classic.feature`, `helm_oci.feature` | Classic signed charts in both URL modes, search/render, layout and lifecycle; OCI push/pull/login/show, overwrite permission, tag retention and JFrog build-info |
| Terraform registry (#556, PR #608) | `terraform_modules.feature`, `terraform_providers.feature`, `terraform_publish.feature`, `terraform_registry.feature` | Private module/provider init and apply, signed registry and TLS mirror, version constraints, credentials, JFrog publishing, wrong-type refusal and delete/reindex recovery |
| Terraform backend (#558, #559; PRs #605, #607) | `terraform_backend_api.feature`, `terraform_backend.feature` | Native remote-backend init/apply, modern upload, state history, locks and force-unlock, prefix workspaces, encrypted state, a 21 MiB state, delete/recreate, pasted-token login and expired-token 401 |
| Shared paths (#560) | `package_wiring.feature` | REST deploy, cross-repository copy, source-only delete, trash restore and completed reindexes for PyPI, NuGet, classic Helm, Terraform modules and provider mirrors; every surviving format download is byte-identical to its deployed archive |
| Repository management (#535, merged) | `test/terraform/run.sh` and `deploy/artifactweave/terraform/repositories` | The separate Terraform CI job applies, plans clean and destroys all seven P8 repository resource types and the GPG key association; this proves management by JFrog's provider, separately from Terraform content protocols |

The format contracts retain the stronger empty-index rebuild checks. The shared acceptance
scenario observes only the local SQLite work queue, read-only and with a deadline, to wait
for asynchronous reindex completion; artifact operations remain HTTP requests. CI timing
and pinned-client details are recorded in [testing/ci.md](../testing/ci.md#package-clients-in-acceptance).

## P9: Remote repositories

Decision: [0007](../research/decisions/0007-remote-repositories.md).
[Delivery epic #612](https://github.com/weaveplatform/artifactweave/issues/612) and the
[retrieval contract](remote-retrieval-contract.md) allocate the full field set, source
boundary, failure tests and phase handoffs. The contract is research, not runtime completion.

**Implementation checkpoint (#621 to #622).** Shared identity, HTTP transport, source security,
durable ingestion and retrieval policy now back ordinary generic remote GET/HEAD.
The [generic operations guide](../operations/remote-repositories.md) records cache
aliases, native curl/JFrog CLI proof, no-store/range/conditional behavior, current
authorization checks, origin metadata and signed delivery. [Cache maintenance](remote-cache-maintenance.md)
now implements metadata-only zap, atomic deletion/restore fencing and persistent unused
cleanup, with native curl rediscovery and database race/restart evidence. Maven-family
remote retrieval (#625) now adds authoritative raw XML, artifacts/POMs/checksums, layout
translation, admission policies, durable bounded companions and cached snapshot retention.
Its [operations guide](../operations/maven-remote-repositories.md) records the native Maven
3.10 cold/outage proof and the separately owned Gradle/Ivy/SBT client gaps. The adapter
checkpoints below identify the implemented formats and remaining qualification work.
P9 is not complete.

**npm adapter checkpoint (#626).** [Remote npm retrieval](../operations/npm-remote.md)
implements full/abbreviated packuments, version documents, dist-tags, filtered search,
and integrity-checked tarballs. Raw upstream signatures and unknown metadata survive
cache/reindex; caller-specific public URLs and version authorization are applied on
response delivery. Native npm 11 and npm 12 prove scoped/unscoped cold install and
`ci` from an empty client cache with the server offline. Other P9 adapters retain their
own tickets; P10 owns virtual dependency-spec rewriting, P28 audit/signing, and P21
browser login.

**Terraform module checkpoint (#631).** [Remote module retrieval](../operations/terraform-remote-modules.md)
uses authoritative discovery/versions and validated upstream download-location metadata,
retains original archive bytes, resolves subdirectory globs and issues credential-bound
signed downloads. Native Terraform initializes and applies ZIP and redirected tar modules,
including relative sibling modules, then repeats from a fresh client cache with the server
offline. Provider retrieval is implemented by #632 below; additional source getters and HTTP vanity
qualification remain explicitly owned by [P28 #668](https://github.com/weaveplatform/artifactweave/issues/668).

**Terraform provider checkpoint (#632).** [Remote provider retrieval](../operations/terraform-remote-providers.md)
preserves upstream GPG key identity and exact checksum/signature bytes. Registry downloads
and registry-backed mirror responses wait for a verified complete package bundle; upstream
mirror JSON retains its strongest supported content hash. Signed URLs recheck the original
credential, current Read grants, source identity and exact bytes. Native Terraform 1.16.4
covers cold installation, verification failures followed by corrected-upstream retry, apply,
and fresh installation from the offline server cache across all three modes. Repository
management by JFrog's Terraform provider remains separately qualified. This checkpoint
retains P10 virtual resolution, P21 login and P28/P41 OpenTofu native qualification owners.

**Go source checkpoint (#633).** The [GOPROXY source](go-upstream-source.md) now
fetches every protocol resource through shared authorization, transport and cache
policy, with source-contract tests for private modules, faults and offline reads.
Direct native remote routes retain 501. P10 owns the mixed local/remote virtual
`go mod download`/`go build` proof with no direct fallback; P9 is not signed off by
source tests alone.

**Python adapter checkpoint (#627).** [Remote Python retrieval](../operations/pypi-remote.md)
retains authoritative HTML/JSON indexes and Warehouse metadata, rewrites distribution
links per request and validates wheel/sdist bytes, metadata sidecars and advertised
signatures. Real pip and uv install wheels and sdists cold and from the offline server
cache with client caches disabled. Permission, integrity, malformed-body and credential
origin tests protect admission and delivery. Provenance passes through
remotes and virtuals (#2777). P28 XML-RPC remains assigned; controlled fixtures do not
change ADR0037 or P19 vendor-capture status.

**Registry adapter checkpoint (#623 to #624).** [Docker/OCI/Helm OCI remotes](../operations/registry-remote.md)
now perform scoped upstream challenge authentication, byte-preserving verified
manifest/index/blob reads, tag/referrer discovery and guarded foreign-layer fallback.
Native Linux crane, ORAS and Helm scenarios cover cold pulls, metadata zap and offline
reads. Existing local client/promote workflows and OCI v1.1.1 conformance remain green.
The guide records bounded traversal and the cache-layout compatibility distinctions
still awaiting P19 capture; P10 retains virtual aggregation.

**NuGet v3 adapter checkpoint (#628).** [Remote NuGet v3 retrieval](../operations/nuget-remote.md)
implements discovered service resources, flat versions, opaque registration pages/leaves,
filtered search/autocomplete and repository-signature/certificate proxying. Complete
archive identity/CRC and declared-hash validation precede publication. Native .NET
restores real signed packages and dependencies, verifies their signatures, then repeats
from an empty client cache while upstream is stopped. #629 adds bounded v2 feeds,
custom/empty contexts, upstream SSQP reads and durable remote prerelease retention.
Native v2 restores and SDK-generated symbol byte/range workflows have separate evidence;
virtual metadata merging remains P10. #700 adds queue-backed reindex of cached remote
packages without upstream fetch or changes to raw v2/v3 version metadata. The worker
revalidates stored bytes and current Manage authority before publishing repaired index
rows and format-owned annotations; an uncached upstream version is not indexed.

**Classic Helm adapter checkpoint (#630).** [Remote classic Helm](../operations/helm-remote.md)
keeps the upstream index independent of cached charts, resolves relative locations
against redirect response bases, rewrites constrained chart/provenance locations,
and validates complete archives and provenance envelopes before caching. Helm
4.3.1 proves cold and offline signed pulls in both URL modes and rejects a tampered
signature using its keyring. Index refresh/zap does not fetch every chart. Helm OCI
is separately qualified by #624; P10 owns virtual merging and P28/P41 the remaining
supported-client generations. This checkpoint does not complete P9.

**Smart Remote checkpoint (#634).** [Discovery and synchronization](smart-remote.md)
now activate initial/TTL properties, bounded durable download reporting and confirmed
source absence under independent flags. Real curl/JFrog CLI controlled-peer scenarios
exercise cached delivery, source removal, offline reads, disabled flags and actual
self-loop prevention. Current 7.x wire remains [I]/#216 and P37 owns external-peer
qualification. Upstream version and GAVC search is implemented by #213, and
transitive AQL by #636, with separate native evidence.

**Remote browsing checkpoint (#635).** Ordinary remote root/folder GET and HEAD
now support opt-in HTML indexes and authenticated Smart Folder Info. The shared source
filters readable children and repeats current source/credential/permission checks
before disclosure. Pagination is bounded and fails without partial success; no binary
prefetch or synthetic item rows are created. Native curl proves uncached discovery,
default-off behavior, cache-only storage/aliases and warm offline browsing.
[#672](https://github.com/weaveplatform/artifactweave/issues/672) adds permission-safe
lossless mapping; #213 uses it for upstream version and exact GAVC search.

**Transitive AQL checkpoint (#636).** [Smart Remote search](../operations/transitive-aql.md)
adds bounded upstream-only rows to direct/virtual `items.find(...).transitive()`,
with five ordered remote members, explicit failure behavior and current authority
fences. Search does not create cache items. Cached-path precedence and cold normal-key
JFrog search/download are covered; precise current-vendor wire mapping remains
[I]/#216. The member limit is fixed at 7.x's default of five (DV-204), and package
virtual delivery stays P10.

**Tasks**
1. `internal/artifacts/core/remote` fetcher with the full remote field set, the retrieval decision table, negative caching, offline and hard-fail modes, assumed-offline tripping, HEAD-before-GET, singleflight, client TLS, custom headers, Docker Hub token auth.
2. Implemented by #621/#622: cache-only `-cache` reads, metadata-only `zap`, deletion
   and persistent unused-cache cleanup; generation checks prevent stale in-flight
   publication. Native adapters must reuse these operations and prove their format rules.
3. Per-format upstream adapters with metadata rewriting through the base-URL resolver.
4. `internal/artifacts/adapters/upstream/fakeupstream` with fault modes; the scheduled/manual
   `-tags e2e` public upstream matrix is implemented by #638. Its first full dispatch passed
   14/15 families; a successful complete rerun on merged main is required before
   completion. See [CI scope and evidence](../testing/ci.md#public-upstream-conformance-p9).
5. Implemented by #213: `remote=1` on the versions and latest version searches uses
   upstream `maven-metadata.xml` or a bounded remote listing for other layouts, with
   permission-safe exact GAVC discovery ([0012](../research/decisions/0012-search-and-aql.md)).

**Exit criteria**
- Generic and every eligible implemented format resolve through a remote against the fakes,
  including cold/warm/expired cache, no-store, denial and each fault mode. P9 supplies the
  tested Go upstream source; native Go virtual resolution is proven in P10.
- Every P9-owned row in the retrieval contract has runtime and fault evidence, including
  Smart Remote, upstream listing/transitive AQL and #213. Provider configuration proof
  is separate from content proof; #639 records final native, security and CI evidence.

## P9b: Newly identified Artifactory formats

**Depends on:** P3 repository management and storage, P6 to P8 format/index lifecycle,
and P9's remote source, transport and cache contracts. This corrective phase owns five
repository package types omitted from the 44-type inventory. Their inclusion in a
current JFrog guide is scope evidence; supported classes and exact wire behavior still
need versioned contract research. The [P9b contract report](../research/33-package-formats.md)
records the 2026-10-22 documentation baseline, the 7.161.32 self-managed versus
7.174.0 SaaS split, and [I] live-capture questions.
The [P9b qualification ledger](../testing/phase9b-signoff.md) maps every
documented class to its controlled native client and final combined-tree gate.

| Package type | Documented class boundary | Primary contract and client proof |
|---|---|---|
| [LuaRocks](https://docs.jfrog.com/artifactory/docs/luarocks-repositories) | Local, remote, virtual, federated | Rockspecs, indexes, publish/install, remote metadata and virtual resolution with LuaRocks; peer convergence remains P13 |
| [NVIDIA NIM](https://docs.jfrog.com/artifactory/docs/nvidia-nim-repositories) | Remote only; requires the paired Docker remote | NGC model metadata/cache and Docker retrieval of the matching NIM image; generic OCI pulls alone do not prove the NIM repository protocol |
| [Skills](https://docs.jfrog.com/artifactory/docs/skills-repositories) | Local only | ClawHub-compatible publish, discovery, version resolution and install with `jf agent skills` and the documented REST API |
| [Agent Plugins](https://docs.jfrog.com/artifactory/docs/agent-plugins-repositories) | Local only | Plugin archive admission, manifest indexing, marketplace files and install with `jf agent plugins` plus a supported harness |
| [Agent Packages](https://docs.jfrog.com/artifactory/docs/agent-packages-repositories) | Local and federated; remote, virtual, Smart Remote and ordinary replication unsupported | APM v1 publish, list, version resolution and install using the native `apm` client; peer convergence remains P13 |

**Tasks**
1. Research each type's target-version package key, repository-class matrix, API paths,
   metadata/layout rules, authentication and client behavior. Record vendor-doc
   conflicts and add inferred compatibility details to #216 for P19's live comparison.
2. Add the five types to repository validation, configuration import/export, schemas
   and management endpoints. Implement dedicated format/index hooks, native routes and
   reindex/lifecycle handling; generic file storage alone does not close a type.
3. Build local, remote and virtual paths where the target supports them. Admit LuaRocks
   and Agent Packages federated repositories with their native local-format behavior;
   P13 owns actual peer convergence. LuaRocks
   virtual resolution may add a narrow shared resolver before P10; P10 adopts that
   primitive for its wider eight-family virtual milestone. NIM reuses P9 transport and
   the Docker remote while retaining its distinct protocol.
4. Add native client fixtures, authorization and project-boundary checks, malformed
   metadata and archive rejection, cache/offline and integrity fault cases where
   applicable. Keep each format's management and native-client proof distinct. Add
   an executable type/class matrix so every P9b type has an owned acceptance case.

**Exit criteria**
- All five package types are accepted for their documented repository classes and
  rejected for unsupported ones. Each has publish/resolve/install or discovery proof
  appropriate to its client, plus deletion, restore and completed reindex proof for
  persistent packages.
- LuaRocks works across local, remote and virtual sources; NIM resolves through its
  remote and paired Docker repository; Skills, Agent Plugins and Agent Packages work
  with their documented local clients and APIs. Denied, malformed and tampered content
  cannot be served as a successful package response.
- The inventory, roadmap and executable format/class matrix list all five; the format inventory check
  (`tools/formatinventory`) keeps newly introduced Artifactory types from becoming unowned again.

## P9d: Modular-monolith migration

Decision: [0044](../research/decisions/0044-modular-monolith-migration.md). Backlog:
[#935](https://github.com/weaveplatform/artifactweave/issues/935), the index issue that
holds the product baseline, the delivery map and the execution conventions. Path map:
[p9d-path-map.json](p9d-path-map.json) gives the final path of every legacy package and
file.

**Depends on:** P9c. P10 starts after P9d and builds straight into the module packages,
with virtual repositories in the artifacts core.

P9d moved the package tree to the modular-monolith layout without changing behaviour.
Every target package was built under `migration/`, the staged future `internal/`, and
[PRO-03](https://github.com/weaveplatform/artifactweave/issues/1102) promoted the staged
tree to `internal/`. Until then a ledger mapped each of the 151 legacy package
directories to its target and owning ticket, with each entry's status derived from the
tree; promotion deleted the ledger and the move tool and kept the final map in the path
map. [repo-layout.md](repo-layout.md) describes the promoted tree.
[PRO-05](https://github.com/weaveplatform/artifactweave/issues/1104) qualified it against
the exit criteria below, and the [Phase 9d qualification record](../testing/phase9d-signoff.md)
holds the evidence.

**Epics**

| Epic | Scope |
|---|---|
| [FND #936](https://github.com/weaveplatform/artifactweave/issues/936) | Migration foundations: CI, ledger, move tool and layout rules |
| [SKL #937](https://github.com/weaveplatform/artifactweave/issues/937) | Target skeleton and roadmap placeholder packages |
| [PLT #938](https://github.com/weaveplatform/artifactweave/issues/938) | Kernel and platform packages |
| [STO #939](https://github.com/weaveplatform/artifactweave/issues/939) | Persistence split by module |
| [ACC #940](https://github.com/weaveplatform/artifactweave/issues/940) | Access module |
| [ART #941](https://github.com/weaveplatform/artifactweave/issues/941) | Artifacts core |
| [RMT #942](https://github.com/weaveplatform/artifactweave/issues/942) | Remote repositories split |
| [ECO #943](https://github.com/weaveplatform/artifactweave/issues/943) | Ecosystem slices |
| [WEB #944](https://github.com/weaveplatform/artifactweave/issues/944) | HTTP surface, configuration and composition root |
| [TST #945](https://github.com/weaveplatform/artifactweave/issues/945) | Server-assembly test suites |
| [PRO #946](https://github.com/weaveplatform/artifactweave/issues/946) | Promotion to `internal/` and P9d qualification |

**Phases.** Phases group the work and give checkpoints. The blocked-by links between
tickets are the only gates, so a ticket starts as soon as its blockers have merged.

| Phase | Tickets | Checkpoint |
|---|---|---|
| 1. Foundations; nothing moves yet | 14: FND-01 to FND-08, SKL-01, ACC-02, ACC-03, STO-02, PLT-01, STO-01 | CI tests and lints `migration/`; decision 0044, the ledger (151 pending), the move tool, layout rules v2, the doc standard and the fixture guard are active; every placeholder exists; schema and credential-reference goldens pin behaviour; mixed files are split in place |
| 2. Kernel, platform and shared persistence | 41: PLT-02 to PLT-19, STO-03 to STO-08, ACC-01, ACC-04, ACC-05, WEB-01, WEB-02, TST-01 to TST-03, ART-01 to ART-06, ART-08, ART-14, ART-15 | The kernel and platform are staged; one unit of work and per-module baseline migrations; `access/api` and the access module root; `artifacts/api/repo`; the format contract with an injected registry; generated servers in `platform/gen`; the exported test harness |
| 3. Module boundaries and ecosystem slices | 61: STO-09 to STO-18, ACC-06 to ACC-10, ACC-15, ACC-16, ART-07, ART-09 to ART-13, ART-18, ECO-01 to ECO-28, RMT-01 to RMT-09 | Every module owns its ports, models and adapters; artifacts reaches access only through `access/api`; the 28 ecosystem slices and the split remote are staged |
| 4. Server split | 24: TST-04 to TST-06, WEB-03 to WEB-17, ACC-11 to ACC-14, ART-16, ART-17 | Route suites live in `test/server`; partial strict servers; handlers live in each module's `adapters/http` and in `ecosystem/<type>/http`; the access core is staged; search logic is in `artifacts/core/search` |
| 5. Composition root and narrow stores | 13: WEB-18 to WEB-22, TST-07, TST-08, ART-19 to ART-22, RMT-10, STO-19 | `app` composes the router; the old server package and the store aggregate are deleted; every service takes a narrow store; every ledger entry is done or bridged |
| 6. Promotion | 5: PRO-01 to PRO-05 | The exit criteria below |

**Working rules during P9d**
- Feature work waits for P9d. Bug fixes may land at any time against the current paths.
  Dependabot pull requests continue. After each merge, open P9d pull requests rebase on
  main.
- Every ticket that creates, moves or splits a package follows the per-ticket checklist,
  rule 12 of the [index issue](https://github.com/weaveplatform/artifactweave/issues/935).
- A ticket is ready when it has no open direct blocker. The longest chain of tickets is 23
  pull requests long, and many chains tie at that length; the index issue lists the
  tickets on it, and those start first when choosing among ready tickets.
- Ticket paths and line numbers are as of `02affc88`; [p9d-path-map.json](p9d-path-map.json)
  gives the final path of each legacy package and file.
- When a ticket's facts are wrong, the implementer comments on the ticket, keeps to its
  scope and raises any follow-up under the same epic; the ticket's acceptance criteria
  still decide completion.
- A change to a handler's direct calls changes the API reliability ledger: run
  `make api-ledger` and commit `docs/research/api-reliability/operations.json`, or
  `TestAccAPIReliabilityLedger` fails.
- Each epic and the index issue stay open until their own acceptance is demonstrated;
  closing their children alone is not enough.

**Exit criteria**
- `go list ./...` shows no `migration/` path and none of the legacy paths.
- `TestUnitImportTiers`, with no legacy exemptions, and `TestUnitPackageDocs`, for every
  package, pass; revive's `exported` and `package-comments` rules are active across the
  repository.
- `make gate` and a `ci:full` run on merged main pass: unit tests on three operating
  systems, Go acceptance, the native-client partitions, OCI conformance, JFrog Terraform
  provider conformance, parity, `make verify-generate`, and coverage of at least 95%
  total and 90% per package.
- The status tables, the route and principal matrices and the acceptance features pass
  without edits to their expectations. The acceptance features are compared with the
  pre-migration base, `ec4592a513985e4986f60b060984e40c3347be73`, the parent of the squash
  commit that brought `migration/` into CI
  ([#1105](https://github.com/weaveplatform/artifactweave/pull/1105), `0e5def29`).
- `artifactweave version` shows the values injected through ldflags.
- [repo-layout.md](repo-layout.md), the server-test guide, the CI documentation and the
  [definition of done](definition-of-done.md) point at the final paths, and this plan
  marks P9d done.

## P10: Virtual repositories

Decision: [0008](../research/decisions/0008-virtual-repositories.md).

**Delivered implementation**

- The shared engine implements effective priority order, nesting/cycle handling,
  member miss/denial rules, hiding, patterns, upstream-origin controls, per-process
  merged metadata, DDR deployment and stored/browse views
  ([engine tickets](https://github.com/weaveplatform/artifactweave/issues/1521)).
- Maven-family item paths add merged metadata, cross-member version/snapshot
  selection, POM cleanup and independent virtual-to-member read layouts
  ([family tickets](https://github.com/weaveplatform/artifactweave/issues/1524)).
  [npm](https://github.com/weaveplatform/artifactweave/issues/1525),
  [PyPI](https://github.com/weaveplatform/artifactweave/issues/1527),
  [NuGet](https://github.com/weaveplatform/artifactweave/issues/1526),
  [Helm](https://github.com/weaveplatform/artifactweave/issues/1523),
  [Go](https://github.com/weaveplatform/artifactweave/issues/1522),
  [Terraform](https://github.com/weaveplatform/artifactweave/issues/1529) and
  [Docker/OCI/Helm OCI](https://github.com/weaveplatform/artifactweave/issues/1520) implement
  their format-specific resolution and documented publication paths; the 23 P9b/P9c
  adapters use the shared walk. The [format matrix](package-format-matrix.md) names
  the mechanism and anchored client/server evidence separately for all 49 types.
- The [virtual operations guide](../operations/virtual-repositories.md) records
  R1–R11, family exceptions and known open defects. Its
  [inference register](../operations/virtual-repositories.md#inference-register)
  links the existing #216 entries; these remain pending vendor comparison.
- The [Terraform virtual configuration scenario](../../deploy/artifactweave/terraform/virtual-repositories)
  implements apply, clean plan and destroy for the provider-supported virtual
  resources ([QUA-01](https://github.com/weaveplatform/artifactweave/issues/1531)).

**M3 qualification boundary**

The retained native scenarios cover local plus remote resolution, including Go,
and the family-specific DDR publication flows. This is an implementation/evidence
map. The [merged-main workflow](https://github.com/weaveplatform/artifactweave/actions/runs/45191301585) passed on
`425ce4de9` at 95.2% coverage. The local `make gate` passed on that commit at
95.1%. It contains #1720, #1721 and #1726 as verified in the [qualification record](p18-qualification.md#earlier-phases).
P13 owns peer federation and P35 owns multi-node cache coordination.

<a id="p11-projects-webhooks-retention-replication"></a>

## P11: Projects, events, cleanup and single replication

Decisions: [0010](../research/decisions/0010-retention-trash-and-gc.md),
[0011](../research/decisions/0011-webhooks.md),
[0013](../research/decisions/0013-projects-and-environments.md),
[0033](../research/decisions/0033-persistent-work-queue.md).

**Allocation decision (2026-11-19).** P11 contains the documented behavior and
project-owned infrastructure that can be implemented before vendor observations. It
has its own complete exit; observation-dependent behavior belongs to the distinct
[P19a](#p19a-observation-dependent-compatibility) phase after P19. This is a scope
refactor, not a P11a/P11b split or a P11 sign-off waiting for P19.

**Current delivery.** Project lifecycle, effective roles and administrative privileges,
synchronous repository attachment and standard sharing, and storage quotas are
implemented on the #1730/#1731 authority foundations. Typed service events and
recoverable consumers, all 24 planned webhook subscription resources, package cleanup
execution/reports and single push and pull are merged. Scheduled/manual execute/status
(#1763) and two-instance native/provider qualification (#1764) are also merged.
#1765 demonstrated the exact combined-main full gate on 2026-11-23 (below). Project-aware
source sharing followed in P19a (#487).

**Qualification status (2026-11-22).** On merged main
`4bacb69d5fa4651fe314c25f7cffc54ecdb51b23`, which includes the #1840 repair (#1844),
the no-input [full workflow 45074906425](https://github.com/weaveplatform/artifactweave/actions/runs/45074906425)
passed all 20 required jobs; only `Documentation checks` and the format-only
`Affected-package coverage` lane skipped, as the full profile intends.
[Its coverage gate](https://github.com/weaveplatform/artifactweave/actions/runs/45074906425/job/137383187616)
measured 95.0% (105,682/111,219) with every package at or above 90%. Literal `make gate`
on the same revision passed vet, lint, unit/race/fuzz and Go acceptance (a first attempt
failed one P9 Maven remote timing test, since tracked as #1866 and fixed by #1868) but failed
`make cover` at 94.9% (105,559/111,180), 62 statements under the floor. `make gate`
merges only the unit and Go acceptance lanes. Merging that run's own `cover-unit-linux`
or `cover-unit-macos` with `cover-accept-go` gives the same 94.9%, so the shortfall does
not depend on the workstation; the hosted gate reaches 95% only with its feature,
native-client and conformance lanes. Deterministic project service and handler,
cleanup-report, replication-status and retention composition failure-path tests were
added in response and merged as #1862.

**Qualification (2026-11-23).** On merged main
`425ce4de9a680b6b6d89c9d62f1c41bffb7481ed`, which includes #1862, the #1868
outbound-timeout and #1865 cron-parser changes that P11 replication and cleanup
share, and #1883's idle work-queue lease read and parallel replication acceptance
suite, the no-input [full workflow 45191301585](https://github.com/weaveplatform/artifactweave/actions/runs/45191301585)
selected the full profile (3,753 unit and 3,137 acceptance tests) and passed all 20
required jobs; only `Documentation checks` and the format-only `Affected-package
coverage` lane skipped, as the full profile intends.
[Its coverage gate](https://github.com/weaveplatform/artifactweave/actions/runs/45191301585/job/137781702693)
merged 11 lane artifacts at 95.2% (109,488/115,050) with every package at or above 90%.
Literal `make gate` on a clean detached checkout of the same revision passed vet,
lint, unit/race/fuzz, Go acceptance, `make cover` at 95.1% (109,372/115,011) with
every package at or above 90%, govulncheck and the build. Earlier literal `make gate` attempts on
`8c7d9986a` and `e2d22420a` never failed a P11 assertion. They stopped on package
timeouts in the P2 trash walk test (cut by #1874) and in this phase's replication
acceptance package (#1882, shortened by #1883), on a lint timeout after a cold
build cache, and on a shared build cache another workstation build removed
mid-link. P11 has met its exit; closing
epic #1742 is left to the maintainer.

**Tracking.** [P11/P19a implementation baseline #1736](https://github.com/weaveplatform/artifactweave/issues/1736)

**Tasks**
1. Serve project lifecycle, roles/membership, environments, synchronous repository
   attach/detach and documented standard share/unshare. Enforce prefixes, effective
   role/environment/token ceilings, granular administration, quota accounting and
   configured soft/hard-limit behavior. Standard read-only sharing does not implement
   the unresolved project-aware repository sharing mode.
2. Generalize the existing transactional outbox for typed module events and independent
   consumer positions. Emit artifact/property/Docker/build/user events in the service
   mutation transaction and dispatch through durable work with rollback, lease-loss,
   deduplication and restart proof. P12–P17 depend on the P11 contracts they consume.
3. Implement webhook subscription CRUD, both handler configurations, criteria and
   template validation, sealed-secret lifecycle and redacted reads. Qualify the 24
   subscription resources required by the plan. Their management does not claim
   outbound delivery, signature, test or troubleshooting support (P19a adds those).
4. Implement package cleanup policy administration, shared Quartz scheduling,
   package-index/version-aware selection, enablement, dry runs, actual execution,
   stop/force-stop/force-disable and accurate run reports. Preserve trash/GC semantics.
   Unconfirmed additional path-pattern wire fields belong to P19a; build/bundle
   cleanup and archive policies retain P24/P16 ownership.
5. Implement single push and pull replication between two instances: configuration,
   sealed credentials, applicable controls, execute/status, scheduling and recoverable
   transfer. Reuse P9 transport/source controls and the durable work queue. P13 peer
   pairing and P37 multi-push/event/checksum protocols are separate capabilities.

**Exit criteria**
- Project provider resources and all 24 planned subscription resources apply, plan
  clean and destroy with current authorization, secret-redaction and API-effect proof.
- Committed service events reach independent consumers after restart; rolled-back
  changes publish no event and unrelated events are never lost by queue coalescing.
- A cleanup dry run reports eligible packages without changing bytes; an actual run,
  cancellation and report agree with observed storage effects.
- Single push and pull synchronize repositories consumed through a representative
  native client, with truthful status and interruption/revocation/restart evidence.
- The combined actual-main full gate meets the unchanged 95% total/90% per-package
  floors and required SQL/client/provider/fault checks. No P19/P19a ticket blocks this
  exit. #487 and vendor webhook execution remain visible P19a capabilities.

## P12: Descriptor export, system configuration, LDAP

Decisions: [0009](../research/decisions/0009-configuration-as-code.md),
[0019](../research/decisions/0019-human-authentication-tiers.md).

**Tasks**
1. XML descriptor `GET`, `baseUrl`, `webServer` with both `sslPort` and `httpsPort`, the nginx snippet, loggers. `baseUrl`, `webServer` and the snippet are stored and served through the descriptor service, and a stored `urlBase` takes precedence over `base_url` for every link (#1826). Temporary logger POST/DELETE/GET now change real process-local handlers with bounded expiry, guarded current authority and shutdown cleanup (#1827); cross-node propagation remains P35 and log collection/streaming remains P38.
2. Full YAML descriptor coverage: `backups`, `mailServer`, `security.*`, `gcConfig`, `trashcanConfig`, `quotaConfig`, `systemMessageConfig`.
3. LDAP bind and group sync through the Access LDAP API.

**Exit criteria**
- `platform_reverse_proxy`, `artifactory_backup`, `artifactory_mail_server`, `artifactory_property_set`, `artifactory_proxy`, `artifactory_repository_layout`, `artifactory_ldap_setting_v2` apply, plan clean, destroy.
- A descriptor round-trips through PATCH and `config apply`; LDAP bind works against a test container.

**Delivery.** Every P12 task is merged: XML export CFG-01 (#1842, with #1884
and #1896 aligning `xs:ID` keys and the exported sections with 7.161.26), base URL,
reverse proxy and nginx CFG-02 (#1863), temporary loggers CFG-03 (#1841), baseline
security CFG-04 (#1871), GC and trash can CFG-05 (#1865), global storage quota
CFG-06 (#1877), backups, mail and system message CFG-07 (#1867), LDAP connections,
bind and group synchronization LDAP-01 to LDAP-03 (#1857, #1864, #1879), NTLM and
redirected proxy credentials PRX-01/PRX-02 (#1850, #1854) and on replication push
(#1859), the seven provider resources QUA-01 (#1897), descriptor shape validation
(#1855), anonymous registry pulls (#303, #1819) and empty proxy-password idempotence
(#1800, #1815). The qualification audit found two more P12 gaps, fixed by #1907: a
`urlBase` at or above a CDN host was refused by PATCH but stored by `config apply`
and the bootstrap descriptor (#1902), and the global
`security.hideUnauthorizedResources` that P10 handed over had no implementation
(#1903). It also moved settings that earlier phases had assigned to P12 without a
P12 task to their delivering owner (#1904; DV-204).

**Epic acceptance, independently of task delivery.** EPIC-CFG (#1821): one
mixed descriptor applies through PATCH and `config apply` to the same protected XML
read model, with reapply, null and invalid-input atomicity (`descriptor.feature`),
the bootstrap descriptor through the same service (`internal/app` bootstrap tests,
including the #1902 CDN refusal), and the runtime effects of each section: nginx
validating the rendered snippet in a pinned container, loggers, baseline
security and global hiding, GC/trash can expiry, global quota admission and
warnings, and real SMTP delivery. EPIC-LDAP (#1822): OpenLDAP over LDAP and LDAPS on
SQLite and PostgreSQL, DN-pattern and search binds, connection tests, STATIC/DYNAMIC/HIERARCHICAL
group import and refresh, and membership revocation that reaches existing tokens
(`test/server/access`). EPIC-PRX (#1823): `jf` cold downloads through one NTLM
connection and through permitted and refused redirects, and replication push
through an NTLM proxy on both stores. EPIC-QUA (#1824): the required Terraform lane
applies, refreshes to an empty plan, reads back and destroys all seven exit-criteria
resources and writes `p12-provider-evidence.json`.

**Qualification (2026-11-23).** On merged main
`b910ea869b65c3f348caba9f432cf58342f8d9c3`, which includes #1907 and #1909, the
no-input [full workflow 45277781762](https://github.com/weaveplatform/artifactweave/actions/runs/45277781762)
selected the full profile (3,768 unit and 3,141 acceptance tests) and passed all 20 required jobs;
only `Documentation checks` and the format-only `Affected-package coverage` lane
skipped, as the full profile intends.
[Its coverage gate](https://github.com/weaveplatform/artifactweave/actions/runs/45277781762/job/138083686724)
merged 11 lane artifacts at 95.2% (109,666/115,238) with every package at or above 90%. Its
Terraform provider conformance lane applied the seven P12 resources and retained
`p12-provider-evidence.json` in `cover-terraform`. Literal `make gate` on a clean
detached checkout of the same revision passed vet, lint, unit/race/fuzz (276
packages) and 270 of 272 Go acceptance packages. `test/server/federation` and
`test/server/retention` timed out under workstation load (load average 30 to 60;
client and transaction deadlines, among them the setup upload of the P12 NTLM push
test, with no assertion reached) and passed when each was rerun once (GATE_RETRY),
after which `make cover` measured 95.1% (109,546/115,199) with every package at or
above 90%, govulncheck found no vulnerabilities and the build passed. An earlier
attempt on `47d08cfdb` failed `TestAccMigrateCommand`, which still expected eight
federation migrations after #1906 added the ninth (fixed by #1909, which derives
each stream's latest version from its files), and, under load, the NuGet
`TestAccSymbolsOppositeMovesOnPostgres` barrier deadline, which also covers its
PostgreSQL start-up. No P12 assertion failed in any attempt. P12 has met its exit;
closing the epics is left to the maintainer.

**After the qualified revision.** #1905 merged as #1912 (`ac9c17180`) with every
check of its own full CI run green, including Terraform provider conformance and
the coverage gate. The XML `security` element now follows 7.161.26's
`SecurityType`: it carries only `hideUnauthorizedResources` and
`passwordSettings.expirationPolicy`. The deprecated `artifactory_ldap_group_setting`
therefore no longer reads back, as on 7.x from 7.57.1. `artifactory_ldap_group_setting_v2`
and the seven exit-criteria resources are unaffected.

**Open follow-ups, outside the phase exit.** #1908 (the global hiding setting on the REST
surfaces 7.x also hides), #1873 (the P39 system message banner) and #1901 (the
weave provider's LDAP manager-password limitation). XML POST, vendor bootstrap
import and backup execution remain P36; other human identity P21/P22; later
operational APIs P38; observation P19.

## P13: Peer trust and federated repositories

Decisions: [0021](../research/decisions/0021-peer-trust-and-sync-protocol.md),
[0022](../research/decisions/0022-federated-repositories.md). Research:
[40](../research/40-federated-repositories-7x.md).

**Tracking.** [P13 implementation backlog and product baseline #1920](https://github.com/weaveplatform/artifactweave/issues/1920)

**Tasks**

Peer trust and the sync protocol (0021):
- PEER-01: specify artifactweave's own peer API (`/artifactweave/peer/v1/`) as `api/src/peer/`, generated like the JFrog-compatible services and outside the parity oracle.
- PEER-02: pairing through the Artifactory and Access `service_trust` `pairing`, `pairings`, `revoke` and `exchange` for `federated-repo/*` and `federated-repo/r`, with the signed single-use 300 s token, `/peer/v1/pair`, peer records and status, and the model's use-case rename from `federation`.
- PEER-03: signed peer transport: RFC 9421 signatures, nonces and five-minute skew, the protocol-version header, the peer client and the server middleware.
- PEER-04: stream delivery: pushed batches, 409 with the expected sequence, acknowledgements and cursors, pull mode, blob fetch, failed-fetch records and retention pruning.
- PEER-05: the stream snapshot and the full-sync fallback.

Federated repositories (0022):
- FED-01: members and configuration: the member URL rules, the paired-peer check (400), at most ten members, `mode`, the `terraformbackend` refusal, `federatedRepoUrlBase`, `configSync`, `migrate` and `convertToLocal`.
- FED-02: event sync of deploys, deletes, moves, copies and properties on the `repo:<key>` stream, applied with the HLC conflict rule and tombstones, with format metadata recomputed on each member.
- FED-03: receiver (unidirectional) members: receive only, paired through `federated-repo/r`.
- FED-04: `fullSync` and `forceFullSync` (with `?mirror`), `recovery`, `reconnect`, `removeMember`, `prioritization` and `propagateCreatedTime`.
- FED-05: status (v1 and v2 repository status, `mirrorsLag`, `unavailableMirrors`, `stateList`, `stateSummary`, `connectionStates`, `state`, `inconsistentRepos`) and the answers to the endpoints only RTFS serves ([research 40 §7](../research/40-federated-repositories-7x.md#7-federation-endpoints-and-how-artifactweave-answers-them)).
- FED-06: failed binaries: list, replay and delete.
- FED-07: federated cleanup selection with current peer download evidence ([#1798](https://github.com/weaveplatform/artifactweave/issues/1798)), extending P11's local and empty-member selection while preserving federated policy CRUD.

Qualification:
- QUA-01: the multi-instance harness in `test/peers`, built from P11's two-process pattern, and the Linux `acceptance-peers` CI job.
- QUA-02: Terraform, in the existing `terraform` CI job against three instances: every resource in the exit set applies with three members, refreshes to an empty plan, reads back and destroys, and writes `p13-provider-evidence.json`; provider faults get scenario workarounds.
- QUA-03: phase qualification: three-instance convergence, full-sync repair of a partitioned member, the hosted full run, literal `make gate` and this plan's record.

**Exit criteria**
- Three instances converge after deploys, deletes and property changes on each; full
  sync repairs a partitioned member.
- `artifactory_federated_*_repository` for every implemented federated type except
  `terraformbackend` ([the 35 resources in research 40](../research/40-federated-repositories-7x.md#9-terraform-exit-set))
  apply, plan clean, destroy.


### P13 qualification record

Baseline: main `d33c22d7a48864f8ea456e7a57459d1832072eea` (2026-11-27).
PR #1979 was rejected and closed. Its implementation and green runs do not qualify
this replacement. Existing merged feature delivery is retained; integrated phase
acceptance was rerun from main in an independent Artifactweave clone outside
Infraweave, with its own Git metadata and build areas, and is recorded under
**Final qualification** below.

The table maps every task to its merged owner and executable proof. Test names
ending in `SQLite/Postgres` denote both explicitly named entry points. Existing
server/component proof and new process proof have different scopes; neither is
silently substituted for the other.

| Task | Merged delivery | Executable evidence |
|---|---|---|
| PEER-01 | [#1939](https://github.com/weaveplatform/artifactweave/pull/1939), [`c351e33f`](https://github.com/weaveplatform/artifactweave/commit/c351e33fe9f8955361a297e660d34ee453f13c12) | Generated peer spec and API-ledger checks |
| PEER-02 | [#1945](https://github.com/weaveplatform/artifactweave/pull/1945), [`14bed964`](https://github.com/weaveplatform/artifactweave/commit/14bed9648a87af19d175eeac2bd7acb1a2b3edc3) | TestAccPairingSQLite/Postgres; TestAccPeerProtocolSQLite/Postgres |
| PEER-03 | [#1944](https://github.com/weaveplatform/artifactweave/pull/1944), [`8e10f500`](https://github.com/weaveplatform/artifactweave/commit/8e10f500535179cf93ec3b15854dd09e7369e9dc) | TestAccPeerProtocolSQLite/Postgres; TestAccPeerLivenessSQLite/Postgres |
| PEER-04 | [#1952](https://github.com/weaveplatform/artifactweave/pull/1952), [`b848dff1`](https://github.com/weaveplatform/artifactweave/commit/b848dff1c1637f3eb407a07b52d4fcf01b2f7a78) | TestAccStreamsSQLite/Postgres; TestAccPeerStreamSQLite/Postgres |
| PEER-05 | [#1957](https://github.com/weaveplatform/artifactweave/pull/1957), [`e997f052`](https://github.com/weaveplatform/artifactweave/commit/e997f0526a1f37c0b82c1df60a577c48f71b7a5b) | TestAccStreamResyncSQLite/Postgres; TestAccPeerStreamSQLite/Postgres |
| FED-01 | [#1953](https://github.com/weaveplatform/artifactweave/pull/1953), [`10a7aa61`](https://github.com/weaveplatform/artifactweave/commit/10a7aa617921fa32a5000e931c433205ab4d0483) | TestAccFederatedMembersSQLite/Postgres; provider federated-repositories scenario |
| FED-02 | [#1959](https://github.com/weaveplatform/artifactweave/pull/1959), [`8bc122f3`](https://github.com/weaveplatform/artifactweave/commit/8bc122f3dff730839dcbe69a1d08594b290607e6) | TestAccFederatedSyncSQLite/Postgres; TestAccFederatedFormatsSQLite/Postgres; TestAccPeerClientsSQLite/Postgres |
| FED-03 | [#1966](https://github.com/weaveplatform/artifactweave/pull/1966), [`80650f3d`](https://github.com/weaveplatform/artifactweave/commit/80650f3d2e0f7d77211bdfa923ff0c2b404db296) | TestAccFederatedReceiverSQLite/Postgres; TestAccFederatedReceiverPullSQLite/Postgres |
| FED-04 | [#1961](https://github.com/weaveplatform/artifactweave/pull/1961), [`e17a6f1b`](https://github.com/weaveplatform/artifactweave/commit/e17a6f1b13fb010a850588c269f8e96dd36b0571) | TestAccFederatedFullSyncSQLite/Postgres |
| FED-05 | [#1972](https://github.com/weaveplatform/artifactweave/pull/1972), [`05eae447`](https://github.com/weaveplatform/artifactweave/commit/05eae4473cae77c3fe0d086f96ffb67a42126270) | TestAccFederatedMonitoringSQLite/Postgres |
| FED-06 | [#1967](https://github.com/weaveplatform/artifactweave/pull/1967), [`5b59084f`](https://github.com/weaveplatform/artifactweave/commit/5b59084fd63a549a201048ede80643bf2e7d9723) | TestAccFailedFederatedBinariesSQLite/Postgres |
| QUA-01 | [#1940](https://github.com/weaveplatform/artifactweave/pull/1940), [`de14ca11`](https://github.com/weaveplatform/artifactweave/commit/de14ca115d05288c8d90e863f8edb4b28e59656a) | TestAccPeersHarnessSQLite/Postgres; required acceptance-peers coverage artifact |
| QUA-02 | [#1973](https://github.com/weaveplatform/artifactweave/pull/1973), [`1ff38529`](https://github.com/weaveplatform/artifactweave/commit/1ff385296bd341ca40e68d53f04d10db5d7cd10f) | make terraform TERRAFORM_MODE=apply; p13-provider-evidence.json |
| FED-07 | [#1990](https://github.com/weaveplatform/artifactweave/pull/1990), [`227d129c`](https://github.com/weaveplatform/artifactweave/commit/227d129c46ed7f816cfd4f8f2ce808894c9c000b) | TestAccFederatedCleanupSQLite/Postgres; TestAccFederatedCleanupNPMSQLite/Postgres; TestAccFederatedCleanupReceiverNPMSQLite/Postgres; `federated_cleanup.feature`; server cleanup-coordination fault, recovery and regression suites |
| QUA-03 | [#1987](https://github.com/weaveplatform/artifactweave/pull/1987), [`92110360`](https://github.com/weaveplatform/artifactweave/commit/9211036008238b5f8980571755153c32bdb5fa14); [#1994](https://github.com/weaveplatform/artifactweave/pull/1994), [`0fbd31cc`](https://github.com/weaveplatform/artifactweave/commit/0fbd31cc4d8b8a59c5193cd70fbe3f82ef710483) | TestAccPeerProtocolSQLite/Postgres; TestAccPeerStreamSQLite/Postgres; TestAccPeerClientsSQLite/Postgres; TestAccFederatedAPIExitSQLite/Postgres; status-only shared diagnostics (#1980); final qualification below |

Additional prerequisites are consumed through main: #1968/#1971 validates every
blob reference's declared size; #1969/#1970 isolates subprocess coverage;
#1974/#1975 repairs fixture admission budgets without changing production defaults;
#1976/#1977 requires actual 404s for absence; #1994 withholds pairing secrets and
signature material from shared failure diagnostics (#1980). Their failure evidence
remains historical evidence, not a replacement qualification pass.

**Exit criteria, epic acceptance and user decisions**

| Requirement | Executable evidence / disposition |
|---|---|
| Three instances, writes/deletes/properties from every origin, native resolutions everywhere (EPIC-FED) | `TestAccFederatedSyncSQLite/Postgres`, `TestAccPeerClientsSQLite/Postgres`; JF generic upload/download/property/delete, npm publish/pack, Maven deploy/cold resolve and Docker push/pull |
| Partition beyond configured retention, truthful status, full-sync repair and continued delivery (EPIC-FED) | `TestAccFederatedFullSyncSQLite/Postgres`, `TestAccFederatedMonitoringSQLite/Postgres`; the live stream case inspects actual scheduler pruning and subsequent snapshot fallback |
| Pairwise trust, `/r`, pairings and cancellation (EPIC-PEER) | `TestAccPeerProtocolSQLite/Postgres`, existing pairing and receiver suites |
| Signed requests and required signed responses; live replay/skew/tampering/version refusals (EPIC-PEER) | `TestAccPeerProtocolSQLite/Postgres`; authenticated version refusals retain signatures, preauthentication refusals are unsigned |
| Exactly-once ordered test-stream application through stopped receiver, partition, restart, pull and pruning/snapshot (EPIC-PEER) | `TestAccPeerStreamSQLite/Postgres`; exact applied histories and production scheduler progress, with existing `streamtest.Kind` and the shared production serving lifecycle |
| Keys and sensitive protocol material (EPIC-PEER; user clarification) | Private keys never appear in responses, logs or evidence. Required `Signature`/`Signature-Input` headers and protocol-required pairing responses remain. Logs, public refusal bodies and exported evidence redact pairing secrets and signature material; protocol suite checks live responses and logs |
| Receiving-only behavior and operation refusals (user decision; EPIC-FED) | Existing receiver/pull suites: incoming changes converge, local writes remain local, no outgoing replication, invalid full-sync/member operations refused |
| Failed-binary list/replay/delete and receiver-safe behavior (EPIC-FED) | `TestAccFailedFederatedBinariesSQLite/Postgres` and receiver suites |
| Cleanup protects recent, in-flight and newly admitted downloads (user decision; EPIC-FED) | #1990: `TestAccFederatedCleanup*SQLite/Postgres` and the cleanup-coordination suites prove coordinated exclusion, execution revalidation and fail-closed deletion when required coordination is unavailable; no observation window authorizes deletion |
| Provider 12.11.14: 35 resources over 34 kinds (user decision; EPIC-QUA) | Existing provider scenario applies, refreshes to an empty plan, reads back and destroys with three members; retain its sanitized `p13-provider-evidence.json` |
| Provider exclusions (user decision) | `docker_v1` is superseded; `releasebundles` belongs to P15; `terraformbackend` is refused and has no federated provider resource |
| Six types without provider resources (user decision) | `TestAccFederatedAPIExitSQLite/Postgres`: `pub`, `nix`, `machinelearning`, `bazelmodules`, `luarocks`, `agentpackages`, repository API creation plus item/property/delete convergence from every origin |
| Member validation, configSync and RTFS-only answers (EPIC-FED) | Existing members/monitoring suites and provider scenario; runtime contract remains ADR 0022 |
| Required multi-instance lane contributes coverage (EPIC-QUA) | `acceptance-peers` runs all peer scenarios, requires pinned client prerequisites on Linux and uploads `cover-accept-peers`; child exits and coverage errors fail the lane |
| Final workflow, local gate and unchanged 95/90 floors (EPIC-QUA) | Passed on merged main `5c596519`; see **Final qualification** |
| Independent epic acceptance | EPIC-PEER #1921, EPIC-FED #1922 and EPIC-QUA #1923 remain open independently of child delivery; maintainer owns review, merge and closure |

**Receiving phases.** P14 owns Access Federation and `pfed`/`grid` topology;
P19/#216 owns live vendor comparison, with no early trial in P13; P37 owns
cross-vendor federation/RTFS interoperability and cold-instance migration;
P40 owns Mission Control/bridge/estate integration. These are receiving owners,
not silently omitted P13 acceptance criteria.

**Qualification provenance.** Replacement local and hosted results must identify
the tested revision, exact command, pass/failure/skip counts and retained evidence.
A PR-head pass is not merged-main phase acceptance.

**Final qualification** (2026-11-30) ran on merged main
[`5c596519`](https://github.com/weaveplatform/artifactweave/commit/5c59651913058d6b19f3d31408413dee9a2bf76c),
which contains every task above plus #1996.

- No-input full workflow [46386188403](https://github.com/weaveplatform/artifactweave/actions/runs/46386188403)
  succeeded with all 20 required jobs passing. Two jobs were skipped, as expected
  for a dispatch: Documentation checks and Affected-package coverage.
  - Multi-instance peers job `141737269458`: `ok test/peers 520.277s`, 46 top-level
    tests passed with zero skips, including `TestAccPeerClientsSQLite/Postgres`.
  - Native clients job `141737269410`: `ok test/acceptance 1414.486s`.
  - Terraform provider conformance job `141737269432` passed.
  - Coverage gate job `141758397400`: 95.1% total (117712/123835); the 90%
    per-package floor was satisfied.
- Literal quiet-window `make gate` on `5c596519`: not completed. Attempts on that commit stopped on host load or disk, without a test fault, and none passed. The passing literal `make gate` for P13 is the [P14 record](#p14-qualification-record)'s on merged main `689f7bd1`, which contains every P13 change.

Earlier attempts are diagnostic history, not qualification:

- The full workflow [46344224411](https://github.com/weaveplatform/artifactweave/actions/runs/46344224411)
  at `227d129c` passed every native scenario, then reached the former 35-minute
  Go timeout ([#1995](https://github.com/weaveplatform/artifactweave/issues/1995),
  fixed by #1996).
- A local gate on Go 1.27.3 failed govulncheck on standard-library advisory
  GO-2026-6859, which is fixed in 1.27.4.
- Local gate attempts that overlapped other builds, or ran out of disk, timed out
  without a test fault.

EPIC-PEER #1921, EPIC-FED #1922 and EPIC-QUA #1923 are closed by the maintainer.

## P14: Platform federation and topology

Decisions: [0025](../research/decisions/0025-platform-federation-and-topology.md),
building on [0021](../research/decisions/0021-peer-trust-and-sync-protocol.md) and
[0022](../research/decisions/0022-federated-repositories.md). Research:
[16 §3](../research/16-enterprise-products.md#3-platform-federation-and-topology),
[40](../research/40-federated-repositories-7x.md).

**Tracking.** [P14 implementation backlog and product baseline #1999](https://github.com/weaveplatform/artifactweave/issues/1999)

**Tasks**

Access Federation (0025):
- AFED-01: the access module's identity change feed and apply contract: users (with PHC password hashes), groups, v2 permissions, token records without their JWTs, and projects with their roles, environments and members, plus the global roles and environments, published inside each write's transaction and applied with the source as authority.
- AFED-02: `access-federation` and `platform-federation` pairing through `service_trust` and `/peer/v1/pair`, with the source's public token keys shared at `access-federation` pairing and re-shared on rotation; imported keys verify federated tokens and never sign.
- AFED-03: the `access` stream kind: one-way, source-wins delivery to registered, active targets, the per-target entity selection and the group and permission filters, snapshot and full broadcast, `force_override`, and a stale target paused until a full broadcast revives it.
- AFED-04: the seven `/access/api/v1/system/federation` operations: list, register, validate, get, update, delete and `full_broadcast`.

Platform federations and Grid topology (0025):
- TOPO-01: JPD records derived from peers, the local instance reported with `local: true`, and `GET /grid/api/v1/jpds`.
- TOPO-02: `pfed` follower JPDs: add (pairing for `platform-federation` with the supplied token), list, get, update and remove.
- TOPO-03: `pfed` federations: connection groups over follower JPDs and their entity types, stored as configuration; P27 moves the Curation data.
- TOPO-04: Grid topologies: create, list, get, update and delete, with site status from peer status.
- TOPO-05: Grid monitoring: per-entity synchronisation status, the entity list and the summary, derived from the `access` stream cursors.
- TOPO-06: `gridTopologyId` on federated repositories: a linked repository takes its members from the topology's sites.

Qualification:
- QUA-01: three-instance `acceptance-peers` scenarios for every exit criterion.
- QUA-02: phase qualification: the hosted full run, literal `make gate` and this plan's record.

**Exit criteria**
- A user, group, permission, token, project and environment created on a source appear on its Access Federation targets; filters exclude what they name; a federated token authenticates on a target; a stale target recovers through `full_broadcast`.
- `pfed` and `grid` report the federation's JPDs, topologies and their health, and per-entity synchronisation status.
- A federated repository linked to a Grid topology has that topology's sites as its members.

### P14 qualification record

Baseline: main `d8f596bae81ff7314cd79f800374a14a5938336d` and the plan and decision
0025 at #1998 head `7249e0148` (2026-11-30), as
[#1999](https://github.com/weaveplatform/artifactweave/issues/1999) records.

The table maps every task to its merged owner and executable proof. Test names
ending in `SQLite/Postgres` denote both explicitly named entry points in `test/peers`,
which the `acceptance-peers` job runs across three instances.

| Task | Merged delivery | Executable evidence |
|---|---|---|
| AFED-01 | [#2016](https://github.com/weaveplatform/artifactweave/pull/2016), [`e5c71286`](https://github.com/weaveplatform/artifactweave/commit/e5c712864c52a294cff2f50a4f157c6df0f75735) | `IdentityFeed` in the app store contract (`internal/app/storetest`) on SQLite and Postgres; `identitysync` publisher, applier and fault suites; convergence through AFED-03 and QUA-01 |
| AFED-02 | [#2015](https://github.com/weaveplatform/artifactweave/pull/2015), [`a2976226`](https://github.com/weaveplatform/artifactweave/commit/a2976226cc428e6674b61c3b16aba4424afafa5d) | TestAccAccessFederationPairingSQLite/Postgres; federated token key suites in `access/core/token` |
| TOPO-01 | [#2017](https://github.com/weaveplatform/artifactweave/pull/2017), [`42f0aa4c`](https://github.com/weaveplatform/artifactweave/commit/42f0aa4c5b71fd61b8a13850cb75eee2b25b089d) | TestAccGridJPDsSQLite/Postgres; TestAccGridJPDsOverStores |
| AFED-03 | [#2027](https://github.com/weaveplatform/artifactweave/pull/2027), [`69eba55e`](https://github.com/weaveplatform/artifactweave/commit/69eba55e7e1bb2a5b6dc2e8efe3d8a6ac0beb03b) | TestAccAccessFederationSyncSQLite/Postgres; `accessfed` stream, harness and fault suites |
| TOPO-02 | [#2029](https://github.com/weaveplatform/artifactweave/pull/2029), [`cb44e255`](https://github.com/weaveplatform/artifactweave/commit/cb44e255705a6e7df1ac3bdfb88e74fd92812ffc) | TestAccPfedFollowersSQLite/Postgres; TestAccPfedFollowersOverStores |
| TOPO-04 | [#2032](https://github.com/weaveplatform/artifactweave/pull/2032), [`f9347e9a`](https://github.com/weaveplatform/artifactweave/commit/f9347e9a9fb629a21e7caf473342d9f1188c6a69) | TestAccGridTopologySitesSQLite/Postgres; TestAccGridTopologiesOverStores |
| TOPO-03 | [#2033](https://github.com/weaveplatform/artifactweave/pull/2033), [`e010e8d0`](https://github.com/weaveplatform/artifactweave/commit/e010e8d0d4d43098ff88777e8aadb7482a0125bd) | TestAccPfedFederationsSQLite/Postgres; TestAccPfedFederationsOverStores |
| TOPO-06 | [#2034](https://github.com/weaveplatform/artifactweave/pull/2034), [`497b25bc`](https://github.com/weaveplatform/artifactweave/commit/497b25bca3a6fb10ca73713fc0a5897e35f415ad) | TestAccFederatedTopologyMembersSQLite/Postgres |
| AFED-04 | [#2036](https://github.com/weaveplatform/artifactweave/pull/2036), [`bcd5cb45`](https://github.com/weaveplatform/artifactweave/commit/bcd5cb45b3c769019317c9835d5945502e650255) | TestAccAccessFederationAPISQLite/Postgres; TestAccAccessFederationTargetsOverStores; API-ledger checks |
| TOPO-05 | [#2040](https://github.com/weaveplatform/artifactweave/pull/2040), [`b2d4ee3c`](https://github.com/weaveplatform/artifactweave/commit/b2d4ee3cfa770fa38180ad834036fdbaae42a11b) | TestAccGridMonitoringSQLite/Postgres; TestAccGridMonitoringOverStores; TestAccPeerCursorSentSeqMigration |
| QUA-01 | [#2050](https://github.com/weaveplatform/artifactweave/pull/2050), [`4d61ff5e`](https://github.com/weaveplatform/artifactweave/commit/4d61ff5e9f82a5bf0a169d72baef63a5ef5f61be) | TestAccPlatformFederationSQLite/Postgres, one named subtest per exit criterion; `internal/access/` selects `acceptance-peers` |
| QUA-02 | This record ([#2014](https://github.com/weaveplatform/artifactweave/issues/2014)) | Final qualification below |

Defects found during P14 were ticketed and fixed separately; each fix is on main
before the qualifying commit. Their failure evidence is diagnostic history, not a
qualification pass.

| Ticket | Fix | Merge commit | Kind |
|---|---|---|---|
| [#2023](https://github.com/weaveplatform/artifactweave/issues/2023) a failed upload's second complete can answer success | [#2024](https://github.com/weaveplatform/artifactweave/pull/2024) | [`60a7be31`](https://github.com/weaveplatform/artifactweave/commit/60a7be31ddac2f965d791365435fce4f0599d68d) | Product (multipart) |
| [#2025](https://github.com/weaveplatform/artifactweave/issues/2025) `TestAccBlobSizeRetryMixedPendingSQLite` races a background retry | [#2026](https://github.com/weaveplatform/artifactweave/pull/2026) | [`32e22272`](https://github.com/weaveplatform/artifactweave/commit/32e22272ec74bd6900f09bd31d638b25f3908baf) | Test |
| [#2030](https://github.com/weaveplatform/artifactweave/issues/2030) Linux packages acceptance cancelled at 40 minutes | [#2031](https://github.com/weaveplatform/artifactweave/pull/2031) | [`924c808e`](https://github.com/weaveplatform/artifactweave/commit/924c808ed83aa6a9787643365a60307658df2025) | CI |
| [#2035](https://github.com/weaveplatform/artifactweave/issues/2035) request-log audit misses an unfinished download | [#2038](https://github.com/weaveplatform/artifactweave/pull/2038) | [`42114449`](https://github.com/weaveplatform/artifactweave/commit/4211444951bdf070920ab268fb1b0d610bb9d09e) | Test |
| [#2037](https://github.com/weaveplatform/artifactweave/issues/2037) native-client downloads have no second source | [#2039](https://github.com/weaveplatform/artifactweave/pull/2039) | [`a850a353`](https://github.com/weaveplatform/artifactweave/commit/a850a353e3fc39a5e19acd576922e4df5e04916c) | CI |
| [#2041](https://github.com/weaveplatform/artifactweave/issues/2041) Terraform PKCE login callback intermittently fails | [#2042](https://github.com/weaveplatform/artifactweave/pull/2042) | [`8351351d`](https://github.com/weaveplatform/artifactweave/commit/8351351da8b4ab173742f38d93d0909d6fa61511) | Test (client workaround) |
| [#2043](https://github.com/weaveplatform/artifactweave/issues/2043) default write budget rejects JFrog's Terraform provider during a federated apply | [#2044](https://github.com/weaveplatform/artifactweave/pull/2044) | [`fe2b27b6`](https://github.com/weaveplatform/artifactweave/commit/fe2b27b6181286c285db8f06eff2abb517ce0ae4) | Product (API limits) |
| [#2045](https://github.com/weaveplatform/artifactweave/issues/2045) request-budget write contends for the SQLite writer | [#2049](https://github.com/weaveplatform/artifactweave/pull/2049) | [`c36f6018`](https://github.com/weaveplatform/artifactweave/commit/c36f6018b3b848dd6191fc50025efe1f15c0cfdf) | Product (API limits) |
| [#2046](https://github.com/weaveplatform/artifactweave/issues/2046) topology scenarios fail when a site's liveness goes stale | [#2047](https://github.com/weaveplatform/artifactweave/pull/2047) | [`5bad9b90`](https://github.com/weaveplatform/artifactweave/commit/5bad9b90d082848982de2586240fc8f7fa7344e7) | Test |
| [#2048](https://github.com/weaveplatform/artifactweave/issues/2048) seeded default permissions held as Access Federation conflicts | [#2053](https://github.com/weaveplatform/artifactweave/pull/2053) | [`689f7bd1`](https://github.com/weaveplatform/artifactweave/commit/689f7bd1ca2ad3a1ec9b2d8d49354a81bbf8ba98) | Product (Access Federation) |

**Exit criteria and epic acceptance**

| Requirement | Executable evidence / disposition |
|---|---|
| A user, group, permission, token, project and environment created on a source appear on its targets (EPIC-AFED; DV-211) | `TestAccPlatformFederationSQLite/Postgres` `every_entity_type_converges_on_targets`; `TestAccAccessFederationSyncSQLite/Postgres` |
| Filters exclude what they name (EPIC-AFED) | `filters_exclude_what_they_name`; `accessfed` selection suites |
| A federated token authenticates on a target; imported keys never sign (EPIC-AFED) | `federated_token_authenticates_on_target`; `TestAccAccessFederationPairingSQLite/Postgres` and the `access/core/token` key suites |
| A stale target recovers through `full_broadcast` (EPIC-AFED) | `stale_target_recovers_through_full_broadcast`; `TestAccAccessFederationAPISQLite/Postgres` (202/204/304) |
| Targets register through the seven `/access/api/v1/system/federation` operations (EPIC-AFED) | `access_targets_register_through_the_api`; `TestAccAccessFederationAPISQLite/Postgres` |
| `pfed` reports followers and federations (EPIC-TOPO) | `pfed_lists_followers_and_federations`; `TestAccPfedFollowers*` and `TestAccPfedFederations*` |
| `grid` reports JPDs, topologies and their health (EPIC-TOPO) | `grid_reports_jpds_and_topology_sites`; `TestAccGridJPDs*` and `TestAccGridTopologySites*` |
| Per-entity synchronisation status (EPIC-TOPO) | `monitoring_reports_each_entity_per_site`; `TestAccGridMonitoringSQLite/Postgres` |
| A federated repository linked to a Grid topology has its sites as members (EPIC-TOPO) | `topology_linked_repository_converges`; `TestAccFederatedTopologyMembersSQLite/Postgres` |
| pfed federations store Curation entity types as configuration only | Partial by design (decision 0025); P27 moves the Curation data |
| Required multi-instance lane contributes coverage (EPIC-QUA) | `acceptance-peers` runs every P14 scenario and uploads `cover-accept-peers` |
| Final workflow, local gate and unchanged 95/90 floors (EPIC-QUA) | Passed on merged main `689f7bd1`; see **Final qualification** |
| Independent epic acceptance | EPIC-AFED #2000, EPIC-TOPO #2001 and EPIC-QUA #2002 remain open independently of child delivery; the maintainer owns review, merge and closure |

**Receiving phases.** P27 owns Curation data over pfed; P26 OneModel topology and
monitoring queries; P37 vendor federation interoperability and JFrog Grid's private
transport; P40 Mission Control, licences and external estate integration; P19/#216
the live 7.x comparison. Every inferred P14 answer is logged on
[#216](https://github.com/weaveplatform/artifactweave/issues/216).

**Final qualification** (2026-12-01) ran on merged main
[`689f7bd1`](https://github.com/weaveplatform/artifactweave/commit/689f7bd1ca2ad3a1ec9b2d8d49354a81bbf8ba98),
which contains every task and fix above.

- No-input full workflow [46629580609](https://github.com/weaveplatform/artifactweave/actions/runs/46629580609)
  succeeded on attempt 2, with all 20 required jobs passing. Two jobs were skipped, as
  expected for a dispatch: Documentation checks and Affected-package coverage.
  - Multi-instance peers job `142613438721` (run in attempt 1 as `142580576270`):
    `ok test/peers 704.907s`, 66 top-level `TestAcc` tests passed with zero skips,
    including all nine named subtests of `TestAccPlatformFederationSQLite/Postgres`.
  - Native clients job `142613414444`: `ok test/acceptance 2050.677s`.
  - Terraform provider conformance job `142613355546` passed: all 35 federated
    resources across three members, and both single-replication provider scenarios.
  - Coverage gate job `142616841825`: 95.1% total (120754/127000); the 90%
    per-package floor was satisfied.
- Literal quiet-window `make gate` with Go 1.27.4, a private GOCACHE and `GOWORK=off`
  passed on the same commit (started 2026-12-01T14:21Z with 34 GiB free, 42m22s wall
  time): vet, lint, unit and acceptance tests (580 `ok` package results across the unit and acceptance runs, no failures), 95.0%
  total coverage (120640/126961) with the 90% per-package floor satisfied, govulncheck
  "No vulnerabilities found" and every cross-compile target built. The P13 code is part
  of this commit, so this is also the passing local gate for P13.

Earlier attempts are diagnostic history, not qualification:

- Full workflow attempt 1 of run 46629580609: Terraform provider conformance job
  `142580576207` failed on a transient download (`curl: (22) The requested URL returned
  error: 618` in the SQLite single-replication provider scenario; the Postgres scenario
  passed), and the coverage gate `142612867228` failed only for that missing source.
  Rerunning the failed jobs passed.
- Local gate attempt 1 (32 GiB free) failed in `accept-go` after 44m34s under host load
  (load average about 32 on 10 cores): request-budget charges timed out on the store,
  so Postgres peer tests met 503 "API admission is temporarily unavailable", and two
  SQL store packages reached the 15-minute test timeout. Every one of these passes on
  hosted CI and in the passing local gate.
- Local gate attempt 2 overlapped another project's test run and was stopped in
  `accept-go`, with no failure, when the shared disk filled.
- Local gate attempt 3 failed in `accept-go` after 35m21s because every container on
  the host, other projects' included, was killed (exit 137) at about 14:15Z while
  tests were using their Postgres containers (`connection reset by peer`,
  `connection refused`). There was no test fault.

## P15: Release bundles v1 and Distribution

Decisions: [0023](../research/decisions/0023-release-bundles-and-distribution.md),
building on [0021](../research/decisions/0021-peer-trust-and-sync-protocol.md),
[0017](../research/decisions/0017-sealed-columns-and-master-key.md) and
[0012](../research/decisions/0012-search-and-aql.md). Research:
[16 §1](../research/16-enterprise-products.md#1-distribution-and-release-bundles-v1),
[17 §5](../research/17-undocumented-shapes.md#5-distribution-and-release-bundles-v1),
[15 §2.15](../research/15-data-model.md#215-release-bundles-v1-and-distribution-research-16).

**Tracking.** [P15 implementation backlog and product baseline #2074](https://github.com/weaveplatform/artifactweave/issues/2074)

**Tasks**

Signing and trusted keys (0023):
- KEY-01: the three trusted-key operations under `/artifactory/api/security/keys/trusted` behind an `access/api` contract, with create answering 201, and the Terraform scenario for `artifactory_distribution_public_key`.
- KEY-02: bundle signing keys in their own sealed table, `bundle_signing_keys`, in the access module behind an `access/api` contract, apart from the token signing keys.
- KEY-03: the canonical manifest, its detached OpenPGP signature and its verification, the passphrase precedence, and the six `keys/pgp` operations: list, upload in the wrapped and the flat form, aliases, and read, rename and delete by alias.
- KEY-04: `keys/pgp/propagate`: the public key lands in each edge's trusted keys, and the answer is the propagation report.

Release bundles v1 (0023):
- RB-01: the releases module assembled and wired into the application, the Distribution error envelope, and the four system operations: `info`, `ping`, and the settings read and write.
- RB-02: a release bundle's AQL queries resolved through the items domain as the caller, behind an `artifacts/api` contract.
- RB-03: bundle versions: create (201, 200 on a dry run, 409 when the version exists), update while open, read, list, `HEAD`, `LATEST` and delete, with path mappings and added and excluded properties.
- RB-04: the `releasebundles` format handler, the `release-bundles` system repository and its write restrictions, the contract that places bundle content by SHA-256, and `artifactory_federated_releasebundles_repository` in the Terraform exit set.
- RB-05: `sign` and `sign_immediately`, the manifest's SHA-256 in `X-Checksum-Sha256`, and the copy of the artifacts in the storing repository.
- RB-06: the Artifactory bundle view's four operations, for bundles stored as source and received as target, as `json` and `jws`.
- RB-07: export and import, six operations, reading archives only from `distribution.import_dir`.
- RB-08: the AQL `releases` and `release_artifacts` domains.
- RB-09: Distribution permissions as projections of the `destination` resource, and the Distribution token operations, seven operations in all.

Distribution to edges (0023, 0021):
- DIST-01: `distribution` pairing on peer protocol 1.2, with the edge reporting its role, site name, city and country code, and `distribution.edge_role`.
- DIST-02: an edge follows JFrog Edge's restrictions: no federated repositories, Smart Remote only, no replication, the `artifactory-edge-uploads` repository as the only place for direct uploads, other local repositories read-only, and distribution content accepted.
- DIST-03: the edge's receive service: staging until the stream completes, verification against the edge's trusted keys, placement at the target paths, missing repositories created on request, and the received record.
- DIST-04: the `distribution` stream kind, one stream per tracker and edge, with its priority order.
- DIST-05: distribute by rules: trackers and jobs, 200 on a dry run and 202 otherwise, priority, abort, `edge_nodes`, and the four status reads in the union shape, seven operations in all.
- DIST-06: remote delete with `on_success` keep or delete, deleting a distributed bundle, and the delete tracker.
- DIST-07: `dynamic/distribute` and the four maintenance operations.
- DIST-08: typed webhook events for the `release_bundle`, `distribution`, `artifactory_release_bundle` and `destination` domains, committed with their writes; P19a qualifies receiver-observed delivery.

Retention and archive (0023):
- RET-01: bundle retention v1, eight operations: configuration, enable (405 when disabled), keep marks, report, delete, audit and the cron run.
- RET-02: the bundle-delete `archive` flag: its 7.x meaning researched from JFrog's sources, then the intended effect implemented, or a deviation recorded with its live-capture dependency. Accepting the flag without effect does not close it. Result: no source then established the effect, so `archive=true` answered 400 and deleted nothing. P19a #2146 then found the Distribution 1.x docs and implements their effect: the version is kept and marked archived [I], retiring DV-213.

Qualification:
- QUA-01: source-and-edge `acceptance-peers` scenarios for every exit criterion, on SQLite and PostgreSQL, driven by `jf ds`, including a manifest altered in transit.
- QUA-02: phase qualification: the hosted full run, literal `make gate` and this plan's record.

**Exit criteria**
- `jf ds rbc`, `rbu` and `rbs` create, update and sign a bundle; the signed manifest's SHA-256 is returned and the artifacts are stored in the storing repository.
- `jf ds rbd --sync` distributes it to an edge peer chosen by rules; the edge verifies the signature against its trusted keys and serves the artifacts at their target paths; a manifest altered in transit fails on the edge and the tracker reports `Failed`.
- `jf ds rbdel` removes the bundle from the edge and the source.
- An edge refuses a deploy to an ordinary local repository, a federated repository, a remote that is not smart and a replication, and accepts a direct upload only in `artifactory-edge-uploads`.
- Bundle retention removes expired versions and honours keep marks.
- `artifactory_distribution_public_key` and `artifactory_federated_releasebundles_repository` apply, plan clean and destroy.
- The 16 retained Distribution operations answer 501 in the Distribution envelope with their receiving phases.

### P15 qualification record

P15 started from main `8ac46bbf4` and the plan and decision 0023 at #2072 head
`47f738444` (2026-12-01), as [#2074](https://github.com/weaveplatform/artifactweave/issues/2074) records.

| Task | Merged PR | Commit | Executable evidence |
|---|---|---|---|
| KEY-01 ([#2080](https://github.com/weaveplatform/artifactweave/issues/2080)) | [#2105](https://github.com/weaveplatform/artifactweave/pull/2105) | `f0f8f00751bf` | `TestUnitTrustedKeys`, `TestAccTrustedKeyEnsureRaceInsideTransaction`, and Terraform `distribution-keys` |
| KEY-02 ([#2085](https://github.com/weaveplatform/artifactweave/issues/2085)) | [#2117](https://github.com/weaveplatform/artifactweave/pull/2117) | `38ca5cb7bb30` | `TestUnitBundleKeysLeaveTokenKeys` and the Access store contract |
| KEY-03 ([#2087](https://github.com/weaveplatform/artifactweave/issues/2087)) | [#2123](https://github.com/weaveplatform/artifactweave/pull/2123) | `c8c920102768` | `TestUnitCanonicalManifest` and releases signing/key HTTP tests |
| KEY-04 ([#2096](https://github.com/weaveplatform/artifactweave/issues/2096)) | [#2128](https://github.com/weaveplatform/artifactweave/pull/2128) | `8d7238235e8d` | `TestAccDistributionKeyPropagationSQLite` and `TestAccDistributionKeyPropagationPostgres` |
| RB-01 ([#2081](https://github.com/weaveplatform/artifactweave/issues/2081)) | [#2106](https://github.com/weaveplatform/artifactweave/pull/2106) | `f810341f5b63` | `TestUnitDistributionSystemOperations` and the generated route status matrix |
| RB-02 ([#2082](https://github.com/weaveplatform/artifactweave/issues/2082)) | [#2109](https://github.com/weaveplatform/artifactweave/pull/2109) | `e3db0350c5f8` | `TestUnitReleaseBundleResolvesAsCaller` |
| RB-03 ([#2086](https://github.com/weaveplatform/artifactweave/issues/2086)) | [#2116](https://github.com/weaveplatform/artifactweave/pull/2116) | `83278fb3977a` | `TestUnitReleaseBundleVersions` and `TestUnitReleaseBundleListsPage` |
| RB-04 ([#2083](https://github.com/weaveplatform/artifactweave/issues/2083)) | [#2112](https://github.com/weaveplatform/artifactweave/pull/2112) | `66e3410e5157` | `TestAccBundleItemsFederatedSQLite` and `TestAccBundleItemsFederatedPostgres`; federated releasebundles Terraform resource |
| RB-05 ([#2088](https://github.com/weaveplatform/artifactweave/issues/2088)) | [#2126](https://github.com/weaveplatform/artifactweave/pull/2126) | `ebdb47e5b7e6` | `TestAccReleaseBundleSigningOverStores` |
| RB-06 ([#2089](https://github.com/weaveplatform/artifactweave/issues/2089)) | [#2125](https://github.com/weaveplatform/artifactweave/pull/2125) | `1c74f40fed55` | `TestUnitReleaseBundleView` and `TestUnitReleaseBundleViewDeleteKept` |
| RB-07 ([#2098](https://github.com/weaveplatform/artifactweave/issues/2098)) | [#2152](https://github.com/weaveplatform/artifactweave/pull/2152) | `8792c107b241` | `TestAccReleaseBundleExportImportOverStores` |
| RB-08 ([#2090](https://github.com/weaveplatform/artifactweave/issues/2090)) | [#2141](https://github.com/weaveplatform/artifactweave/pull/2141) | `8de3be516bda` | `TestAccReleaseBundleAQL` and the AQL store contract |
| RB-09 ([#2091](https://github.com/weaveplatform/artifactweave/issues/2091)) | [#2118](https://github.com/weaveplatform/artifactweave/pull/2118) | `76ae6911d6c1` | `TestUnitDistributionSecurity` |
| DIST-01 ([#2084](https://github.com/weaveplatform/artifactweave/issues/2084)) | [#2108](https://github.com/weaveplatform/artifactweave/pull/2108) | `e318fe193a53` | `TestAccDistributionPairingSQLite` and `TestAccDistributionPairingPostgres` |
| DIST-02 ([#2094](https://github.com/weaveplatform/artifactweave/issues/2094)) | [#2119](https://github.com/weaveplatform/artifactweave/pull/2119) | `b2fb94bacf7b` | `TestAccDistributionEdgeRestrictionsSQLite` and `TestAccDistributionEdgeRestrictionsPostgres` |
| DIST-03 ([#2095](https://github.com/weaveplatform/artifactweave/issues/2095)) | [#2127](https://github.com/weaveplatform/artifactweave/pull/2127) | `bc251e2e8943` | `TestAccReceiveDistributedBundle` and the releases receiver contract |
| DIST-04 ([#2097](https://github.com/weaveplatform/artifactweave/issues/2097)) | [#2135](https://github.com/weaveplatform/artifactweave/pull/2135) | `89f7c2827bec` | `TestAccDistributionStreamSQLite` and `TestAccDistributionStreamPostgres` |
| DIST-05 ([#2099](https://github.com/weaveplatform/artifactweave/issues/2099)) | [#2143](https://github.com/weaveplatform/artifactweave/pull/2143) | `761dfaaee2a9` | `TestAccDistributionDistributeSQLite` and `TestAccDistributionDistributePostgres` |
| DIST-06 ([#2100](https://github.com/weaveplatform/artifactweave/issues/2100)) | [#2151](https://github.com/weaveplatform/artifactweave/pull/2151) | `45ee0e6ba412` | `TestAccDistributionRemoteDeleteSQLite` and `TestAccDistributionRemoteDeletePostgres` |
| DIST-07 ([#2101](https://github.com/weaveplatform/artifactweave/issues/2101)) | [#2155](https://github.com/weaveplatform/artifactweave/pull/2155) | `e290c1b5ba33` | `TestAccDistributionMaintenanceSQLite` and `TestAccDistributionMaintenancePostgres` |
| DIST-08 ([#2102](https://github.com/weaveplatform/artifactweave/issues/2102)) | [#2159](https://github.com/weaveplatform/artifactweave/pull/2159) | `b88651b8e060` | Release event unit and store contracts and the source/edge event sequence in the peer distribution and delete scenarios |
| RET-01 ([#2092](https://github.com/weaveplatform/artifactweave/issues/2092)) | [#2124](https://github.com/weaveplatform/artifactweave/pull/2124) | `ef7867e0ce46` | `TestUnitBundleRetentionScheduledByRuntime` and the bundle retention status matrix |
| RET-02 ([#2093](https://github.com/weaveplatform/artifactweave/issues/2093)) | [#2145](https://github.com/weaveplatform/artifactweave/pull/2145) | `d83e29aa3a2c` | Archive refusal status matrix and DV-213, since retired: P19a #2146 keeps and marks the version as Distribution 1.x documented |
| QUA-01 ([#2103](https://github.com/weaveplatform/artifactweave/issues/2103)) | [#2171](https://github.com/weaveplatform/artifactweave/pull/2171) | `f22136c420a7` | `TestAccReleaseBundleDistributionSQLite` and `TestAccReleaseBundleDistributionPostgres` |
| QUA-02 ([#2104](https://github.com/weaveplatform/artifactweave/issues/2104)) | This qualification record | Commit containing this record | Merged-main full workflow and literal local `make gate` |

| Defect | Fix PR | Commit | Kind |
|---|---|---|---|
| [#2107](https://github.com/weaveplatform/artifactweave/issues/2107), public-key provider import and drift | [#2105](https://github.com/weaveplatform/artifactweave/pull/2105) | `f0f8f00751bf` | Client workaround for tabbed armour. The Terraform provider follow-up stays open |
| [#2110](https://github.com/weaveplatform/artifactweave/issues/2110), sbt client download | [#2113](https://github.com/weaveplatform/artifactweave/pull/2113) | `bba7af6773d4` | CI |
| [#2111](https://github.com/weaveplatform/artifactweave/issues/2111), local JPD site and location | [#2114](https://github.com/weaveplatform/artifactweave/pull/2114) | `0663a81a62ba` | Product |
| [#2120](https://github.com/weaveplatform/artifactweave/issues/2120), Access Federation broadcast during full sync | [#2121](https://github.com/weaveplatform/artifactweave/pull/2121) | `2198922f24b8` | Product |
| [#2122](https://github.com/weaveplatform/artifactweave/issues/2122), sender resumes past a stale cursor | [#2150](https://github.com/weaveplatform/artifactweave/pull/2150) | `26d249baa56e` | Product |
| [#2129](https://github.com/weaveplatform/artifactweave/issues/2129), Distribution delete leaves stored bundle files | [#2131](https://github.com/weaveplatform/artifactweave/pull/2131) | `ff7e4562fb18` | Product |
| [#2130](https://github.com/weaveplatform/artifactweave/issues/2130), concurrent PostgreSQL trusted-key ensure | [#2138](https://github.com/weaveplatform/artifactweave/pull/2138) | `d1b8a516b899` | Product |
| [#2136](https://github.com/weaveplatform/artifactweave/issues/2136), edge staging and holds outlive a lost job | [#2162](https://github.com/weaveplatform/artifactweave/pull/2162) | `65e51a25fc94` | Product |
| [#2137](https://github.com/weaveplatform/artifactweave/issues/2137), forgotten streams leave applied records | [#2147](https://github.com/weaveplatform/artifactweave/pull/2147) | `07e14cfb791a` | Product |
| [#2139](https://github.com/weaveplatform/artifactweave/issues/2139), unbounded sbt bootstrap | [#2140](https://github.com/weaveplatform/artifactweave/pull/2140) | `c346091bc94f` | CI |
| [#2142](https://github.com/weaveplatform/artifactweave/issues/2142), AQL build paths to release artifacts | [#2166](https://github.com/weaveplatform/artifactweave/pull/2166) | `e008bf990cc2` | Product |
| [#2144](https://github.com/weaveplatform/artifactweave/issues/2144), abort leaves unsent job entries | [#2147](https://github.com/weaveplatform/artifactweave/pull/2147) | `07e14cfb791a` | Product |
| [#2148](https://github.com/weaveplatform/artifactweave/issues/2148), unpaired federation members block stream pruning | [#2150](https://github.com/weaveplatform/artifactweave/pull/2150) | `26d249baa56e` | Product |
| [#2153](https://github.com/weaveplatform/artifactweave/issues/2153), Xet HEAD and GET timestamps disagree | [#2167](https://github.com/weaveplatform/artifactweave/pull/2167) | `f3330d0a9569` | Product |
| [#2156](https://github.com/weaveplatform/artifactweave/issues/2156), version deletes leave exports | [#2158](https://github.com/weaveplatform/artifactweave/pull/2158) | `3d25bbf42690` | Product. Cold-tier reads remain P16 |
| [#2157](https://github.com/weaveplatform/artifactweave/issues/2157), v1 rule precedence | [#2162](https://github.com/weaveplatform/artifactweave/pull/2162) | `65e51a25fc94` | Product |
| [#2161](https://github.com/weaveplatform/artifactweave/issues/2161), authenticated peer readiness triggers test lockout | [#2168](https://github.com/weaveplatform/artifactweave/pull/2168) | `24f50010f5e9` | Test |
| [#2163](https://github.com/weaveplatform/artifactweave/issues/2163), forgotten Distribution job status retries | [#2170](https://github.com/weaveplatform/artifactweave/pull/2170) | `4e18ff7506c2` | Product |
| [#2164](https://github.com/weaveplatform/artifactweave/issues/2164), pruned blob retries and lost source status | [#2165](https://github.com/weaveplatform/artifactweave/pull/2165) | `d8f2a2905dc1` | Product |
| [#2172](https://github.com/weaveplatform/artifactweave/issues/2172), hosted multi-instance peers suite deadline | [#2173](https://github.com/weaveplatform/artifactweave/pull/2173) | `8b0763bc6237` | CI |
| [#2175](https://github.com/weaveplatform/artifactweave/issues/2175), shared PostgreSQL fixture runs out of connections | [#2176](https://github.com/weaveplatform/artifactweave/pull/2176) | `fd143e71ec63` | Test |

| Exit criterion | Qualification evidence |
|---|---|
| 1. Create, update, and sign with `jf ds` | `jf_creates_updates_and_signs_a_bundle` |
| 2. Distribute to a rule-selected edge and reject a changed manifest | `jf_distributes_to_an_edge_chosen_by_rules` and `manifest_altered_in_transit_fails_on_the_edge` |
| 3. Delete the bundle on the edge and the source | `jf_deletes_the_bundle_from_edge_and_source` |
| 4. Apply edge repository and upload restrictions | `edge_refuses_writes_outside_edge_uploads` |
| 5. Retain newest versions and respect keep marks | `retention_removes_expired_versions_and_honours_keep_marks` |
| 6. Apply, plan clean, and destroy both provider resources | Terraform job and inventories for `artifactory_distribution_public_key` and `artifactory_federated_releasebundles_repository` |
| 7. Retain 16 Distribution operations with their 501 envelope | `retained_operations_answer_501_in_the_distribution_envelope` and `TestAccAPIReliabilityLedger` |

| Epic | Acceptance evidence |
|---|---|
| [Signing and trusted keys #2075](https://github.com/weaveplatform/artifactweave/issues/2075) | KEY-01–04 above cover both key upload forms, propagation, trusted-key Terraform import, separate token and bundle defaults, passphrase precedence and response secrecy. RB-05 and DIST-03 verify signing and edge verification. |
| [Release bundles v1 #2076](https://github.com/weaveplatform/artifactweave/issues/2076) | Criteria 1 and 6 cover native bundle commands and the federated repository resource. RB-02–05 cover caller permissions, immutability, retained stored copies and repository write restrictions. The API ledger records every served and retained operation. |
| [Distribution to edges #2077](https://github.com/weaveplatform/artifactweave/issues/2077) | Criteria 2–4 cover rule selection, verification failure, deletion and edge restrictions. DIST-01 and DIST-04 cover pairing version and role, partition recovery, blob reuse and abort. DIST-08 covers transactional event producers. |
| [Retention and the archive flag #2078](https://github.com/weaveplatform/artifactweave/issues/2078) | Criterion 5 and RET-01 cover count and age rules, keep marks, disabled responses, authorization, and audit. RET-02 recorded the archive flag as DV-213; P19a #2146 implements the Distribution 1.x effect and retires it. |
| [P15 qualification #2079](https://github.com/weaveplatform/artifactweave/issues/2079) | The criteria table, 16-operation ledger, full coverage gate, task table and #216 capture entries form the qualification evidence. |

P19a implements the bundle-delete archive flag from the Distribution 1.x docs ([#2146](https://github.com/weaveplatform/artifactweave/issues/2146)) and owns receiver-observed webhook delivery. P24 owns
Distribution v2 and Lifecycle. P26 owns the scan trigger. P18 owns Distribution
metrics and P38 owns the support bundles. P37 owns vendor Edge interoperability,
and P40 owns estate and bridge integration.

The QUA-01 PR head `9fa28d0d5` passed all seven subtests on SQLite and
PostgreSQL in [peers job 144863621521](https://github.com/weaveplatform/artifactweave/actions/runs/47279679775/job/144863621521).
[Terraform job 144863621734](https://github.com/weaveplatform/artifactweave/actions/runs/47279679775/job/144863621734)
passed the 36-resource federated repository scenario and the P15 public-key
scenario, including apply, an empty plan, and destroy. The PR merged at 07:37 UTC
and its [Quality gate](https://github.com/weaveplatform/artifactweave/actions/runs/47279679775/job/144899239455)
reported success at 07:40 UTC.

**Final qualification.** The merged-main commit
[`fd143e71e`](https://github.com/weaveplatform/artifactweave/commit/fd143e71ec635ab25f432bb11f67b7b87622737b)
contains every implementation task and fix above. The [no-input full workflow
47310122778](https://github.com/weaveplatform/artifactweave/actions/runs/47310122778)
passed on this commit. The [P16 local gate](p16-qualification.md) passed on
`04582babf` at 95.0% coverage. An ancestry check confirmed it contains
the P15 qualification commit `fd143e71e`.

- [Terraform job 144964103402](https://github.com/weaveplatform/artifactweave/actions/runs/47310122778/job/144964103402)
  passed the 36-resource federated inventory on three members, including the
  P15 releasebundles repository and cleanup on every member. It applied both
  trusted-key resources, imported the plain key by alias, planned clean, and
  destroyed both.
- [Multi-instance peers job 144964103208](https://github.com/weaveplatform/artifactweave/actions/runs/47310122778/job/144964103208)
  passed 93 top-level acceptance tests in 1000.451s with zero skips. Each of
  the seven P15 subtests passed on both SQLite and PostgreSQL.
- [Linux native clients job 144964103287](https://github.com/weaveplatform/artifactweave/actions/runs/47310122778/job/144964103287)
  passed the feature suite in 1518.527s. The full profile selected 617
  native-client feature scenarios, with 28 in the separate NuGet job and 16
  in the JVM recipe job. The native job reported 13 named regression passes
  across SwiftPM, Hugging Face, VCS, Bazel and Terraform with zero reported
  skips. The external Bower probe is opt-in and Gradle has a separate
  informational job.
- Attempt 1 passed with 21 successful jobs. [Quality gate 144989794600](https://github.com/weaveplatform/artifactweave/actions/runs/47310122778/job/144989794600)
  and [coverage job 144989235082](https://github.com/weaveplatform/artifactweave/actions/runs/47310122778/job/144989235082)
  passed with 95.1% total coverage (127103/133634) and the 90% per-package
  floor satisfied. Documentation checks (144964106639) and affected-package
  coverage (144989237167) were the two expected skips for a full dispatch.

Earlier CI runs explain the fixes recorded above. The peers job in
[run 47277248022](https://github.com/weaveplatform/artifactweave/actions/runs/47277248022/job/144854724148)
hit its 20-minute suite deadline while the SQLite snapshot recovery test was
still running. The rebased readiness change passed the
[same job](https://github.com/weaveplatform/artifactweave/actions/runs/47281245816/job/144869130742).
The [first deadline-change run](https://github.com/weaveplatform/artifactweave/actions/runs/47281443273)
caught a stale workflow fingerprint. Regenerating the client recipes lock
allowed the [peers suite](https://github.com/weaveplatform/artifactweave/actions/runs/47282039387/job/144871229822)
to pass with the new budget.
The [initial hosted qualification](https://github.com/weaveplatform/artifactweave/actions/runs/47290835513)
passed on `56fedda65` at 95.1% coverage. The local gate in Linux failed
`TestAccDirectoryTLS` because the fixture certificate was for `localhost` and
the container addressed Docker-published ports through `host.docker.internal`.
The native retry passed LDAP and `test/peers`, then failed federation server
acceptance with PostgreSQL SQLSTATE 53300. PR [#2176](https://github.com/weaveplatform/artifactweave/pull/2176)
raised the managed fixture connection limit to 256, checked the setting, and
passed federation acceptance at the original ten-way parallelism.

## P16: Cold storage archive and retention

Decision: [0024](../research/decisions/0024-cold-storage-tier.md).

**Tasks**
1. A cold blob tier configured beside the hot store; archive policies, runs, search
   across tiers, legacy restore jobs and executions.
2. Serve Smart archive policy controls and archive-run reports. P19a implements
   the Smart package search and restore routes and the restore case of the
   shared summary operation from the 7.161.26 source and docs
   ([#2231](https://github.com/weaveplatform/artifactweave/issues/2231); the
   [#2230](https://github.com/weaveplatform/artifactweave/issues/2230) handoff
   research is folded into it, its open points [I] on #216).

**Exit criteria**
- An archive policy moves eligible versions to the cold tier in MinIO on SQLite
  and PostgreSQL. Archived item AQL finds the files, legacy restore uses the
  returned paths and retrieves byte-identical files, and scheduled expiry
  removes archive references.
- The pinned `artifactory_archive_policy` applies, plans clean and destroys.

The [qualification record](p16-qualification.md) maps the 30 operations and
tracks the evidence. The [operator guide](../operations/cold-storage.md) covers
configured and unconfigured servers. Maintainer signoff requires the local
and hosted full gates on the same merged revision. [#2195](https://github.com/weaveplatform/artifactweave/issues/2195).

## P17: Workers

Decision: [0026](../research/decisions/0026-workers-runtime.md). Research:
[17 §3](../research/17-undocumented-shapes.md#3-workers-and-cold-storage-archive),
[16 §5](../research/16-enterprise-products.md#5-workers).

**Tracking.** [P17 implementation backlog and product baseline #2239](https://github.com/weaveplatform/artifactweave/issues/2239)

**Tasks**

Workers API and definitions:
- API-01: the 19 operations specified: the 15 published ones and the 4 the pinned `jf worker` calls (`POST` and `PUT /worker/api/v2/workers`, `POST /worker/api/v2/test/{workerKey}`, `GET /worker/api/v1/options`), the `{"workers": [...]}` list shape with its `action` and `projectKey` filters, and `projectKey` on the keyed operations. The list shape follows the pinned client (user decision 2026-12-06); P19 (#216) captures it and the v2 operations.
- API-02: the workers module assembled and wired into the application, the `workers.*` settings, and the action catalogue: `v1/actions`, `v2/actions` with our own samples, `scaffold/tsconfig`, `v1/options` and the two health probes.
- API-03: worker definitions saved, listed and deleted through v1 and v2, with validation, compilation at save, sealed secrets, properties, the `version` object and project workers, and the Terraform `platform_workers_service` resource.

The sandboxed runtime (0026):
- RT-01: esbuild compiles worker TypeScript for goja at save time, refusing `import` and sources over 100,000 characters, with programs cached by source hash.
- RT-02: the hidden `worker-host` helper runs one program per execution in a fresh goja runtime under JFrog's limits: 64 MiB memory, 1 s CPU, 5 s per call, 20 s overall and 100 KiB payloads.
- RT-03: a pool of `min(4, GOMAXPROCS)` replaceable helpers with a 30 s queue wait, recycling after 1000 executions and replacing a helper that crashes, leaks or is killed.
- RT-04: the worker `context`: `platformHttp` and `platformToken` into this instance, `axios` to allow-listed hosts only, `wait`, `state`, `getRemainingExecutionTime`, `crypto` and secrets.

Execution:
- EXE-01: one engine for every trigger, with filters evaluated before a runtime exists, one execution per worker at a time, the worker call depth of 5, history, failure back-off and blocking.
- EXE-02: the six execution operations: `execute`, both v1 tests and the v2 test, `rerun` by history `traceId`, and `execution_history`.
- EXE-03: `SCHEDULED_EVENT` workers run on their cron schedule and time zone.

Action producers (the catalogue's 47 names):
- HOOK-01: `BEFORE_DOWNLOAD_REQUEST` and `BEFORE_DOWNLOAD` refuse (403) or warn on downloads.
- HOOK-02: `AFTER_CREATE` workers run from committed events through the work queue.
- HOOK-03: `BEFORE_UPLOAD` and `BEFORE_CREATE` run before items are stored, with `modifiedRepoPath`.
- HOOK-04: copy, move and delete workers, before and after.
- HOOK-05: property create and delete workers, before and after.
- HOOK-06: repository create, update and delete workers, before and after.
- HOOK-07: build-info save workers on publish.
- HOOK-08: workers before token creation, revocation and expiry, through an `access/api` token gate.
- HOOK-09: `AFTER_DOWNLOAD` and `AFTER_DOWNLOAD_ERROR` workers.
- HOOK-10: workers before and after remote downloads, and `BEFORE_REMOTE_INFO`.
- HOOK-11: the `ALT_*` workers on remote fetches.
- HOOK-12: workers before push replication items; `BEFORE_STATISTICS_REPLICATION` is owned by P37.

Qualification:
- QUA-01: the Terraform scenario for `platform_workers_service`: apply, clean plan and destroy.
- QUA-02: `jf worker` end to end and the exit scenarios, with the action matrix.
- QUA-03: phase qualification on merged main, decision 0026 amended in place, and Workers guidance for authors and operators.

**Exit criteria**
- A `BEFORE_DOWNLOAD` worker blocks a download and an `AFTER_CREATE` worker sets a
  property; a looping worker is terminated by its timeout; a worker allocating past
  64 MiB fails with the memory-limit error while the server's heap is unaffected, and
  the next execution runs on a healthy helper.
- `platform_workers_service` applies, plans clean and destroys.
- `jf worker` deploys, lists, test-runs, executes, reads history and undeploys.
- Every catalogue action has a producer test or a named P27 owner, in the action matrix.
- P17 is qualified on merged main. **M4.**

The [qualification record](p17-qualification.md) maps every task, exit criterion,
operation and action to its evidence, lists every P17 defect with its fix, and holds
the hosted full workflow and the literal `make gate` on one merged-main commit. The
[Workers guide](../operations/workers.md) covers operators and authors.

## P18: Hardening and release

Decision: [0016](../research/decisions/0016-observability-and-health.md).

**Tracking.** [P18 index](https://github.com/weaveplatform/artifactweave/issues/2336).

**Tasks**
1. Prometheus metrics, health, rate and body limits, request timeouts, graceful shutdown.
2. Threat model completed and reviewed, including peer trust and the Workers sandbox;
   fuzz tests for layouts, AQL, archive explode and the peer protocol decoder.
3. goreleaser with signed binaries and a distroless container image; operations docs completed.
   Landed early: the binaries, checksums, SBOMs and keyless signature with #507, and the
   signed multi-arch distroless image on GHCR with #510.
4. Review decision records for the delivered scope and move settled decisions to Accepted.
   Sections governing observation-dependent P19a behavior retain their unresolved
   status and receiving owner; this release does not claim those capabilities.

**Exit criteria**
- A release covering the completed pre-observation phases and revised P11 scope is tagged; the full applicable Terraform fixture applies clean against a fresh instance; the [release smoke list](../testing/ci.md#release-smoke-list) passes against the container image. Select its version at this milestone; the original `v0.1.0-rc` target predates the early releases noted above.

The [qualification record](p18-qualification.md) links the tests, releases,
review decisions and remaining work.

## P19: Live Artifactory comparison and tidy-up

P1 to P18 were built from JFrog's documentation, published source and inference. P19 checks the
answers that matter against Artifactory 7.x and changes artifactweave where they differ.
Decided on 2026-12-16: P19 is a loop that produces changes, not a capture of every inferred item.

**The loop**
1. Observe what Artifactory 7.x does: the published 7.161.26 source, documentation and release
   notes first, then a live server.
2. If it is the same, tick the question.
3. If it differs and it matters, open a pull request that changes artifactweave, with a
   regression test and any correction to the decisions, research or deviations.
4. Take the next question.

A difference matters when it affects security, stored data, or something `jf`, a Terraform
provider or a package client relies on.

**Tracking.** Milestone "P19 Live Artifactory comparison and tidy-up". The sub-issues of
[#216](https://github.com/weaveplatform/artifactweave/issues/216) are the whole of P19, each with a closed list of questions.

**P19a.** Its tickets observe the behaviour they need themselves. Smart Archiving
([#2230](https://github.com/weaveplatform/artifactweave/issues/2230)) is one of them.

**Later families.** Product families scheduled after P19 observe their own behaviour in P21 to P40
and are compared in P41.

**Exit criteria**
- Every P19 sub-issue is closed: each question is the same, changed, or not observed with a reason.
- A question nobody could observe keeps artifactweave's answer and its [I] mark, and does not hold
  the phase open.

## P19a: Observation-dependent compatibility

**Status.** Every task is merged ([#2521](https://github.com/weaveplatform/artifactweave/pull/2521)). The
[qualification record](p19a-qualification.md) names the proof of each criterion; the full
gate on merged main is still to be recorded there.
No live Artifactory was observed: the contracts come from JFrog's documentation and the 7.161.26
source, and what neither settles stays **[I]** on [#216](https://github.com/weaveplatform/artifactweave/issues/216).

**Depends on:** P19 and the specific delivered P11 services used by each implementation.
Each ticket first observes the Artifactory behaviour it needs. P11 has already completed its own exit. Existing P21–P41
phase numbers are retained.

**Tracking.** [P11/P19a implementation baseline #1736](https://github.com/weaveplatform/artifactweave/issues/1736); existing [#487](https://github.com/weaveplatform/artifactweave/issues/487)
retains its feature scope, delivery history and complete acceptance matrix here.

**Tasks**
1. Complete project-scoped remote configuration, producer sharing-mode administration,
   connectable/consumer discovery and effective native retrieval from observed behaviour.
   Prove warm/in-flight revocation, source/project delete-recreate, cycles, filtered
   metadata and signed/redirect delivery authority before closing #487.
2. Observe webhook requests and responses, then implement
   serialization, signing/authentication, actor context, both handler executions,
   durable per-delivery retry/order, attempt logs, test and troubleshooting operations.
   Qualify delivered producer domains through a controlled receiver; later expanded
   product phases retain their own producer completion.
3. Implement the cleanup path criteria (`includedFolderPaths`, `excludedFolderPaths`)
   on package cleanup and Smart Archive policies from the 7.161.26 source and the
   "Create a Cleanup Policy" rules ([#1770](https://github.com/weaveplatform/artifactweave/issues/1770)),
   matching each pattern against the lead file's folder; the non-Maven basis and the
   REST error wording stay [I] on #216.
4. Qualify the full observed scope on actual merged main with native/provider/receiver,
   SQL migration, authorization, rollback and recovery evidence.
5. Serve Smart archived package search and restore ([#2231](https://github.com/weaveplatform/artifactweave/issues/2231)) using the manifest
   contract and restore-summary lookup the 7.161.26 source and docs settle.
   Qualify the public search-to-restore round trip over real HTTP, current
   project scope and byte-identical output, with the 10,000-file Smart limit.

**Exit criteria**
- Each feature traces to observed Artifactory behaviour or an evidence-backed deviation;
  no guessed public field or schema-only success stands in for runtime completion.
- The #487 matrix, receiver-observed webhook delivery/test/troubleshooting and cleanup
  additions pass, with the unchanged full 95% total/90% per-package gate.
- Smart archive package search feeds the observed restore and summary contract
  and passes the cross-store round trip.
- P21 onward can use this completed baseline. Epic closure remains maintainer-owned.


## P20: Contract coverage

**Skipped on 2026-12-21.** The maintainer skipped this phase: its inventory and
verification work was planning data with little value, and it changed no server answer.
P21 onward follow P19a directly. Its former index [#2525](https://github.com/weaveplatform/artifactweave/issues/2525)
is superseded. What merged before the skip stays:

**Shipped before the skip**
- The eight service specs declare OpenAPI 3.1.0 (#2596), and the servers and Go clients
  are generated with oapi-codegen v2.9.0 (#2602).
- The parity oracle's source catalogue covers every API family docs.jfrog.com lists
  (`api/oracle-sources.json`, #2576).
- `TestAccGeneratedClientsDriveEveryFlatOperation` drives every flat operation through its
  generated Go client against the assembled server: each status is one the spec declares
  and each answer parses into the client's typed field. `TestAccStatusTable` holds every
  error answer to its service's envelope (#2598).
- Product fixes: federated repositories of every package type 7.x accepts (#2582),
  buildinfo repositories on the classes 7.x accepts (#2587), the project filter on the
  build list and runs operations (#2571), an edge's entries refused on a stream the
  restored source found diverged (#2581), and the webhook troubleshooting stream described
  and read by the event client as newline-separated records (#2605).

The phase also built a capability inventory of operations, clients, formats and gaps, with
CI guards over it. The maintainer removed the inventory and its guards on 2026-12-21
(#2607). Capability ownership stays in the hand-maintained [roadmap](capability-roadmap.md).

## P21: Browser and enterprise authentication

**Depends on:** P19a, P4 identity and P12 directory/system configuration.

**Tasks**
1. Build browser sessions and native-client approval flows, including npm web login and
   Terraform `login.v1` with PKCE (#262), consent, expiry, CSRF protection and logout.
2. Implement SAML, human OIDC/OAuth, Crowd and trusted-proxy HTTP-SSO settings and login
   behavior. Keep workload OIDC exchange distinct; define account linking, group/role
   mapping, local-admin recovery, MFA policy and identity-provider failure behavior.
3. Prove provider resource lifecycles and real protocol flows with controlled identity
   providers. Establish the small browser foundation later used by P39.

**Exit criteria**
- Native npm/Terraform browser login obtains usable, scoped credentials; invalid/replayed
  approvals fail. Each identity provider signs in and maps access, with negative signature,
  issuer/audience, proxy-spoofing, MFA and session-expiry cases.
- Login does not require the future general console; no external identity mode is treated
  as satisfied by persisting its settings or returning 501.

**Status (2026-12-23).** Every task is merged (ID-01 to ID-04, SAML, OAUTH, CRWD and HSSO 01 and 02, QUA-01
and QUA-02). The [qualification record](p21-qualification.md) maps each exit criterion to its tests. All pass.
P21 is qualified: the full `quality-gate.yml` run dispatched on merged main passed as run 51380579662 at `06899ba6f`,
and the maintainer accepted that hosted run in place of the literal `make gate`. Where the merged
code differs from the backlog, the record lists the difference. Notably, group mapping is add-only (owner decision 19),
OAuth access is permissions on the signed-in user with no group mapping (R9), and every OAuth provider type shares
one callback path, the flow record naming the provider (research 44, XR-15; #2671).

## P22: SCIM and identity lifecycle

**Depends on:** P19a and the identity mapping/session contracts of P21.

**Tasks**
1. Implement SCIM discovery, users/groups, filters, pagination, attributes, PATCH and
   provider-specific interoperability, with idempotent reconciliation and conflict rules.
2. Link provisioned identities to local/external subjects without password copying or
   account takeover; propagate membership changes, deactivation and deletion to effective
   permissions, sessions, tokens and federation where applicable.
3. Exercise supported provisioning clients and Terraform resources, including retries,
   partial failures and administrator recovery.

**Exit criteria**
- Provision → group assignment → login/use → deactivate removes effective access within
  a documented bound. Replay and concurrent reconciliation do not duplicate identities.
- SCIM works through its API independently of whether the general web console is deployed.

**Built (2026-12-27).** The thirteen build and proof tasks are merged; the maintainer dropped QUA-03. The sixteen operations under
`/access/api/v1/scim/v2` read and change real identities, in `access/core/scim` and
`access/adapters/http/scim`, bound in `internal/access/bind_scim.go`. The phase builds on P21's
`external_subjects` and `external_memberships` tables and on `identity.Service`. P21's owner
decision 19 already gives SCIM every removal of a membership that a sign-in does not own, and
deprovisioning. The [operator guide](../operations/scim.md) tells an operator how to connect a
provisioning client. Five decisions were taken:

- **Module.** The filter and PATCH-path grammar of RFC 7644 is parsed by
  `github.com/scim2/filter-parser/v2`. Resources, filter evaluation, PATCH and discovery are
  the project's own code over the generated strict server; no SCIM framework is imported.
- **Propagation.** A deactivation or a deletion deletes the user's tokens and ends their
  browser sessions and pending approvals as part of the write, as `DeleteUser` already
  deletes tokens, so the documented bound is "at once": from the next request on the
  instance that took the write, and when a federated peer applies the change. A membership
  removal deletes nothing and takes effect at the user's next request. Access Federation
  keeps receiving identity changes through `access/core/identitysync`, and a peer that
  applies a disable or a delete deletes its own token records for that user. Internal
  events are published for a user's deactivation, reactivation and deletion and for every
  group or membership write, whatever wrote it; they are not webhook event types.
- **First sign-in.** A provisioned user has no password. The application key
  `scim.sign_in_provider` names the one provider (`ldap` or an external provider) that may
  link a provisioned user who has never signed in; while it is unset no provider may. 7.x
  has no such setting, so it is recorded as a deviation.
- **Administrators.** SCIM reads every user and writes any non-administrator. It refuses a
  write to an administrator, to a built-in user and to a group with administrator
  privileges, and it cannot grant that privilege.
- **Clients.** Okta and Microsoft Entra ID, the two providers JFrog documents, are hosted
  services, so acceptance replays the request sequences each documents, kept as fixtures in
  `access/accesstest`. The JFrog Terraform provider's `platform_scim_user` and
  `platform_scim_group` run for real.

| Task | Outcome | After |
|---|---|---|
| SCIM-01 ([#2684](https://github.com/weaveplatform/artifactweave/issues/2684)) | The 7.x SCIM contract as a research page: the sixteen operations, user and group names as resource ids, the `system:identities` scopes, and each inferred answer on #216; typed schemas replace the untyped `ScimResource` in the spec | |
| SCIM-02 ([#2685](https://github.com/weaveplatform/artifactweave/issues/2685)) | Discovery (`ServiceProviderConfig`, `ResourceTypes`, `Schemas`), `application/scim+json`, the SCIM error body and scope authorization | SCIM-01 |
| SCIM-03 ([#2686](https://github.com/weaveplatform/artifactweave/issues/2686)) | The filter and PATCH-path engine in `access/core/scim`, fuzzed | SCIM-01 |
| SCIM-04 ([#2687](https://github.com/weaveplatform/artifactweave/issues/2687)) | Users: list with `filter`, `startIndex`, `count` and `excludedAttributes`; create, read, replace, patch and delete | SCIM-02, SCIM-03 |
| SCIM-05 ([#2688](https://github.com/weaveplatform/artifactweave/issues/2688)) | Groups: the same, with member add, remove and replace as the authoritative membership source | SCIM-02, SCIM-03 |
| LIFE-01a ([#2689](https://github.com/weaveplatform/artifactweave/issues/2689)) | Only the designated provider links a provisioned user's first sign-in | SCIM-04 |
| LIFE-01b ([#2690](https://github.com/weaveplatform/artifactweave/issues/2690)) | A provisioned identity is linked to its external subject, with no password copied and no takeover of an existing or administrator account | LIFE-01a, SCIM-05 |
| LIFE-02 ([#2691](https://github.com/weaveplatform/artifactweave/issues/2691)) | Deactivation and deletion remove effective access at once: tokens, browser sessions and pending approvals; a membership removal holds from the next request | SCIM-04, LIFE-01b |
| LIFE-03a ([#2692](https://github.com/weaveplatform/artifactweave/issues/2692)) | User lifecycle events on every path, Access Federation propagation proven, and a peer's tokens deleted for a removed user | LIFE-02 |
| LIFE-03b ([#2693](https://github.com/weaveplatform/artifactweave/issues/2693)) | `group.changed` for every group and membership write, whatever its source | LIFE-03a, SCIM-05 |
| LIFE-04 ([#2694](https://github.com/weaveplatform/artifactweave/issues/2694)) | Idempotent reconciliation: a replay or a concurrent create never duplicates an identity; the conflict rules | SCIM-04, SCIM-05, LIFE-01a, LIFE-02 |
| QUA-01 ([#2695](https://github.com/weaveplatform/artifactweave/issues/2695)) | The scripted Okta and Entra sequences against the assembled server | SCIM-04, SCIM-05, LIFE-01a, LIFE-02 |
| QUA-02 ([#2696](https://github.com/weaveplatform/artifactweave/issues/2696)) | The Terraform scenario applies, imports and destroys both SCIM resources | SCIM-04, SCIM-05 |
| QUA-03 ([#2697](https://github.com/weaveplatform/artifactweave/issues/2697)) | Dropped: the qualification record and the merged-main gate. The operator guide was written | every other task |

The backlog's baseline issue records the owner decisions and rulings in full.

## P23: Evidence and provenance

**Depends on:** P19a, P4 key/permission services, P5 builds and P15 signing foundations.

**Tasks**
1. Research and implement Evidence contracts, subject identity and association for artifacts,
   builds, packages, releases and applications; define immutable payloads and allowed mutation.
2. Implement attestation upload/retrieval/query, DSSE/signature verification, trusted signer
   policy, key publication/rotation and the package-signing administration APIs still stubbed.
   Serve the evidence queries of the OneModel GraphQL endpoint, which `jf evd get`, `jf evd
   verify` and the Skills and Agent Plugins installs read; P26 adds the other services.
3. Define permission filtering, retention, deletion, replication and archive behavior, and
   capture native JFrog evidence and standards-based provenance workflows. [Research
   46](../research/46-evidence.md) holds the captures.
4. Serve npm attestations through local, remote and virtual repositories, the Go checksum
   database through remotes, and PyPI provenance from remotes. P28 owns the other formats.

**Exit criteria**
- A signed attestation is published, verified and retrieved for its exact subject; tampered
  payloads, wrong subjects, revoked/untrusted keys and unauthorized reads fail predictably.
- Copy, promotion, replication and subject deletion preserve the documented evidence policy.

**Built (2026-12-30).** The twenty-six tasks of the backlog
([#2754](https://github.com/weaveplatform/artifactweave/issues/2754)) are delivered. The
evidence module is `internal/evidence`, and `internal/gateway/onemodel` serves its queries
over GraphQL. A signed statement is attached to a file, a package version, a build or an
entity, judged once at upload, read over REST, GraphQL and `jf evd`, and revoked. It stays
with its subject through copy, move, overwrite, the trash can, archive and a remote
repository's cache, and reaches the members of a federated repository, each of which
decides its own verdict. npm attestations, the Go checksum database and PyPI provenance
reach their clients. The [operator guide](../operations/evidence.md) tells an operator how
to set up trust and what to expect. These decisions shape the phase:

- **Trust.** `verified` is true only for a signature of an uploaded trusted key, or for a
  certificate-signed Sigstore bundle that the administrator's trust root file verifies
  and one of the administrator's signer rules matches
  ([DV-225](deviations.md)). A server key pair is not a trusted key. Trust for bundles
  is application configuration, `evidence.trusted_root_file` and
  `evidence.trusted_signers`, read at start, and the server makes no outbound call.
- **One verdict.** The verdict is decided at upload and never again. A copy, a move and
  a restart with other trust change none. A client signs again, or revokes and posts
  the same document.
- **The file leads.** Evidence is a file below `.evidence/` of its subject's repository,
  carried with the subject in the subject's transaction. The index follows from an
  event.
- **Not in P23.** Release bundle v2 subjects (P24), application versions (P25), the other
  OneModel services (P26) and the remaining native signatures (P28).
- **No qualification record** (owner decision 65). `evidence_jf.feature`,
  `evidence_sigstore.feature`, `test/server/evidence` and `test/peers` prove the phase
  in CI. Every answer no 7.x source settles is `[I]` in
  [research 46](../research/46-evidence.md) and listed on
  [#216](https://github.com/weaveplatform/artifactweave/issues/216).

## P24: Lifecycle and release bundles v2

**Depends on:** P23, P5 build-info, P11 projects/cleanup and P15 Distribution.

**Tasks**
1. Implement stages/lifecycle contracts and immutable release bundles v2 from builds,
   artifacts, packages, AQL and existing bundles, including signing, snapshots and collisions.
2. Implement promotion, records/status/history, permissions, v2 edge distribution, export/
   import, cleanup and build/release-bundle cleanup policies omitted from P11.
3. Share release/evidence foundations with P25. JFrog recommends AppTrust as the RLM
   successor; retain the explicitly requested Lifecycle/RBv2 API compatibility and prove
   migration rather than building unrelated duplicate engines.

**Exit criteria**
- Native `jf release-bundle-*` and Terraform resources create, sign, promote, distribute,
  inspect and delete a v2 release. Source deletion cannot corrupt an immutable release.
- Permission failures, retries, edge interruption and cleanup preserve release consistency;
  P25 owns the subsequent application-model migration proof, preserving provenance and history.

- **Observed contract.** [Research 47](../research/47-release-lifecycle.md) records what a
  7.184.0 platform answered: a version is a signed in-toto statement with a copy of every
  file, stage order is not enforced, and a promoted file cannot be deleted until its
  promotion is. The trial had no Distribution service and hid export behind its licence, so
  distribution to edges, export and import follow JFrog's reference and client source and
  every answer for them is `[I]`.
- **In P24 by owner decision.** The release bundle queries over GraphQL, beside REST; both
  export and import families on one archive engine.
- **No qualification record** (owner decision): each task carries its proof in CI, and the
  last tasks are the `jf` and Terraform client proofs and the operator guide.

## P25: AppTrust and policy governance

**Depends on:** P23/P24 and P11 project authorization. Security-dependent rules integrate
with P26/P27; their incompleteness must remain visible until those phases pass.

**Tasks**
1. Implement applications, versions, package binding, stages and lifecycle transitions,
   ownership, release eligibility, Application Admin roles and the AppTrust client/provider
   contracts, using P11's project-role foundation.
2. Implement Unified Policy templates, rules, policies, evaluation records, evidence-based
   control points, approvals/waivers and immutable audit history.
3. Integrate evidence and release models, with explicit behavior for stale/missing evidence,
   unavailable policy inputs and invalid transitions; expose the same decisions to automation.

**Exit criteria**
- An application version binds artifacts, collects evidence, passes or fails a control
  point and advances only when authorized. Repeated evaluation is traceable and reproducible.
- Missing required security evidence cannot silently produce an approved release. Existing
  Lifecycle consumers and newer AppTrust workflows use the same verified underlying state.
- Lifecycle/RBv2 migration to the application model preserves subject identities, provenance,
  permissions and release history; exercise both compatibility and AppTrust clients.

## P26: Security scanning and intelligence

**Depends on:** P19a, P5 build graphs, P11 jobs/events and P23 subject/evidence contracts.
P24/P25 and P14 must supply their data contracts before release/AppTrust/Grid subgraph
integration closes; scanning foundations can proceed independently.

**Tasks**
1. Research Xray and Catalog/OneModel APIs, select explicit analysis engines and permitted
   vulnerability/license intelligence sources, and define freshness, provenance and offline
   operation. Do not equate API compatibility with proprietary analysis equivalence.
2. Implement indexing, dependency/component graphs, SBOM import/export, vulnerability and
   license analysis, scan jobs, policies/watches/violations, ignore decisions and reports.
3. Integrate artifact/build/release scanning, `trigger_xray_scan`, native `jf scan`/`audit`
   workflows, Terraform resources and the AppTrust security-input contract.
4. Extend the OneModel GraphQL endpoint, whose evidence queries P23 serves, into the gateway
   and subject/subgraph contracts for stored packages,
   Catalog, Evidence, releases, AppTrust and Grid, with schema-version, permission and
   partial-error behavior. Keep the service-specific data owners and client/MCP consumers explicit.

**Exit criteria**
- Controlled vulnerable/clean and allowed/denied-license fixtures produce the expected
  findings, graph, SBOM and policy outcomes through real clients; false-success stubs fail.
- Feed updates, unavailable data, reindex, rescans and authorization behave predictably;
  no "clean" result is emitted merely because an engine or intelligence source is missing.
- Catalog label/license mutations affect subsequent queries; OneModel queries across the
  implemented subgraphs return permission-filtered data and defined partial errors.

## P27: Advanced Security and Curation

**Depends on:** P26, P25 policy integration and P9/P10 package retrieval.

**Tasks**
1. Inventory and implement the advanced-analysis contracts: applicability/contextual analysis,
   secrets, infrastructure/code analysis and malicious-package checks exposed to target clients.
2. Implement Curation admission policy, exceptions, audit decisions, PTC/package rerouting,
   and propagation of curation policies through P14's federation settings.
3. Define scanning/enforcement boundaries and engine capabilities; prove policy updates,
   cache invalidation, upstream outages and overrides without treating missing analysis as pass.
4. Implement the inventoried Runtime/workload ingestion and IDE/Frogbot integration contracts,
   including the event producers that P17 Workers and governance rules consume, such as
   `AFTER_WORKLOAD_STATE_CHANGE` and `AFTER_WORKLOAD_STATE_CHANGE_REQUEST`.

**Exit criteria**
- Native audit/curation workflows and controlled analysis fixtures exercise real findings
  and decisions. A prohibited dependency is blocked on cache miss and cached retrieval;
  approved exceptions and expiry have an auditable effect.
- Application/release gates consume these results, with documented stale/offline behavior.
- A native package client completes a TLS-protected PTC reroute/install workflow under
  admission policy; a runtime workload event triggers the intended Worker and records its
  outcome. Denied routing, duplicate events and unavailable integrations are exercised.

## P28: Existing ecosystem and core API completion

**Depends on:** P19a, P9/P10 remote/virtual behavior; npm audit/security integration also
requires P26/P27. Independent client and signing work may land earlier.

**Tasks**
1. Complete npm ECDSA signing/key discovery and native signature verification (#362), npm
   audit proxy/API behavior and VCS-backed module remotes. The Go checksum
   database proxy was delivered in P23 (#2776).
2. Inventory and implement remaining NuGet v2/client queries and private-index PyPI XML-RPC
   search, and capture/implement the legacy `/api/pypi/<repo>/packages/<path>` alias or
   prove its replacement and migration. Add native nuget.exe/JFrog/Chocolatey/PowerShell coverage, and resolve or retain
   evidence for Gradle, JFrog Poetry, Twine and Maven extractor (#523) client constraints.
3. Implement Docker port-per-repository access and remaining core search/build contracts,
   including Builds Diff, AQL item/property-change information, archive-content search, license/Maven indexes and
   build-artifact archives. Map every unsupported domain/query to an implementation or a
   proved replacement; broad input refusal must not hide an unplanned feature.
4. Complete NuGet non-normalized mode/migration and global SemVer2/authentication settings,
   Helm global policy enforcement, Docker list-overwrite cleanup and target digest variants,
   copy-time creation timestamps and global exclude patterns, each with its descriptor or
   system-property surface (#1904), and P36 migration support. P9/P10 retain remote NuGet signatures
   and other upstream/class behavior; these must be checked in their own exits.
5. Research and deliver the target npm stage/token/profile/legacy-search contracts and
   trusted-publishing integration with P21/P23. Decide on demand which of RubyGems, Conda, Pub,
   Swift, Ansible, p2 and Conan signatures and attestations to serve. Implement Terraform state-version
   outputs and registry details/latest-download/search/listing contracts, and resolve the
   explicitly owned cloud/runs/configuration/variables/projects/tags
   contracts, including a named execution-service dependency for any retained remote-run
   capability. Do not mistake Artifactory state compatibility for a complete TFE implementation.

**Exit criteria**
- Each formerly omitted protocol/API has success and denial/fault tests plus a real-client
  proof where a client exists; signature tampering and sumdb trust failures are rejected.
- #362 closes with native verification; #523 closes only after a released extractor runs on
  Maven 3.10. An unresolved upstream blocker remains owned and cannot be counted as passed.

## P29: Linux package repositories

The P29 to P33 format requirements below are delivered through [P9c #753](https://github.com/weaveplatform/artifactweave/issues/753)
and its 28 format issues. These sections remain the original requirement source;
their old phase numbers are not a second delivery or exit. P9c owns native
virtual behavior and one-node federated proof for each approved format; P13
owns cross-peer convergence.

**Depends on:** P19a, P9/P10 format sources and P23 signing/verification contracts.

**Tasks**
1. Research Alpine, Debian, RPM and Opkg layouts, metadata, signing, upload and native reads.
2. Implement format/index hooks, local/remote/virtual paths where supported, reindex,
   snapshots and management endpoints, including Debian snapshot and Yum metadata APIs.
3. Add per-format client fixtures and lifecycle/permission/fault matrices; validate both
   metadata signatures and artifact checksums after copy, restore and cache refresh.

**Exit criteria**
- `apk`, APT, RPM/DNF/Yum and `opkg` install from their supported repository classes;
  metadata rebuild is equivalent, and tampered indexes/packages fail verification.

## P30: Language package repositories

**Depends on:** P19a and P9/P10; shared signing/security behavior follows P23/P27.

**Tasks**
1. Implement Cargo, Composer, Gems, Pub, Swift, Hex and Bower, with contract research and
   separate PR sequences for each ecosystem rather than generic-file demonstrations.
2. Cover indexes, publish/install, version resolution, yanking/deletion and authentication;
   support modern and compatibility protocols where consumers still require them.
3. Prove local/remote/virtual behavior where each format supports it, with native clients,
   metadata rewriting, denied members and upstream/cache failure cases.

**Exit criteria**
- Cargo, Composer, RubyGems/Bundler, Dart pub, SwiftPM, Hex and Bower resolve actual packages
  through the supported class matrix; reindex and artifact lifecycle preserve those reads.
- An ecosystem's age alone is not grounds to omit it; any supersession carries a proved
  client migration and replacement in the capability roadmap.

## P31: Native build and plugin repositories

**Depends on:** P19a and P9/P10.

**Tasks**
1. Implement Conan, CocoaPods, Bazel modules, P2, JetBrains plugins and AI editor extensions,
   including plugin/catalog discovery, manifests, version matching and archive delivery.
2. Research current clients and required legacy adapters, including Conan revisions and
   client generations; implement the supported repository classes and management APIs.
3. Add deterministic native build/install/update fixtures, rebuild and permission checks.

**Exit criteria**
- Each ecosystem completes an actual build, dependency install or plugin discovery/update
  workflow. Editor/IDE cases use controlled client integration evidence where CLI-only
  acceptance cannot prove the behavior; uploading a plugin archive alone is insufficient.

## P32: Data and model repositories

**Depends on:** P19a and P9/P10; storage and signed delivery from P2b/P4b.

**Tasks**
1. Implement Conda and CRAN indexes, publishing, environment/package resolution and caching.
2. Implement Hugging Face ML and Machine Learning repository contracts, including model
   revisions, large-file/chunked/Xet paths and authentication as required by current clients.
3. Implement legacy model-layout migration to the current layout, reindex and integrity
   checks without treating model hosting itself as superseded.
4. Implement the Machine Learning role/action vocabulary and effective authorization,
   using P11 project roles; repository CRUD alone does not supply model-service access.

**Exit criteria**
- Conda and R install controlled packages/environments; current model clients retrieve a
  pinned model revision with verified bytes, resume/retry and authorization behavior.
- Migration preserves model/revision identity and hashes; concurrent large transfers and
  cache/redirect failures do not yield partial successful results.

## P33: Automation and source repositories

**Depends on:** P19a and P9/P10.

**Tasks**
1. Implement Ansible, Chef, Puppet, Vagrant, VCS, Git LFS and Nix protocol/index contracts.
2. Cover dependency metadata, SCM archive/ref resolution, large-file object transfer,
   signed caches, provider-specific authentication and supported repository classes.
3. Integrate generic lifecycle, retention, reindex, replication/archive classification and
   native clients, including invalid refs, integrity failures and permission filtering.

**Exit criteria**
- Native automation tools resolve and use their content; Git LFS checks out verified large
  objects; Nix verifies cache signatures; VCS archive/ref workflows preserve commit identity.
- The original 28 additional format types have native proof by the P9c combined
  exit (#792), alongside P15's release-bundle storage and P9b's five newly
  identified types.

## P34: Database portability

**Depends on:** P19a and existing store contracts.

**Tasks**
1. Implement the MySQL dialect, migrations, transactions, query compiler and locking
   behavior. Record supported versions and explicitly assess MariaDB compatibility and
   any additional engines discovered by contract research.
2. Run store/AQL/index/work-queue contracts on the real engine, including concurrency,
   rollback, collation, timestamps, deadlocks and schema upgrade/downgrade boundaries.
3. Document deployment, backup and database migration paths without changing the SQLite/
   PostgreSQL guarantees; engine omissions found during research retain phase ownership.

**Exit criteria**
- Identical contract fixtures produce equivalent ordered results and rollback behavior;
  native acceptance and coverage gates pass against MySQL as well as existing backends.
- Supported-engine and version claims match real acceptance evidence.

## P35: High availability

**Depends on:** P19a, P34's database contracts and shared blob storage from P2b.

**Tasks**
1. Remove single-node dependencies in upload staging/sessions, authentication throttling,
   lock ownership, cached configuration, scheduling and work dispatch; define fencing and
   clock/lease behavior. Reuse existing durable leases rather than assuming they prove HA.
2. Implement multi-node deployment, readiness/drain, rolling upgrades, migration coordination
   and failure recovery with explicit consistency and duplicate-work guarantees.
3. Test process/network/database/object-store failure, partitions and failover while native
   package uploads, Terraform state locks and metadata jobs are active.
4. Deliver compute-hosting references for the supported clouds/topologies, including secret
   injection, TLS, upgrade and teardown, with real-cloud proof. Resolve internal RPC/protobuf
   and peer-version negotiation against actual consumers rather than a speculative rewrite.

**Exit criteria**
- Requests can move between nodes without lost sessions or double publication; stale workers
  cannot commit after losing ownership. A rolling upgrade and node loss preserve content,
  identity revocation and Terraform lock/state consistency within documented bounds.

## P36: Migration, backup and recovery

**Depends on:** P19a, P12 descriptor and P18 recovery groundwork; integrate P35 HA.
P23/P24/P25 data models are prerequisites for evidence/release/governance recovery proof;
the transfer and backup foundations may land before those producers.

**P18 recovery groundwork** is three delivered items and nothing else: the recovery-point
rules ([recovery-point-rules.md](../research/recovery-point-rules.md)), the automated restore
drill (`test/acceptance/features/restore_drill.feature`) and the operator guide
([backup-restore.md](../operations/backup-restore.md)). P18 delivers no backup command and no
completeness scanner; both stay in this phase, with the open items the rules list. P18 also
gives federation streams an identity, so a restored member and its peers refuse to sync a
stream until a full sync resets it (decision 0021).

**Tasks**
1. Implement Artifactory repository/system import/export and Access backup import/export,
   Artifactory bootstrap-file compatibility and Access bootstrap migration, full system
   XML descriptor POST, scheduled backups and recoverable run/report state.
2. Define portable content/metadata/identity transfer, encrypted-secret handling, permission
   mapping, checksum migration, key retention and dry-run/validation/resume behavior.
3. Exercise coordinated database/blob/key recovery on each supported backend and migration
   from controlled Artifactory exports, including old authentication/layout replacement paths.

**Exit criteria**
- A restored or migrated instance preserves bytes, metadata, identities/permissions,
  evidence/releases and encrypted Terraform state. Truncated exports, missing keys and
  conflicting paths produce actionable failures without partial silent success.
- Recovery and restore tests establish documented RPO/RTO targets; operators can prove
  backup completeness rather than relying on storage-info totals.

## P37: Advanced replication and interoperability

**Depends on:** P11 single replication, P13/P14 peers, P35 HA and P36 portable transfer.
Replication of newly added formats and governance/security entities closes only after
the relevant P23 to P33 producer contracts and permission models are implemented.

**Tasks**
1. Implement multi-push, event-triggered and checksum replication, schedules, per-target
   status, retry/catch-up, conflict/delete/property behavior and new format/evidence support.
   Statistics synchronisation (`syncStatistics`, refused at admission since P11) belongs
   here, and with it the `BEFORE_STATISTICS_REPLICATION` worker call site: the P17 gate
   already runs the action (HOOK-12, #2267), so P37 only asks it before each statistics item.
2. Research and implement the documented cross-vendor replication/federation integration
   contracts. Preserve the existing artifactweave peer protocol; external interoperability
   requires its own adapter and observed evidence, not an assertion of wire compatibility.
3. Validate filtered/project-scoped replication, outage recovery, key/permission boundaries
   and retention/archive interaction through multi-instance client workflows.
4. Complete separate cold-instance archive/restore, real Edge/RTFS/Access Federation adapters
   and federation of the new lifecycle/governance/curation entities, with observed transport
   contracts and required external test environments.

**Exit criteria**
- Fan-out and event replication converge after interruption with no unauthorized content
  transfer or lost deletes; status and retry outcomes identify each target accurately.
- Cross-vendor capabilities pass controlled source/target tests, or remain explicitly
  blocked within this phase until the contract and required environment are available.

## P38: Operations and external integrations

**Depends on:** P19a, P18 observability baseline and relevant identity/storage services.

**Tasks**
1. Implement AWS IAM mapping, Vault/secret integrations, external log shipping/cloud-log
   collection, standalone signed-URL/key APIs and certificate/encryption-key administration.
2. Build support bundles (the five Artifactory and six Distribution operations, none of
   which P18 built), and complete system info/tasks, live logs/configuration, debug
   loggers, locks, the application metrics API (`/artifactory/api/v1/metrics/application`)
   and persistent-work administration, including safe
   retry/unpark/cancel semantics and audit history.
3. Prove actual integration effects, rotation, permission boundaries, redaction, outage
   behavior and operational diagnostics through REST/CLI/Terraform acceptance.
4. Resolve the Azure hierarchical-namespace rename fast path and external KMS key references
   with bounded implementation/measurement work and provider-specific recovery tests.

Support bundles and application metrics have no 7.x capture yet; #216 lists what to
observe before they are built.

**Exit criteria**
- A configured integration performs the requested action against a controlled real service;
  secrets stay redacted and failures are observable. Existing CDN redirects do not substitute
  for separate signed-URL APIs, and persisting a Vault configuration does not prove retrieval.
- Operators diagnose a failed job, inspect permitted logs, retry it and verify the result;
  support bundles and metrics disclose no credentials or unauthorized tenant information.

## P39: Web console

**Depends on:** P21/P22 identity, P25 governance and P38 operator APIs; add format/security
views as P27 to P33 complete.

**Tasks**
1. Build repository/artifact browsing, search, download/publish and package/build views,
   then identity/project/configuration and release/evidence/policy workflows.
2. Expose logs/jobs/replication/archive/backup status and authorized operator actions using
   the same public APIs; preserve GitOps behavior and avoid UI-only hidden configuration.
3. Add browser acceptance, accessibility, authorization/tenant isolation and session/CSRF
   checks, including error/recovery paths and concurrent configuration updates.

**Exit criteria**
- A developer and a restricted administrator complete their intended workflows in the UI;
  inaccessible actions remain denied by the server, and equivalent API automation agrees.
- The console operates against the supported deployment modes without weakening session,
  approval, permission or secret-handling guarantees.

## P40: Estate and hosted-service integrations

**Depends on:** P19a, P14 topology, P37 interoperability and P38 integration primitives.

**Tasks**
1. Resolve contracts for Mission Control/estate functions, MyJFrog/account and network APIs,
   JFConnect registration/entitlement, SaaS bridges and their service-trust use cases. For
   each operation state whether it manages this platform, calls an authorized external
   account or provides a compatibility representation, and implement the observable effect.
2. Inventory Pipelines and other retired service workflows. Select and prove named modern
   replacements/migration paths where they cover the original use cases; implement required
   capabilities or adapters where they do not. EOL alone is not an exclusion.
3. Add credentials/entitlement prerequisites, API/provider acceptance, controlled external
   integration evidence and support/migration documentation; remove resolved parity gaps.
4. Map Integration Service, user/plugin extension and CI/CD trigger/run/log/artifact workflows
   to explicit implementations or proved Workers/webhook/maintained-engine migrations.
   Reuse topology identities while implementing distinct estate/account control contracts.

**Exit criteria**
- Estate, bridge and account operations perform verified authorized actions; no fabricated
  billing, licence, registration or network-provisioning successes satisfy a test.
- Every former ignore/404 family has a working contract or documented supersession with
  migration proof. Missing external access remains a named blocker, not a quiet scope cut.

## P41: Expanded platform qualification

**Depends on:** P21 to P40 capability completion and the original P19 evidence baseline.

**Tasks**
1. Refresh the live vendor/client comparison for every newly implemented family and clear
   the [capability roadmap](capability-roadmap.md) against current primary sources and captures.
2. Run end-to-end identity → publication → scanning/evidence → governance → distribution
   workflows, plus HA, upgrade, database migration, backup/recovery and security fault tests.
3. Review threat models, performance/capacity targets, deployment/operations docs, client
   constraints and supersession migrations; publish precise support and release matrices.

**Exit criteria**
- No unowned capability, unexplained parity exception or unimplemented operation remains
  in a family claimed complete. Explicit replacements preserve the original use case and
  have migration evidence; unresolved integration blockers prevent the affected sign-off.
- Real clients and providers pass across the supported deployment/backend matrix, release
  artifacts are verified, and docs distinguish observed compatibility from remaining limits.
