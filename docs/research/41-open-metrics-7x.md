# Open Metrics in Artifactory 7.x, Distribution and Workers

Checked against JFrog documentation on 2026-12-09 and the Artifactory OSS 7.161.26 source archive on the same date. A versioned source assertion establishes what that version's code expects. The complete HTTP response of an installed commercial distribution still needs a P19 capture.

| Marker | Evidence |
|---|---|
| **[S]** | Seen in the cited JFrog source archive or tagged public JFrog repository. |
| **[D]** | Documented in the cited JFrog reference or its OpenAPI block. |
| **[KB]** | Published in a cited JFrog knowledge-base article. |
| **[J]** | Reported in the cited JFrog public Jira issue. |
| **[I]** | Inferred or unresolved. Section 8 specifies the capture for [#216](https://github.com/weaveplatform/artifactweave/issues/216). |

## Sources

- [JFrog OSS 7.161.26 source archive](https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz), SHA-256 `b867422f3137c542b402c38a2ca2584396ef431b691ca70f038ff5cc3768802c`, inspected outside the checkout. Nothing in the archive was built or run. Java paths below are relative to `jfrog-artifactory-7.161.26/`. The provider directory is `backend/core/src/main/java/org/artifactory/metrics/framework/providers/`. Spring classes are in the sibling `spring/` directory. Provider tests are under `backend/core/src/test/java/org/artifactory/metrics/framework/providers/`.
- [Open Metrics][guide], updated 2026-11-16T15:06:17.000Z. [Artifactory System YAML][yaml], updated 2026-12-07T05:16:10.000Z. [Artifactory endpoint][art], updated 2026-12-01T17:37:43.000Z. [Application metrics][app], updated 2026-12-01T17:37:41.000Z. [Distribution endpoint][dist], updated 2026-08-05T12:31:19.000Z. [Create Support Bundle][bundle], updated 2026-12-01T14:37:02.000Z.
- Cached JFrog OpenAPI definitions, `.specoracle/manifest.json` `fetched_at` = `2026-11-22T11:24:07.529817Z`. Under `.specoracle/`: `artifactory-artifacts-storage-api/getopenmetricsforartifactory.json`, `artifactory-artifacts-storage-api/getartifactoryapplicationmetrics.json`, `artifactory-jfrog-distribution-api/getopenmetricsfordistribution.json`, `administration-jfrog-platform-rest-apis/createsupportbundle.json`. The last definition documents milliseconds between thread dumps. The cache predates the December API reference updates.
- [RTFACT-25408 via the public Jira REST API](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-25408), read 2026-12-09. Its affected-version field lists 7.16.3, and its reporter names 7.17 and 7.27 in the environment.
- [JFrog Worker ServiceMonitor][chart] and [its values][values], pinned at `artifactory-107.161.26`. External library references for the named writer and binder are [simpleclient 0.16.0 TextFormat][writer], [Micrometer v1.14.0 TomcatMetrics][tomcat] and [DefaultJerseyTagsProvider][jersey]. These tags illustrate library behavior. They do not certify a commercial distribution's exact dependency build.

[guide]: https://docs.jfrog.com/administration/docs/open-metrics.md
[yaml]: https://docs.jfrog.com/installation/docs/artifactory-system-yaml.md
[art]: https://docs.jfrog.com/artifactory/reference/getopenmetricsforartifactory.md
[app]: https://docs.jfrog.com/artifactory/reference/getartifactoryapplicationmetrics.md
[dist]: https://docs.jfrog.com/artifactory/reference/getopenmetricsfordistribution.md
[bundle]: https://docs.jfrog.com/administration/reference/createsupportbundle.md
[chart]: https://github.com/jfrog/charts/blob/artifactory-107.161.26/stable/worker/templates/servicemonitor.yaml
[values]: https://github.com/jfrog/charts/blob/artifactory-107.161.26/stable/worker/values.yaml
[writer]: https://github.com/prometheus/client_java/blob/parent-0.16.0/simpleclient_common/src/main/java/io/prometheus/client/exporter/common/TextFormat.java
[tomcat]: https://github.com/micrometer-metrics/micrometer/blob/v1.14.0/micrometer-core/src/main/java/io/micrometer/core/instrument/binder/tomcat/TomcatMetrics.java
[jersey]: https://github.com/micrometer-metrics/micrometer/blob/v1.14.0/micrometer-core/src/main/java/io/micrometer/core/instrument/binder/jersey/server/DefaultJerseyTagsProvider.java

## 1. Artifactory endpoint

**[S]** `GET /artifactory/api/v1/metrics` returns all metrics. The class requires the administrator role and the method annotates the additional `system:metrics:r` scope. The older database statistics resource under `system/metrics` is a separate API. See `web/rest/src/main/java/org/artifactory/rest/resource/metrics/MetricsAPIResource.java:20–41` and `web/rest/src/main/java/org/artifactory/rest/resource/system/MetricsResource.java`.

**[D]** The November oracle and administrator guide allow a scoped token issued by an administrator starting in 7.21.1. The December endpoint reference only mentions the administrator. JFrog documents Self-Managed with Pro, Pro X, Enterprise X or Enterprise+ licensing. Native artifactweave features have no licence gate under decision 0001. [Open Metrics][guide] · [endpoint reference][art] · [decision 0001](decisions/0001-mirror-the-jfrog-api-surface.md)

**[D]** Missing or invalid credentials receive 401. A caller lacking the required permission receives 403. Both response schemas describe JSON with `errors[]` containing `status` and `message`. Neither schema gives a literal refusal body. [Artifactory endpoint][art]

**[S]** The admission rule is settled from source. `AllowedPermissionScopeDynamicFeature.PermissionScopeFilter` lifts the class's administrator role check for an access token granted `system:metrics:r`; every other caller falls to the administrator role. The only other exception, a SaaS dashboard user (`aolService.isAol() && isDashboardUser()`), does not apply to self-managed. artifactweave's `internal/operations/adapters/http/metrics.go` admits the same callers (`authz.System`: an administrator, or a token whose scope has a matching system entry).

**[I]** The exact JSON keys present and message strings of the refusals require [the refusal capture](#artifactory-authorization).

## 2. Output format

**[S]** `MetricsServiceImpl.java:getOpenMetrics` concatenates the last collector snapshot and additional writers. `org.jfrog.metrics.MetricsCollector` is imported from outside the archive. Its wire output is nevertheless tested directly by `StorageSummaryMetricProviderTest.java`: the fixture fixes the clock, calls `openMetricsCollect()` and asserts an entire storage snapshot. It emits TYPE before HELP, integer samples with a millisecond timestamp, a fixed provider-fixture order (checkpoint binaries precede checkpoint binary size) and LF endings, without UPDATED or EOF in this fixture. This test also settles differing project-family spellings in provider comments.

**[D]** The self-managed reference instead illustrates HELP, UPDATED with a millisecond value, and a scientific-notation heap sample carrying its own millisecond timestamp. The SaaS reference illustrates HELP, TYPE and a scientific-notation disk sample without a timestamp. Neither excerpt specifies a universal ordering or promises that all those lines accompany every family. [Self-managed][art] · [application metrics][app]

**[J]** RTFACT-25408 records CRLF on Windows, integer memory samples with millisecond timestamps, and a separate heap update timestamp. [Jira record](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-25408)

**[S]** `MetricsServiceImpl.java:setLineBreakConfig` reads `artifactory.metrics.logging.lineBreaks.platformDependant`, default true. False requests Unix line breaks from the JFrog collector. `SpringOpenMetricsWriter.java:write` sends the infrastructure registry then the application registry to `TextFormat.writeOpenMetrics100` for a full scrape, or only the application registry for an application scrape. That writer emits TYPE and HELP, converts sample doubles to Go-format text and writes a final LF-terminated EOF on each successful invocation. The full Spring part thus contributes two EOF lines and the application Spring part one, when the writer runs successfully. [Prometheus writer][writer]

**[I]** Which providers contribute UPDATED, timestamps, number spellings, family ordering and terminators to an actual latest-7.x scrape remains unresolved. Both references declare `text/plain`, as does Artifactory's `@Produces`, without establishing HTTP parameters from a deployed server. P18 applies R1 and the OBS-02 header fallback below. [Format capture](#wire-format) · [header capture](#response-headers)

## 3. Enablement

| Key | What the cited source establishes | Marker |
|---|---|---|
| `shared.metrics.enabled` | The system YAML template shows true for shared collection/logging. The guide instructs administrators to set it true and restart. [Template][yaml] · [guide][guide] | **[D]** |
| `artifactory.database.metrics.enabled` | The guide instructs administrators to set this YAML key true and restart. It gives no default there. [Guide][guide] | **[D]** |
| `artifactory.metrics.enabled` | `MetricsServiceImpl.java:isMetricsEnabled` ORs the system YAML/SysConfig boolean (lookup fallback false) with the Artifactory system property whose declared default is true (`base/config/src/main/java/org/artifactory/common/ConstantValues.java`). Both inputs must be false to disable this implementation. The decision is checked on the request and during service initialization. | **[S]** |
| `artifactory.metrics.intervalSecs`, `artifactory.metrics.exclude` | The former sets the collector interval in seconds, default 60, the latter excludes named providers. The service always appends `sys_memory,sys_cpu` to exclusions. Neither key enables the route. `MetricsServiceImpl.java:startMetricsHelper,excludedProviders`. | **[S]** |
| `artifactory.metrics.http-server.enabled` | Jersey instrumentation checks this Spring property and `artifactory.metrics.enabled` for true. `JerseyServerMetricsConfiguration.java`. | **[S]** |
| Provider switches | `ConstantValues.java` sets `artifactory.storage.per.repo.metrics.enabled`, `artifactory.consumption.usage.metrics.enabled` and `artifactory.federated.metrics.enabled` false. `artifactory.httpconnections.metrics.max.total.repositories` limits reported outbound pools to 10 by default. [Guide][guide] · `HttpConnectionsMetricProvider.java`. | **[S]** |

**[D]** The shared and service YAML entries belong in the installation’s `var/etc/system.yaml`. The guide describes the outbound repository limit in `$JFROG_HOME/var/etc/artifactory/artifactory.system.properties` and the federation setting as an Artifactory system property. The guide calls for a restart after changing its two YAML enablement keys. [System YAML][yaml] · [Open Metrics][guide]

**[S]** When the effective check is false, `MetricsServiceImpl.java:getOpenMetrics` returns the empty string and `MetricsAPIResource.java` wraps it in `Response.ok()`: HTTP 200 with an empty body after authorization.

**[I]** The full template describes service metric logging. The refresh interval and provider lists are configured at initialization. Independent hot-reload behavior and the fresh-install defaults of the JDBC and Jersey-specific switches need verification. The public packaging material read here does not establish which setting wins across shared YAML, service YAML and property overrides for a fresh or restarted commercial installation. R1 therefore gives artifactweave `metrics.enabled: true`. [Enablement capture](#effective-enablement)

## 4. Name list

The first 53 rows follow **Artifactory Service Metrics**. The guide separately supplies 13 Release Lifecycle Management names and six federated repository names. These groupings describe the published inventory. Product availability, configuration and activity affect an actual scrape. **[D]** [Open Metrics][guide]

Rows marked **[S]** identify the Java source or a literal serialization fixture. **[D]** names and types come from the linked table. An unknown label or default is a capture item, not a proposed label. **[I]** source-derived candidate spellings are withheld from the P18 JFrog namespace. For artifactweave's own rows the marker identifies the status of the JFrog mapping (no verified equivalent), while the Go data source and P18 name are local decisions under R18. Labels on groups identify metric-specific dimensions. Static deployment labels supplied by a scraper are outside this inventory.

Local data sources are [usage summary](../../internal/artifacts/core/usage/usage.go), [capacity](../../internal/artifacts/core/usage/capacity.go), [GC](../../internal/artifacts/core/gc/gc.go), [database pool](../../internal/platform/sql/dialect/store.go), [upstream client](../../internal/artifacts/adapters/upstream/client.go), [blob operations](../../internal/platform/blob/blob.go), [remote policy](../../internal/artifacts/core/remote/circuit.go) and [scheduler](../../internal/platform/schedule/service.go). The final two columns distinguish an available quantity from permission to use its JFrog spelling. The [OBS-03](https://github.com/weaveplatform/artifactweave/issues/2351), [OBS-04](https://github.com/weaveplatform/artifactweave/issues/2352), [OBS-05](https://github.com/weaveplatform/artifactweave/issues/2353) and [OBS-06](https://github.com/weaveplatform/artifactweave/issues/2354) contracts also define local HTTP, storage, GC, remote, blob, scheduler and worker instruments.

| Family | Type | Labels | 7.x source or local decision | Marker | On by default | artifactweave data source | Assignment reason | P18 ticket |
|---|---|---|---|---|---|---|---|---|
| `app_disk_used_bytes` | gauge | none shown | [Guide][guide] | **[D]** | unknown | `usage.Capacity.Measure` on the application data directory | Matching quantity | OBS-04 |
| `app_disk_free_bytes` | gauge | none shown | [Guide][guide] | **[D]** | unknown | `usage.Capacity.Measure` on the application data directory | Matching quantity | OBS-04 |
| `jfrt_artifacts_gc_duration_seconds` | gauge | start, end, status, type | [Guide][guide] · `GarbageCollectionMetricProvider.java` | **[D]** | unknown | `gc.Report` and elapsed pass time | No JFrog strategy in `gc.Report`. Use bounded local pass measurements | not served |
| `jfrt_artifacts_gc_binaries_total` | gauge | start, end, status, type | [Guide][guide] · `GarbageCollectionMetricProvider.java` | **[D]** | unknown | `gc.Report` and elapsed pass time | No JFrog strategy in `gc.Report`. Use bounded local pass measurements | not served |
| `jfrt_artifacts_gc_size_cleaned_bytes` | gauge | start, end, status, type | [Guide][guide] · `GarbageCollectionMetricProvider.java` | **[D]** | unknown | `gc.Report` and elapsed pass time | No JFrog strategy in `gc.Report`. Use bounded local pass measurements | not served |
| `jfrt_artifacts_gc_current_size_bytes` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | Deprecated since 7.79.0, no full-GC post-pass size | not served |
| `jfrt_repo_by_type_total` | gauge (guide says counter) | type, package | [Guide][guide] · `RepositoryMetricProvider.java` | **[S]** | unknown | `usage.Summary.Rows`, count real repositories by type and package | Matching quantity | OBS-04 |
| `jfrt_runtime_heap_freememory_bytes` | gauge | none | [Guide][guide] · `RuntimeMemoryMetricsProvider.java` | **[D]** | unknown | none | Java heap measure differs from Go runtime's heap and soft memory limit | not served |
| `jfrt_runtime_heap_maxmemory_bytes` | gauge | none | [Guide][guide] · `RuntimeMemoryMetricsProvider.java` | **[D]** | unknown | none | Java heap measure differs from Go runtime's heap and soft memory limit | not served |
| `jfrt_runtime_heap_totalmemory_bytes` | gauge | none | [Guide][guide] · `RuntimeMemoryMetricsProvider.java` | **[D]** | unknown | none | Java heap measure differs from Go runtime's heap and soft memory limit | not served |
| `jfrt_runtime_heap_processors_total` | counter | none | [Guide][guide] · `RuntimeMemoryMetricsProvider.java` | **[D]** | unknown | none | JFrog declares a counter for a current count. P18 exposes the Go count as a gauge | not served |
| `jfrt_db_connections_active_total` | gauge | none | [Guide][guide] · `DatabaseConnectionMetricProvider.java` | **[D]** | unknown | `postgres.Stats(dialect.Store.DB()).InUse` | Matching quantity | OBS-04 |
| `jfrt_db_connections_idle_total` | gauge | none | [Guide][guide] · `DatabaseConnectionMetricProvider.java` | **[D]** | unknown | `postgres.Stats(dialect.Store.DB()).Idle` | Matching quantity | OBS-04 |
| `jfrt_db_connections_max_active_total` | gauge | none | [Guide][guide] · `DatabaseConnectionMetricProvider.java` | **[D]** | unknown | `postgres.Stats(dialect.Store.DB()).MaxOpenConnections` | Matching quantity | OBS-04 |
| `jfrt_db_connections_min_idle_total` | gauge | none | [Guide][guide] · `DatabaseConnectionMetricProvider.java` | **[D]** | unknown | none | SQLite has no minimum-idle quantity; on PostgreSQL it is the configured `database.max_idle_conns` | not served |
| `jfrt_http_connections_available_total` | gauge | pool, max | [Guide][guide] · `HttpConnectionsMetricProvider.java` · `HTTPConnectionPool.java:69–79` | **[D]** | unknown | none | Go Transport does not expose this count | not served |
| `jfrt_http_connections_leased_total` | gauge | pool, max | [Guide][guide] · `HttpConnectionsMetricProvider.java` · `HTTPConnectionPool.java:69–79` | **[D]** | unknown | none | An in-flight HTTP request can share a connection | not served |
| `jfrt_http_connections_pending_total` | gauge | pool, max | [Guide][guide] · `HttpConnectionsMetricProvider.java` · `HTTPConnectionPool.java:69–79` | **[D]** | unknown | none | Go Transport does not expose this count | not served |
| `jfrt_http_connections_max_total` | gauge | pool, max | [Guide][guide] · `HttpConnectionsMetricProvider.java` · `HTTPConnectionPool.java:69–79` | **[D]** | unknown | `upstream.Client` per-host limit only | Go limits each host, not the whole JFrog pool | not served |
| `jfrt_slow_queries_duration_seconds` | gauge | query | [Guide][guide] · `SlowQueriesMetricsProvider.java` | **[D]** | unknown | none | Raw SQL text is unsuitable as a label | not served |
| `jfsh_binaries_bytes_download_total` | counter | name | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_binaries_bytes_upload_total` | counter | name | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_binaries_download_failures_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | `blob.Store.Open` or upload commit observes operation admission | Opening a reader omits subsequent read failures. Tier-level commit omits provider-chain outcomes | not served |
| `jfsh_binaries_download_successes_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | `blob.Store.Open` or upload commit observes operation admission | Opening a reader omits subsequent read failures. Tier-level commit omits provider-chain outcomes | not served |
| `jfsh_binaries_upload_failures_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | `blob.Store.Open` or upload commit observes operation admission | Opening a reader omits subsequent read failures. Tier-level commit omits provider-chain outcomes | not served |
| `jfsh_binaries_upload_successes_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | `blob.Store.Open` or upload commit observes operation admission | Opening a reader omits subsequent read failures. Tier-level commit omits provider-chain outcomes | not served |
| `jfsh_binaries_count_total` | gauge | name, id | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_binaries_download_total` | counter | name, id | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_binaries_not_found_total` | counter | name, id | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_binaries_upload_total` | counter | name, id | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_shard_accessibility_status_total` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_sharding_optimization_required_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_cache_bypass_large_binary_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_cache_evicted_bytes` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_storage_size_bytes` | gauge | name, id | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_signed_url_redirect_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_signed_url_redirect_bytes_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_http_connection_leased_total` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_http_connection_pending_total` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_http_connection_max_total` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_thread_pool_active_count_total` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jfsh_thread_pool_ending_tasks_total` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JFrog binary-provider scope or labels unavailable from a tier wrapper | not served |
| `jvm_threads_daemon_threads` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JVM/Tomcat runtime only | not served |
| `jvm_threads_live_threads` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JVM/Tomcat runtime only | not served |
| `jvm_threads_peak_threads` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JVM/Tomcat runtime only | not served |
| `jvm_threads_states_threads` | gauge | unknown | [Guide][guide] | **[D]** | unknown | none | JVM/Tomcat runtime only | not served |
| `jvm_threads_started_threads_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | JVM/Tomcat runtime only | not served |
| `release_bundle_deletion_total` | counter | actor, bundle_type | [Guide][guide] | **[D]** | unknown | none | P15 lacks combined v1/v2 source and target attribution | not served |
| `thread_local_cache_event_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | No Java thread-local cache | not served |
| `thread_local_cache_fallback_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | No Java thread-local cache | not served |
| `tomcat_threads_busy_threads` | gauge | name (binder) | [Guide][guide] · [Tomcat binder][tomcat] | **[D]** | unknown | none | JVM/Tomcat runtime only | not served |
| `tomcat_threads_config_max_threads` | gauge | name (binder) | [Guide][guide] · [Tomcat binder][tomcat] | **[D]** | unknown | none | JVM/Tomcat runtime only | not served |
| `tomcat_threads_current_threads` | gauge | name (binder) | [Guide][guide] · [Tomcat binder][tomcat] | **[D]** | unknown | none | JVM/Tomcat runtime only | not served |
| `jfbh_rbv2_artifact_copied_seconds` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_artifacts_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_bundle_operations_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_creation_agents_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_creation_methods_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_promotion_created_seconds` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_promotion_deletion_agents_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_promotion_operations_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_promotions_completed_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_properties_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_release_bundles_total` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_version_created_seconds` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfbh_rbv2_version_deleted_seconds` | counter | unknown | [Guide][guide] | **[D]** | unknown | none | Release Bundle v2 lifecycle outside P18 | not served |
| `jfrt_federation_member_lag_total` | counter | unknown | [Guide][guide] · `ConstantValues.java` | **[D]** | no | none | P37 federation | not served |
| `jfrt_federation_max_lag_ms_total` | counter | unknown | [Guide][guide] · `ConstantValues.java` | **[D]** | no | none | P37 federation | not served |
| `jfrt_federation_num_mirrors_exceeding_lag_threshold_total` | counter | unknown | [Guide][guide] · `ConstantValues.java` | **[D]** | no | none | P37 federation | not served |
| `jfrt_federation_num_repos_exceeding_lag_threshold_total` | counter | unknown | [Guide][guide] · `ConstantValues.java` | **[D]** | no | none | P37 federation | not served |
| `jfrt_federation_num_members_disabled_total` | counter | unknown | [Guide][guide] · `ConstantValues.java` | **[D]** | no | none | P37 federation | not served |
| `jfrt_federation_num_repos_status_total` | unknown | unknown | [Guide][guide] · `ConstantValues.java` | **[D]** | no | none | P37 federation | not served |
| `jfrt_stg_summary_checkpoint_binaries_total` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summarize` / BinariesCount | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_checkpoint_binaries_size_bytes` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summarize` / BinariesSize | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_checkpoint_time_total` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summarize` / successful sample completion time in Unix milliseconds | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_files_total` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summarize` / ArtifactsCount | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_folders_total` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summarize` / ItemsCount − ArtifactsCount | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_project_count_total` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` carries ProjectKey only for represented rows | Project-wide population and empty-project semantics unresolved | not served |
| `jfrt_stg_summary_project_files_total` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` carries ProjectKey only for represented rows | Project-wide population and empty-project semantics unresolved | not served |
| `jfrt_stg_summary_project_max_files_total` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` carries ProjectKey only for represented rows | Project-wide population and empty-project semantics unresolved | not served |
| `jfrt_stg_summary_project_max_size_bytes` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` carries ProjectKey only for represented rows | Project-wide population and empty-project semantics unresolved | not served |
| `jfrt_stg_summary_project_size_bytes` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` carries ProjectKey only for represented rows | Project-wide population and empty-project semantics unresolved | not served |
| `jfrt_stg_summary_repo_count_total` | gauge | type, package | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` excluding synthetic trash, grouped by Type and PackageType: number of repositories | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_repo_files_total` | gauge | type, package | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` excluding synthetic trash, grouped by Type and PackageType: sum of Files | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_repo_folders_total` | gauge | type, package | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` excluding synthetic trash, grouped by Type and PackageType: sum of Folders | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_repo_max_files_total` | gauge | type, package | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` excluding synthetic trash, grouped by Type and PackageType: maximum Files | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_repo_max_folders_total` | gauge | type, package | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` excluding synthetic trash, grouped by Type and PackageType: maximum Folders | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_repo_max_size_bytes` | gauge | type, package | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` excluding synthetic trash, grouped by Type and PackageType: maximum Bytes | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_repo_size_bytes` | gauge | type, package | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summary.Rows` excluding synthetic trash, grouped by Type and PackageType: sum of Bytes | Matching snapshot quantity | OBS-04 |
| `jfrt_stg_summary_size_bytes` | gauge | none | `StorageSummaryMetricProvider.java` · `StorageSummaryMetricProviderTest.java` | **[S]** | unknown | `usage.Summarize` / ArtifactsSize | Matching snapshot quantity | OBS-04 |
| `jfrt_artifacts_gc_next_run_seconds` | gauge (seconds) | none | `GarbageCollectionConfigMetricProvider.java` | **[I]** | unknown | none | Next GC scheduling differs; verify rendered spelling | not served |
| `jfrt_events_gc_size_cleaned_bytes` | gauge | type | `EventsBaseGcMetricProvider.java` | **[I]** | unknown | none | Event-based GC pipeline unavailable; verify rendered spelling | not served |
| `jfrt_events_gc_binaries_deleted_total` | counter | type | `EventsBaseGcMetricProvider.java` | **[I]** | unknown | none | Event-based GC pipeline unavailable; verify rendered spelling | not served |
| `jfrt_events_gc_failures_total` | counter | type | `EventsBaseGcMetricProvider.java` | **[I]** | unknown | none | Event-based GC pipeline unavailable; verify rendered spelling | not served |
| `jfrt_events_gc_retry_exhausted_total` | counter | type | `EventsBaseGcMetricProvider.java` | **[I]** | unknown | none | Event-based GC pipeline unavailable; verify rendered spelling | not served |
| `jfrt_events_gc_deduped_events_total` | counter | type | `EventsBaseGcMetricProvider.java` | **[I]** | unknown | none | Event-based GC pipeline unavailable; verify rendered spelling | not served |
| `jfrt_events_gc_squashed_events_total` | counter | type | `EventsBaseGcMetricProvider.java` | **[I]** | unknown | none | Event-based GC pipeline unavailable; verify rendered spelling | not served |
| `jfrt_events_gc_waiting_total` | gauge | type | `EventsBaseGcMetricProvider.java` | **[I]** | unknown | none | Event-based GC pipeline unavailable; verify rendered spelling | not served |
| `jfrt_events_gc_events_total` | counter | type | `EventsBaseGcMetricProvider.java` | **[I]** | unknown | none | Event-based GC pipeline unavailable; verify rendered spelling | not served |
| `jfrt_repo_avg_members_total` | gauge | type, package | `RepositoryMetricProvider.java` | **[I]** | unknown | none | No P18 membership measurement; verify rendered spelling | not served |
| `jfrt_repo_max_members_total` | gauge | type, package | `RepositoryMetricProvider.java` | **[I]** | unknown | none | No P18 membership measurement; verify rendered spelling | not served |
| `jfrt_slow_queries_count_total` | counter | query | `SlowQueriesMetricsProvider.java` | **[I]** | unknown | none | Raw SQL text; verify rendered spelling | not served |
| `jfrt_storage_current_total_size_bytes` | gauge | none | `StorageMetricProvider.java` | **[I]** | unknown | `usage.Summary.BinariesSize` counts unique bytes | The calculation uses JFrog's storage collector; verify rendered spelling | not served |
| `jfrt_shadow_requests_total` | counter | packageType, result | `ShadowMetricProvider.java` | **[I]** | unknown | none | ShadowRequestService's ShadowMetric.requests measures shadow traffic; verify rendered spelling | not served |
| `jfrt_projects_active_total` | counter | none | `ProjectsAmountMetricProvider.java` · `usage/entry/UsageConsumptionEntry.java` | **[S]** | unknown | none | Active project count outside P18 storage sampler | not served |
| `jfrt_package_count_total` | gauge | package_type | `PackageCountMetricProvider.java` | **[S]** | unknown | none | 7.x selects only specific generic package types | not served |
| `jfrt_package_event_count` | count counter | package_type, action_type | `PackageConsumptionMetricProvider.java` | **[S]** | no | none | Billing consumption snapshots reset action counts | not served |
| `http_server_requests_seconds_count` | timer count | method, uri, exception, status, outcome | `JerseyServerMetricsConfiguration.java` · [Jersey binder][jersey] | **[S]** | unknown | none | Jersey timer dimensions differ from the all-service Go middleware | not served |
| `http_server_requests_seconds_sum` | timer sum | method, uri, exception, status, outcome | `JerseyServerMetricsConfiguration.java` · [Jersey binder][jersey] | **[S]** | unknown | none | Jersey timer dimensions differ from the all-service Go middleware | not served |
| `http_server_requests_seconds_max` | gauge | method, uri, exception, status, outcome | `JerseyServerMetricsConfiguration.java` · [Jersey binder][jersey] | **[S]** | unknown | none | Jersey timer dimensions differ from the all-service Go middleware | not served |
| `tomcat_global_sent_bytes_total` | counter | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_global_received_bytes_total` | counter | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_global_error_total` | counter | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_global_request_seconds_count` | timer count | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_global_request_seconds_sum` | timer sum | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_global_request_max_seconds` | gauge | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_servlet_error_total` | counter | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_servlet_request_seconds_count` | timer count | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_servlet_request_seconds_sum` | timer sum | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `tomcat_servlet_request_max_seconds` | gauge | name | `TomcatMetricsConfiguration.java` · [Tomcat binder][tomcat] | **[I]** | unknown | none | MBean-specific, exact packaged exposition needs a scrape | not served |
| `artifactweave_http_server_requests_total` | counter | service, method, status | [OBS-03](https://github.com/weaveplatform/artifactweave/issues/2351) | **[I]** | n/a | `httpkit/middleware` responses | P18 local name | OBS-03 |
| `artifactweave_http_server_request_duration_seconds` | histogram | service, method, status_class | [OBS-03](https://github.com/weaveplatform/artifactweave/issues/2351) | **[I]** | n/a | `httpkit/middleware` elapsed time | P18 local name | OBS-03 |
| `artifactweave_http_server_active_requests` | gauge | service | [OBS-03](https://github.com/weaveplatform/artifactweave/issues/2351) | **[I]** | n/a | `httpkit/middleware` in-flight requests | P18 local name | OBS-03 |
| `artifactweave_runtime_heap_in_use_bytes` | gauge | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `runtime.MemStats.HeapInuse` | Go/process-specific quantity | OBS-04 |
| `artifactweave_runtime_heap_limit_bytes` | gauge | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `runtime/metrics` /gc/gomemlimit:bytes (Go soft runtime memory limit, not JVM max heap) | Go/process-specific quantity | OBS-04 |
| `artifactweave_runtime_goroutines` | gauge | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `runtime.NumGoroutine` | Go/process-specific quantity | OBS-04 |
| `artifactweave_runtime_processors` | gauge | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `runtime.NumCPU` | Go/process-specific quantity | OBS-04 |
| `artifactweave_runtime_gc_pause_seconds_total` | counter | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `runtime.MemStats.PauseTotalNs` converted to seconds | Go/process-specific quantity | OBS-04 |
| `artifactweave_process_cpu_seconds_total` | counter | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `syscall.Getrusage(RUSAGE_SELF)` user + system, Unix | Go/process-specific quantity | OBS-04 |
| `artifactweave_process_resident_memory_bytes` | gauge | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `/proc/self/statm` resident pages × page size, Linux | Go/process-specific quantity | OBS-04 |
| `artifactweave_process_open_fds` | gauge | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `/proc/self/fd` descriptor count, Linux | Go/process-specific quantity | OBS-04 |
| `artifactweave_process_start_time_seconds` | gauge | none | [OBS-04, R18](https://github.com/weaveplatform/artifactweave/issues/2352) | **[I]** | n/a | `internal/app.OpenRuntime` start timestamp | Go/process-specific quantity | OBS-04 |
| `jfrt_qrl_permits_total` | gauge | qrl_type | `QueryRateLimiterMetricProvider.java` · `CoreMetricsRegistry.java` | **[I]** | unknown | none | Query limiter metrics, suffix needs capture | not served |
| `jfrt_qrl_queries_total` | gauge | qrl_type | `QueryRateLimiterMetricProvider.java` · `CoreMetricsRegistry.java` | **[I]** | unknown | none | Query limiter metrics, suffix needs capture | not served |
| `jfrt_qrl_charged_query_time_total` | gauge | qrl_type | `QueryRateLimiterMetricProvider.java` · `CoreMetricsRegistry.java` | **[I]** | unknown | none | Query limiter metrics, suffix needs capture | not served |
| `jfrt_qrl_slowed_down_ratio` | ratio | qrl_type | `QueryRateLimiterMetricProvider.java` · `CoreMetricsRegistry.java` | **[I]** | unknown | none | Query limiter metrics, suffix needs capture | not served |
| `jfrt_qrl_slowed_down_by_time_quota_ratio` | ratio | qrl_type | `QueryRateLimiterMetricProvider.java` · `CoreMetricsRegistry.java` | **[I]** | unknown | none | Query limiter metrics, suffix needs capture | not served |
| `jfrt_rrl_drop_count_total` | counter | domainSuffix, isBlockingEnabled | `RequestRateLimiterMetricProvider.java` · `GenericRequestRateLimiter.java` | **[I]** | unknown | none | Request limiter reports interval counts, verify rendered spelling | not served |
| `jfrt_rrl_total_count_total` | counter | domainSuffix, isBlockingEnabled | `RequestRateLimiterMetricProvider.java` · `GenericRequestRateLimiter.java` | **[I]** | unknown | none | Request limiter reports interval counts, verify rendered spelling | not served |
| `jfrt_storage_client_http_connections_available_total` | gauge | max | `StorageClientMetricsProvider.java` · `HTTPConnectionPool.java` | **[I]** | unknown | none | Storage client pool, suffix needs capture | not served |
| `jfrt_storage_client_http_connections_leased_total` | gauge | max | `StorageClientMetricsProvider.java` · `HTTPConnectionPool.java` | **[I]** | unknown | none | Storage client pool, suffix needs capture | not served |
| `jfrt_storage_client_http_connections_pending_total` | gauge | max | `StorageClientMetricsProvider.java` · `HTTPConnectionPool.java` | **[I]** | unknown | none | Storage client pool, suffix needs capture | not served |
| `jfrt_storage_client_http_connections_max_total` | gauge | max | `StorageClientMetricsProvider.java` · `HTTPConnectionPool.java` | **[I]** | unknown | none | Storage client pool, suffix needs capture | not served |

**[S]** The four outbound pool gauges have both `pool` and `max` labels: `HttpConnectionsMetricProvider.java` supplies the first, and `base/common/src/main/java/org/artifactory/repo/http/mbean/HTTPConnectionPool.java:69–79` adds the second before each observation. Repository counts in `RepositoryMetricProvider.java` use the configured repository type; map the storage view's `CACHE` back to a remote configuration when counting by repository type. Use storage-view types for the storage summary itself. The source emits a gauge for this count while the guide describes a counter. The active Go DB pool count uses `DBStats.InUse`; a zero unlimited `MaxOpenConnections` does not establish a finite maximum. [Guide][guide] · [usage summary](../../internal/artifacts/core/usage/usage.go)

**[S]** The Jersey listener reports a timer with sum, count and max samples. The listener and Tomcat binder are independent; neither describes the number of active Go requests. Spring's `OpenMetricsBeansConfig.java:commonTagsFilter` also adds `application="Artifactory"`. `JvmMetricsConfiguration.java`, `SystemMetricsConfiguration.java` and `LogbackMetricsConfiguration.java` register library instruments, and the system calls `Providers.getPredefinedProviders` before adding application-specific providers. `MetricsServiceImpl.java` also adds a feature-adoption provider from its external library. The full scrape is extensible and configuration-dependent. [Tomcat binder][tomcat] · [Jersey binder][jersey]

**[I]** For providers lacking a literal serialized fixture, source rows explicitly marked inferred are candidate wire names. Their Java keys and units are visible. For example, `QueryRateLimiterMetricProvider.java` delegates to `metrics/core/CoreMetricsRegistry.java`. `RequestRateLimiterMetricProvider.java` builds names dynamically from service-supplied keys under `jfrt_rrl`, with `domainSuffix` and `isBlockingEnabled` dimensions. The generic limiter supplies drop and total counts, resets each on read, and accounts for the two candidate rows. `StorageClientMetricsProvider.java` instruments a separate outbound storage pool. A static list cannot establish every externally supplied, plugin-specific or dynamically generated name, type or default. The capture also needs to identify the type omitted by the guide for `jfrt_federation_num_repos_status_total`. [Inventory capture](#installed-families)

## 5. Application metrics

**[D]** `GET /artifactory/api/v1/metrics/application` returns application-related metrics for a Cloud administrator, on all Cloud licences. The source filters the collector and appends the application registry only. In P18 the operation retains its existing 501. [Application metrics][app] · [OBS-08](https://github.com/weaveplatform/artifactweave/issues/2355)

**[S]** `MetricsAPIResource.java:getAppOpenMetrics` carries the same `system:metrics:r` annotation as the full endpoint. `web/rest/src/main/java/org/artifactory/rest/filter/AllowedPermissionScope.java` describes how the role and token scope act as alternatives. **[I]** Whether the SaaS ingress admits a non-admin caller bearing such a token needs [a Cloud capture](#application-scope).

## 6. Distribution

**[D]** `GET /distribution/api/v1/metrics` returns `text/plain`. The service reference requires system metrics read permission. Invalid credentials receive 401, insufficient permission 403. Both schemas specify JSON and allow `errors[]`, `detail`, `message` and `status_code`; the reference gives no literal body. Its table names 31 metrics. The documented histogram bucket thresholds are 10, 50, 100, 500, 1000, 5000, 10000, 50000 and +Inf. [Distribution reference][dist]

**[I]** Mapping the permission to `system:metrics:r` for a non-administrator, either exact refusal body and a disabled response of 200 with an empty body are P18 fallbacks, pending [a Distribution capture](#distribution-access). The reference describes dimensions semantically (per request type, status and package type) without prescribing their label keys or persistence across restarts. Rows requiring an unresolved label stay unserved under OBS-07's R1 fallback. `none specified` describes the documentation; an OBS-07 unlabelled counter is the local fallback. [Counter capture](#distribution-counters) · [OBS-07](https://github.com/weaveplatform/artifactweave/issues/2371)

The P15 mappings use [bundle creation and deletion](../../internal/releases/core/bundlev1/service.go), [signing](../../internal/releases/core/bundlev1/sign.go), [AQL/path mapping](../../internal/releases/core/bundlev1/rules.go), [bundle and tracker data](../../internal/releases/core/model/distribution.go), [distribution and abort](../../internal/releases/core/distribution/distribute.go), and [remote deletion](../../internal/releases/core/distribution/delete.go). A tracker abort is not a successful distribution. For P18 the owner selected process-lifetime counters for bundles created and artifact bytes signed. Count a bundle when its first local source version commits, even if a received sibling exists. Add bytes on the first committed transition to signed, including create-and-sign. Deletion leaves both totals intact. A count of extant database rows loses prior deletions and cannot supply either cumulative figure. See [OBS-07](https://github.com/weaveplatform/artifactweave/issues/2371).

| Family | Type | Labels | 7.x source | Marker | P15 source | Assignment reason | P18 ticket |
|---|---|---|---|---|---|---|---|
| `jfds_total_number_of_release_bundles_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `bundlev1.Service.Create` knows successful version creation | Count the first committed local source version, once per bundle creation | OBS-07 |
| `jfds_number_of_created_release_bundle_versions_total` | counter | request type (wire key unknown) | [Distribution reference][dist] | **[D]** | `bundlev1.Service.Create` | Origin label required, wire key unknown | not served |
| `jfds_number_of_signed_release_bundle_versions_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `bundlev1.Service.Sign`, including create-and-sign transition | Successful v1 operation | OBS-07 |
| `jfds_number_of_deleted_release_bundle_versions_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `bundlev1.Service.Delete` / `DeleteAll`, count removed versions | Successful v1 operation | OBS-07 |
| `jfds_size_of_release_bundle_versions_in_bytes_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `bundlev1.Service.Sign` and `model.BundleArtifact.Size` | On the first committed transition to signed, add the artifact sizes once | OBS-07 |
| `jfds_number_of_artifacts_in_release_bundle_version_max` | gauge | none specified | [Distribution reference][dist] | **[D]** | `bundlev1.Service.Create`, frozen artifact list length | Maximum over observed versions | OBS-07 |
| `jfds_number_of_artifacts_in_release_bundle_version_bucket` | histogram | le (histogram convention) | [Distribution reference][dist] | **[D]** | `bundlev1.Service.Create`, frozen artifact list length | Wire bucket sample of the `jfds_number_of_artifacts_in_release_bundle_version` family. Observe once per created version using the documented boundaries. | OBS-07 |
| `jfds_number_of_artifacts_in_release_bundle_version_per_package_type_total` | counter | package type (wire key unknown) | [Distribution reference][dist] | **[D]** | none | Frozen artifacts have path and size but lack package type | not served |
| `jfds_number_of_artifactory_queries_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `bundlev1.Service.resolve`, AQL clauses in `model.BundleSpec` | Successful v1 operation | OBS-07 |
| `jfds_number_of_queries_with_additional_properties_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `model.BundleQuery.AddedProps` on successful create | Successful v1 operation | OBS-07 |
| `jfds_number_of_queries_with_path_mapping_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `model.BundleQuery.Mappings` on successful create | Successful v1 operation | OBS-07 |
| `jfds_number_of_path_mapping_based_on_last_promotion_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Release Bundle v2 is P24 | not served |
| `jfds_number_of_modifications_of_path_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `bundlev1.Assemble`, `model.BundleArtifact.SourcePath` / `TargetPath` | P15 records materialization edits, not a separately confirmed distribution-phase modification | not served |
| `jfds_number_of_modifications_of_repo_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `bundlev1.Assemble`, `model.BundleArtifact.SourcePath` / `TargetPath` | P15 records materialization edits, not a separately confirmed distribution-phase modification | not served |
| `jfds_distribution_build_info` | gauge | version/revision (wire keys unknown) | [Distribution reference][dist] | **[D]** | `distribution.Version` only | No Distribution revision or sourced wire keys | not served |
| `jfds_total_number_of_distribution_requests_total` | counter | none specified | [Distribution reference][dist] | **[D]** | `distribution.Distributor.Distribute` after tracker creation | Successful v1 operation | OBS-07 |
| `jfds_total_number_of_distribution_requests_v2_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Release Bundle v2 is P24 | not served |
| `jfds_total_number_of_distribution_requests_with_project_v2_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Release Bundle v2 is P24 | not served |
| `jfds_number_of_distribution_requests_per_trigger_type_total` | counter | trigger type (wire key unknown) | [Distribution reference][dist] | **[D]** | `distribution.Distributor.Distribute` | API starts observable, wire label key unknown | not served |
| `jfds_total_number_of_exports_requests_v2_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Release Bundle v2 is P24 | not served |
| `jfds_number_of_distributions_per_status_total` | counter | status (wire key unknown) | [Distribution reference][dist] | **[D]** | `model.DistributionTracker`, completed/failed transitions | Tracker outcomes exist, wire key unknown | not served |
| `jfds_number_of_distributions_per_status_v2_total` | counter | status (wire key unknown) | [Distribution reference][dist] | **[D]** | none | Release Bundle v2 is P24 | not served |
| `jfds_number_of_exports_per_status_v2_total` | counter | status (wire key unknown) | [Distribution reference][dist] | **[D]** | none | Release Bundle v2 is P24 | not served |
| `jfds_number_of_remote_deletion_requests_per_trigger_type_total` | counter | trigger type (wire key unknown) | [Distribution reference][dist] | **[D]** | `distribution.Distributor.Delete` | Remote-delete action exists, wire key unknown | not served |
| `jfds_number_of_remote_deletion_requests_per_trigger_type_v2_total` | counter | trigger type (wire key unknown) | [Distribution reference][dist] | **[D]** | none | Release Bundle v2 is P24 | not served |
| `jfds_number_of_approved_distributions_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Xray decision is P26 | not served |
| `jfds_number_of_approved_distributions_v2_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Xray decision is P26 | not served |
| `jfds_number_of_xray_scan_result_not_allowed_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Xray decision is P26 | not served |
| `jfds_number_of_rejected_distributions_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Xray decision is P26 | not served |
| `jfds_number_of_rejected_distributions_v2_total` | counter | none specified | [Distribution reference][dist] | **[D]** | none | Xray decision is P26 | not served |
| `jfds_number_of_api_requests_per_endpoint_total` | counter | endpoint (wire key unknown) | [Distribution reference][dist] | **[D]** | none | No sourced bounded Distribution endpoint-label set | not served |

## 7. Workers

**[D]** The guide gives `/workers/api/v1/metrics` and the ten names below. It specifies milliseconds for the CPU and wall time totals, and octets for the memory gauge. The per-tenant failure-event description establishes a tenant dimension but gives no label key. It names no worker dimension. [Worker Metrics][guide]

**[S]** JFrog's tagged Worker chart configures `/worker/api/v1/metrics` and `/router/api/v1/metrics`, plus `/observability/api/v1/metrics` when enabled. The optional monitor defaults off, routes through port 8082 by default, and uses a bearer token. [ServiceMonitor][chart] · [values][values]

**[I]** Neither the active ingress alias nor per-worker labels and test-run inclusion have been observed. P18 uses aggregates with sourced semantics for the assigned rows, keeps the bounded worker dimensions under its own names, and serves them on the Artifactory scrape. This follows the [OBS-06 contract](https://github.com/weaveplatform/artifactweave/issues/2354); [worker API fragments](../../api/src/worker) contain no metrics operation. Local readings are from the [execution engine](../../internal/workers/core/execute/engine.go), [run measurements](../../internal/workers/core/model/run.go) and [worker definitions](../../internal/workers/core/model/worker.go). [Workers capture](#workers-route-and-labels)

| Family | Type | Name below Worker 1.203.0 | Labels | 7.x source | Marker | Local quantity | P18 ticket |
|---|---|---|---|---|---|---|---|
| `jfwks_execution_count_count` | counter | `jfwks_execution_count_total` | unknown | [Worker Metrics][guide] | **[D]** | `execute.Engine` completed runs | OBS-06 |
| `jfwks_execution_cpu_time_count` | counter | `jfwks_execution_cpu_time_total` | unknown | [Worker Metrics][guide] | **[D]** | `model.RunOutput.CPU`, milliseconds | OBS-06 |
| `jfwks_execution_failure_count` | counter | no rename documented | unknown | [Worker Metrics][guide] | **[D]** | `execute.Engine` failed runs | OBS-06 |
| `jfwks_execution_failure_event_count` | counter | `jfwks_execution_failure_event_total` | per tenant, key unknown | [Worker Metrics][guide] | **[D]** | none (tenant dimension) | not served |
| `jfwks_execution_memory_count` | gauge | `jfwks_execution_memory_total` | unknown | [Worker Metrics][guide] | **[D]** | `model.RunOutput.PeakHeap` measures a peak, not accumulated octets | not served |
| `jfwks_execution_processing_count` | gauge | no rename documented | unknown | [Worker Metrics][guide] | **[D]** | `execute.Engine` admitted but unfinished runs | OBS-06 |
| `jfwks_execution_success_count` | counter | no rename documented | unknown | [Worker Metrics][guide] | **[D]** | `execute.Engine` successful runs | OBS-06 |
| `jfwks_execution_reruns_count` | counter | `jfwks_execution_reruns_total` | unknown | [Worker Metrics][guide] | **[D]** | none (no matching rerun count) | not served |
| `jfwks_execution_time_count` | counter | `jfwks_execution_time_total` | unknown | [Worker Metrics][guide] | **[D]** | `model.RunOutput.Ran`, milliseconds | OBS-06 |
| `jfwks_workers_count_total` | gauge | no rename documented | unknown | [Worker Metrics][guide] | **[D]** | `model.Worker` saved definitions | OBS-06 |

## 8. Black spots

These are the live comparisons for [P19, issue #216](https://github.com/weaveplatform/artifactweave/issues/216). The comparisons below refer to the archive, API references and chart evidence in [Sources](#sources).

### Wire format

**[I]** Save raw bytes for empty and populated Artifactory full and app scrapes on the same latest 7.x version. Capture multiple collectors, collector versus Spring boundaries, TYPE/HELP/UPDATED ordering, numeric notation, timestamps, blank lines, line endings across platforms and every EOF. Compare two scrapes with unchanged data.

### Response headers

**[I]** Capture the exact successful and disabled Content-Type, including every parameter, separately for Artifactory and Distribution. Record the Accept header and version.

### Effective enablement

**[I]** Record a fresh install's defaults, then toggle shared.metrics.enabled, artifactory.database.metrics.enabled and service YAML and system-property artifactory.metrics.enabled one at a time and in conflicting combinations. Scrape before and after restart and after one collection interval.

### Artifactory authorization

**[I]** Compare anonymous, invalid credentials, an unprivileged user, an administrator and a system:metrics:r-only token at the full endpoint. Keep status and redacted complete JSON, including key presence and message literals. Who is admitted is settled from source (section 1); only the refusal bodies are open.

### Installed families

**[I]** Inventory a fresh installation and a populated installation with outbound repositories, storage, federation, projects, package activity, GC, JDBC, JVM/Micrometer and Jersey. Collect type, spelling, labels, units, provider eligibility and default presence for every section 4 row marked inferred or unknown. Exercise conditional and service-supplied providers, including request/query rate limiting; check the provider-only suffixes and the missing federation type. Compare actual JFrog figures against the proposed local HTTP and Go mappings. Exclude local-only P18 names from JFrog capture expectations.

### Application scope

**[I]** On Cloud, compare application and full scrape access using an administrator and a non-admin system:metrics:r-only token. Record refusals, returned families, tenant gating and formatting.

### Distribution access

**[I]** Exercise the Distribution endpoint as administrator, unprivileged user, scoped token, invalid token and anonymous caller. Record exact refusal statuses and redacted bodies. Disable metrics, restart and record its status, headers and byte count.

### Distribution counters

**[I]** Observe a v1 create/sign/delete/distribute/abort/remote-delete sequence and restart. Capture label keys and values for request origin, package type, status and version information, histogram samples, units, and persistence. Include deleting the last version to distinguish an event total from present bundle/byte counts.

### Workers route and labels

**[I]** Check both singular and plural Workers URLs through the router with a metrics-scoped token. Run two named workers, one unsaved test, a success, a failure and a rerun. Record exact labels, names, types, units, aggregate versus per-worker samples and version-specific aliases.

## Decisions for P18

| ID | Question | Answer | Marker | Used by |
|---|---|---|---|---|
| M1 | Which format does Artifactory return? | The complete response combines a provider-specific collector and optional OpenMetrics 1.0 registry streams. A uniform wire grammar is unresolved. Apply R1 to the P18 stream: HELP then TYPE then samples, LF, no UPDATED, sample timestamps or EOF. | **[I]** | OBS-02 |
| M2 | Which Content-Type? | Both references declare text/plain. Pending exact deployed parameters, P18 uses `text/plain; version=0.0.4; charset=utf-8` on both endpoints as specified by OBS-02. | **[I]** | OBS-02, OBS-03, OBS-07 |
| M3 | Which setting and default? | The source checks service YAML or the system property with a true default. Full packaged precedence remains open. Set artifactweave `metrics.enabled` true by default. | **[I]** | OBS-02 |
| M4 | What does disabled Artifactory return? | Authorized caller: 200 with an empty body, from the source guard and the REST response builder in sections 1 and 3. | **[S]** | OBS-03 |
| M5 | Which Artifactory families? | Section 4 assigns individual evidenced names to their data. The Jersey timer dimensions and Tomcat MBeans do not match Go's all-service HTTP middleware. Use the three local HTTP rows; use the local runtime and process rows for OBS-04. Default installations still need an inventory. | **[I]** | OBS-03, OBS-04, OBS-05, OBS-06 |
| M6 | Which Distribution permission, refusals and disabled answer? | System metrics read permission; 401/403 JSON. Pending captures, use OBS-07's administrator/scoped-token authorization, Distribution error envelope and disabled 200/empty fallback. | **[I]** | OBS-07 |
| M7 | Which Distribution families? | The 31 names and documented types are in section 6. Serve only rows assigned to OBS-07, with a P15 source and supported dimensions. P18 counts first committed bundle creation and first signing of each version as process-lifetime events; deletion does not subtract. | **[D]** | OBS-07 |
| M8 | Where are per-worker figures served, and under which names? | Guide plural and chart singular paths disagree, worker labels remain unverified. Assign only the aggregate Workers rows in section 7. Publish per-worker dimensions under artifactweave names on the Artifactory scrape in P18. | **[I]** | OBS-06 |

Where M1 is [I] or silent on a detail, write Prometheus text exposition format 0.0.4: `# HELP` and `# TYPE` lines, no sample timestamps, `\n` line ends. The output must parse with the Prometheus text parser.

A JFrog name is written only where the name list gives it an [S], [D], [KB] or [J] source and an artifactweave data source. A JFrog family with no data is not written. artifactweave's own families are `artifactweave_*`.

`metrics.enabled` defaults to true unless M3 records a different effective 7.x default.

200 with an empty body unless M4 records otherwise.
