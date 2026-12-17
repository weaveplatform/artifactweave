# P17 Workers qualification

This record audits P17 on merged main. The baseline was main
[`add5cd41a`](https://github.com/weaveplatform/artifactweave/commit/add5cd41af21751d622f568088d40248e60a801a), when the backlog and
its product baseline, [INDEX #2239](https://github.com/weaveplatform/artifactweave/issues/2239), were published on 2026-12-06 with
no Workers feature. P17 delivers the Workers API, the TypeScript runtime in `worker-host`
helpers, event, HTTP and scheduled execution, and a producer for every catalogue action
P17 owns ([decision 0026](../research/decisions/0026-workers-runtime.md)). The
[Workers guide](../operations/workers.md) covers operators and authors.

Every task and every P17 defect below merged before the qualifying commit. The
hosted full workflow and the literal `make gate` ran on that commit, which
[Merged-main gate](#merged-main-gate) records.

## Tasks

| Task | Issue | Merged PR | Merge commit | Executable evidence |
|---|---|---|---|---|
| API-01 | [#2245](https://github.com/weaveplatform/artifactweave/issues/2245) | [#2272](https://github.com/weaveplatform/artifactweave/pull/2272) | [`0de35c9c5`](https://github.com/weaveplatform/artifactweave/commit/0de35c9c50015137c5e211be24ba217076b58748) | `TestAccSpecParity` (`api/parity_test.go`) with the list-shape divergence, `TestAccAPIReliabilityLedger`; the v2 save and test through `jf worker deploy` and `test-run` in `workers.feature` |
| API-02 | [#2247](https://github.com/weaveplatform/artifactweave/issues/2247) | [#2277](https://github.com/weaveplatform/artifactweave/pull/2277) | [`044c98709`](https://github.com/weaveplatform/artifactweave/commit/044c98709427188145fdd076d1f8a1121056383a) | `TestUnitWorkersProbes`, `TestUnitWorkersActionNames`, `TestUnitWorkersActionMetadata`, `TestUnitWorkersScaffoldTsConfig`, `TestUnitWorkersOptions` (`internal/workers/adapters/http/workers_test.go`), `TestAccWorkersOverRuntime`; `jf worker list-event` and `init` in `workers.feature` |
| API-03 | [#2249](https://github.com/weaveplatform/artifactweave/issues/2249) | [#2279](https://github.com/weaveplatform/artifactweave/pull/2279) | [`2931e58c3`](https://github.com/weaveplatform/artifactweave/commit/2931e58c36ba297210219fe77c31e333b535d95f) | `TestUnitDefinitionsV1RoundTrip`, `TestUnitDefinitionsV2AndList`, `TestUnitDefinitionsProjects` (`internal/workers/adapters/http/definitions_test.go`), the store contract in `internal/workers/adapters/storetest`; `jf worker deploy`, `list`, `undeploy` and `add-secret` in `workers.feature` |
| RT-01 | [#2246](https://github.com/weaveplatform/artifactweave/issues/2246) | [#2271](https://github.com/weaveplatform/artifactweave/pull/2271) | [`153c6a0c7`](https://github.com/weaveplatform/artifactweave/commit/153c6a0c7d3ef69cf0ab970c3d7dcdc89fbdc208) | `TestUnitTranspileFeatureMatrix`, `TestUnitAuthoringGuideMatchesFeatureMatrix`, `TestUnitTranspileRefusesImports`, `TestUnitTranspileSourceLimit` (`internal/workers/adapters/sandbox/transpile_test.go`) |
| RT-02 | [#2248](https://github.com/weaveplatform/artifactweave/issues/2248) | [#2278](https://github.com/weaveplatform/artifactweave/pull/2278) | [`60c7c65da`](https://github.com/weaveplatform/artifactweave/commit/60c7c65daec861f03c29b2ea2f8f9595a7974a8a) | `TestUnitHostMemoryLimit`, `TestUnitHostHardMemoryExit`, `TestUnitHostCPULimit`, `TestUnitHostCallTimeout`, `TestUnitHostDeadline` (`internal/workers/adapters/sandbox/host`) |
| RT-03 | [#2250](https://github.com/weaveplatform/artifactweave/issues/2250) | [#2281](https://github.com/weaveplatform/artifactweave/pull/2281) | [`1c921cb58`](https://github.com/weaveplatform/artifactweave/commit/1c921cb58d55412f5f7b028d95f35a49eb7495a9) | `TestUnitPoolServerHeapUnaffected`, `TestUnitPoolKillsAfterBreach`, `TestUnitPoolReplacesExitedHelper`, `TestUnitPoolRecycle`, `TestUnitPoolConcurrencyAndQueueTimeout` (`internal/workers/adapters/sandbox/pool_test.go`); the sandbox-limit outline of `workers_exit.feature` |
| RT-04 | [#2251](https://github.com/weaveplatform/artifactweave/issues/2251) | [#2282](https://github.com/weaveplatform/artifactweave/pull/2282) | [`da75d9e32`](https://github.com/weaveplatform/artifactweave/commit/da75d9e3238c41c0a1ab895ea9b1200e1e9f50f5) | `TestAccWorkerContextPlatformHTTP`, `TestUnitAxiosRefusesLoopbackMetadataAndSelf`, `TestUnitAxiosAllowList`, `TestUnitSecretsStagedAndNeverLogged` (`internal/workers/core/runctx`); the outbound outline of `workers_exit.feature` |
| EXE-01 | [#2253](https://github.com/weaveplatform/artifactweave/issues/2253) | [#2284](https://github.com/weaveplatform/artifactweave/pull/2284) | [`0c2da6872`](https://github.com/weaveplatform/artifactweave/commit/0c2da6872baa4adeb101c597aaf7c211bd91e4f4) | `TestAccWorkersEngineOverStores`, `TestUnitEngineBackoff`, `TestUnitEngineSingleFlight`, `TestUnitEngineCallChain`, `TestUnitEngineRedactsSecrets` (`internal/workers/core/execute`); the back-off and concurrency outlines of `workers_exit.feature` |
| EXE-02 | [#2254](https://github.com/weaveplatform/artifactweave/issues/2254) | [#2289](https://github.com/weaveplatform/artifactweave/pull/2289) | [`7dd9cbdca`](https://github.com/weaveplatform/artifactweave/commit/7dd9cbdcac0a39f499dc5e95edd4491f349ba92f) | `TestAccWorkersExecutionOverStores`; `workers_execution.feature`; the counter outline of `workers.feature` |
| EXE-03 | [#2255](https://github.com/weaveplatform/artifactweave/issues/2255) | [#2291](https://github.com/weaveplatform/artifactweave/pull/2291) | [`44d132940`](https://github.com/weaveplatform/artifactweave/commit/44d1329400292ac8916e4b4ed2d1a726e03ddea7) | `TestAccWorkersScheduledOverStores`, `TestAccWorkersScheduledTwoInstances`, `TestUnitCronToQuartz`; the `edit-schedule` outline of `workers.feature` |
| HOOK-01 | [#2256](https://github.com/weaveplatform/artifactweave/issues/2256) | [#2293](https://github.com/weaveplatform/artifactweave/pull/2293) | [`6ec603f8d`](https://github.com/weaveplatform/artifactweave/commit/6ec603f8d6144768cb54baf615aa8a637c5c7b75) | `TestAccWorkersBeforeDownloadOverStores`; `workers_hooks.feature` |
| HOOK-02 | [#2257](https://github.com/weaveplatform/artifactweave/issues/2257) | [#2295](https://github.com/weaveplatform/artifactweave/pull/2295) | [`d39be19a2`](https://github.com/weaveplatform/artifactweave/commit/d39be19a29e988ba3ccd9f28015707d8056c0135) | `TestAccWorkersAfterCreateOverStores`; `workers_hooks.feature` |
| HOOK-03 | [#2258](https://github.com/weaveplatform/artifactweave/issues/2258) | [#2296](https://github.com/weaveplatform/artifactweave/pull/2296) | [`40b40e281`](https://github.com/weaveplatform/artifactweave/commit/40b40e2818dea2f549b5d1121e20541a4c0926c0) | `TestAccWorkersBeforeUploadOverStores`; `workers_upload_hooks.feature` |
| HOOK-04 | [#2259](https://github.com/weaveplatform/artifactweave/issues/2259) | [#2298](https://github.com/weaveplatform/artifactweave/pull/2298) | [`672e37fad`](https://github.com/weaveplatform/artifactweave/commit/672e37fada9bdb909d3b9db6aa76cf6303c3fdae) | `TestAccWorkersCopyMoveDeleteOverStores`; the workers outline of `copy_move.feature` |
| HOOK-05 | [#2260](https://github.com/weaveplatform/artifactweave/issues/2260) | [#2300](https://github.com/weaveplatform/artifactweave/pull/2300) | [`be9879c05`](https://github.com/weaveplatform/artifactweave/commit/be9879c057e3b60af9e3591fd674b507689f0086) | `TestAccWorkersPropertiesOverStores`; `workers_properties.feature` |
| HOOK-06 | [#2261](https://github.com/weaveplatform/artifactweave/issues/2261) | [#2302](https://github.com/weaveplatform/artifactweave/pull/2302) | [`679a17db6`](https://github.com/weaveplatform/artifactweave/commit/679a17db6657de7f3c98f9b96496be44cb8029b5) | `TestAccWorkersRepositoryOverStores`; the workers outline of `repositories.feature` |
| HOOK-07 | [#2262](https://github.com/weaveplatform/artifactweave/issues/2262) | [#2305](https://github.com/weaveplatform/artifactweave/pull/2305) | [`96d35a47f`](https://github.com/weaveplatform/artifactweave/commit/96d35a47f67e9ad774923310a733d2d5c7535f71) | `TestAccWorkersBuildInfoOverStores`; the workers outline of `builds.feature` |
| HOOK-08 | [#2263](https://github.com/weaveplatform/artifactweave/issues/2263) | [#2299](https://github.com/weaveplatform/artifactweave/pull/2299) | [`92e4727f2`](https://github.com/weaveplatform/artifactweave/commit/92e4727f27752bb3a23ab6674db835a5221742e0) | `TestAccWorkersTokenGateOverStores`; `workers_token_hooks.feature` |
| HOOK-09 | [#2264](https://github.com/weaveplatform/artifactweave/issues/2264) | [#2306](https://github.com/weaveplatform/artifactweave/pull/2306) | [`99f0cbde6`](https://github.com/weaveplatform/artifactweave/commit/99f0cbde6a4ba71e9f059595e96e6b32adbdbbfa) | `TestAccWorkersAfterDownloadOverStores`; `workers_download_hooks.feature` |
| HOOK-10 | [#2265](https://github.com/weaveplatform/artifactweave/issues/2265) | [#2313](https://github.com/weaveplatform/artifactweave/pull/2313) | [`3eb097afd`](https://github.com/weaveplatform/artifactweave/commit/3eb097afd6589e37cdfbc8e198b093d27b72a1ee) | `TestAccWorkersRemoteDownloadOverStores`; `workers_remote_hooks.feature` |
| HOOK-11 | [#2266](https://github.com/weaveplatform/artifactweave/issues/2266) | [#2315](https://github.com/weaveplatform/artifactweave/pull/2315) | [`7b0c99388`](https://github.com/weaveplatform/artifactweave/commit/7b0c99388eadab95ca40b0bf09db8dd052e7b69b) | The `TestAccRemoteAlt*` tests of `internal/artifacts/core/remote/hooks_alt_test.go`; `workers_remote_alt_path.feature` |
| HOOK-12 | [#2267](https://github.com/weaveplatform/artifactweave/issues/2267) | [#2314](https://github.com/weaveplatform/artifactweave/pull/2314) | [`0cd13c733`](https://github.com/weaveplatform/artifactweave/commit/0cd13c733d5b43f6c6927ec9cb1d755029f9a203) | `TestAccSinglePushWorkersSQLite`, `TestAccSinglePushWorkersPostgres` (`test/server/federation/push_workers_test.go`); `workers_replication_hooks.feature` |
| QUA-01 | [#2252](https://github.com/weaveplatform/artifactweave/issues/2252) | [#2280](https://github.com/weaveplatform/artifactweave/pull/2280) | [`e6e106b96`](https://github.com/weaveplatform/artifactweave/commit/e6e106b964892ebb897317951b82a554a666fa67) | The [workers Terraform reference](../../deploy/artifactweave/terraform/workers/README.md) through `test/terraform/run.sh` and `check-workers.py`, with `cover/terraform/workers-provider-evidence.json` |
| QUA-02 | [#2268](https://github.com/weaveplatform/artifactweave/issues/2268) | [#2322](https://github.com/weaveplatform/artifactweave/pull/2322) | [`bc42c4560`](https://github.com/weaveplatform/artifactweave/commit/bc42c456015765ef9bcf619761a9a19eab5d7624) | `workers_exit.feature`, the native outlines of `workers.feature`, `TestUnitEveryActionHasAProducer`, `TestAccWorkersUnmatchedDownloadLatency` |
| QUA-04 | [#2326](https://github.com/weaveplatform/artifactweave/issues/2326) | [#2327](https://github.com/weaveplatform/artifactweave/pull/2327) | [`1cac75747`](https://github.com/weaveplatform/artifactweave/commit/1cac757476996b7b0e13444cab030cae568412b7) | `workers_integrated.feature`: every produced action in one jf session, and a `STOP` on every deciding before-action |
| QUA-03 | [#2269](https://github.com/weaveplatform/artifactweave/issues/2269) | this record's PR | n/a | This record, the [Workers guide](../operations/workers.md) and the amended registers |

QUA-04 was not in the published backlog. QUA-02 proposed it, and the user decided on
2026-12-08 to prove the HOOK epic's two combined criteria in a separate ticket. Feature
files are under `test/acceptance/features`. Every acceptance feature above runs on SQLite
and PostgreSQL, and every `TestAcc…OverStores` test runs on both stores.

## Defects

Every defect and gap found during P17 is listed, whatever its area, with its fix on main
before the qualifying commit. Kinds: product (a server answer or effect changed), test (a
test's own fault), CI (tooling or the spec oracle) and docs. P17 needed no client
workaround.

| Ticket | Found during | Fix PR | Commit | Kind | What changed |
|---|---|---|---|---|---|
| [#2270](https://github.com/weaveplatform/artifactweave/issues/2270) | API-01 | [#2274](https://github.com/weaveplatform/artifactweave/pull/2274) | [`1d9eaba89`](https://github.com/weaveplatform/artifactweave/commit/1d9eaba89b1868f3a1fa643348677c9c30d285be) | CI | A fresh spec-oracle fetch had lost the `artifactory-system` family and reported 58 false regressions; parity was restored against JFrog's current documentation |
| [#2273](https://github.com/weaveplatform/artifactweave/issues/2273) | RT-01 CI | [#2276](https://github.com/weaveplatform/artifactweave/pull/2276) | [`8c5bc2b67`](https://github.com/weaveplatform/artifactweave/commit/8c5bc2b67a08a7fce80abfbea3c493d994f9fb34) | product | The shared work queue's `EnqueueNow` failed with not found when another worker completed the item first |
| [#2275](https://github.com/weaveplatform/artifactweave/issues/2275) | #2274 | [#2283](https://github.com/weaveplatform/artifactweave/pull/2283) | [`eca02ad5d`](https://github.com/weaveplatform/artifactweave/commit/eca02ad5db62f5efcb2c0bda0253a49fc4898e3e) | product (projects) | Repository sharing modes from Artifactory 7.174.0, which #2274 had recorded as parity gaps |
| [#2290](https://github.com/weaveplatform/artifactweave/issues/2290) | EXE-03 | [#2303](https://github.com/weaveplatform/artifactweave/pull/2303) | [`9e637ebbf`](https://github.com/weaveplatform/artifactweave/commit/9e637ebbf0e61def3a6cc97c7832fdfff52b00c7) | test | `TestUnitHostMemoryLimit` missed a breach under `-race` with parallel packages |
| [#2294](https://github.com/weaveplatform/artifactweave/issues/2294) | HOOK-01 | [#2321](https://github.com/weaveplatform/artifactweave/pull/2321) | [`591fa78ed`](https://github.com/weaveplatform/artifactweave/commit/591fa78edf1b6ba4043d215cd28599cabb9f4939) | test | `TestAccAPIRestrictionLookupBesideTheWriter` failed its 500 ms deadline on a loaded host |
| [#2297](https://github.com/weaveplatform/artifactweave/issues/2297) | HOOK-03 | [#2308](https://github.com/weaveplatform/artifactweave/pull/2308) | [`5cf4614ad`](https://github.com/weaveplatform/artifactweave/commit/5cf4614ad4a1cb123fa77feb5b0591628a4c846a) | product (retention) | Archive restore execution results record a failure reason per unit, which a refused `BEFORE_CREATE` worker needs |
| [#2301](https://github.com/weaveplatform/artifactweave/issues/2301) | HOOK-06 | [#2319](https://github.com/weaveplatform/artifactweave/pull/2319) | [`be24da3bb`](https://github.com/weaveplatform/artifactweave/commit/be24da3bb55aea9940e5489a72f87e51404eb1e7) | product | An enabled `BEFORE_REPO_CREATE` worker needs a repository filter, as in 7.x |
| [#2304](https://github.com/weaveplatform/artifactweave/issues/2304) | HOOK-06 | [#2320](https://github.com/weaveplatform/artifactweave/pull/2320) | [`c642355fa`](https://github.com/weaveplatform/artifactweave/commit/c642355fa2aa8c2033d97fdfc28ee2f711b25f03) | test | `TestAccWorkersPropertiesOverStores/postgres` ran no create gate once under load |
| [#2307](https://github.com/weaveplatform/artifactweave/issues/2307) | HOOK-07 | [#2323](https://github.com/weaveplatform/artifactweave/pull/2323) | [`83caa7375`](https://github.com/weaveplatform/artifactweave/commit/83caa737544c1d680da5d6846a6dadcc5f117493) | docs | DV-215 records the always-enforced `STOP` of every entitlement-gated before-action |
| [#2309](https://github.com/weaveplatform/artifactweave/issues/2309) | JFrog docs 2026-12-08 | [#2310](https://github.com/weaveplatform/artifactweave/pull/2310) | [`7e742aafe`](https://github.com/weaveplatform/artifactweave/commit/7e742aafe72f44ca51536c75d3ae7548367005f3) | product | The v1 worker tests accept JFrog's new `chainKey` |
| [#2312](https://github.com/weaveplatform/artifactweave/issues/2312) | #2310 | [#2317](https://github.com/weaveplatform/artifactweave/pull/2317) | [`39a141518`](https://github.com/weaveplatform/artifactweave/commit/39a1415187a6b51e6362fdddc5746e001412433e) | CI | The spec oracle fetches the JFrog Platform - Workers API family |
| [#2311](https://github.com/weaveplatform/artifactweave/issues/2311) | #2312 | [#2325](https://github.com/weaveplatform/artifactweave/pull/2325) | [`39d85966d`](https://github.com/weaveplatform/artifactweave/commit/39d85966df8090057523bb64152f344fe8b6b96e) | product | JFrog Chains: seven operations, shared properties and secrets, and the 409 on deleting a member |
| [#2318](https://github.com/weaveplatform/artifactweave/issues/2318) | #2312 | [#2324](https://github.com/weaveplatform/artifactweave/pull/2324) | [`d72f85ea0`](https://github.com/weaveplatform/artifactweave/commit/d72f85ea010c0045e60ec2c4d924b519e6de263f) | product | List Code Samples (`GET /worker/api/v1/code-samples`) |
| [#2326](https://github.com/weaveplatform/artifactweave/issues/2326) | QUA-02 | [#2327](https://github.com/weaveplatform/artifactweave/pull/2327) | [`1cac75747`](https://github.com/weaveplatform/artifactweave/commit/1cac757476996b7b0e13444cab030cae568412b7) | test | One integrated session proves every produced action and every `STOP` (recorded as QUA-04) |
| [#2328](https://github.com/weaveplatform/artifactweave/issues/2328) | QUA-04 | [#2330](https://github.com/weaveplatform/artifactweave/pull/2330) | [`d6ac7bbc2`](https://github.com/weaveplatform/artifactweave/commit/d6ac7bbc24fa30dd704b623d51da2fb48caabbc5) | test | `TestAccAccessFederationSyncSQLite` paused its target on a loaded runner, because the 2 s stale window expired before convergence |
| [#2331](https://github.com/weaveplatform/artifactweave/issues/2331) | QUA-03 | [#2333](https://github.com/weaveplatform/artifactweave/pull/2333) | [`291cae8bf`](https://github.com/weaveplatform/artifactweave/commit/291cae8bf2c68b86fe44a1f60ee1d1147e7ad4a1) | product | A project worker of a repository action ran for repositories outside its project. The fix limits it to its project's own and shared repositories, and a save naming a repository outside the project answers 400 (user decision 2026-12-09: fix before qualification) |
| none (found by the QUA-03 local gate) | QUA-03 | [#2334](https://github.com/weaveplatform/artifactweave/pull/2334) | [`286ced7a4`](https://github.com/weaveplatform/artifactweave/commit/286ced7a49d44bdab029d05c2f8b4f8dd4a205ba) | build | The Dockerfile built with Go 1.27.4 while 1.27.5 was the latest patch, so `TestUnitDockerfileGoNotBehindToolchain` failed the local gate run with 1.27.5 (user decision 2026-12-09: bump, then re-qualify) |

## Operations

The [API reliability ledger](../research/api-reliability/operations.json) holds 27
Workers operations, all `implemented`; none is `stub: 501`. The ledger derives each state
from the served handler (`TestAccAPIReliabilityLedger`), so a stub could not read
`implemented`. They are:

- EPIC-QUA's 19: the 15 that JFrog's Platform REST API family publishes and the four that
  only the pinned `jf worker` calls (API-01);
- eight more, from JFrog's Workers API family, which joined the documentation on
  2026-12-08: the seven Chains operations ([#2311](https://github.com/weaveplatform/artifactweave/issues/2311)) and List Code Samples
  ([#2318](https://github.com/weaveplatform/artifactweave/issues/2318)).

The spec oracle (`api/oracle-inventory.json`) lists 23 of them: 15 under
`administration-jfrog-platform-rest-apis` and 8 under
`administration-jfrog-platform-workers-api`. The four client-only operations are outside the
oracle. `TestAccSpecParity` passes with one Workers entry in `api/parity-baseline.json`, the
deliberate divergence of `GET /worker/api/v1/workers`: it answers `{"workers": [...]}`, which
the pinned client reads, and not the bare array JFrog's page shows (user decision
2026-12-06, [I] on #216).

| Method and path | Operation ID | Set | Ledger state | Owner | Evidence |
|---|---|---|---|---|---|
| `GET /worker/api/v1/actions` | `getWorkerActions` | 19, published | implemented | [#2277](https://github.com/weaveplatform/artifactweave/pull/2277) | [catalogue], [runtime] |
| `GET /worker/api/v1/chains` | `listChains` | Workers API family | implemented | [#2325](https://github.com/weaveplatform/artifactweave/pull/2325) | [chains] |
| `POST /worker/api/v1/chains` | `createChain` | Workers API family | implemented | [#2325](https://github.com/weaveplatform/artifactweave/pull/2325) | [chains] |
| `DELETE /worker/api/v1/chains/{chainKey}` | `deleteChain` | Workers API family | implemented | [#2325](https://github.com/weaveplatform/artifactweave/pull/2325) | [chains] |
| `GET /worker/api/v1/chains/{chainKey}` | `getChain` | Workers API family | implemented | [#2325](https://github.com/weaveplatform/artifactweave/pull/2325) | [chains] |
| `PUT /worker/api/v1/chains/{chainKey}` | `updateChain` | Workers API family | implemented | [#2325](https://github.com/weaveplatform/artifactweave/pull/2325) | [chains] |
| `POST /worker/api/v1/chains/{chainKey}/members` | `addChainMember` | Workers API family | implemented | [#2325](https://github.com/weaveplatform/artifactweave/pull/2325) | [chains] |
| `DELETE /worker/api/v1/chains/{chainKey}/members/{workerKey}` | `removeChainMember` | Workers API family | implemented | [#2325](https://github.com/weaveplatform/artifactweave/pull/2325) | [chains] |
| `GET /worker/api/v1/code-samples` | `listWorkerCodeSamples` | Workers API family | implemented | [#2324](https://github.com/weaveplatform/artifactweave/pull/2324) | [samples] |
| `POST /worker/api/v1/execute/{workerKey}` | `executeHttpTriggeredWorker` | 19, published | implemented | [#2289](https://github.com/weaveplatform/artifactweave/pull/2289) | [execution], [native] |
| `GET /worker/api/v1/execution_history` | `getWorkerExecutionHistory` | 19, published | implemented | [#2289](https://github.com/weaveplatform/artifactweave/pull/2289) | [execution], [native] |
| `GET /worker/api/v1/options` | `getWorkerOptions` | 19, jf only | implemented | [#2277](https://github.com/weaveplatform/artifactweave/pull/2277) | [catalogue], [runtime] |
| `POST /worker/api/v1/rerun/{workerKey}` | `rerunWorker` | 19, published | implemented | [#2289](https://github.com/weaveplatform/artifactweave/pull/2289) | [execution], [native] |
| `GET /worker/api/v1/scaffold/tsconfig` | `getWorkerScaffoldTsConfig` | 19, published | implemented | [#2277](https://github.com/weaveplatform/artifactweave/pull/2277) | [catalogue], [runtime] |
| `GET /worker/api/v1/system/liveness` | `checkWorkersLiveness` | 19, published | implemented | [#2277](https://github.com/weaveplatform/artifactweave/pull/2277) | [catalogue], [runtime] |
| `GET /worker/api/v1/system/readiness` | `checkWorkersReadiness` | 19, published | implemented | [#2277](https://github.com/weaveplatform/artifactweave/pull/2277) | [catalogue], [runtime] |
| `POST /worker/api/v1/test` | `executeWorkerTestGeneric` | 19, published | implemented | [#2289](https://github.com/weaveplatform/artifactweave/pull/2289) | [execution], [native] |
| `POST /worker/api/v1/test/{workerKey}` | `executeWorkerTest` | 19, published | implemented | [#2289](https://github.com/weaveplatform/artifactweave/pull/2289) | [execution], [native] |
| `GET /worker/api/v1/workers` | `getWorkers` | 19, published | implemented | [#2279](https://github.com/weaveplatform/artifactweave/pull/2279) | [definitions], [native] |
| `POST /worker/api/v1/workers` | `createWorker` | 19, published | implemented | [#2279](https://github.com/weaveplatform/artifactweave/pull/2279) | [definitions], [terraform] |
| `PUT /worker/api/v1/workers` | `updateWorker` | 19, published | implemented | [#2279](https://github.com/weaveplatform/artifactweave/pull/2279) | [definitions], [terraform] |
| `DELETE /worker/api/v1/workers/{workerKey}` | `deleteWorker` | 19, published | implemented | [#2279](https://github.com/weaveplatform/artifactweave/pull/2279) | [definitions], [terraform] |
| `GET /worker/api/v1/workers/{workerKey}` | `getWorker` | 19, published | implemented | [#2279](https://github.com/weaveplatform/artifactweave/pull/2279) | [definitions], [terraform] |
| `GET /worker/api/v2/actions` | `getWorkerActionsMetadata` | 19, published | implemented | [#2277](https://github.com/weaveplatform/artifactweave/pull/2277) | [catalogue], [runtime] |
| `POST /worker/api/v2/test/{workerKey}` | `executeWorkerTestV2` | 19, jf only | implemented | [#2289](https://github.com/weaveplatform/artifactweave/pull/2289) | [execution], [native] |
| `POST /worker/api/v2/workers` | `createWorkerV2` | 19, jf only | implemented | [#2279](https://github.com/weaveplatform/artifactweave/pull/2279) | [definitions], [native] |
| `PUT /worker/api/v2/workers` | `updateWorkerV2` | 19, jf only | implemented | [#2279](https://github.com/weaveplatform/artifactweave/pull/2279) | [definitions], [native] |

[catalogue]: ../../internal/workers/adapters/http/workers_test.go
[runtime]: ../../internal/app/workers_test.go
[definitions]: ../../internal/workers/adapters/http/definitions_test.go
[terraform]: ../../deploy/artifactweave/terraform/workers/README.md
[native]: ../../test/acceptance/features/workers.feature
[execution]: ../../internal/app/workers_execution_test.go
[samples]: ../../internal/app/workers_code_samples_test.go
[chains]: ../../internal/app/workers_chains_test.go

Evidence names: `TestUnitWorkers*` and `TestAccWorkersOverRuntime` for the catalogue,
`TestUnitDefinitions*` for definitions, the Terraform scenario of QUA-01 for the v1 save,
read and delete that the provider calls, the jf outlines of `workers.feature` for the v2
save, the list, the v2 test and execute, `TestAccWorkersExecutionOverStores` for execution
and history, `TestAccWorkersCodeSamples` and `TestAccWorkersChainsOverStores`.

## Exit criteria

| Plan exit criterion | Scenario or job | Evidence on the qualifying commit |
|---|---|---|
| A `BEFORE_DOWNLOAD` worker blocks a download | `workers_hooks.feature`: "a BEFORE_DOWNLOAD worker blocks a download on <backend>" (QUA-02's named scenario for HOOK-01), SQLite and PostgreSQL | [Native-clients job](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490502) |
| An `AFTER_CREATE` worker sets a property | `workers_hooks.feature`: "an AFTER_CREATE worker sets a property on <backend>" | [Native-clients job](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490502) |
| A looping worker is terminated by its timeout | `workers_exit.feature`: "each sandbox limit fails one execution and the next runs on <backend>" (a loop awaiting `context.wait` fails with `WORKER_EXECUTION_TIMEOUT` within 25 s) | [Native-clients job](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490502) |
| A worker allocating past 64 MiB fails with the memory-limit error, the server's heap is unaffected, and the next execution runs on a healthy helper | The same outline (memory past 64 MiB, and one 256 MiB native allocation, give `WORKER_MEMORY_LIMIT`; the server answers its ping; the next execution succeeds); `TestUnitPoolServerHeapUnaffected`, `TestUnitPoolKillsAfterBreach`, `TestUnitPoolReplacesExitedHelper` | [Native-clients job](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490502) and unit jobs ([ubuntu](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490423), [windows](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490274), [macos](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490220)) |
| `platform_workers_service` applies, plans clean and destroys | QUA-01's Terraform scenario (`deploy/artifactweave/terraform/workers`, `jfrog/platform` 2.2.11): two revisions, each with an empty plan and read-back, then destroy and three 404s | [Terraform job](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490385) |
| `jf worker` deploys, lists, test-runs, executes, reads history and undeploys | `workers.feature`: "jf worker deploys, lists and undeploys a worker", "jf worker counts state, tests, fails and reruns a worker", "jf worker add-secret stores a secret that never comes back", "jf worker edit-schedule runs a worker at the next minute"; `workers_execution.feature` | [Native-clients job](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490502) |
| Every catalogue action has a producer test or a named P27 owner, in the action matrix | `internal/workers/action_producers.json`, kept true by `TestUnitEveryActionHasAProducer`; [Actions](#actions) below | Unit jobs ([ubuntu](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490423), [windows](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490274), [macos](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148225490220)) |
| P17 is qualified on merged main. **M4** | This record | [Merged-main gate](#merged-main-gate) |

No scenario of these is skipped: each runs in the Linux native-clients job on both databases.

## Actions

The catalogue accepts 47 action names: the 43 it lists and four aliases (`AFTER_SAVE`,
`BEFORE_UPLOAD_REQUEST`, `BEFORE_REMOTE_INFO_REQUEST` and
`AFTER_WORKLOAD_STATE_CHANGE_REQUEST`). The [action matrix](../../internal/workers/action_producers.json)
names a producer test for 44 of them. P27 owns the two workload-state names, and P37 owns
`BEFORE_STATISTICS_REPLICATION`, with statistics replication.
`TestUnitEveryActionHasAProducer` checks that each named test is declared in its file and
that the file names the action. P20's capability inventory reads the matrix.
`workers_integrated.feature` (QUA-04) also fires all 44 together in one jf session.

| Action | Ticket or phase | Producer test |
|---|---|---|
| `AFTER_BUILD_INFO_SAVE` | HOOK-07 | `TestAccWorkersBuildInfoOverStores` (`internal/app/workers_build_test.go`) |
| `AFTER_COPY` | HOOK-04 | `TestAccWorkersCopyMoveDeleteOverStores` (`internal/app/workers_copy_move_delete_test.go`) |
| `AFTER_CREATE` | HOOK-02 | `TestAccWorkersAfterCreateOverStores` (`internal/app/workers_after_create_test.go`) |
| `AFTER_DELETE` | HOOK-04 | `TestAccWorkersCopyMoveDeleteOverStores` (`internal/app/workers_copy_move_delete_test.go`) |
| `AFTER_DOWNLOAD` | HOOK-09 | `TestAccWorkersAfterDownloadOverStores` (`internal/app/workers_after_download_test.go`) |
| `AFTER_DOWNLOAD_ERROR` | HOOK-09 | `TestAccWorkersAfterDownloadOverStores` (`internal/app/workers_after_download_test.go`) |
| `AFTER_MOVE` | HOOK-04 | `TestAccWorkersCopyMoveDeleteOverStores` (`internal/app/workers_copy_move_delete_test.go`) |
| `AFTER_PROPERTY_CREATE` | HOOK-05 | `TestAccWorkersPropertiesOverStores` (`internal/app/workers_properties_test.go`) |
| `AFTER_PROPERTY_DELETE` | HOOK-05 | `TestAccWorkersPropertiesOverStores` (`internal/app/workers_properties_test.go`) |
| `AFTER_REMOTE_DOWNLOAD` | HOOK-10 | `TestAccWorkersRemoteDownloadOverStores` (`internal/app/workers_remote_download_test.go`) |
| `AFTER_REPO_CREATE` | HOOK-06 | `TestAccWorkersRepositoryOverStores` (`internal/app/workers_repository_test.go`) |
| `AFTER_REPO_DELETE` | HOOK-06 | `TestAccWorkersRepositoryOverStores` (`internal/app/workers_repository_test.go`) |
| `AFTER_REPO_UPDATE` | HOOK-06 | `TestAccWorkersRepositoryOverStores` (`internal/app/workers_repository_test.go`) |
| `AFTER_SAVE` | HOOK-02 | `TestAccWorkersAfterCreateOverStores` (`internal/app/workers_after_create_test.go`) |
| `AFTER_WORKLOAD_STATE_CHANGE` | P27 | none until P27 |
| `AFTER_WORKLOAD_STATE_CHANGE_REQUEST` | P27 | none until P27 |
| `ALT_ALL_RESPONSES` | HOOK-11 | `TestAccRemoteAltAllResponsesStopOnAMiss` (`internal/artifacts/core/remote/hooks_alt_test.go`) |
| `ALT_REMOTE_CONTENT` | HOOK-11 | `TestAccRemoteAltContentSkipsHeadAndNotModified` (`internal/artifacts/core/remote/hooks_alt_test.go`) |
| `ALT_REMOTE_PATH` | HOOK-11 | `TestAccRemoteAltPathFetchesTheAlternativePath` (`internal/artifacts/core/remote/hooks_alt_test.go`) |
| `ALT_RESPONSE` | HOOK-11 | `TestAccRemoteAltResponseSeesSuccessOnly` (`internal/artifacts/core/remote/hooks_alt_test.go`) |
| `BEFORE_BUILD_INFO_SAVE` | HOOK-07 | `TestAccWorkersBuildInfoOverStores` (`internal/app/workers_build_test.go`) |
| `BEFORE_COPY` | HOOK-04 | `TestAccWorkersCopyMoveDeleteOverStores` (`internal/app/workers_copy_move_delete_test.go`) |
| `BEFORE_CREATE` | HOOK-03 | `TestAccWorkersBeforeUploadOverStores` (`internal/app/workers_before_upload_test.go`) |
| `BEFORE_CREATE_TOKEN` | HOOK-08 | `TestAccWorkersTokenGateOverStores` (`internal/app/workers_token_gate_test.go`) |
| `BEFORE_DELETE` | HOOK-04 | `TestAccWorkersCopyMoveDeleteOverStores` (`internal/app/workers_copy_move_delete_test.go`) |
| `BEFORE_DELETE_REPLICATION` | HOOK-12 | `TestAccSinglePushWorkersPostgres` (`test/server/federation/push_workers_test.go`) |
| `BEFORE_DIRECTORY_REPLICATION` | HOOK-12 | `TestUnitPushWorkersDirectoryStopSkipsOnlyTheFolder` (`internal/federation/core/replication/push_workers_test.go`) |
| `BEFORE_DOWNLOAD` | HOOK-01 | `TestAccWorkersBeforeDownloadOverStores` (`internal/app/workers_before_download_test.go`) |
| `BEFORE_DOWNLOAD_REQUEST` | HOOK-01 | `TestUnitDownloadRequestGate` (`internal/artifacts/adapters/http/itemkit/download_gate_test.go`) |
| `BEFORE_FILE_REPLICATION` | HOOK-12 | `TestAccSinglePushWorkersPostgres` (`test/server/federation/push_workers_test.go`) |
| `BEFORE_MOVE` | HOOK-04 | `TestAccWorkersCopyMoveDeleteOverStores` (`internal/app/workers_copy_move_delete_test.go`) |
| `BEFORE_PROPERTY_CREATE` | HOOK-05 | `TestAccWorkersPropertiesOverStores` (`internal/app/workers_properties_test.go`) |
| `BEFORE_PROPERTY_DELETE` | HOOK-05 | `TestAccWorkersPropertiesOverStores` (`internal/app/workers_properties_test.go`) |
| `BEFORE_PROPERTY_REPLICATION` | HOOK-12 | `TestAccSinglePushWorkersPostgres` (`test/server/federation/push_workers_test.go`) |
| `BEFORE_REMOTE_DOWNLOAD` | HOOK-10 | `TestAccWorkersRemoteDownloadOverStores` (`internal/app/workers_remote_download_test.go`) |
| `BEFORE_REMOTE_INFO` | HOOK-10 | `TestAccRemoteHooksRunAroundTheExchanges` (`internal/artifacts/core/remote/hooks_test.go`) |
| `BEFORE_REMOTE_INFO_REQUEST` | HOOK-10 | `TestAccWorkersRemoteDownloadOverStores` (`internal/app/workers_remote_download_test.go`) |
| `BEFORE_REPO_CREATE` | HOOK-06 | `TestAccWorkersRepositoryOverStores` (`internal/app/workers_repository_test.go`) |
| `BEFORE_REPO_DELETE` | HOOK-06 | `TestAccWorkersRepositoryOverStores` (`internal/app/workers_repository_test.go`) |
| `BEFORE_REPO_UPDATE` | HOOK-06 | `TestAccWorkersRepositoryOverStores` (`internal/app/workers_repository_test.go`) |
| `BEFORE_REVOKE_TOKEN` | HOOK-08 | `TestAccWorkersTokenGateOverStores` (`internal/app/workers_token_gate_test.go`) |
| `BEFORE_STATISTICS_REPLICATION` | P37 | none until P37 |
| `BEFORE_TOKEN_EXPIRY` | HOOK-08 | `TestAccWorkersTokenGateOverStores` (`internal/app/workers_token_gate_test.go`) |
| `BEFORE_UPLOAD` | HOOK-03 | `TestAccWorkersBeforeUploadOverStores` (`internal/app/workers_before_upload_test.go`) |
| `BEFORE_UPLOAD_REQUEST` | HOOK-03 | `TestAccWorkersBeforeUploadOverStores` (`internal/app/workers_before_upload_test.go`) |
| `GENERIC_EVENT` | EXE-02 | `TestAccWorkersExecutionOverStores` (`internal/app/workers_execution_test.go`) |
| `SCHEDULED_EVENT` | EXE-03 | `TestAccWorkersScheduledOverStores` (`internal/app/workers_schedule_test.go`) |

## Epic acceptance

| Epic | Criterion | Evidence |
|---|---|---|
| [API #2240](https://github.com/weaveplatform/artifactweave/issues/2240) | One worker round-trips through jf and Terraform, and secret values never appear | `workers.feature` (deploy 201 and 204, list, undeploy 204, `add-secret`), QUA-01's Terraform scenario (v1 refresh, empty plan, v1 update) |
| API | Compile, import and size refusals on v1 and v2, nothing stored | `TestUnitCreateValidation`, `TestUnitSaveIsOneTransaction`, `TestUnitTranspileRefusesImports`, `TestUnitTranspileSourceLimit` |
| API | Filter refusals by action | `TestUnitCreateValidation`, `TestUnitDefinitionsRepositoryCreateFilter` |
| API | Project administrators: own project only; non-administrators 403; probes without credentials | `TestUnitProjectAdministrators`, `TestUnitDefinitionsProjects`, `TestUnitWorkersProbes` |
| API | Operations implemented, parity with the one list-shape divergence | [Operations](#operations): 27 `implemented`; `TestAccSpecParity` |
| [RT #2241](https://github.com/weaveplatform/artifactweave/issues/2241) | The seven-failure sequence on one pool, the server answering throughout | `workers_exit.feature` (sandbox limits), `TestUnitPoolServerHeapUnaffected` |
| RT | `platformHttp` as the creator, refused after a permission is lost | `TestAccWorkerContextPlatformHTTP` |
| RT | `axios` refusals and an allow-listed host reached | `workers_exit.feature` (outbound), `TestUnitAxiosRefusesLoopbackMetadataAndSelf`, `TestUnitAxiosAllowList` |
| RT | Cross-compiled with `CGO_ENABLED=0`; sandbox tests on Linux, macOS and Windows | `make build` in the local gate, the hosted unit jobs on the three systems ([Merged-main gate](#merged-main-gate)) |
| [EXE #2242](https://github.com/weaveplatform/artifactweave/issues/2242) | State counted by execute, a test run that changes nothing, a failure, a rerun by `traceId` | The counter outline of `workers.feature` |
| EXE | Concurrent triggers run one at a time | `workers_exit.feature` (concurrency), `TestUnitEngineSingleFlight` |
| EXE | Ten failures block; queue timeouts and test runs do not count | `workers_exit.feature` (back-off), `TestAccWorkersEngineOverStores` |
| EXE | One run per cron tick across a restart and across two instances | `TestAccWorkersScheduledOverStores`, `TestAccWorkersScheduledTwoInstances`, the `edit-schedule` outline |
| EXE | History filters and project scope | `TestAccWorkersExecutionOverStores` |
| [HOOK #2243](https://github.com/weaveplatform/artifactweave/issues/2243) | One instance with a worker for every produced action; one jf session fires each once; decoys fire zero times | `workers_integrated.feature`, first outline (QUA-04) |
| HOOK | A `STOP` on every before-action refuses with 409 (403 for the token actions); nothing written, no event, no after-action | `workers_integrated.feature`, second outline (QUA-04) |
| HOOK | A kill between commit and after-action runs it exactly once after restart, on SQLite and PostgreSQL | `workers_exit.feature`: "an after-action survives a kill between its commit and its run on <backend>" (the only helper is held so the kill lands in the window every time); also `TestAccWorkersAfterCreateOverStores` (stop and restart after a commit) |
| HOOK | No-match latency unchanged within noise against Workers disabled | `TestAccWorkersUnmatchedDownloadLatency`: alternating rounds with the download workers enabled but filtered elsewhere and disabled; the medians may differ by no more than the wider IQR plus a tenth of the baseline median. QUA-02 measured 534-543 µs against 532-538 µs over five runs |
| HOOK | The matrix: a producer test for each of the 44 produced names, P27 for the two workload-state names, P37 for `BEFORE_STATISTICS_REPLICATION` | [Actions](#actions); `TestUnitEveryActionHasAProducer` |
| [QUA #2244](https://github.com/weaveplatform/artifactweave/issues/2244) | Each plan exit criterion maps to a passing named scenario or job on the qualifying commit, none skipped | [Exit criteria](#exit-criteria) |
| QUA | The operations read `implemented`; none is `stub: 501` | [Operations](#operations) |
| QUA | The hosted full workflow and a literal `make gate` pass on the same commit at the 95% and 90% floors | [Merged-main gate](#merged-main-gate) |
| QUA | Every [I] answer is on #216; 0026, the deviations, the roadmap and research 12 describe what P17 implemented | [Inferred answers](#inferred-answers); [0026](../research/decisions/0026-workers-runtime.md), [DV-006 and DV-010](deviations.md#security), [roadmap](capability-roadmap.md), [research 12](../research/12-open-questions.md) |

Epic closure is the maintainer's, after reviewing this record.

## Merged-main gate

The qualifying commit is main
[`286ced7a4`](https://github.com/weaveplatform/artifactweave/commit/286ced7a49d44bdab029d05c2f8b4f8dd4a205ba)
(after #2334).

The hosted full workflow passed on it with no inputs: [run 48281292907](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907), attempt 1,
[Quality gate](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148263037659), [Coverage](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907/job/148262107379) at 95.1% (137,809 of
144,952 statements) with every scoped package at or above 90%. No job was rerun. Its
setup-go installed Go 1.27.4, because the action's manifest had not yet picked up 1.27.5;
the image the workflow builds uses 1.27.5.

The literal local `make gate` passed on the same commit on 2026-12-09 with Go 1.27.5 (the
latest patch), `GOWORK=off` and a private build cache, 30 GiB free at the start, in 2,042 s:
95.0% (137,683 of 144,909 statements) with every scoped package at or above 90%. The
hosted and local statement counts differ because the hosted figure merges the unit runs
of three operating systems.

### Earlier attempts

Earlier runs are diagnostic history, not qualification.

On main [`291cae8bf`](https://github.com/weaveplatform/artifactweave/commit/291cae8bf2c68b86fe44a1f60ee1d1147e7ad4a1)
(after #2333), the hosted full workflow passed: [run 48224126945](https://github.com/weaveplatform/artifactweave/actions/runs/48224126945), attempt 1,
[Quality gate](https://github.com/weaveplatform/artifactweave/actions/runs/48224126945/job/148054276004), [Coverage](https://github.com/weaveplatform/artifactweave/actions/runs/48224126945/job/148053794305) at 95.1%
(137,811 of 144,952 statements) with every scoped package at or above 90%. Its setup-go
installed Go 1.27.4, because the action's manifest had not yet picked up 1.27.5. The
literal local `make gate` on the same commit, run with Go 1.27.5 (the latest patch),
failed after 1,075 s in `make test` on one test, `TestUnitDockerfileGoNotBehindToolchain`:
the Dockerfile still built with `golang:1.27.4-bookworm`. Every other package passed.
The guard did its job. The user decided on 2026-12-09 to move the image to Go 1.27.5
([#2334](https://github.com/weaveplatform/artifactweave/pull/2334)) and re-qualify on the
resulting main head rather than run the local gate on the older patch.

On the qualifying commit, two earlier local runs failed on package timeouts and are not
qualification. The first ran for 3,421 s and stopped in `make accept-go`: two packages
(`test/server/artifacts/maven`, `test/server/retention`) reached the 15-minute package
timeout with tests still progressing, and one federation test's child process exited. The
second ran for 1,214 s and stopped in `make test` on the same timeout in two packages.
Both ran while other work loaded the machine (load average above 30). The passing run
started with no other work of this project running. No test, timeout or retry was changed
between the runs.

## Inferred answers

Every P17 answer inferred rather than taken from JFrog's documentation or a pinned client
is on [#216](https://github.com/weaveplatform/artifactweave/issues/216) for P19's live
comparison. The tasks logged them as they settled them, and QUA-03 checked the list this
ticket names against the issue:

| Answer | On #216 |
|---|---|
| The `{"workers": [...]}` list shape | [list shape](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7466262569) |
| The v2 workers and test endpoints and `v1/options` | [v2 save and test bodies](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7466263011), [options document](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7466263386) |
| The four alias action names | [action aliases](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7469404856) |
| The stop and warn status names per family, and the warning header | [stop and warn status names](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7480444432), [the warning header](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7494506403) |
| The failure `executionStatus` | [the failed executionStatus](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7486880351) |
| Rerun's `historyEntryId` as the `traceId` | [rerun history entry](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7466263822), [traceId as the rerun key](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7480445785) |
| The error body | [400 "CODE: message" in the Access envelope](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7486873607), [readiness answer](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7469406497) |
| `context.secrets` and `context.properties` | [secrets and properties on context](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7474840976) |
| `AFTER_CREATE` on a remote cache fill | [a remote cache fill runs AFTER_CREATE](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7495487212) |
| `AFTER_DOWNLOAD_ERROR`'s triggers | [which failures run AFTER_DOWNLOAD_ERROR](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7510094298) |
| The `BEFORE_TOKEN_EXPIRY` trigger | [when BEFORE_TOKEN_EXPIRY runs](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7502517369) |
| The `ALT_*` semantics | seven HOOK-11 entries, from [ALT_REMOTE_PATH within the same remote](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7516882804) to [no replacement content](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7516886643) |
| Replication `STOP` effects | [a replication STOP skips the item](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7516641753) |
| History retention | [retention, trimming and truncation](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7536389503) (added by QUA-03), [log cap](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7470723509) |
| Chains and List Code Samples | seven #2311 entries from [keyed Chain operations](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7530010049); [List Code Samples](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7526892341); [the superseded no-chains entry](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7536390123) (added by QUA-03) |

The other entries the tasks added, about 150 in all, are on the same issue under
"P17 Workers", "Workers:" and "[I] <task>" headings.

## Receiving phases

| Phase | What it receives from P17 |
|---|---|
| [P18](plan.md#p18-hardening-and-release) | [#2354](https://github.com/weaveplatform/artifactweave/issues/2354) delivered metrics per worker, including before-action execution time ([0016](../research/decisions/0016-observability-and-health.md)). P18 still owns the Workers threat model (sandbox, outbound allow-list, `platformToken`) and the review that moves [0026](../research/decisions/0026-workers-runtime.md) from Proposed |
| P19 ([#216](https://github.com/weaveplatform/artifactweave/issues/216)) | The live comparison of every [I] answer above against the latest Artifactory 7.x |
| P20 | The action mapping: `internal/workers/action_producers.json` in its capability inventory |
| P27 | The producer of `AFTER_WORKLOAD_STATE_CHANGE` and its alias `AFTER_WORKLOAD_STATE_CHANGE_REQUEST`, from a runtime-workload event source |
| P37 | `BEFORE_STATISTICS_REPLICATION`, with statistics replication |
| P40 | Workers as the replacement for user plugins, and migration of plugin estates |
