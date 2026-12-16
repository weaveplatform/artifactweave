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
| ADR-05 | [#2375](https://github.com/weaveplatform/artifactweave/issues/2375) | [#2488](https://github.com/weaveplatform/artifactweave/pull/2488) | [`2746530bd`](https://github.com/weaveplatform/artifactweave/commit/2746530bdafdf90307a338181d0e14a4bed9dd46) | `docs/research/decisions/0043-api-reliability.md` |
| ADR-06 | [#2376](https://github.com/weaveplatform/artifactweave/issues/2376) | [#2489](https://github.com/weaveplatform/artifactweave/pull/2489) | [`b9371b27e`](https://github.com/weaveplatform/artifactweave/commit/b9371b27e6261f3c249e9d35ffd30e5105423065) | `docs/research/decisions/0026-workers-runtime.md` |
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
| REL-04 | [#2377](https://github.com/weaveplatform/artifactweave/issues/2377) | [#2486](https://github.com/weaveplatform/artifactweave/pull/2486) | [`3b5364ae0`](https://github.com/weaveplatform/artifactweave/commit/3b5364ae037c06ec9539dee0fd7c8bb291ac1758) | `docs/operations/monitoring.md` |
| RUN-01 | [#2362](https://github.com/weaveplatform/artifactweave/issues/2362) | [#2421](https://github.com/weaveplatform/artifactweave/pull/2421) | [`851b2e715`](https://github.com/weaveplatform/artifactweave/commit/851b2e715fa8096a9f0fad5a7a32a62e4b1be064) | `TestUnitServerConfig` |
| RUN-02 | [#2363](https://github.com/weaveplatform/artifactweave/issues/2363) | [#2480](https://github.com/weaveplatform/artifactweave/pull/2480) | [`15da5c2dd`](https://github.com/weaveplatform/artifactweave/commit/15da5c2dd4e0c29a020ea175e72ab9b93f4c6d88) | `TestAccEveryBodyRouteIsBounded` |
| RUN-03 | [#2364](https://github.com/weaveplatform/artifactweave/issues/2364) | [#2480](https://github.com/weaveplatform/artifactweave/pull/2480) | [`15da5c2dd`](https://github.com/weaveplatform/artifactweave/commit/15da5c2dd4e0c29a020ea175e72ab9b93f4c6d88) | `TestAccRunStaysReadyToServeDuringTheDelay` |
| RUN-04 | [#2373](https://github.com/weaveplatform/artifactweave/issues/2373) | [#2485](https://github.com/weaveplatform/artifactweave/pull/2485) | [`09afce94`](https://github.com/weaveplatform/artifactweave/commit/09afce94dc2e19a9748a789e1a023ae820e58a6c) | `TestAccOverloadAnswersWhilePermitsAreHeld` |
| RUN-05 | [#2365](https://github.com/weaveplatform/artifactweave/issues/2365) | [#2483](https://github.com/weaveplatform/artifactweave/pull/2483) | [`6bd9ad4c3`](https://github.com/weaveplatform/artifactweave/commit/6bd9ad4c39ce97c628e08a86b2228fcd4a2723d1) | `TestAccStalledBodyIsEnded` |
| SEC-01 | [#2366](https://github.com/weaveplatform/artifactweave/issues/2366) | [#2401](https://github.com/weaveplatform/artifactweave/pull/2401) | [`79a92d2c3`](https://github.com/weaveplatform/artifactweave/commit/79a92d2c3c411aa80e1ac364e35ef0bac9b8631e) | `FuzzAQLParse` |
| SEC-02 | [#2367](https://github.com/weaveplatform/artifactweave/issues/2367) | [#2464](https://github.com/weaveplatform/artifactweave/pull/2464) | [`83db95b0b`](https://github.com/weaveplatform/artifactweave/commit/83db95b0b8380785a8a727025485ca912a978c25) | `FuzzReadFrame` |
| SEC-03 | [#2368](https://github.com/weaveplatform/artifactweave/issues/2368) | [#2402](https://github.com/weaveplatform/artifactweave/pull/2402) | [`40b8962be`](https://github.com/weaveplatform/artifactweave/commit/40b8962be1b0e2fa136c7d8f146716eeb080bf94) | `docs/security/threat-model.md` |
| SEC-04 | [#2369](https://github.com/weaveplatform/artifactweave/issues/2369) | [#2413](https://github.com/weaveplatform/artifactweave/pull/2413) | [`055ab5040`](https://github.com/weaveplatform/artifactweave/commit/055ab5040de9aba4f573d2a67107f479dba5230a) | `docs/security/threat-model.md` |
| SEC-05 | [#2374](https://github.com/weaveplatform/artifactweave/issues/2374) | [#2487](https://github.com/weaveplatform/artifactweave/pull/2487) | [`76ae791d1`](https://github.com/weaveplatform/artifactweave/commit/76ae791d1b6e3550877bf6ba1899f499bdccdc09) | `docs/security/threat-model.md` |
| SEC-06 | [#2370](https://github.com/weaveplatform/artifactweave/issues/2370) | [#2465](https://github.com/weaveplatform/artifactweave/pull/2465) | [`3276cf2db`](https://github.com/weaveplatform/artifactweave/commit/3276cf2db4795d72390686356b5365365b5ce833) | `TestAccRevocationConfigured` |

## Defects

See the [fuzz campaign results](../security/fuzz-campaigns.md). Reconcile the defect
list against the qualifying commit before signoff.

| Issue | Follow-up | PR | Merge commit | Kind |
|---|---|---|---|---|
| [#2386](https://github.com/weaveplatform/artifactweave/issues/2386) | Federation rejects batches beyond the configured event-time allowance and reports recovery | [#2475](https://github.com/weaveplatform/artifactweave/pull/2475) | [`91361c129`](https://github.com/weaveplatform/artifactweave/commit/91361c129ecb0df35c5b88852592e5992dd608cb) | Product |
| [#2387](https://github.com/weaveplatform/artifactweave/issues/2387) | Peer pairing and outbound connections require verified HTTPS | [#2438](https://github.com/weaveplatform/artifactweave/pull/2438) | [`feb29d101`](https://github.com/weaveplatform/artifactweave/commit/feb29d10146a6d837c38e49254dc6df317c3b8be) | Product |
| [#2388](https://github.com/weaveplatform/artifactweave/issues/2388) | Server tests prove snapshot cursors are scoped to their stream | [#2403](https://github.com/weaveplatform/artifactweave/pull/2403) | [`957ff33c5`](https://github.com/weaveplatform/artifactweave/commit/957ff33c50e7724f055de33d7280f9c23b02ac7d) | Test |
| [#2391](https://github.com/weaveplatform/artifactweave/issues/2391) | Prove peer ingress refuses before reading the request body | [#2404](https://github.com/weaveplatform/artifactweave/pull/2404) | [`0f6f85aee`](https://github.com/weaveplatform/artifactweave/commit/0f6f85aee67549cd893a157264caccf3fe2479b8) | Test |
| [#2392](https://github.com/weaveplatform/artifactweave/issues/2392) | Refuse a second server process on the same SQLite database | [#2437](https://github.com/weaveplatform/artifactweave/pull/2437) | [`051f85425`](https://github.com/weaveplatform/artifactweave/commit/051f85425bd03f5876fd7aad0824c06c2814ec67) | Product |
| [#2393](https://github.com/weaveplatform/artifactweave/issues/2393) | Validate populated domain converter outputs against bundled OpenAPI schemas | [#2480](https://github.com/weaveplatform/artifactweave/pull/2480) | [`15da5c2dd`](https://github.com/weaveplatform/artifactweave/commit/15da5c2dd4e0c29a020ea175e72ab9b93f4c6d88) | Test |
| [#2408](https://github.com/weaveplatform/artifactweave/issues/2408) | Enforce filesystem and network confinement for Workers helpers | [#2420](https://github.com/weaveplatform/artifactweave/pull/2420) | Open | Product |
| [#2409](https://github.com/weaveplatform/artifactweave/issues/2409) | Validate Workers helper message association and ordering | [#2419](https://github.com/weaveplatform/artifactweave/pull/2419) | [`014b8ca2e`](https://github.com/weaveplatform/artifactweave/commit/014b8ca2ecd1e71877b8269c8fd8a87a4c8f688f) | Product |
| [#2410](https://github.com/weaveplatform/artifactweave/issues/2410) | Bound Workers history and redact accessible secrets | [#2425](https://github.com/weaveplatform/artifactweave/pull/2425) | [`7e9b66017`](https://github.com/weaveplatform/artifactweave/commit/7e9b660177c644c0ab2e56caff2b1f1b1728b766) | Product |
| [#2411](https://github.com/weaveplatform/artifactweave/issues/2411) | Enforce Workers authority when executable code changes | [#2427](https://github.com/weaveplatform/artifactweave/pull/2427) | [`ea13bac4f`](https://github.com/weaveplatform/artifactweave/commit/ea13bac4f81823b710d0bd2baa6d30731f976976) | Product |
| [#2412](https://github.com/weaveplatform/artifactweave/issues/2412) | Bound outstanding Workers context calls per execution | [#2426](https://github.com/weaveplatform/artifactweave/pull/2426) | [`2160558e8`](https://github.com/weaveplatform/artifactweave/commit/2160558e87a49bc5999fd0dab99b3755cbb569c6) | Product |
| [#2415](https://github.com/weaveplatform/artifactweave/issues/2415) | Scope the combined Terraform audit to the native client command | [#2418](https://github.com/weaveplatform/artifactweave/pull/2418) | [`6958975ca`](https://github.com/weaveplatform/artifactweave/commit/6958975caa6718b2ad2fa10a78efc6a78a484269) | CI |
| [#2422](https://github.com/weaveplatform/artifactweave/issues/2422) | Document the virtual Storage API statistics response | [#2430](https://github.com/weaveplatform/artifactweave/pull/2430) | [`1a73458cb`](https://github.com/weaveplatform/artifactweave/commit/1a73458cb8043c560008be4d8cb5b81a43744698) | Product |
| [#2432](https://github.com/weaveplatform/artifactweave/issues/2432) | Restore JFrog parity for LDAP and release bundle writes | [#2433](https://github.com/weaveplatform/artifactweave/pull/2433) | [`122b665ab`](https://github.com/weaveplatform/artifactweave/commit/122b665ab3418d719661c3407ab5bbf5f0d46768) | Product |
| [#2434](https://github.com/weaveplatform/artifactweave/issues/2434) | Isolate native acceptance from the Terraform snapshot deadline | [#2436](https://github.com/weaveplatform/artifactweave/pull/2436) | [`23f51303e`](https://github.com/weaveplatform/artifactweave/commit/23f51303e17ae4e63ecb40c80b9388eb83f4a3f2) | CI |
| [#2435](https://github.com/weaveplatform/artifactweave/issues/2435) | Document existing Access permission fields in the bundled schema | [#2439](https://github.com/weaveplatform/artifactweave/pull/2439) | [`6ec1e0618`](https://github.com/weaveplatform/artifactweave/commit/6ec1e06187e02824e203515362eafae367bd5b2a) | Product |
| [#2440](https://github.com/weaveplatform/artifactweave/issues/2440) | Require the patched Go toolchain in the quality gate | [#2441](https://github.com/weaveplatform/artifactweave/pull/2441) | [`e6f884da6`](https://github.com/weaveplatform/artifactweave/commit/e6f884da67a0145baad3d3947f95d3fb9ff04448) | CI |
| [#2442](https://github.com/weaveplatform/artifactweave/issues/2442) | Observe completed Workers history in crash recovery acceptance | [#2443](https://github.com/weaveplatform/artifactweave/pull/2443) | [`263380ad9`](https://github.com/weaveplatform/artifactweave/commit/263380ad9ac4d6727ee89513b264c8fc27c4ea76) | Test |
| [#2444](https://github.com/weaveplatform/artifactweave/issues/2444) | Synchronize the Worker recovery reply observation | [#2445](https://github.com/weaveplatform/artifactweave/pull/2445) | [`57a931c1e`](https://github.com/weaveplatform/artifactweave/commit/57a931c1ed8c80c2e9712d6fd77ce3173df0139d) | Test |
| [#2446](https://github.com/weaveplatform/artifactweave/issues/2446) | Drain in-flight peer probes before partition assertions | [#2447](https://github.com/weaveplatform/artifactweave/pull/2447) | [`9743acf0a`](https://github.com/weaveplatform/artifactweave/commit/9743acf0a8146bc268c873e9a8e4dc927f5de550) | Test |
| [#2448](https://github.com/weaveplatform/artifactweave/issues/2448) | Support multiple OIDC identity-mapping group patterns | [#2449](https://github.com/weaveplatform/artifactweave/pull/2449) | [`709abe697`](https://github.com/weaveplatform/artifactweave/commit/709abe6975d81b6d9de7f319e181ecc288127cb2) | Product |
| [#2451](https://github.com/weaveplatform/artifactweave/issues/2451) | Verify original and rewritten public Terraform module archives | [#2452](https://github.com/weaveplatform/artifactweave/pull/2452) | [`5e261f77f`](https://github.com/weaveplatform/artifactweave/commit/5e261f77f073ca25edd3a79c567c87a42ff0c140) | Test |
| [#2453](https://github.com/weaveplatform/artifactweave/issues/2453) | Diagnose native Worker remote-download refusal failures | [#2457](https://github.com/weaveplatform/artifactweave/pull/2457) | [`383d1a032`](https://github.com/weaveplatform/artifactweave/commit/383d1a032b3bc918e03a81d1938461498dfb946b) | Test |
| [#2455](https://github.com/weaveplatform/artifactweave/issues/2455) | Preserve the Go patch in dependency refreshes | [#2456](https://github.com/weaveplatform/artifactweave/pull/2456) | [`d29b9ae0f`](https://github.com/weaveplatform/artifactweave/commit/d29b9ae0fda265edf3794f3a5afcc5d1fe476066) | CI |
| [#2467](https://github.com/weaveplatform/artifactweave/issues/2467) | Export the telemetry SDK overflow aggregate | [#2470](https://github.com/weaveplatform/artifactweave/pull/2470) | [`827553f1f`](https://github.com/weaveplatform/artifactweave/commit/827553f1ffcb4fe5dfdf71215e5549859f4ba036) | Product |
| [#2471](https://github.com/weaveplatform/artifactweave/issues/2471) | Isolate the mixed blob retry rollback proof | [#2474](https://github.com/weaveplatform/artifactweave/pull/2474) | [`ef0b9ec6b`](https://github.com/weaveplatform/artifactweave/commit/ef0b9ec6b448246cea5b97f3476e41b4aa19290b) | Test |
| [#2472](https://github.com/weaveplatform/artifactweave/issues/2472) | Isolate app package tests within the Linux gate | [#2473](https://github.com/weaveplatform/artifactweave/pull/2473) | [`746d37cb6`](https://github.com/weaveplatform/artifactweave/commit/746d37cb6d32dee104dd07bc77a8c4e902078395) | CI |
| [#2476](https://github.com/weaveplatform/artifactweave/issues/2476) | Keep retired Distribution cursors removed | [#2466](https://github.com/weaveplatform/artifactweave/pull/2466) | [`b87cd141f`](https://github.com/weaveplatform/artifactweave/commit/b87cd141faec4f8fbb6837f195665d615b8247d5) | Product |
| [#2477](https://github.com/weaveplatform/artifactweave/issues/2477) | Preserve the terminal status of a cancelled Distribution stream | [#2468](https://github.com/weaveplatform/artifactweave/pull/2468) | [`6f63a561b`](https://github.com/weaveplatform/artifactweave/commit/6f63a561b8275cb3ef2794fb147b828cb29e358b) | Product |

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
| T-WRK-02 | [#2408](https://github.com/weaveplatform/artifactweave/issues/2408) | Open | Yes | Waived for this release |

On 2026-12-16 the maintainer selected [0.6.0](https://github.com/weaveplatform/artifactweave/pull/2417)
and chose to release with #2408 outstanding.
The [Workers threat register](../security/threat-model.md#workers-sandbox)
still records T-WRK-02 as needing a fix. The helper runs with the registry
account's filesystem and network permissions. The exception applies only to
the release decision. It does not establish operating-system confinement.

## Inferred answers

Reconcile the [P19 comparison](https://github.com/weaveplatform/artifactweave/issues/216) with the final record.

## Receiving phases

P19 owns live comparison. P19a owns observation-dependent changes.
P36 owns backup commands and completeness scanning. P38 owns support bundles
and application-specific metrics.
