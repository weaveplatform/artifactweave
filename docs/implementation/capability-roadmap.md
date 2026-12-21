# Capability scope and roadmap

The tables between `capability-inventory` markers are generated from the capability
inventory in [`capability-inventory/`](capability-inventory/README.md#roadmap-rows): edit
`roadmap.json` or `supersessions.json` there and run `go run ./tools/capabilityinventory`.
Each row keeps its `CAP` or `SUP` ID for ever; an ID is never reused.

Reviewed **2026-10-22**, against merged P8 (`d0925b85`), the documentation audit
and current JFrog package-type guides.
This is a planning baseline. P0–P8 are implemented; the phases below remain planned
unless the [build status](plan.md#build-status) says otherwise.

## Scope rule

The maintainer's direction is that **only capabilities superseded by newer ones may
be excluded**. Every other identified capability has an implementation phase, including
the former "cut from v1" list. Decision [0042](../research/decisions/0042-capability-scope-and-supersession.md)
records this rule. Phase assignment commits the capability to the roadmap; it does not
claim runtime support or a delivery date.

Use these distinct states: implemented with evidence; partially implemented; planned
with a phase; blocked within an owning phase; or superseded with a replacement and
migration evidence. `stub` describes a current response, not a permanent scope choice.

## Coverage baseline

The audit uses the [previous scope inventory](../research/10-scope-and-tiers.md),
[open questions](../research/12-open-questions.md), all decision records,
[`internal/artifacts/api/repo`](../../internal/artifacts/api/repo/repo.go), the [format selector](../../internal/artifacts/ecosystem/registry.go),
the authored/generated APIs, handwritten routes and
[`api/parity-baseline.json`](../../api/parity-baseline.json).

Three kinds of gap must be counted separately:

- An authored schema can still dispatch to a generated 501 handler. Management
  definitions and stored configuration do not prove a workflow works.
- A product-prefix 501 handler can exist without that product's operation-level
  schema. An API absent from both schema and routing normally reaches 404.
- Native package protocols, format/class combinations and client workflows can be
  absent even when repository CRUD and the schema parity check pass.

The initial format audit counted 44 package types accepted by artifactweave. It was
incomplete against Artifactory's current documented catalog: LuaRocks, NVIDIA NIM,
Skills, Agent Plugins and Agent Packages were absent from both the code and the plan.
All five now belong to [P9b](plan.md#p9b-newly-identified-artifactory-formats).
At that audit, 29 of the original 44 non-generic types used the generic fallback.
`releasebundles` was implemented in [P15](plan.md#p15-qualification-record). The other
28 have qualified native implementations under [P9c](../testing/phase9c-signoff.md),
accelerating their former P29–P33 delivery slots.
Generic storage remains intentional; the internal build-info repository is accounted
for by P5, not an extra package protocol. This is an inventory finding, not a promise
that every class is valid for every type: each format phase must verify its supported
local/remote/virtual/federated combinations.

P9c [INV-01](package-format-matrix.md) adds a versioned format/class/client
inventory and unmapped-format CI guard. P20 still owns the wider operation-level
inventory across products, APIs and clients.

## Work already owned by P9–P19a

<!-- capability-inventory:begin delivered -->
| ID | Capability | Owner and completion boundary | Gaps |
|---|---|---|---|
| CAP-0001 | Upstream fetch/cache, credentials, metadata rewrite, remote version searches, Smart Remote synchronization/transitive lookup | P9, [epic #612](https://github.com/weaveplatform/artifactweave/issues/612); the [retrieval contract](remote-retrieval-contract.md) maps every field to an owner and tests. Generic remote retrieval, [npm remote retrieval](../operations/npm-remote.md), [Python remote retrieval](../operations/pypi-remote.md), [NuGet v2/v3 and symbol remote retrieval](../operations/nuget-remote.md), [classic Helm remote retrieval](../operations/helm-remote.md), the shared source/transport/security/cache foundation and [cache maintenance](remote-cache-maintenance.md) are implemented. NuGet remote/cache reindex (#700) rebuilds index rows only from verified cached archives. [Maven-family remote retrieval](../operations/maven-remote-repositories.md) is implemented with native Maven evidence; [Terraform module remote retrieval](../operations/terraform-remote-modules.md) and [provider remote retrieval](../operations/terraform-remote-providers.md) are implemented with pinned native cold/offline evidence; [Smart Remote synchronization](smart-remote.md) is implemented with current-wire #216 and external-peer P37 qualification retained; [remote folder browsing](../operations/remote-repositories.md#remote-folder-browsing) is implemented with bounded HTML/Smart listings; [transitive AQL](../operations/transitive-aql.md) is implemented with direct/virtual member bounds and native CLI evidence. [#213 upstream search](../operations/upstream-search.md) discovers authoritative metadata/listings without binary prefetch, including permission-safe differing layouts through #672. The [P9 sign-off ledger](../testing/phase9-signoff.md) records the passing all-15 public conformance run (#638) and exact-head combined-tree exit through #639 after the provider compatibility fix (#701) | 0 |
| CAP-0002 | LuaRocks, NVIDIA NIM, Skills, Agent Plugins and Agent Packages | P9b implements repository management and native protocols for every documented supported class. These five were missing from the original 44-type inventory and are separate from P9c's 28 generic-fallback formats | 0 |
| CAP-0003 | Virtual resolution and metadata merging | Implemented P10 mechanisms and retained client/server evidence are mapped in the [virtual guide](../operations/virtual-repositories.md) and [type matrix](package-format-matrix.md). See the [final qualification](../testing/phase10-signoff.md#final-qualification) | 0 |
| CAP-0004 | Projects, durable events, webhook subscription administration, package cleanup, single push/pull replication | P11 implements documented project administration, durable event consumers, subscription management, package cleanup and single replication, qualified on merged main `425ce4de9a68` by #1765 ([full workflow 45191301585](https://github.com/weaveplatform/artifactweave/actions/runs/45191301585) and literal `make gate`). P19a adds project-scoped remotes (#487), webhook delivery, test and troubleshooting (#1766-#1769) and the cleanup path criteria and default ages (#1770) | 1 |
| CAP-0005 | Full descriptor, system configuration, LDAP, anonymous access and configured mail notifications | P12; #1832 manages LDAP connections through the Access API and `security.ldapSettings` and authenticates users against them (#1833); #1834 synchronises LDAP group settings through the Access API and `security.ldapGroupSettings` and makes the directory's groups each fresh login's and refresh's memberships; #1827 implements process-local temporary logger controls over real handlers (P35 cross-node propagation; P38 streaming/support bundles); #303 includes native anonymous reads with an explicit permission grant; mail settings must result in delivery. Proxy #1835 implements artifact-source NTLMv2/domain/ntHost and #1836 scoped redirected Basic credentials for artifact downloads with independent credential/destination rules and required native evidence; #1848 applies NTLMv2 proxies and valid redirected-host settings to single-replication push. #618 supplies HTTP(S) Basic proxies and checked-IP CONNECT for DNS-named HTTP sources. #1903 adds the global `security.hideUnauthorizedResources`. P12 is qualified on merged main `b910ea869b65` by #1838 ([full workflow 45277781762](https://github.com/weaveplatform/artifactweave/actions/runs/45277781762) and literal `make gate`); #1912 (#1905) then aligned the XML `security` element with 7.161.26, and #1908 (global hiding on REST surfaces) remains open | 0 |
| CAP-0006 | Repository and Access Federation, topology | P13/P14 for artifactweave peers; external interoperability is additionally owned by P37/P40. P13 federates every implemented local type except `terraformbackend`, which 7.x cannot federate, includes receiver (unidirectional) members, and answers the endpoints only RTFS serves as [research 40](../research/40-federated-repositories-7x.md#7-federation-endpoints-and-how-artifactweave-answers-them) records; its Terraform exit is the [35 resources of research 40 §9](../research/40-federated-repositories-7x.md#9-terraform-exit-set). P14 adds one-way Access Federation of users, groups, permissions, tokens, projects and environments, pfed followers and federations (Curation data is P27's), and Grid JPDs, topology, monitoring and topology-linked federated repositories, qualified on merged main `689f7bd1` ([record](plan.md#p14-qualification-record)) | 2 |
| CAP-0007 | Release bundles v1 and Distribution | [Implemented in P15](plan.md#p15-qualification-record). Signing and trusted keys, bundle versions and storage, distribution to artifactweave edges, edge restrictions, retention v1, the AQL `releases` and `release_artifacts` domains, and webhook producer events are implemented. `archive=true` keeps the bundle and marks it archived, as Distribution 1.x documented (P19a #2146). P19a delivers their webhooks, P24 owns v2 and Lifecycle, P18 serves Distribution metrics, P38 owns the six Distribution support-bundle operations, and P26 owns the scan trigger | 1 |
| CAP-0008 | Cold storage and archive/restore policies | P16 implements the in-instance tier, policy runs, archived-item AQL, legacy restore and expiry. [Qualification record](p16-qualification.md). P19 captures the Smart package manifest and restore-summary handoff. P19a owns the deferred Smart package search and restore endpoints and their integrated verification. | 0 |
| CAP-0009 | Workers | Implemented in P17 and qualified on merged main ([record](p17-qualification.md), [guide](../operations/workers.md)): the 27 Workers operations, the TypeScript runtime in `worker-host` helpers under JFrog's limits, event, HTTP and scheduled execution with history and back-off, Chains, and a producer for 44 of the 47 action names the catalogue accepts, each named in `internal/workers/action_producers.json`. P18 serves scheduler and per-worker metrics on the Artifactory scrape. P27 owns the producer of `AFTER_WORKLOAD_STATE_CHANGE` and its alias, P37 `BEFORE_STATISTICS_REPLICATION` with statistics replication, P18 the threat model and the review of decision 0026, P19 the live comparison of the [I] answers on #216, P20 the action mapping in its capability inventory, P38 the worker HTTP responses over 8 MiB (DV-214), and P40 Workers as a replacement for user plugins | 3 |
| CAP-0010 | Incoming API budgets, temporary principal restriction/recovery, optional durable build-append retries and bounded Access identity pages | P18, [#890](https://github.com/weaveplatform/artifactweave/issues/890); [operation ledger and execution review](../research/api-reliability/README.md), fault tests (`TestAccAPILimitEveryOperationUnavailable`, `TestAccAPIBudgetBackendFailure`, `TestAccExpensiveDeadlineFreesItsPermit`), load tests (`RequestBudgetUnderLoad`, `TestAccOverloadAnswersWhilePermitsAreHeld`, `TestAccOverloadExpensiveLane`, `TestAccAdmissionCountsExactlyUnderConcurrentClients`), paging tests (`TestAccRepositoriesWalkVisitsEachOnce`, `TestAccAccessPermissionsWalkVisitsEachOnce`, `TestAccIdentityPagingAtScale`, `TestAccAccessListsAtScale`, `TestAccRepoPagesAtScale`) and [full quality gate](https://github.com/weaveplatform/artifactweave/issues/2378). P19/#216 owns live wire confirmation; P20 retains the wider product/client inventory | 0 |
| CAP-0011 | First delivery sequence: hardening and live comparison | P18 is qualified on merged main using the [hosted gate record](p18-qualification.md). Release verification, P19 comparison and P19a implementation remain open | 5 |
<!-- capability-inventory:end delivered -->

## P20 onward: capability ownership

The [phase tasks and exits](plan.md#p20-capability-inventory-and-contract-coverage)
define delivery. The table is the scope checklist; related work stays visible even
when its first implementation is in an earlier phase. The gap behind each stub and
each refusal, with its owning phase and acceptance test, is listed in
[capability-gaps.md](capability-gaps.md).

<!-- capability-inventory:begin ownership -->
| ID | Capability / gap | Current boundary | Owning phase | Gaps |
|---|---|---|---|---|
| CAP-0012 | Complete API/client/format inventory; schema and runtime coverage tracking | Existing parity baseline is a schema comparison, not a capability inventory | P20 | 0 |
| CAP-0013 | Browser approval, npm web login, Terraform `login.v1` and PKCE (#262) | Legacy npm and pasted-token Terraform login work | P21 | 1 |
| CAP-0014 | SAML, human OIDC/OAuth, Crowd, HTTP-SSO, session/MFA and trusted-proxy policy | Local identities and CI OIDC exchange work; external human identity workflows remain incomplete | P21 | 6 |
| CAP-0015 | SCIM user/group provisioning, lifecycle, deactivation and session/token revocation | Generated endpoints remain unimplemented; SCIM is useful independently of a web UI | P22 | 2 |
| CAP-0016 | Evidence, attestations, provenance, signature verification and signing-key APIs | Key storage and some package signing exist; full Evidence service does not | P23 | 4 |
| CAP-0017 | Lifecycle, stages, release bundles v2, promotion, distribution and bundle cleanup | Product prefix/selected generated stubs; stages/lifecycle Access resources lack routes | P24 | 13 |
| CAP-0018 | AppTrust applications/versions/package binding, Application Admin roles, Unified Policy, approvals and evaluations | Prefix stub or absent contract; no working governance engine | P25 | 6 |
| CAP-0019 | Xray scanning, SBOMs, vulnerability/license intelligence, policies/watches/violations, reports; Catalog and OneModel GraphQL gateway/subgraphs | Xray prefix stub; Catalog/OneModel contract needs research and implementation | P26 | 10 |
| CAP-0020 | Advanced Security, contextual analysis, Runtime/workload ingestion and Worker events, IDE/Frogbot integration, Curation, PTC/package rerouting and enforcement | No working analysis or admission service; `AFTER_WORKLOAD_STATE_CHANGE[_REQUEST]` producers remain absent | P27 | 7 |
| CAP-0021 | npm audit proxy/API, NuGet upstream vulnerability-resource proxying (P27 security-data integration), Go sumdb and VCS-backed module remotes | Explicit omissions from the first eight-format implementation | P28 | 1 |
| CAP-0022 | Remaining NuGet v2 query/client behavior, Chocolatey/PowerShell/nuget.exe/JFrog acceptance, private-index PyPI XML-RPC search and legacy `/packages/<path>` alias | Bounded v2 and modern native clients work; broader behavior and legacy-route replacement are not proved | P28 | 4 |
| CAP-0023 | NuGet non-normalized mode/migration, SemVer2 and authentication settings; Helm global enforcement; Docker list-overwrite cleanup/digest variants; global excludes and copy timestamps | Present settings/behavior are narrower; P28 owns each setting's descriptor or system-property surface with its behavior (#1904), the transitive AQL member limit is fixed at five (DV-204), and P36 owns migration support | P28 | 16 |
| CAP-0024 | npm staged publication, token/profile/legacy-search contracts; provenance and trusted publishing | Missing routes or unverified target behavior; P21/P23 provide identity/evidence foundations | P28 | 4 |
| CAP-0025 | Additional Terraform module source getters, HTTP vanity indirection, checksum-file URLs and Git snapshot semantics | [#668](https://github.com/weaveplatform/artifactweave/issues/668) adds bounded HTTP vanity/checksum sources, shorthand selectors, portable archive delivery and pinned Terraform/OpenTofu SQL/native acceptance. Snapshot/ref/depth/LFS/submodule limits and source-capability binding have explicit controls; #1734 qualified them on Linux in [full workflow 44522799712](https://github.com/weaveplatform/artifactweave/actions/runs/44522799712). Zstandard stays out because neither pinned client's getter map has it. Generic Git/Hg/SSH/cloud activation requires its separate target and credential contract (owner decision); #216/P19 retains live vendor captures | P28 | 1 |
| CAP-0026 | Terraform state-version outputs and registry details/latest-download/search/listing; TFE cloud/execution/runs/configuration/variable/project/tag contracts | State storage/local execution work; broader API applicability and execution-service dependencies require explicit research | P28 | 12 |
| CAP-0027 | Docker port-per-repository routing; remaining search/AQL/build-info gaps, Builds Diff, archive-content search, build artifact archives, Maven/license search indexes | Some explicit refusals, missing client coverage and unimplemented management operations | P28 | 8 |
| CAP-0028 | Alpine, Debian, RPM, Opkg | Native indexes, signed metadata where applicable, client installs, remote cache/offline, virtual ordering and hosted lifecycle implemented; [combined qualification](../testing/phase9c-signoff.md) passed under #792 | P9c; P29 for the inert repository fields | 3 |
| CAP-0029 | Cargo, Composer, Gems, Pub, Swift, Hex, Bower | Native publish/resolve and approved-class cache/lifecycle paths implemented; Bower private Git registration and external dependency rewriting included. [Matrix](package-format-matrix.md) preserves Cargo L/R/F and Hex L/R/V limits | P9c; P30 for the inert repository fields | 2 |
| CAP-0030 | Conan, Bazel modules, P2, JetBrains plugins, AI editor extensions | Native client protocols implemented across the [approved classes](package-format-matrix.md); P2 is R/V and IDE proxies are R only. Curation policy enforcement remains P27 | P9c; P31 for P2 remote authentication | 1 |
| CAP-0031 | CocoaPods | Native CDN metadata and HTTP/Git source archives, recursive pinned submodules, cold/offline cache and L/R/V/one-node F client proof; [client guide](../testing/cocoapods.md) | P9c #771; P31 for the Specs Git repository | 1 |
| CAP-0032 | Conda, CRAN, Hugging Face ML and ML roles/actions | Native channels, CRAN indexes, Hub/Xet transfers and authorized legacy-layout migration implemented; [format inventory](package-format-inventory.json). External ML service roles/actions retain their separate owners | P9c; P32 for the Hugging Face ML layout | 1 |
| CAP-0033 | Machine Learning | FrogML SDK model publication/download for local and federated repositories, principal-owned staging and immutable version manifests; [client guide](../operations/machinelearning.md). External JFrog ML service registration and roles/actions remain outside this repository protocol | P9c #780 | 0 |
| CAP-0034 | Chef | Native cookbook publish, metadata, versions, dependency install, remote refresh/offline, ordered virtual members and one-node F; [current Knife evidence](../testing/chef.md) | P9c (#783) | 0 |
| CAP-0035 | Nix | Native signed binary caches across L/R/V/one-node F; [client and trust evidence](../testing/nix.md) | P9c (#788) | 0 |
| CAP-0036 | Ansible, Puppet, Vagrant, VCS, Git LFS | Native collections/modules/boxes, Git archive proxying including legacy providers, and LFS object transfer/locking implemented; [class/client matrix](package-format-matrix.md). Final combined acceptance is recorded in the [qualification ledger](../testing/phase9c-signoff.md) | P9c | 0 |
| CAP-0037 | MySQL and database portability | SQLite/PostgreSQL implemented; MySQL unimplemented | P34 | 0 |
| CAP-0038 | High availability, shared sessions, distributed scheduling, compute-hosting references, rolling upgrades and failover | Single-process deployment contract; storage/CDN deployment references already exist | P35 | 1 |
| CAP-0039 | Artifactory/Access import/export and bootstrap migration, XML descriptor POST, scheduled backup and restore, checksum migration | Recovery-point rules, an automated restore drill and the [operator guide](../operations/backup-restore.md) (P18); no backup command or completeness check; import/export and vendor bootstrap compatibility remain incomplete | P36 | 7 |
| CAP-0040 | Multi-push/event replication, checksum replication, newly added types, cross-vendor/Edge/Access Federation and separate cold-instance interoperability | P11/P13–P16 own initial replication/peer/archive work; broader behavior remains unimplemented | P37 | 5 |
| CAP-0041 | AWS IAM mapping, Vault/secret backends, log shipping/cloud logs, support bundles (5 Artifactory and 6 Distribution operations, 501 today; behaviours to observe on #216), tasks/info/debug/lock APIs, queue administration | Stored or generated shapes do not supply operational behavior | P38 | 13 |
| CAP-0042 | Standalone signed-URL/key APIs, application metrics (`GET /artifactory/api/v1/metrics/application`, 501 today; to observe on #216), CA/root-certificate and encryption-key administration | CDN redirects and existing key rotation work; these separate APIs remain gaps | P38 | 4 |
| CAP-0043 | Azure hierarchical-namespace rename optimization; external KMS master-key references | Explicit deferred storage/integration work; requires measured provider and failure-path evidence | P38 | 0 |
| CAP-0044 | Web console: artifact browsing/search, configuration, identity, governance and operational workflows | No general UI; P21 supplies only login/approval foundations | P39 | 3 |
| CAP-0045 | Mission Control/estate management, MyJFrog/account APIs, JFConnect registration/entitlement, SaaS bridges and service pairing | Most absent from schema or routing; some compatibility sinks already work | P40 | 13 |
| CAP-0046 | Pipelines, Integration Service, user/plugin extension capability, migration and supported CI/CD integration contracts | Retirement or a possible Workers replacement does not itself prove equivalent behavior | P40 | 14 |
| CAP-0047 | Expanded compatibility, migration, security, performance and disaster-recovery qualification | P18/P19 cover the earlier sequence only | P41 | 0 |
| CAP-0085 | JFrog MCP Server tools whose REST calls are not served | No MCP endpoint; at least one call of each tool is not a delivered operation, so the JFrog MCP Server pointed at artifactweave cannot answer it | P40 | 15 |
| CAP-0086 | Client proof of the JFrog MCP Server tools whose REST calls are served | Every REST operation the tools call is delivered; no test runs the JFrog MCP Server against artifactweave | P41 | 13 |
| CAP-0087 | Zero-Touch Remediation | No remediation service; no operation of it is in the schema, the routing or JFrog's catalogue | P27 | 0 |
| CAP-0088 | Webhook producer of the `artifact_lifecycle` domain (archive and restore events) | A subscription is saved and the Terraform provider applies it; no event is delivered, because P16 built archive and restore without the producer | P28 | 1 |
| CAP-0089 | Native-client, `jf` and Terraform provider proof of served operations | The operations are served; no recipe, `jf` scenario or Terraform apply runs them, virtual publication of 20 types included | P28 | 6 |
| CAP-0090 | Native API for every repository class the configuration accepts | The repository API accepts the class, as 7.x does; the federated class of the remote-only types, and a class a format serves only as a member of another, answer 501 or 404 through the native API | P28 | 2 |
| CAP-0091 | Distribution of artifacts to Bintray; trace download | Both operations answer 501 | P28 | 2 |
| CAP-0092 | The caller's effective permissions, token resource scopes that grant access, and the global build-info read settings | Permission targets alone grant access: the effective-permissions read answers 404, an `artifact:` scope only narrows (DV-092), and the build-info read settings answer 400 | P21 | 3 |
<!-- capability-inventory:end ownership -->

### Repository type and class checklist

This table accounts for the original 44 types accepted by
[`AllowedPackageTypes`](../../internal/artifacts/api/repo/packagetypes.go). **L/R/V/F mean
configuration acceptance** for local/remote/virtual/federated repositories; they do not claim native
protocol support, upstream resolution or peer convergence. P20 and each format phase
revalidate this source-union matrix against the target contract. A class the target
itself rejects is a compatibility rule, not a missing product feature.

<!-- capability-inventory:begin type-class -->
| ID | Public type(s) | Accepted classes | Native behavior owner | Gaps |
|---|---|---|---|---|
| CAP-0048 | `docker`, `oci`, `helmoci`, `go`, `helm`, `maven`, `gradle`, `ivy`, `sbt`, `npm`, `nuget`, `pypi`, `terraform` | L/R/V/F | Local protocols P6–P8 and remote P9; P10 virtual metadata/item resolution and family DDR flows implemented ([evidence](../operations/virtual-repositories.md#family-evidence)); peer federation P13, remaining protocol gaps P28 | 19 |
| CAP-0049 | `terraformbackend` | L | P8 state service; remaining applicable APIs P28. Not federated: 7.x excludes it ([research 40](../research/40-federated-repositories-7x.md#4-package-types)) | 0 |
| CAP-0050 | `generic` | L/R/V/F | P3 storage, P9 HTTP remote retrieval and P10 ordered virtual fetch/DDR/browse implemented; peer federation P13; one-node federated client proof P28 | 1 |
| CAP-0051 | `releasebundles` | L/F | [Implemented in P15](plan.md#p15-qualification-record) through the format handler, the `release-bundles` system repository and the federated Terraform resource. P24 owns v2 workflows | 1 |
| CAP-0052 | `alpine` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0053 | `debian` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted; cached-remote index P28 | 1 |
| CAP-0054 | `rpm` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted; remote metadata calculation P28 | 1 |
| CAP-0055 | `opkg` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0056 | `cargo` | L/R/F | P9c; verify the documented federation workaround separately; peer federation P13 | 0 |
| CAP-0057 | `composer` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0058 | `gems` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0059 | `pub` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted; remote reindex P28 | 1 |
| CAP-0060 | `swift` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted; registry login P28 | 1 |
| CAP-0061 | `hex` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted; federated repositories P28 (#2582) | 1 |
| CAP-0062 | `bower` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0063 | `conan` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0064 | `cocoapods` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0065 | `bazelmodules` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0066 | `p2` | R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted; virtual deploy P28 | 1 |
| CAP-0067 | `jetbrainsplugins` | R/F | P9c | 0 |
| CAP-0068 | `aieditorextensions` | R/F | P9c | 0 |
| CAP-0069 | `conda` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0070 | `cran` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0071 | `huggingfaceml` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0072 | `machinelearning` | L/F | P9c | 0 |
| CAP-0073 | `ansible` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0074 | `chef` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0075 | `puppet` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0076 | `vagrant` | L/F | P9c #785: native metadata, verified boxes and Vagrant client proof; [guide](../testing/vagrant.md); peer federation P13 | 0 |
| CAP-0077 | `vcs` | R/F | P9c | 0 |
| CAP-0078 | `gitlfs` | L/R/V/F | P9c protocol; P10 shared virtual walk ([current mechanism/evidence](package-format-matrix.md)); peer federation P13 where accepted | 0 |
| CAP-0079 | `nix` | L/R/V/F; signed binary cache native proof | P9c #788 | 0 |
<!-- capability-inventory:end type-class -->

P9b registers the five documented types below for their target classes. LuaRocks,
Skills, Agent Plugins and Agent Packages now have the native paths listed below.
NVIDIA NIM resolves documented NGC metadata/model URLs through its remote and
uses the separate Docker remote for images; [#693](https://github.com/weaveplatform/artifactweave/issues/693)
retains the final merged-head qualification evidence.
The class matrix and three repository JSON keys remain subject to target-release
verification. P9b owns native behavior in federated repositories;
P13 owns peer convergence. The [P9b contract report](../research/33-package-formats.md)
records exact native prefixes, provisional repository JSON keys, the SaaS/self-managed
version split and the P19 captures required before claiming vendor parity.
The [P9b qualification ledger](../testing/phase9b-signoff.md) maps each class
to its native client, controlled fault evidence and final gate.

<!-- capability-inventory:begin new-type -->
| ID | New type | Documented class target | Native status and handoff | Gaps |
|---|---|---|---|---|
| CAP-0080 | [LuaRocks](https://docs.jfrog.com/artifactory/docs/luarocks-repositories) | L/R/V/F | Local, remote, virtual and one-node federated native paths implemented; peer convergence P13 | 0 |
| CAP-0081 | [NVIDIA NIM](https://docs.jfrog.com/artifactory/docs/nvidia-nim-repositories) | R/F | Documented NGC metadata/model reads and paired Docker pull implemented; exact Artifactory runtime wire remains inferred pending #216; model-file reads and the native NGC client P28 | 1 |
| CAP-0082 | [Skills](https://docs.jfrog.com/artifactory/docs/skills-repositories) | L/F | Publish, discovery, search and CLI install/update implemented; real scanning P26; federated repositories P28 | 2 |
| CAP-0083 | [Agent Plugins](https://docs.jfrog.com/artifactory/docs/agent-plugins-repositories) | L/F | ZIP index, marketplaces and CLI publish/install/update implemented; signed Evidence P23; federated repositories P28 | 2 |
| CAP-0084 | [Agent Packages](https://docs.jfrog.com/artifactory/docs/agent-packages-repositories) | L/F | APM v1 local and one-node federated native paths implemented; peer convergence P13 | 0 |
<!-- capability-inventory:end new-type -->

### Delivered virtual capabilities and later owners

The P10 implementation tickets are merged: the shared walk/configuration gates,
item upstream fetching, metadata cache, browsing and DDR mapping, followed by
Maven, npm, PyPI, NuGet, Helm, Go, Terraform and Docker/OCI/Helm OCI protocols and
the 23 adopted adapters. The [operations guide](../operations/virtual-repositories.md)
links every family and its retained evidence. `native merge`, `item routes` and
`first member wins` are implementation mechanisms; the inventory's separate
client/server references determine the evidence strength.

P10 does not qualify cross-peer federation (P13), project-source sharing (P19a, using P11 authority foundations),
multi-node cache coordination (P35) or unrelated unfinished protocol/API surface
(P28 and the named format owners). The merged cache is bounded per process as
recorded by the [remote cache policy](remote-cache-policy.md#concurrency-and-publication).
Native evidence is not a live vendor-parity capture. #216 retains the inferred
comparisons and P19 owns that comparison environment. The [closeout ledger](../testing/phase10-signoff.md)
records P10 qualification on merged main.

### Existing issues and client blockers

| Issue | Disposition |
|---|---|
| #213 | P9 upstream version search exit |
| #672 | P9 permission-safe differing-layout discovery prerequisite for #213; canonical authorization and layout/source/credential mutation fences, with no binary prefetch |
| #487 | Design in P9; merged private authority/role foundations and documented project administration in P11; complete observed project-aware sharing and native/security proof in P19a |
| #262 | P21 shared browser approval/native login exit |
| #303 | P12 anonymous-access configuration and native acceptance |
| #362 | Delivered: npm local and federated signing and the native `npm audit signatures` proof; remote key relay is #1318 and virtual signature merging #1319 |
| #523 | Delivered: `jf mvn` runs on Maven 3.10 with the JFrog Maven extractor 2.44.1 that `jf` 2.131.0 downloads |
| #216 | P19 first live comparison; P19a implements the explicitly deferred observed contracts; P20 onward adds new capture work to its owning phases and P41 verifies the expanded result |

Applicability research is bounded work, not permission to erase a row. For example,
P28 must distinguish Artifactory's Terraform state/output contract from a complete
Terraform Cloud execution platform, and identify the execution-service design required
by any retained runs/cloud capability. Its result and any receiving phase must be
recorded before closure; local `remote`-backend execution is not proof of remote execution.

Architecture alternatives are decisions rather than user features: the OpenAPI 3.1.0 migration was decided on 2026-12-20
([decision 0002](../research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md)); P35 owns the internal
RPC/protobuf decision if multi-node consumers require it. Neither can indefinitely hide
a missing public contract behind an undecided implementation technology.

Pinned-client limitations stay visible: informational Gradle, JFrog Poetry install
rewriting, Twine retry behavior, and untested legacy NuGet tools are P28 acceptance
work. Where a client intentionally refuses a feature, the exit proves the supported
workflow and records the client constraint; it does not pretend the server can change
the client. A tested, bounded adapter or migration can satisfy a superseded protocol's
use case only with explicit evidence.

## Supersession register

Deprecation is a research input, not automatic permission to drop a feature. These
entries identify the narrow interface being replaced, not an entire product family.
P20 validates this register against the then-current sources and consumers.

<!-- capability-inventory:begin supersession -->
| ID | Older interface | Replacement and evidence | Planned treatment |
|---|---|---|---|
| SUP-01 | Creation of legacy API keys | Reference/identity tokens; [JFrog API key guidance](https://docs.jfrog.com/user-management/docs/api-key) explicitly names the replacement | Keep existing token support; P21/P36 prove authentication and migration paths, without restoring a separate permanent-key issuer |
| SUP-02 | Docker Registry HTTP API V1 | Registry V2/OCI; [Docker engine deprecations](https://docs.docker.com/engine/deprecated/#interacting-with-v1-registries) records V1 client removal | V2/OCI remains the runtime target; P28 records old-client/image migration requirements |
| SUP-03 | Legacy npm PGP registry signatures | ECDSA registry signatures; [npm's replacement guidance](https://docs.npmjs.com/about-registry-signatures/) | P28 implements ECDSA and native verification; do not create a parallel obsolete signing mechanism |
| SUP-04 | Legacy Hugging Face storage layout | Current Machine Learning layout; [JFrog migration guidance](https://docs.jfrog.com/artifactory/docs/hugging-face-repositories) | P9c #789 owns the format migration; P36 owns broader estate migration. Retire only the replaced layout |
| SUP-05 | NuGet `GetUpdates` functions; old generic-repository Terraform state backend | Search/current NuGet protocol and the dedicated Terraform remote backend respectively; [JFrog deprecations](https://docs.jfrog.com/releases/docs/artifactory-deprecations) | P28 proves migration; NuGet v2 and Terraform state hosting remain in scope |
| SUP-06 | Workers `ALT_RESPONSE` action | `ALT_ALL_RESPONSES`; JFrog's [worker event types](https://docs.jfrog.com/administration/docs/worker-event-types.md) mark `ALT_RESPONSE` "Deprecated from version 7.119.0" | P17 HOOK-11 (#2266) keeps it with a producer, on 200 and 206 responses, because 7.x still accepts it **[I]**; QUA-02's action matrix (#2268) maps it to `TestAccRemoteAltResponseSeesSuccessOnly`, and the [Workers guide](../operations/workers.md#alternative-remote-hooks) marks it deprecated |
| SUP-07 | Helm 2 client generation | Helm 3 migration; [Helm's guidance](https://helm.sh/blog/helm-2-becomes-unsupported/) | Qualify supported Helm generations in P28/P41; classic Helm repositories remain supported alongside OCI |
| SUP-08 | Raw security XML descriptor and old Access context | Security REST/Access bootstrap and `/access`; [JFrog release notes](https://docs.jfrog.com/releases/do/docs/artifactory-self-managed-releases) | P12/P21/P36 complete the replacement/migration. Full system XML descriptor POST is a different capability and remains P36 |
| SUP-09 | RLM product trajectory | [JFrog recommends AppTrust](https://docs.jfrog.com/releases/do/docs/release-lifecycle-management-deprecation-end-of-life); existing RLM support continues toward its stated EOL | P23–P25 share evidence, release and governance foundations. Lifecycle and release bundles v2 remain explicitly in scope as requested, including compatibility and migration |
| SUP-10 | Pipelines and other retired estate services without a proven complete replacement | [Pipelines EOL guidance](https://docs.jfrog.com/releases/docs/pipeline-deprecation-end-of-life) asks customers to select another CI/CD solution | P40 must name and prove the replacement/migration or implement the missing capability; retirement alone does not close the row |
<!-- capability-inventory:end supersession -->

SAML is not superseded merely because OIDC exists. SCIM provisioning is not replaced
by authentication. A package format is not superseded merely because another format
can store similar files. PyPI.org removing an endpoint does not establish that a
private package index's corresponding capability has disappeared.

## Hosted and proprietary service boundaries

P40 must resolve whether each operation acts on artifactweave's own estate, an
authorized external JFrog account, or a compatibility representation. Document the
actual service, credentials, entitlement and observable effect. Never return a fake
success for registration, billing, licence issuance, network provisioning or an
external service action. An integration unavailable to local tests needs controlled
acceptance evidence and remains blocked until it exists.

The same rule applies to P26/P27 intelligence and scanning: select explicit engines
and permitted data sources, define update/freshness and disconnected behavior, and
test analysis outcomes. A matching API envelope is not equivalent to scanning.

## Planning and closure controls

- Split each phase into research/contracts, model/migrations, service/API work,
  client/provider acceptance and documentation/sign-off PRs. Each additional format
  gets its own implementation PR sequence; a generic upload is not its exit proof.
- P20 records every discovered operation and format/class combination under a stable
  capability identifier, with source, current response, owner, dependency and test.
  New upstream surface must acquire an owner before a parity exception is accepted.
- P20 adds the automated unmapped-gap check. Thereafter the phase exit requires that
  the operation inventory, runtime matrix and docs agree, including explicit failure
  semantics while dependent phases remain incomplete.
- P41 checks the whole expanded inventory, including migrations for superseded
  interfaces. No capability may disappear through an unowned "later", a green schema
  parity run, a successful repository CRUD test or a product rename.

### P13 qualification status

The [P13 requirement-to-evidence record](plan.md#p13-qualification-record) maps
all peer/federation tasks, exit criteria and accepted user decisions to their
merged owners and executable proof. PR #1979 is rejected; its runs do not qualify
the replacement. FED-07 merged as #1990, and the literal local gate and no-input
full workflow passed on merged main `5c596519`. Child delivery does not close
EPIC-PEER, EPIC-FED or EPIC-QUA; the maintainer does.
P14 owns Access Federation/topology, P19 live vendor comparison, P37 cross-vendor
synchronization/migration and P40 Mission Control/estate integration.
