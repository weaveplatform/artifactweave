# Monitoring and health

Status: P18 operator guide.

## Health probes

All paths below use GET and accept requests without credentials. Each database
or binary-store check has a five-second timeout. A probe that checks both
stores checks the database first. The binary-store check reaches the hot store
using a known digest. It checks that the store answers, even if the object is
absent. Use the Artifactory liveness probe for container restarts and its
readiness probe for load-balancer admission. Restarting the process cannot
restore an unavailable database or blob store.

| Path | Purpose | Credentials | Healthy answer | Unhealthy answer |
| --- | --- | --- | --- | --- |
| `/artifactory/api/system/ping` | Database and hot binary-store reachability | None | 200, plain `OK` | 500, plain reason |
| `/artifactory/api/v1/system/readiness` | Database and hot binary-store reachability | None | 200, `{"code":"OK"}` | 500, reason in the Artifactory error body |
| `/artifactory/api/v1/system/liveness` | Process is serving | None | 200, `{"code":"OK"}` | No response if the process has stopped |
| `/access/api/v1/system/ping` | Database reachability | None | 200, plain `OK` | 500, plain reason |
| `/access/api/v1/system/readiness` | Database reachability | None | 200, `{"code":"OK"}` | 500, reason in the Access error body |
| `/access/api/v1/system/liveness` | Process is serving | None | 200, `{"code":"OK"}` | No response if the process has stopped |
| `/router/api/v1/system/health` | Router, Artifactory and Access status | None | 200, each entry `HEALTHY` with message `OK` | 503, router `UNHEALTHY_PEER` and affected services `UNHEALTHY` with a reason |
| `/router/api/v1/system/readiness` | Database and hot binary-store reachability | None | 200, `{"code":"OK"}` | 500, reason in the Artifactory error body |
| `/router/api/v1/system/liveness` | Process is serving | None | 200, `{"code":"OK"}` | No response if the process has stopped |
| `/worker/api/v1/system/liveness` | Process is serving the Worker probe | None | 200, plain `OK` | No response if the process has stopped |
| `/worker/api/v1/system/readiness` | Workers service can reach its store and run helpers | None | 200, plain `OK` | 503, `workers are not ready` |

When a database or binary-store check fails, the public reason is
`The database is not available` or `The binary store is not available`. The
access log retains the cause. Router health identifies Artifactory and Access
as services and includes the node ID, state and message for each entry.

## Shutdown and draining

On SIGTERM the server immediately withdraws readiness. Artifactory, Access and
Router readiness return 500 with the message `The server is shutting down` in
their usual error bodies. The two pings return 500 with that reason in plain text.
Workers readiness returns 503 with `workers are not ready`. Liveness stays
healthy while the listener serves. Router health continues to check its stores.

1. Set `server.shutdown_delay` so the load balancer can observe failed readiness
   and stop routing new traffic. The default delay is `0s`.
2. On SIGTERM the readiness failures begin. The listener stays open for the
   configured delay, then closes. Requests already in flight get up to
   `server.drain_timeout` beyond that point, `10s` by default.
3. The process cancels and closes requests that overrun the drain. Runtime
   cleanup, including mirror commits and Worker helpers, gets another
   `server.drain_timeout`. A clean stop exits with code 0. A drain or cleanup
   failure exits with an error.

Set the supervisor's termination grace period longer than
`server.shutdown_delay` plus twice `server.drain_timeout`.
[Server settings](configuration-reference.md#application-configuration-keys) ·
[Stop and restart](install.md#stop-and-restart).

## Metrics endpoints

| Path | Required permission | Content type | Collection disabled |
| --- | --- | --- | --- |
| `GET /artifactory/api/v1/metrics` | Administrator or an authenticated token with `system:metrics:r` | `text/plain; version=0.0.4; charset=utf-8` | 200 with an empty body for an authorized request |
| `GET /distribution/api/v1/metrics` | Administrator or an authenticated token with `system:metrics:r` | `text/plain; version=0.0.4; charset=utf-8` | 200 with an empty body for an authorized request |

Artifactory serves the HTTP, storage, work, scheduler, Workers and outbound TLS
families below. Distribution serves only the `jfds_` families. Missing or
invalid authentication receives 401. A credential without the required
permission receives 403.
[Configuration](configuration-reference.md#application-configuration-keys).

Set `AW_URL` to the registry base URL and `AW_TOKEN` to a metrics credential.

```sh
curl -fsS -H "Authorization: Bearer $AW_TOKEN" "$AW_URL/artifactory/api/v1/metrics"
```

To scrape both endpoints, add a job for each path. Set `targets` to the TLS
endpoint and mount a protected file containing the bearer token.

```yaml
scrape_configs:
  - job_name: artifactweave-artifactory
    scheme: https
    metrics_path: /artifactory/api/v1/metrics
    authorization:
      credentials_file: /etc/prometheus/secrets/artifactweave
    static_configs:
      - targets: [registry.example.com]
  - job_name: artifactweave-distribution
    scheme: https
    metrics_path: /distribution/api/v1/metrics
    authorization:
      credentials_file: /etc/prometheus/secrets/artifactweave
    static_configs:
      - targets: [registry.example.com]
```

## Metric families

Each row names a Prometheus family. Histograms also export `_bucket`,
`_count` and `_sum` samples, with `le` on each bucket. A dash means no
ordinary labels. Repository keys and package types may be labels where listed,
while repository paths and principals are excluded. When the telemetry SDK
aggregates excess cardinality, the exporter marks its aggregate with
`otel_metric_overflow="true"`. Series may be absent until the code first
records an event or successfully collects a sample.

### HTTP requests and work queue

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `artifactweave_http_server_requests_total` | Counter | `service`, `method`, `status` | Completed requests by code or `aborted` if the stream ended before a response. |
| `artifactweave_http_server_request_duration_seconds` | Histogram | `service`, `method`, `status_class` | Request duration by response class or `aborted`. |
| `artifactweave_http_server_active_requests` | Gauge | `service` | Requests in flight. |
| `artifactweave_work_runs_total` | Counter | `kind`, `outcome` | Completed attempts to run persistent work. |
| `artifactweave_work_items` | Gauge | `kind`, `state` | Counts of pending, leased and parked items. |
| `artifactweave_work_oldest_pending_seconds` | Gauge | `kind` | Age of the oldest pending item by work kind. Zero means there are no pending items for a reported kind. |

### Storage and repositories

Storage samplers use `metrics.collect_interval`. A failed sample retains the
previous values, while sample age keeps increasing.

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `jfrt_stg_summary_checkpoint_binaries_total` | Gauge | — | Number of binaries in the storage summary. |
| `jfrt_stg_summary_checkpoint_binaries_size_bytes` | Gauge | — | Binary bytes in the storage summary. |
| `jfrt_stg_summary_checkpoint_time_total` | Gauge | — | Last successful sample time as Unix milliseconds. |
| `jfrt_stg_summary_files_total` | Gauge | — | Number of stored artifact items. |
| `jfrt_stg_summary_folders_total` | Gauge | — | Number of folder items. |
| `jfrt_stg_summary_size_bytes` | Gauge | — | Total artifact bytes. |
| `artifactweave_storage_items` | Gauge | — | All item records in the summary. |
| `artifactweave_storage_sample_age_seconds` | Gauge | — | Seconds since the last successful storage sample. |
| `jfrt_repo_by_type_total` | Gauge | `type`, `package` | Repository count grouped by configured class and package type. |
| `jfrt_stg_summary_repo_count_total` | Gauge | `type`, `package` | Repository count grouped by storage type and package type. A remote cache contributes to `CACHE`. |
| `jfrt_stg_summary_repo_files_total` | Gauge | `type`, `package` | Sum of files in the storage group. |
| `jfrt_stg_summary_repo_folders_total` | Gauge | `type`, `package` | Sum of folders in the storage group. |
| `jfrt_stg_summary_repo_size_bytes` | Gauge | `type`, `package` | Sum of bytes in the storage group. |
| `jfrt_stg_summary_repo_max_files_total` | Gauge | `type`, `package` | Largest repository file count in the group. |
| `jfrt_stg_summary_repo_max_folders_total` | Gauge | `type`, `package` | Largest repository folder count in the group. |
| `jfrt_stg_summary_repo_max_size_bytes` | Gauge | `type`, `package` | Largest repository byte count in the group. |

### Database pool

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `jfrt_db_connections_active_total` | Gauge | — | Connections in use. |
| `jfrt_db_connections_idle_total` | Gauge | — | Open idle connections. |
| `jfrt_db_connections_max_active_total` | Gauge | — | Database pool maximum. Zero denotes an unlimited pool. |
| `artifactweave_db_connections_wait_total` | Counter | — | Number of waits for a connection. |
| `artifactweave_db_connections_wait_duration_seconds_total` | Counter | — | Total time spent waiting for connections. |

### Garbage collection

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `artifactweave_gc_passes_total` | Counter | `outcome` | Passes marked `completed`, `failed` or `skipped`. |
| `artifactweave_gc_pass_duration_seconds` | Histogram | — | Elapsed time of passes that ran. |
| `artifactweave_gc_blobs_deleted_total` | Counter | — | Indexed and orphan blobs deleted by passes. |
| `artifactweave_gc_bytes_freed_bytes_total` | Counter | — | Bytes freed during passes. |
| `artifactweave_gc_trash_purged_total` | Counter | — | Trash entries purged during passes. |
| `artifactweave_gc_uploads_reaped_total` | Counter | — | Uploads reaped during passes. |

### Disk and process

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `app_disk_used_bytes` | Gauge | — | Used bytes on the data directory's filesystem, when measurable. |
| `app_disk_free_bytes` | Gauge | — | Available bytes on that filesystem. |
| `artifactweave_runtime_heap_in_use_bytes` | Gauge | — | Go heap bytes in use. |
| `artifactweave_runtime_heap_limit_bytes` | Gauge | — | Go runtime memory limit. |
| `artifactweave_runtime_goroutines` | Gauge | — | Current Go goroutines. |
| `artifactweave_runtime_processors` | Gauge | — | Logical CPUs available to the process at startup. |
| `artifactweave_runtime_gc_pause_seconds_total` | Counter | — | Accumulated Go garbage-collector pause time. |
| `artifactweave_process_start_time_seconds` | Gauge | — | Process start time as Unix seconds. |
| `artifactweave_process_cpu_seconds_total` | Counter | — | Process CPU seconds on Linux and macOS. |
| `artifactweave_process_resident_memory_bytes` | Gauge | — | Resident process bytes on Linux. |
| `artifactweave_process_open_fds` | Gauge | — | Open file descriptors on Linux. |

### Upstream, remote cache and blob store

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `artifactweave_upstream_requests_total` | Counter | `repo`, `outcome` | HTTP exchanges by response class or failure, including origin HEAD probes and redirects. |
| `artifactweave_upstream_request_duration_seconds` | Histogram | `repo` | Time to upstream response headers or failure. |
| `artifactweave_upstream_active_requests` | Gauge | `repo` | Upstream exchanges waiting for headers. |
| `artifactweave_remote_cache_reads_total` | Counter | `repo`, `result` | Completed cache reads by result. |
| `artifactweave_remote_offline_transitions_total` | Counter | `repo`, `to` | Transitions into or out of assumed offline state. |
| `artifactweave_remote_offline` | Gauge | `repo` | One when the remote is assumed offline, zero while online. |
| `artifactweave_blob_operations_total` | Counter | `tier`, `operation`, `outcome` | Logical hot or cold store calls, counted once outside any mirror fan-out. |
| `artifactweave_blob_operation_duration_seconds` | Histogram | `tier`, `operation` | Duration of a logical store call. |
| `artifactweave_blob_bytes_read_bytes_total` | Counter | `tier` | Bytes delivered through readers, recorded on close. |
| `artifactweave_blob_bytes_written_bytes_total` | Counter | `tier` | Bytes accepted by upload appends, including resumed uploads. |

### Scheduler

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `artifactweave_schedule_fires_total` | Counter | `kind` | Scheduled occurrences enqueued. |
| `artifactweave_schedule_runs_total` | Counter | `kind`, `outcome` | Dispatch outcomes. |
| `artifactweave_schedule_run_duration_seconds` | Histogram | `kind` | Handler execution time. |
| `artifactweave_schedule_lag_seconds` | Histogram | `kind` | Time from the scheduled fire to handler start. |

### Workers

Saved definitions refresh at `metrics.collect_interval`. Unsaved executions
use `_unsaved` for the `worker` label. Saved keys beginning with an underscore
gain one leading underscore. Test runs contribute to the local families only.

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `artifactweave_workers_executions_total` | Counter | `worker`, `action`, `trigger`, `outcome` | Execution outcomes, including bounded failure categories. |
| `artifactweave_workers_skipped_total` | Counter | `action`, `reason` | Workers skipped before admission. |
| `artifactweave_workers_execution_duration_seconds` | Histogram | `worker` | Time spent executing on a helper. |
| `artifactweave_workers_execution_queued_seconds` | Histogram | `worker` | Time spent waiting for a helper. |
| `artifactweave_workers_execution_cpu_seconds_total` | Counter | `worker` | Measured CPU time of the helper execution. |
| `artifactweave_workers_execution_peak_heap_bytes` | Gauge | `worker` | Last reported peak heap for the Worker. |
| `artifactweave_workers_saved` | Gauge | `state` | Saved definitions by enabled, disabled or blocked state. |
| `artifactweave_workers_before_action_duration_seconds` | Histogram | `action`, `decision` | Duration of the before-action gate by its final decision. |
| `jfwks_execution_count_count` | Counter | — | Completed executions, excluding tests. |
| `jfwks_execution_success_count` | Counter | — | Successful executions, excluding tests. |
| `jfwks_execution_failure_count` | Counter | — | Failed executions, excluding tests. |
| `jfwks_execution_processing_count` | Gauge | — | Executions in progress, excluding tests. |
| `jfwks_execution_cpu_time_count` | Counter | — | Total measured Worker CPU milliseconds, excluding tests. |
| `jfwks_execution_time_count` | Counter | — | Total Worker execution milliseconds, excluding tests. |
| `jfwks_workers_count_total` | Gauge | — | Total saved Worker definitions. |

### Distribution

These process-local instruments describe events at successful source operations.
A tracker count means the Distribution request was accepted and created a
tracker. It does not establish successful delivery to every target.

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `jfds_total_number_of_release_bundles_total` | Counter | — | First successful local source version created for a bundle name. |
| `jfds_number_of_signed_release_bundle_versions_total` | Counter | — | Source versions signed. |
| `jfds_number_of_deleted_release_bundle_versions_total` | Counter | — | Source versions deleted. |
| `jfds_size_of_release_bundle_versions_in_bytes_total` | Counter | — | Artifact bytes in signed source versions. |
| `jfds_number_of_artifactory_queries_total` | Counter | — | AQL queries used to create source versions. |
| `jfds_number_of_queries_with_additional_properties_total` | Counter | — | Successful creation queries that add properties. |
| `jfds_number_of_queries_with_path_mapping_total` | Counter | — | Successful creation queries with path mappings. |
| `jfds_total_number_of_distribution_requests_total` | Counter | — | Requests creating a Distribution tracker. |
| `jfds_number_of_artifacts_in_release_bundle_version` | Histogram | — | Artifact counts per successfully created source version. |
| `jfds_number_of_artifacts_in_release_bundle_version_max` | Gauge | — | Highest artifact count observed for a created source version. |

### Outbound TLS revocation

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `artifactweave_outbound_tls_refusals_total` | Counter | `family`, `reason` | Outbound TLS connections refused by the local CRL check. |
| `artifactweave_outbound_tls_crl_reload_failures_total` | Counter | — | Refused reloads of the configured file set. |
| `artifactweave_outbound_tls_crl_next_update_timestamp_seconds` | Gauge | `index` | Next update time for the loaded CRL in Unix seconds. |

## What to alert on

- Alert when the ingress readiness probe fails. Check router health and the
  access log to distinguish dependency failures from a stopping process.
- Compare `jfrt_db_connections_active_total` to a nonzero pool maximum and
  track increases in `artifactweave_db_connections_wait_total`. Choose a
  threshold for your load.
- Investigate a remote whose `artifactweave_remote_offline` stays at one or
  whose transitions increase repeatedly.
- Track `artifactweave_work_oldest_pending_seconds` by kind alongside
  `artifactweave_schedule_lag_seconds`. An increasing age or lag means work is
  falling behind. Choose a threshold for your load.
- Track 429 outcomes in `artifactweave_http_server_requests_total` by service
  and inspect any `Retry-After` returned to callers. A 503 from admission
  indicates budget storage failed or exceeded its deadline. The status metric
  includes other sources of 503, so check the client answer and access logs.
- Track `app_disk_free_bytes` for the data filesystem and
  `artifactweave_storage_sample_age_seconds` for stale storage reporting.
  Choose thresholds for your load and storage growth.
- Alert on sustained increases in
  `artifactweave_gc_passes_total{outcome="failed"}` and use the log to identify
  the failed operation.
- Investigate `outbound TLS connection refused` and
  `outbound TLS CRL reload refused`. [Certificate revocation lists](configuration-reference.md#certificate-revocation-lists).

## Limits an operator will see

| Client symptom | Settings and interpretation |
| --- | --- |
| Connection ends while request headers are incomplete | `server.read_header_timeout` bounds the time to read the headers before an API handler runs. The server may close the connection without an application error response. |
| Idle keep-alive closes | `server.idle_timeout` controls time waiting for another request. An idle close has no application response. |
| HTTP 431 | `server.max_header_bytes` caps the header read, including the request line. Go allows 4,096 bytes of buffer slack. This happens before application admission. |
| HTTP 408 while receiving a bounded body | `server.body_timeout` starts at the first read. Management JSON and release imports close the connection on expiry. AQL and Git LFS batch return 400. Streaming artifact uploads remain exempt. |
| HTTP 413 for a management request | `server.management_body_limit` bounds management JSON and release-bundle archive imports. Artifact uploads remain streaming, and individual protocol limits apply separately. |
| HTTP 429 with `Retry-After` | The relevant `api.*_per_minute` allowance or process or expensive-operation concurrency limit was reached. `RateLimit` and `RateLimit-Policy` appear when admission evaluated a rate policy. A refusal at the process concurrency gate has only `Retry-After: 1`. |
| HTTP 503 with `Retry-After: 1` from admission | Budget storage was unavailable, reached its configured key limit or exceeded `api.budget_timeout`. Retry after the indicated delay. |

The authorized metrics scrapes bypass process permits and the global and
principal budgets, but still spend the authentication allowance. Health
probes have their own exempt admission class.
[Application configuration keys](configuration-reference.md#application-configuration-keys) ·
[API reliability and headers](../research/decisions/0043-api-reliability.md#rate-headers-and-retry-after).

## Logs

`log.format` chooses JSON or text. The request access record includes
`method`, `path`, `status`, `bytes`, `duration`, `request_id` and, for a
verified request, `user`. It omits credentials. Use the request ID to
correlate the access record with a reverse proxy's logs or a server error.
[Request cancellation diagnostics](configuration-reference.md#request-cancellation-diagnostics).

## Not included

- Application-specific metrics, externally gathered cloud logs and support
  bundles are tracked in [P38](../implementation/plan.md#p38-operations-and-external-integrations).
- Deployment-wide operational state for multiple registry processes belongs
  to [P35](../implementation/plan.md#p35-high-availability).
- The metrics endpoint provides Prometheus text. A tracing exporter and
  packaged dashboards or alerting rules are outside this release.
