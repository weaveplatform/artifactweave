# P16 cold storage qualification

This record audits the merged implementation at
[`04582babf83ecdca4be7525b6c20e8c6b81f9369`](https://github.com/weaveplatform/artifactweave/commit/04582babf83ecdca4be7525b6c20e8c6b81f9369).
P16 delivers one in-instance archive tier, both policy families and their
archive runs, archived item AQL, legacy restore and scheduled expiry.
The [operator guide](../operations/cold-storage.md) covers setup and recovery.
Final acceptance is tracked in [#2195](https://github.com/weaveplatform/artifactweave/issues/2195).

## API inventory

Each row identifies the operation in the [OpenAPI source](../../api/src/artifactory/paths-archive.yaml)
and [bundled Artifactory contract](../../api/artifactory.openapi.yaml). Prefix the
route with `/artifactory` to find its entry in the
[API reliability ledger](../research/api-reliability/operations.json).
The status column uses the ledger wording verbatim. Owner links identify the
activating PR or the implementing issue. The record covers 30 P16
operations: 28 implemented and two partial.

| Method and path under `/artifactory` | OpenAPI operation ID | Ledger state | Owner | Executable evidence |
| --- | --- | --- | --- | --- |
| `GET /api/retention/namespace` | `getNamespace` | implemented | [#2196](https://github.com/weaveplatform/artifactweave/pull/2196) | [namespace] |
| `GET /api/archive/v2/packages/policies` | `getAllSmartArchivingPolicies` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `GET /api/archive/v2/packages/policies/view` | `viewSmartArchivingPolicies` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `DELETE /api/archive/v2/packages/policies/{policyKey}` | `deleteSmartArchivingPolicy` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `GET /api/archive/v2/packages/policies/{policyKey}` | `getSmartArchivingPolicy` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `POST /api/archive/v2/packages/policies/{policyKey}` | `createSmartArchivingPolicy` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `PUT /api/archive/v2/packages/policies/{policyKey}` | `updateSmartArchivingPolicy` | partial: handler enforces the contract's limitations | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `POST /api/archive/v2/packages/policies/{policyKey}/enablement` | `enableDisableSmartArchivingPolicy` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `GET /api/retention/archive/policies` | `getAllArchivePolicies` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `DELETE /api/retention/archive/policies/{policyKey}` | `deleteArchivePolicy` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `GET /api/retention/archive/policies/{policyKey}` | `getArchivePolicy` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `POST /api/retention/archive/policies/{policyKey}` | `createArchivePolicy` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `PUT /api/retention/archive/policies/{policyKey}` | `updateArchivePolicy` | implemented | [#2197](https://github.com/weaveplatform/artifactweave/pull/2197) | [policies] |
| `POST /api/retention/archive/policies/convertToAql` | `convertSearchCriteriaToAql` | implemented | [#2199](https://github.com/weaveplatform/artifactweave/pull/2199) | [preview] |
| `POST /api/retention/archive/policies/preview` | `previewArchivePolicyByModel` | implemented | [#2199](https://github.com/weaveplatform/artifactweave/pull/2199) | [preview] |
| `GET /api/retention/archive/executions` | `getArchivePolicyStatus` | implemented | [#2228](https://github.com/weaveplatform/artifactweave/pull/2228) | [legacy] |
| `POST /api/retention/archive/policies/{policyKey}/preview` | `previewArchivePolicyByKey` | implemented | [#2228](https://github.com/weaveplatform/artifactweave/pull/2228) | [legacy] |
| `POST /api/retention/archive/policies/{policyKey}/stop` | `stopArchivePolicy` | implemented | [#2228](https://github.com/weaveplatform/artifactweave/pull/2228) | [legacy] |
| `POST /api/retention/archive/policies/{policyKey}/trigger` | `runArchivePolicy` | implemented | [#2228](https://github.com/weaveplatform/artifactweave/pull/2228) | [legacy], [keyed] |
| `POST /api/retention/search` | `searchArchives` | partial: native dispatch; supported modes follow the contract | [#2219](https://github.com/weaveplatform/artifactweave/pull/2219) | [search] |
| `POST /api/retention/restore` | `restoreFromArchive` | implemented | [#2222](https://github.com/weaveplatform/artifactweave/pull/2222) | [restore] |
| `GET /api/retention/restore/executions` | `getRestoreProcessStatus` | implemented | [#2222](https://github.com/weaveplatform/artifactweave/pull/2222) | [restore] |
| `PUT /api/archive/v2/packages/policies/forceDisableAll` | `disableAllSmartArchivingPolicies` | implemented | [#2233](https://github.com/weaveplatform/artifactweave/pull/2233) | [smart] |
| `GET /api/archive/v2/packages/policies/runs/downloadReport` | `downloadSmartArchivingPolicyRunReport` | implemented | [#2233](https://github.com/weaveplatform/artifactweave/pull/2233) | [reports] |
| `PUT /api/archive/v2/packages/policies/runs/forceStopAll` | `stopAllRunningSmartArchivingPolicies` | implemented | [#2233](https://github.com/weaveplatform/artifactweave/pull/2233) | [smart] |
| `GET /api/archive/v2/packages/policies/runs/summaryReports` | `viewSmartArchivingPolicyRunSummaryReport` | implemented | [#2233](https://github.com/weaveplatform/artifactweave/pull/2233) | [reports] |
| `PUT /api/archive/v2/packages/policies/runs/{runId}` | `stopRunningSmartArchivingPolicy` | implemented | [#2233](https://github.com/weaveplatform/artifactweave/pull/2233) | [smart] |
| `PUT /api/archive/v2/packages/policies/{policyKey}/run` | `runSmartArchivingPolicy` | implemented | [#2233](https://github.com/weaveplatform/artifactweave/pull/2233) | [smart], [keyed] |
| `POST /api/archive/v2/restore/packages` | `restoreArchivedPackages` | implemented | [#2231](https://github.com/weaveplatform/artifactweave/issues/2231) | [packages] |
| `POST /api/retention/searchPackages` | `searchPackageArchives` | implemented | [#2231](https://github.com/weaveplatform/artifactweave/issues/2231) | [packages] |

[namespace]: ../../internal/app/archive_namespace_test.go
[policies]: ../../test/server/retention/archive_policies_test.go
[preview]: ../../internal/app/archive_preview_test.go
[legacy]: ../../internal/app/archive_legacy_runs_test.go
[search]: ../../internal/app/archive_search_test.go
[restore]: ../../internal/app/archive_restore_test.go
[smart]: ../../test/server/retention/smart_archive_runs_test.go
[reports]: ../../internal/app/archive_smart_runs_test.go
[packages]: ../../internal/app/archive_smart_restore_test.go
[keyed]: ../../test/server/artifacts/keyed_operations_test.go

Evidence names in table order are `TestAccArchiveNamespaceOverStores`,
`TestAccArchivePolicyRoutes` and `TestAccArchivePolicySQLRoutes`,
`TestAccArchivePreviewOverStores`, `TestAccLegacyArchiveRunRoutes`,
`TestAccArchivedDiscoveryOverStores`, `TestAccLegacyArchiveRestoreRoutes`,
`TestAccSmartArchiveControlRoutes`, `TestAccSmartArchiveRunRoutes`,
`TestAccKeyedOperationsReplayOnce`, and
`TestAccSmartArchivePackageSearchAndRestore`. Report authorization has dedicated
scope coverage in [`TestAccSmartArchiveReportScopes`](../../test/server/retention/smart_archive_report_scope_test.go).
PR [#2234](https://github.com/weaveplatform/artifactweave/pull/2234) also fixes
the Smart summary's package-version counts. A Maven version with a JAR and
POM counts once in the summary and CSV.

### Profiles and error boundaries

- The namespace, legacy policies, legacy run history and controls, archived
  item AQL and legacy restore require platform administration. Smart policy
  and run controls use platform or project administration. For Smart
  collections that accept `projectKey`, omission selects the global scope
  and requires platform administration. The two Smart bulk controls act on
  global policies or runs and require platform administration. Report access
  follows the run's original scope and the caller's current authority.
- Policy keys are unique within a family. A duplicate create in the same
  family returns HTTP 409. The Smart update's partial classification covers
  scope and enablement constraints. Set enablement through its dedicated
  operation. Disabled or already active policy runs return HTTP 400. Legacy
  submit and stop return HTTP 202. Smart submit returns HTTP 200 with
  `triggerId`. A missing or out-of-scope Smart report returns HTTP 404
  to an authenticated scoped administrator. The CSV also returns 404 while a
  matching run is unfinished.
- Archived AQL's partial classification covers the supported `items.find`
  domain, item fields, properties and statistics. Transitive search, joins,
  relations and virtual repository modes return HTTP 400, as do invalid
  queries. The configured AQL timeout returns HTTP 408, and admission can
  return HTTP 429. Legacy archive and restore history accept `from` and `to`
  in epoch milliseconds. Malformed or reversed bounds return HTTP 400.
  The ledger records the expensive admission profile for archive preview,
  AQL, restore and Smart reports. The profile has a 2-minute default
  request deadline and 32 local and 16 per-principal permits. The namespace
  uses ordinary admission.
- Legacy restore accepts explicit file paths and expands a package request to
  at most 30,000 files. Folder requests and invalid or occupied destinations
  return HTTP 400. Cold storage unavailability at restore admission returns
  HTTP 503. Keyed legacy run, Smart run and legacy restore support replay
  after current authorization. Conflicting reuse of a live key can return
  HTTP 422. For configured limits and no-tier behavior, see the
  [operator guide](../operations/cold-storage.md).
- The shared Smart run summary covers archive runs and, by the
  `runSummaryId` a package restore answers, Smart package restores (P19a
  [#2231](https://github.com/weaveplatform/artifactweave/issues/2231)).
  Package search reads only archive metadata. Package restore expands each
  manifest to its whole version, at most 10,000 files in all. A larger
  selection is answered 200 and its run fails at once with nothing restored.
  An unknown, expired, out-of-scope or repeated manifest, or an occupied
  destination version, returns HTTP 400. The
  [compatibility record](../research/p16-jfrog-archive-compatibility.md#smart-package-search-and-restore)
  lists the sources and the points still marked [I].

## Exit evidence

| Exit criterion | Executable proof | Feature acceptance evidence |
| --- | --- | --- |
| Real archive, archived item AQL, byte-identical legacy restore and expiry | [`TestAccArchiveLifecycleOnMinIO`](../../internal/app/archive_minio_test.go) runs `legacy_lifecycle` and `smart_retry` on SQLite and PostgreSQL. It verifies the cold bucket independently, a hot ineligible control, exact restored bytes and properties, shared references through expiry, and a recoverable version transfer fault and retry with Smart summaries and CSV. Linux CI requires all four leaves and the separate S3 MinIO contract with zero skips in the explicit check. | [#2194](https://github.com/weaveplatform/artifactweave/issues/2194) · [#2234 Linux packages job](https://github.com/weaveplatform/artifactweave/actions/runs/47661869304/job/146121619459) |
| Pinned `artifactory_archive_policy` lifecycle | The [Terraform scenario](../../deploy/artifactweave/terraform/archive-policy/README.md) runs apply, policy readback, refreshed clean plan, destroy and absence checks with `jfrog/artifactory` 12.11.14. It emits `cover/terraform/archive-policy-provider-evidence.json`. | [#2193](https://github.com/weaveplatform/artifactweave/issues/2193) · [#2204 provider job](https://github.com/weaveplatform/artifactweave/actions/runs/47372323587/job/145179530283) |

The pre-merge MinIO job checked out `d4fed8bde6fc770e1ffc55032942f0f96addda79`.
The explicit check reported four lifecycle passes, the separate S3 contract
pass and zero skips. The container fixture pins MinIO by digest.
[MinIO fixture](../../pkg/containertest/emulators.go) · [MinIO job](https://github.com/weaveplatform/artifactweave/actions/runs/47661869304/job/146121619459).

The pre-merge Terraform artifact identifies its server as
`d50bbca86e5cf911cf3e25e441dca47903bc747d`. With Terraform 1.17.1 and
`jfrog/artifactory` 12.11.14 it recorded create 201, enablement 200,
matching API readback and state, refreshed plan exit 0, destroy 200,
read-after-destroy 404 and empty state.
[Terraform pre-merge evidence](https://github.com/weaveplatform/artifactweave/actions/runs/47372323587/artifacts/15861922883).

The provider job in the full hosted workflow repeated these results on
`04582babf83ecdca4be7525b6c20e8c6b81f9369`. The archive-policy evidence file
records the same Terraform and provider versions, status codes, readback,
clean plan and post-destroy checks.
[Exact-revision provider job](https://github.com/weaveplatform/artifactweave/actions/runs/47668745118/job/146143310762) · [Exact-revision Terraform artifact](https://github.com/weaveplatform/artifactweave/actions/runs/47668745118/artifacts/15995229517).

### Operator exercise on merged main

A command-line server built from the audited SHA with Go 1.27.3 on Darwin
arm64 ran on loopback with SQLite and separate filesystem hot and cold
stores. An admin token and curl exercised the namespace, unsaved and saved
preview, legacy trigger and history, and archived item AQL. The selected
file disappeared from the hot repository, the ineligible control stayed
readable, and inspection of the cold filesystem independently found the
original bytes. Legacy restore used the AQL response with
`addNamespace:false`, completed by the returned execution ID, and returned
byte-identical content with SHA-256
`5121497f68a3c56a08b785e0432d62bc96daae9a19af79dc89ef944c962d6e35`.
The occupied destination returned 400 and the two Smart package routes
returned 501. A Smart dry run selected one Maven version with two files,
reported one summary unit and one CSV row, and left the hot files readable.

After restart against the same database with `cold_blob` omitted, the
namespace was unchanged. Preview, archived metadata AQL and Smart dry-run
summary and CSV still returned 200. Real archive admissions returned 202
for legacy and 200 for Smart, then reported terminal failures with zero
selected work. Legacy restore returned 503 and `Retry-After: 1` without
adding a history row. The cold object, ineligible hot control and restored
warm copy stayed readable.
MinIO expiry and recoverable transfer faults use the feature lifecycle
fixture above.

### Full gate on merged main

The no-input hosted workflow passed with 21 successful jobs. Documentation
checks and affected-package coverage were the two expected skips for this
full run. The coverage job passed at 95.1% aggregate (131,562 of 138,375
statements) and met the 90% threshold in every scoped package.
[Full workflow](https://github.com/weaveplatform/artifactweave/actions/runs/47668745118) · [Quality gate](https://github.com/weaveplatform/artifactweave/actions/runs/47668745118/job/146160813330) · [Coverage](https://github.com/weaveplatform/artifactweave/actions/runs/47668745118/job/146160468892).

The Linux package job passed both MinIO lifecycle cases on SQLite and
PostgreSQL plus the separate S3-compatible storage test. It recorded 23
named passes and zero skips in the explicit MinIO check. The Windows SQLite
lane recorded ten passes and zero skips. The pinned Terraform provider
lifecycle ran on the same revision.
[Linux package job](https://github.com/weaveplatform/artifactweave/actions/runs/47668745118/job/146143310815) · [Windows SQLite job](https://github.com/weaveplatform/artifactweave/actions/runs/47668745118/job/146143310800) · [Terraform provider job](https://github.com/weaveplatform/artifactweave/actions/runs/47668745118/job/146143310762).

The literal local `make gate` passed on the same merged revision with Go
1.27.4 on Darwin arm64, `GOWORK=off` and a private Go build cache. It exited
zero after vet, blocking lint, unit and fuzz-seed tests, Go acceptance,
coverage, vulnerability scanning and cross-compilation for all six release
targets. Local coverage passed at 95.0% aggregate (131,435 of 138,336
statements) and met the 90% threshold in every scoped package.

## Follow-up ownership

| Scope | Owner and current behavior |
| --- | --- |
| Release bundle v1 delete with `archive=true` | P19a [#2146](https://github.com/weaveplatform/artifactweave/issues/2146) retired DV-213: both delete operations keep the version and its stored copy, mark it `archived`, and answer 204, or 404 when missing, as Distribution 1.x documented. An omitted flag or `archive=false` retains normal deletion. The 7.x effect is [I] on P19 [#216](https://github.com/weaveplatform/artifactweave/issues/216) · [Release bundle archive and ordinary-delete control](../../internal/app/release_bundles_test.go#L252) |
| JFrog Smart manifest handoff | P19 [#2230](https://github.com/weaveplatform/artifactweave/issues/2230) was folded into #2231: the 7.161.26 source, the docs and JFrog's published drafts settle the handoff, and the points they leave open are [I] on P19 [#216](https://github.com/weaveplatform/artifactweave/issues/216). |
| Public Smart package discovery and restore | P19a [#2231](https://github.com/weaveplatform/artifactweave/issues/2231) implements package search, package restore and restore-summary correlation, proved end to end by `TestAccSmartArchivePackageSearchAndRestore`. |
| External cold instance | [P37](plan.md#p37-advanced-replication-and-interoperability) owns separate-instance pairing, transfer and restore, including vendor interoperability. |
