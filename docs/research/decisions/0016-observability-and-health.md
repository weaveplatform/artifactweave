# 0016: Observability and health

Status: Proposed

Implementation status (2026-12-15): **delivered in P18, application metrics owned by P38** ([metrics contract](../41-open-metrics-7x.md)). The server provides health probes, structured logs and Artifactory and Distribution scrapes. P19 owns wire confirmation.

Checked against: Artifactory 7.161.32; audited against KB, Jira and client sources on
2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)). **[KB]** marks
a JFrog KB article, as in the [research README](../README.md#target-version-and-sources).

## Context

Clients and orchestrators probe Artifactory through several health endpoints
(`/api/system/ping`, `/api/v1/system/readiness` and `liveness`,
`/access/api/v1/system/ping`, `readiness` and `liveness`, `/router/api/v1/system/health`,
`readiness` and `liveness`). Operators expect metrics
and structured logs. hostweave's decision 0015 defined a telemetry seam with no-op
defaults and test recorders.

## Decision

All documented health endpoints are served with their documented bodies and status codes,
and each probe checks what its service needs
([#403](https://github.com/weaveplatform/artifactweave/issues/403); research 06,
[system endpoints](../06-system-configuration-and-descriptor.md#system-endpoints)):
- `GET /artifactory/api/system/ping` answers `OK` while the database and the binary store
  answer, and 500 with the reason as plain text otherwise
  ([ping](https://docs.jfrog.com/administration/reference/artifactoryping.md): "500":
  "Internal Server Error"). The 7.161.26 `PingResource` checks storage and Access
  **[S]**. `GET /access/api/v1/system/ping`
  checks the database alone.
- `GET /artifactory/api/v1/system/readiness` answers `{"code":"OK"}` while the database and
  the binary store answer, and 500 otherwise, with the reason in the Artifactory error
  envelope ([readiness](https://docs.jfrog.com/administration/reference/getreadinessprobe.md):
  "Returns HTTP error code with reason if not working properly"). The failure body is
  **[I]**: no page shows one.
- The liveness probes answer `{"code":"OK"}` while the process serves requests and check no
  store: an orchestrator restarts a container whose liveness fails, and a restart brings
  back no database or bucket. 7.x documents a 500 for liveness as for readiness
  ([liveness](https://docs.jfrog.com/administration/reference/getlivenessprobe.md)).
  Its service can fail liveness after sustained unready state **[S]**.
- `GET /router/api/v1/system/health` gives the router and each service a `node_id`, `state`
  and `message`, and names the services by the stored instance id as `jfrt@<uuid>` and
  `jfac@<uuid>`, the id `service_id` returns and the token issuer carries. Access (`jfac`)
  needs the database and Artifactory (`jfrt`) the database and the binary store. A service
  whose probe fails is `UNHEALTHY` with the reason as its message, the router is then
  `UNHEALTHY_PEER`, and the answer is 503. These fields, the 503 and `UNHEALTHY_PEER` come
  from the search-indexed copy of the removed reference page, and the ids from a **[KB]**
  [sample response](https://jfrog.com/help/r/artifactory-how-to-use-artifactory-health-check/sample-response-for-health-check-on-artifactory-ha).
  Which entry carries which unhealthy state, the `OK` message of a healthy entry, and
  `node_id` being the host name, as for a node with no configured id, are **[I]**.
- `/router/api/v1/system/readiness` and `liveness` and `/access/api/v1/system/readiness` and
  `liveness` answer without credentials, because JFrog's Helm charts, Wingman and the secret
  rotator poll them through the public URL
  ([jfrog/charts `stable/artifactory/values.yaml`](https://github.com/jfrog/charts/blob/master/stable/artifactory/values.yaml),
  [jfrog-secret-rotator-lambda `lambda_function.py`](https://github.com/jfrog/jfrog-secret-rotator-lambda/blob/main/secret-rotator/lambda_function.py)).
  They answer as Artifactory's probes do: the router is ready while both of its services
  are, and Access while the database answers. No page documents them, so their bodies are
  **[I]**.

**Readiness while draining.** A stop signal immediately withdraws readiness. Artifactory, Access
and Router readiness answer 500 in their usual envelopes. The Artifactory and
Access pings answer 500 in plain text. All five say “The server is shutting down”
without reading a store. We keep the documented readiness failure status **[D]**
instead of adding 503. Workers readiness retains its own 503 “workers are not
ready”. All four liveness probes stay at 200 and router health continues to
check the stores. These precise stopping responses are **[I]** for 7.x.
The listener still serves ordinary traffic for `server.shutdown_delay` (default
`0s`), then closes. Active requests have `server.drain_timeout` (default `10s`)
to finish before cancellation. Runtime cleanup gets the same budget again.
An equivalent 7.x signal-to-drain budget remains **[I]**.

A store probe reads the instance identity from the database and asks the binary store whether it
holds one blob, the SHA-256 of empty content, each within 5 seconds. The failure reason
names the part that failed, "The database is not available" or "The binary store is not
available", and nothing more, for every caller: the probes answer without credentials, and
a store's own error can carry a database host and user, a file path or a bucket name. The
cause goes to the access log with the request. Whether 7.x's reason text carries such
detail is **[I]**.

`GET /artifactory/api/v1/metrics` serves HTTP request, persistent work-queue, storage,
database pool, garbage collection, disk, Go runtime, process, upstream request,
remote cache, assumed-offline, blob, scheduler and worker metrics in the text format specified by
[research 41](../41-open-metrics-7x.md). An administrator or a token with
`system:metrics:r` receives 200, with an empty body when metrics are disabled. Storage
collection attempts run every `metrics.collect_interval`. A failed collection retains
the last successful sample and the endpoint reports its age.

Upstream calls count each HTTP exchange, including HEAD probes and redirects.
An NTLM upload counts the HEAD and POST sent to the origin and excludes proxy-only 407s.
The remote gauge uses in-memory circuit state and disappears on repository removal.
Counters retain their series until restart. `artifactweave_blob_operations_total`
measures each hot or cold tier outside the mirror. Uploads count accepted bytes on
each append, including after resume. Readers report bytes on close.

Scheduler counters report fires and dispatch outcomes by registered kind, with
histograms for handler time and lag from the scheduled fire. Worker metrics include
the aggregate families assigned in [section 7](../41-open-metrics-7x.md#7-workers),
saved definitions by state, execution outcomes, time in the queue and on the helper,
CPU time, last peak heap, skips and total before-action wait by gate decision.
Test runs appear only in the local worker families.

`GET /distribution/api/v1/metrics` serves release-bundle and distribution metrics
in the same text format and under the same administrator or `system:metrics:r`
permission. Disabled collection returns 200 with an empty body.

Logs are already
`slog` JSON with request ids, and a request that authenticated names its user in its
access log line, never the credential it sent
([#532](https://github.com/weaveplatform/artifactweave/issues/532)). OpenTelemetry instruments record metrics through the configured provider.
The metric seam in `internal/platform/observe` exports the
persistent work queue’s runs, item counts and oldest pending age. `metrics.enabled`
controls collection and `metrics.collect_interval` sets the refresh period for background samplers.

**Cancelled HTTP requests** ([#1816](https://github.com/weaveplatform/artifactweave/issues/1816)).
If an error wraps `context.Canceled` and that HTTP request's context is itself
cancelled, the shared error writer preserves the cause and aborts through the
existing `http.ErrAbortHandler` boundary. It sends no replacement error response.
The access record has `aborted: true`; before any response starts, `status: 0`
and `bytes: 0` mean no response was published, not an HTTP status sent to the
client. A response already started retains its actual status and byte count.
This is artifactweave's local request-reliability policy, not an observation of
Artifactory's wire behavior. An independent backend cancellation while the HTTP
request remains live, an unrelated storage failure, a server deadline and a typed
authentication/authorization refusal retain their existing response classification.
The [operator reference](../../operations/configuration-reference.md#request-cancellation-diagnostics)
explains how to distinguish these records from server failures.

Handlers that select their own error profile use the same request-aware boundary
through `httpkit.WriteErrProfile` ([#1851](https://github.com/weaveplatform/artifactweave/issues/1851)).
Docker's registry and config lookup, package protocol routes, Terraform backend
errors and Chef/Puppet reindex retain their explicit envelopes and fault callbacks.
Matching request cancellation aborts before rendering; a live request's backend cancellation still
renders its genuine server failure. Format policy refusals retain their existing
status, message and registry code.

P12 implements configuration logger POST/DELETE/GET over actual named slog handlers
([#1827](https://github.com/weaveplatform/artifactweave/issues/1827)). Configuration
core owns whole-request validation, current guarded administration, one bounded
session and expiration; `platform/logging` owns only runtime handler decisions.
The existing sink, structured attributes/groups and redaction stay in the record
path at every level. Deletion and expiration reveal the original handler's current
level, and runtime Close restores it and joins every timer callback. A conflicting
POST is refused with 400; replace with DELETE followed by POST, as the primary
[Set API](https://docs.jfrog.com/administration/reference/setloggerdebuglevels)
instructs. Unknown classes have no effect and GET uses the root level. These
process-local controls persist no configuration and are absent after restart.
An internally owned standalone-router logger binding requires an `OnClose`
registrar; without one its logger API remains unavailable and no internal control
or session service is created. Callers drain HTTP, then invoke registered cleanup;
injected logger APIs retain their external ownership, including partial APIs.
All three module API operations require a standalone context: an enclosing
metadata transaction is refused before the logger lock, avoiding a lock cycle
with another call's current-authority transaction.
Naming, effective-level aliases and source distinctions are recorded in
[research 06](../06-system-configuration-and-descriptor.md).

**Not delivered (owner: P35).** P35 owns cross-node
propagation.

**Not delivered (owner: P38).** P38 extends that baseline with application metrics
(`/artifactory/api/v1/metrics/application`), live log and debug controls, lock and
background-task visibility, system information, support bundles (five Artifactory and six Distribution operations)
and cloud log collection. P18 builds no support bundle. P35 supplies
the HA state those operators inspect. P41 qualifies
observability across the expanded platform. The
[capability roadmap](../../implementation/capability-roadmap.md) tracks these obligations.
The two implemented scrapes cover Artifactory and Distribution metrics.

**Request body limits.** JSON management routes use the configured management
body cap. The router guard `TestAccEveryBodyRouteIsBounded` requires evidence
for each exception. An `own` entry names the handler's limit and its test.
A `none` entry names a test that exercises the route with a body that fails
on the first read. A `streaming` entry explains which artifact content is
stored and records any protocol-specific size bound.
The first read starts a single `server.body_timeout` budget for receiving a
bounded body (five minutes by default, `0s` to disable). A stalled management
JSON request receives 408 and the server closes the connection. Finishing
the read clears the deadline so the handler can continue working. Artifact
content can take longer to transfer on slow links. Its readers opt out
through `middleware.ContentBody` and keep their protocol size limits.

**Telemetry sinks.** `POST /artifactory/api/system/usage` and
`POST /jfconnect/api/v1/backoffice/metrics/log` receive the usage reports and metrics that
`jf` and the Terraform providers post ([research 06](../06-system-configuration-and-descriptor.md#system-endpoints)).
Both answer 200 and discard a body of up to 1 MiB. A longer body answers 413 in the
Artifactory error envelope: a declared length over the limit is refused before any of the
body is read, and an undeclared one is read only to the limit
([#431](https://github.com/weaveplatform/artifactweave/issues/431)). The reports the clients
send are well under a kilobyte.

Both sinks answer without credentials, and stay that way until the live check on
[#216](https://github.com/weaveplatform/artifactweave/issues/216) settles what 7.x does.
Whether 7.x requires authentication on `/api/system/usage` is **[I]**:
[RTFACT-22629](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-22629), an open request for
an unauthenticated call-home endpoint, lists the current endpoint as "Auth required", but it
has no fix version and no JFrog staff comment, so it does not settle the question. The
clients only log a failed post, so either answer leaves them working.

**Server limits.** `server.read_header_timeout` defaults to `10s`,
`server.idle_timeout` defaults to `0s` (no idle deadline), and
`server.max_header_bytes` defaults to `1MiB`. The server leaves the
whole-request read timeout and write timeout unset so uploads and downloads
can stream for as long as the client needs. Per-request deadlines belong in
the handlers. [Server limits research](../06-system-configuration-and-descriptor.md#server-limits-and-lifecycle)

## Rationale

Load balancers can stop routing new traffic while requests already routed
still reach a live server. An intentional shutdown must not trigger a restart.
This differs from the [7.161.26 service checks](../06-system-configuration-and-descriptor.md#server-limits-and-lifecycle)
for ping and sustained unready state ([DV-216](../../implementation/deviations.md#operations)).

The endpoints are required for compatibility; Prometheus text is what every operator
already scrapes. Reusing the hostweave seam keeps the platform consistent.

**Alternatives considered:**
- *JFrog's own metrics format only*: it is OpenMetrics text, so the same endpoint serves
  both.

## Constraints

- Metrics never contain repository paths or principals as labels; cardinality is bounded
  to repository keys, package types and worker keys.
- Every never-saved test program uses `worker="_unsaved"`. Saved keys beginning
  with an underscore gain one leading underscore in metrics. Deleting a worker
  removes its peak heap on the next scrape. Counters and histograms retain
  cumulative values until restart.
- The Prometheus exporter reserves `otel_metric_overflow="true"` for points carrying
  the SDK's standalone Boolean `otel.metric.overflow=true` marker. The aggregate
  shares its instrument's family and type. Ordinary points retain their common label
  schema, and the exporter rejects the reserved label as an instrument attribute.

## Verification

- Health endpoint shape tests, and probe tests with a failing database and a failing binary
  store: each probe's status, body and reason, the services router health marks unhealthy,
  and that no answer repeats the cause while the log keeps it.
- `TestAccMetricsServed` parses the Artifactory scrape with the Prometheus text parser.
- `TestAccDistributionMetricsServed` verifies the Distribution scrape.
- Log field tests for request id propagation.
- Telemetry sink tests: a body over 1 MiB answers 413 on each sink and is not read to the
  end; a client's report answers 200.

## References

- [06-system-configuration-and-descriptor](../06-system-configuration-and-descriptor.md), system API
- `weaveplatform/hostweave@main`, `docs/research/decisions/0015-telemetry-seam.md`
- [Open Metrics in 7.x](../41-open-metrics-7x.md), the P18 wire contract and metric-family assignments
