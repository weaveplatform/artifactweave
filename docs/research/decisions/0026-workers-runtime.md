# 0026: Workers runtime

Checked against: Artifactory 7.161.32

Status: Proposed

Implementation status (2026-12-15): **features delivered, P17 qualified on merged main**
([P17 qualification record](../../implementation/p17-qualification.md)). The [Workers threat register](../../security/threat-model.md#workers-sandbox) records the helper boundary and the outstanding confinement work in #2408. Operators and authors use the [Workers guide](../../operations/workers.md). The
tasks amended the decision below in place as they settled each fact, in this order.
On 2026-12-06 RT-01 implemented the compiler that Compilation describes
(`internal/workers/adapters/sandbox`); since API-03
([#2249](https://github.com/weaveplatform/artifactweave/issues/2249)) the API compiles
on save. RT-02 ([#2248](https://github.com/weaveplatform/artifactweave/issues/2248))
implemented the `worker-host` helpers, their frame protocol and the limits that
Execution hosts and Limits describe; the server does not start them until RT-03.
On 2026-12-07 API-02 ([#2247](https://github.com/weaveplatform/artifactweave/issues/2247))
assembled the workers module, served the probes, the catalogue, `scaffold/tsconfig` and
the options document, and accepted the `workers.*` limits. It amended the call depth
below from 100 to 5: 7.x documents `maxCallDepth` as "maximum call depth allowed for a
single worker" with default 5
([Workers YAML](https://docs.jfrog.com/installation/docs/worker-yaml-configuration.md)),
so the 100 was not JFrog's default.
RT-04 ([#2251](https://github.com/weaveplatform/artifactweave/issues/2251)) implemented
the `context` object that Execution, Outbound network and Secrets describe: the members
in the helper (`internal/workers/adapters/sandbox/host`) and the server-side services
they call (`internal/workers/core/runctx`); executions start with RT-03 and EXE-01.
EXE-01 ([#2253](https://github.com/weaveplatform/artifactweave/issues/2253)) implemented
the one engine every trigger runs through (`internal/workers/core/execute`): the filter
pre-check, single flight, the call chain, the status table, state, the execution record,
its retention (`internal/workers/core/history`) and the back-off, as amended below.
HOOK-01 ([#2256](https://github.com/weaveplatform/artifactweave/issues/2256))
implemented the first hook point, `BEFORE_DOWNLOAD` and `BEFORE_DOWNLOAD_REQUEST`, as the
download gates that Hook points describe (`internal/workers/core/gate`).
HOOK-03 ([#2258](https://github.com/weaveplatform/artifactweave/issues/2258)) implemented
`BEFORE_UPLOAD`, its alias `BEFORE_UPLOAD_REQUEST` and `BEFORE_CREATE` as the write gates.
HOOK-05 ([#2260](https://github.com/weaveplatform/artifactweave/issues/2260)) implemented
`BEFORE_PROPERTY_CREATE` and `BEFORE_PROPERTY_DELETE` as the property gates, and
`AFTER_PROPERTY_CREATE` and `AFTER_PROPERTY_DELETE` from the committed property events.
HOOK-12 ([#2267](https://github.com/weaveplatform/artifactweave/issues/2267)) implemented
`BEFORE_DIRECTORY_REPLICATION`, `BEFORE_FILE_REPLICATION`, `BEFORE_PROPERTY_REPLICATION`
and `BEFORE_DELETE_REPLICATION` as the replication gates of push replication;
`BEFORE_STATISTICS_REPLICATION`'s call site is P37's, with statistics synchronisation.
HOOK-06 ([#2261](https://github.com/weaveplatform/artifactweave/issues/2261)) implemented
`BEFORE_REPO_CREATE`, `BEFORE_REPO_UPDATE` and `BEFORE_REPO_DELETE` as the repository
gates, and the `AFTER_REPO_*` actions from the committed repository events.
HOOK-09 ([#2264](https://github.com/weaveplatform/artifactweave/issues/2264)) implemented
`AFTER_DOWNLOAD` and `AFTER_DOWNLOAD_ERROR` as the download after-actions, a direct
handoff rather than an event.
HOOK-10 ([#2265](https://github.com/weaveplatform/artifactweave/issues/2265)) implemented
`BEFORE_REMOTE_INFO` (and its alias `BEFORE_REMOTE_INFO_REQUEST`), `BEFORE_REMOTE_DOWNLOAD`
and `AFTER_REMOTE_DOWNLOAD` as the remote gates, around a remote repository's own
upstream requests.
HOOK-08 ([#2263](https://github.com/weaveplatform/artifactweave/issues/2263)) implemented
`BEFORE_CREATE_TOKEN`, `BEFORE_REVOKE_TOKEN` and `BEFORE_TOKEN_EXPIRY` as the token gates.
The other tasks are recorded where their facts are: API-01 and API-03 under API surface,
RT-03 under Execution hosts, EXE-02 under API surface, EXE-03 under Scheduled workers,
HOOK-02 and HOOK-04 under After-actions and Copy, move and delete gates, HOOK-07 under
Build-info gates and HOOK-11 under Remote gates. JFrog's 2026-12-08 documentation added
Chains and List Code Samples, which P17 also serves
([#2311](https://github.com/weaveplatform/artifactweave/issues/2311),
[#2318](https://github.com/weaveplatform/artifactweave/issues/2318)). QUA-01, QUA-02 and
QUA-04 supplied the Verification evidence.
P27 owns runtime-workload integration contracts and P40 additional estate/pipeline
integration. No accepted action may remain permanently without a producer. [0042](0042-capability-scope-and-supersession.md)
replaces permanent scope cuts; [research 10](../10-scope-and-tiers.md) records current
availability.

## Context

JFrog Workers attach TypeScript functions to platform actions: before-actions that can
stop a request, after-actions that run asynchronously, HTTP-triggered workers
(`GENERIC_EVENT`) and, from 7.104.5, scheduled workers (`SCHEDULED_EVENT`) on a cron
expression ([research 16](../16-enterprise-products.md#5-workers),
[7.104.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71045-self-managed)). The action list is the one
`api/src/worker/paths-workers.yaml` specifies; research 16 maps it to the current 7.x
event catalogue. The owner brought Workers into
scope on 2026-10-13 and chose goja, a pure-Go JavaScript engine, with esbuild transpiling
TypeScript in-process, so the single static binary stays a single static binary.

## Decision

**Compilation.** On create and update, the worker's `sourceCode` (decoded first when it
is sent as `base64:<encoded>`) is transpiled by esbuild's Go API from TypeScript to
CommonJS JavaScript at ES2022, the level goja executes. goja runs async functions,
generators and the other ES2022 features natively, so they are not lowered. Two features
goja lacks are marked unsupported through esbuild's `Supported` option: async generators,
which esbuild lowers to generators, and the regular expression `d` flag, which esbuild
cannot lower and reports as a compile error (RT-01 established this by test). Any import is
rejected with 400, as in JFrog: an `import` declaration including `import type`, an
`export … from`, a dynamic `import()` and a `require(…)`; the word `import` in a string or
comment is not. JFrog's `jf worker deploy` strips leading `import` lines before it sends
the source, so an import that reaches the server comes from a client that did not. Sources
above `workers.source_limit` characters (not bytes; 100,000 by default) are rejected. The
compiled program is cached by the SHA-256 of its source; a compile error is returned on
save, never at first execution. Since API-03
([#2249](https://github.com/weaveplatform/artifactweave/issues/2249)) every create, and
every update that sends a source, compiles it before the save's transaction opens, so a
refused source stores nothing; the source is stored as sent, `base64:` prefix included,
with the program's hash. The supported and refused features are listed for authors in the
[authoring guide](../../operations/workers.md#language-features), whose table a test
checks against the feature fixtures that compile and run on goja.

**Execution.** Each execution runs in a fresh goja runtime (programs are shared, runtimes
are not), calls the default export with `(context, data)` and awaits its promise. The
`context` object provides what JFrog documents: `baseUrl`; `platformToken`, a short-lived
access token scoped to the worker's owner and the action; `clients.platformHttp`, an
in-process client to this instance's own API; `clients.axios`, an outbound HTTP client;
`wait(ms)`; `state`, persisted per worker with JFrog's default limits (10 items,
40-character keys, 250-character values; not saved when the execution fails);
`getRemainingExecutionTime()`; `crypto` with `hash`, `hmac` (sha256, sha512) and
`randomBytes` (at most 4,096 bytes). JFrog has since added
`platformHttp.request(method, body, headers)` (Workers 1.216) and fire-and-forget `axios`
methods (`getAndForget`, `postAndForget`, `deleteAndForget`; Workers 1.494 SaaS, 1.542
self-managed), which return as soon as the request is scheduled ([Workers releases](https://docs.jfrog.com/releases/docs/jfrog-workers-release-information));
artifactweave provides both. `console` output is captured into the execution
record. No filesystem, no timers other than `wait`, no Node modules.

The members follow JFrog's TypeScript definitions: the "TypeScript code for workers" page
**[D]** ([page](https://docs.jfrog.com/administration/docs/typescript-code-for-workers.md))
and the `jfrog-workers` npm package 0.20.0 that the pinned client's templates depend on
**[J]**. Since RT-04 ([#2251](https://github.com/weaveplatform/artifactweave/issues/2251)):

- `baseUrl` is `base_url` **[D]**. `platformToken` is a getter: the server issues the
  token the first time a script reads it or calls `platformHttp`, so a worker that does
  neither costs no token. It is an ordinary access token ([0005](0005-authentication-and-tokens.md))
  for the worker's creator (`created_by`; the caller for a test of unsaved code) with scope
  `applied-permissions/user`, force-revocable, not refreshable, expiring at the
  execution's deadline plus one minute, and revoked by id when the execution ends. JFrog
  scopes it "to the action" too; no token field carries that, so its description,
  `worker:<key>:<action>`, does **[I]**. A creator who is unknown, disabled or
  API-restricted gets no token: the getter throws `the platform token is unavailable`
  **[I]**, and so does every `platformHttp` call.
- `clients.platformHttp` has `get(endpoint, headers?)`, `post(endpoint, data?, headers?)`,
  `put` and `patch` as `post`, and `delete(endpoint, headers?)` **[D]**, and
  `request(method, endpoint, headers?, data?)` **[J]**: the documentation page and the
  release note give `request(method, body, headers)` without the endpoint, which cannot
  work, so the package's order is followed. It resolves with `{status, headers, data}`,
  `data` parsed when the body is JSON, and rejects a status of 400 or more with
  `PlatformHttpClientError {message, status}` **[D]** (the code samples). The server builds
  the request for `base_url` plus the endpoint (a path, or an absolute URL on `base_url`'s
  origin; any other is refused with `only this platform's API can be called` **[I]**),
  sets `Authorization: Bearer <platformToken>` and calls the router's handler in-process,
  so every authentication, authorization, limit and idempotency middleware applies and no
  connection is made. `internal/app` binds the handler after building the router; until
  then calls reject with `the platform client is not ready` **[I]**. The request context
  carries the chain of worker keys (`workers/api.WithChain`), which EXE-01 uses to skip a
  worker already on it. In a test run every method but `GET`, `HEAD` and `OPTIONS` rejects
  with `writes are refused in a test run` **[I]** before the handler runs.
- `clients.axios` has `request(config)`, `get`, `delete`, `head`, `post`, `put` and
  `patch` with axios's argument order, response `{status, statusText, headers, data,
  config}` and rejection (a status outside 2xx, or what `validateStatus` refuses, rejects
  with an `AxiosError` carrying `response`) **[D]**, and the seven `*AndForget` methods
  **[J]**, which resolve once the server has scheduled the request and are not floating
  promises. Scheduled requests run on a server-wide pool of 32 for at most 20 s; their
  outcome is logged at debug only.
- `state` has `get`, `set`, `has`, `delete`, `clear` and `getAll`; `set` stores a value
  that is not a string as its JSON **[D]** and throws when the state would break the
  limits above, which `model.ValidateWorkerState` applies. `get` of an unknown key is
  `undefined` **[I]**. The helper returns the whole state as the result's `StagedState`.
- `crypto.hash(algorithm, data, encoding?)`, `crypto.hmac(algorithm, key, data,
  encoding?)` and `crypto.randomBytes(size, encoding?)`, hex by default or base64, with
  JFrog's error texts **[D]**.
- `secrets.get(key)` and `properties.get(key)` **[J]**; see Secrets.
- A `platformHttp` or `axios` response body over 8 MiB, the frame cap, rejects with
  `response too large` (DV-214).

**Execution hosts.** Workers do not run inside the registry process. A small pool of
helper processes, the same `artifactweave` binary started with a hidden `worker-host`
subcommand, each runs one execution at a time in a fresh goja runtime and talks to the
server over a pipe with length-prefixed JSON frames. Each frame is a 4-byte big-endian
length and a JSON object with a `type`, at most 8 MiB: the server sends `load` (a compiled
program, which the helper caches by hash), `run` (one execution with its limits and
context), `reply` (the answer to a context call) and `shutdown`; the helper sends `ready`,
`need_program`, `call`, `breach` (a limit interrupted the script) and `result`
(`internal/workers/adapters/sandbox/protocol.go`). A helper reads no configuration: each
`run` carries its limits, so a helper holds no master key or database credentials. One
execution per helper is what makes a memory cap enforceable with goja: the helper's heap
growth during a run is that run's allocation, so it can be measured exactly. A crash, a
kill or a leak in a script costs one helper, never the server. A helper that reads a frame
it cannot accept exits with code 3, which the server treats as `WORKER_KILLED`, and one
whose script's live heap reaches twice the memory cap exits with code 4, treated as
`WORKER_MEMORY_LIMIT`. The JavaScript call stack is bounded at 1,000 frames (goja
`SetMaxCallStackSize`); a deeper script fails with `WORKER_SCRIPT_ERROR` and the message
"Maximum call stack size exceeded", V8's text, because goja's own error has none **[I]**
(RT-02, [#2248](https://github.com/weaveplatform/artifactweave/issues/2248)). Helpers are
started when the first worker is enabled, replaced when they exit and recycled after a fixed number of executions to shed any slow
leak. The pool (`internal/workers/adapters/sandbox/pool.go`, RT-03,
[#2250](https://github.com/weaveplatform/artifactweave/issues/2250)) also starts helpers on
demand for an execution while no worker is enabled, so a test run never waits for one. It
starts each with an empty environment (only `SYSTEMROOT` on Windows) and an empty temporary
working directory, and copies its standard error to the server log at debug, up to 64 KiB.
The pool establishes an OS-enforced file and network boundary before sending the first
script frame. Linux applies Landlock and a seccomp filter inherited across exec and by
every helper thread. macOS applies a process sandbox profile before executing the helper.
Windows creates each helper in the pool's low-privilege AppContainer with no network
capabilities, access to its private scratch space and read access to its staged executable.
The [operator guide](../../operations/workers.md#the-helper-pool) describes host verification
and startup diagnostics. A helper that sends no `ready` within 10 s is killed and counts as a failed start; after three
failed starts in a row the queued executions fail with `WORKER_KILLED` and an error is
logged, and no further start is tried until the next execution, rather than restarting in a
loop. A helper is recycled after 1,000 executions once it is idle, so no execution fails for
it. When the server stops, the pool stops admission: a new execution fails with
`WORKER_KILLED` and JFrog's "Worker pool rejected the task as it is in closing state"
(research 17, line 327; the code is **[I]**). Executions already on a helper get until the
shutdown deadline to finish; then every helper is killed and reaped, so none outlives the
server.

The server accepts `ready` once at startup. After `run`, it checks the execution ID
before dispatching a context call, loading a requested program, recording a breach or
accepting the result. The helper may request the run's program by hash in its first
message. The server reloads it and resends the run once. Within a run, call IDs are positive and
strictly increasing. Multiple calls may be pending and their replies may arrive in
any order. A helper that reports a time, CPU or memory breach stops sending calls.
Its only permitted next message is the result with the matching limit error. A limit
detected by the final measurement can appear directly in the result. A result ends
the run, including when the script left a call outstanding. Between runs the helper
sends no messages. A protocol fault during a run fails it with `WORKER_KILLED`. The pool cancels its
call context, kills the helper and restores capacity
(`TestUnitHelperMessageLifecycle`, `TestUnitPoolMessageFaultRecovery`,
`TestUnitPoolConcurrentContextCalls` and `TestUnitHostContextCallAtBreach`).

**Limits and defaults.** The defaults follow JFrog's documented Workers defaults so
existing workers behave the same. The limits in this table are configurable globally
under `workers.` in the application configuration.

| Limit | Default | Enforcement |
|---|---|---|
| Memory per execution | 64 MiB | A watchdog in the helper samples heap held by objects (`runtime/metrics`) every 10 ms against the live heap measured after a collection before the run. Heap over the cap may be garbage, so the watchdog collects and rereads live heap; the collector counts what is allocated while it marks as live, so the watchdog subtracts the bytes allocated during the collection, and only growth still over the cap calls goja's `Interrupt` and sends a `breach`: garbage a script drops is not counted. Stopped timers drop their functions, so nothing of one execution stays reachable into the next one's baseline. A final check when the script stops catches what it retained between two samples. The helper sets `debug.SetMemoryLimit` to the memory it holds plus twice the cap so the collector works hard before the ceiling. If live heap reaches baseline plus twice the cap (the interrupt did not land, for example inside one native call), the helper exits with code 4 and no result; if the interrupt has not landed within 100 ms of the `breach`, the server kills the helper. Either way a new helper starts and the execution fails with a memory-limit error |
| CPU time per execution | 1 s | Process CPU time of the helper (`getrusage` on Unix, `GetProcessTimes` on Windows), sampled by the same watchdog and checked again when the script stops; exact because the helper runs nothing else, and it includes the garbage collection the script causes |
| Wall-clock call time | 5 s per call | goja `Interrupt` from a timer on each contiguous run of JavaScript: the call into the default export and each continuation after an await. JFrog defines `callTimeMillis` only as call time, so this reading is **[I]**; `context.getRemainingExecutionTime()` reports what is left of the execution time |
| Execution time | 20 s overall | the ceiling for a whole execution including awaited platform calls, counted from its start on a helper: time spent queued for one is not counted **[I]** (RT-03). A helper with no result 100 ms after the deadline is killed and the execution fails with `WORKER_EXECUTION_TIMEOUT` |
| Call depth | 5 | worker executions nested in one chain, a worker that runs another through `platformHttp` counting one level; a deeper one is not run, is not recorded, and returns proceed with a WARN naming the chain, so the outer execution goes on. A worker already on the chain is skipped at once in the same way, so a `BEFORE_DOWNLOAD` worker that downloads a file its own filter selects completes **[I]**. The default is 7.x's `maxCallDepth`; applying it to nested executions is **[I]** ([#2253](https://github.com/weaveplatform/artifactweave/issues/2253)). It does not bound the JavaScript call stack, which the runtime bounds itself |
| Payload in and out | 100 KiB | checked before the payload is queued, so an oversized one uses no helper, and on the result; either fails with `WORKER_PAYLOAD_TOO_LARGE` |
| Source size | 100,000 characters | checked at save time |
| Helpers | `min(4, GOMAXPROCS)` | executions queue first in, first out for a free helper; a queue wait over 30 s (JFrog's `maxWaitingInQueueMillis` default) fails the execution with `WORKER_QUEUE_TIMEOUT` ("Worker waited for too long in the queue") without using a helper |

The server admits up to eight outstanding context calls per execution across all
services **[I]** ([SEC-15](https://github.com/weaveplatform/artifactweave/issues/2412)).
This fixed limit applies before service dispatch. A call at capacity immediately
receives `too many requests in flight`. The script can handle the error and continue.
A slot becomes available when the admitted service returns after success, failure or
cancellation. Each execution has its own slots. An `axios.*AndForget` call uses one
while it schedules its request. The detached request uses the separate server-wide
pool described under **Execution**. JFrog's [Workers limits](https://docs.jfrog.com/administration/docs/workers-limitations)
and [Workers YAML reference](https://docs.jfrog.com/installation/docs/worker-yaml-configuration)
give no per-execution context-call count or refusal message.

At most one execution of a given worker runs at a time on one instance (JFrog does not
support concurrent runs of one worker's state); a second waits for the first within the
same `workers.queue_timeout`, which also bounds its wait for a helper, and fails with
`WORKER_QUEUE_TIMEOUT` past it. Single flight is per instance **[I]**: state is saved in
one transaction after the run, so two instances' executions cannot interleave a write.

After ten failures within ten minutes a worker is blocked for 2^level seconds, the level
rising from 1 to 10 (2 s up to 1,024 s, about 17 minutes) with each block and returning
to 0 a day after the last block, the shape of 7.x's `errorRateLimiter`. The block is
logged at WARN. A blocked worker is not run, recorded or counted; its event proceeds. Test
runs, queue timeouts and a closing pool never count. A failure is counted in the worker's
row in one transaction, so concurrent failures on several instances are all counted.

**Results.** A before-action's `status` is accepted as its number (1 proceed, 2 stop,
3 warn, as JFrog's samples return them), as the action's family name
(`DOWNLOAD_PROCEED`, `UPLOAD_STOP`, `CREATE_TOKEN_WARN`, `REVOKE_TOKEN_STOP` and so on)
or as the bare `PROCEED`, `STOP` or `WARN` **[I]**; `BEFORE_TOKEN_EXPIRY` is not a
decision and returns only a message, as an after-action does **[I]**. Anything else
is `WORKER_SCRIPT_ERROR` "invalid status for <action>". The extras an action defines
(`modifiedRepoPath`, `requestHeaders`, `executionStatus`) are kept for that action
alone. A successful run's staged `state` replaces the saved state in one transaction,
within the `state` limits; a failed run, a test run or state over the limits saves
nothing.

**Execution record.** An execution is recorded, when `workers.history_enabled` is on, if
it failed, if its worker has `debug`, or if the trigger forces it (a test run records only
then). History is off by default, as `worker.execution.history.enabled` is in 7.x **[D]**.
A record holds the trace ID (32 hex digits, also the rerun key **[I]**), worker, action,
trigger, who triggered it, test flag, executed version, project, start and end, status
(`STATUS_SUCCESS` or `STATUS_FAIL`, the documented execute enum **[D]**), error code and message, payload, result
and console logs. History results and error messages, debug console logs and test console
lines mask saved, staged and Chain secret values and the issued platform token with
`***` **[I]**. Values resolved during execution stay protected if a secret changes.
If the engine cannot read the configured secrets, it omits those output fields.
The history API reads metadata and redacted errors. An authorized rerun replays the
exact retained input using the worker's current source, or returns 400 if the input
was dropped. The SQL store seals new inputs under the storage keyring with the
execution ID and a distinct column purpose (decision 0017, maintainer decision
#2410). Without a keyring, inputs rely on operator-managed at-rest protection.
Existing rows age out under normal retention.
The combined byte length of the input, encoded result, encoded console lines and error
message is bounded by `workers.history_max_entry_size` (130 KiB). Over-budget records
are marked truncated. The newest console lines go first, then the result is shortened
to a JSON string prefix and then the input is dropped. An error too large on its own
is cut at a UTF-8 boundary. Metadata and the sealing envelope are outside that budget. Records older than
`workers.history_max_age` (15 days) are pruned every minute in batches, and each worker
keeps its `workers.history_max_entries` (100) newest, 7.x's `ttl`, `maxTrimLength` and
`trimInterval` defaults **[D]**. Memory, CPU and time failures are recorded with distinct
error codes.

**Outbound network.** `clients.axios` only reaches hosts on an allow-list in the
application configuration (empty by default), never link-local or loopback addresses,
and never this instance except through `platformHttp`. Every network call a worker makes,
to this instance or outside, is made by the server, not the helper: the helper only sends
`call` frames and has no network capability, so the allow-list, DNS pinning and
credentials stay in one place, and the operating system denies the helper's direct network access.
`TestUnitHelperProcessConfinement` exercises both a direct connection to an owned listener
and a server-mediated context call. This departs from the target layout's sketch of
allow-listed outbound HTTP inside
`host/` ([architecture option 5](../architecture-options/5-modular-monolith.md)). The
server sends through `internal/platform/outbound`, one client per origin (at most 64
kept), whose policy checks every DNS answer when the request is sent and dials the exact
addresses it checked. `workers.http_allow_list` entries are `host`, `host:port`,
`*.domain` (subdomains only) and exact origins `scheme://host[:port]`, matched
case-insensitively; only an exact origin may resolve to a private address **[I]**.
Loopback (literal, `localhost` or a name that resolves to it), link-local and
cloud-metadata addresses, this instance's `base_url` origin and schemes other than `http`
and `https` are refused whatever the list holds. A refusal rejects with
`host is not allowed` **[I]** and sends nothing (RT-04). Self-managed JFrog Workers also
refuse some hosts: with `enableLocalNetworkValidation`, on by default, `axios` cannot call
localhost, "unicast IPs" or JFrog's domain names, and any other host is allowed
([Workers YAML](https://docs.jfrog.com/installation/docs/worker-yaml-configuration.md)).
The allow-list is the stricter of the two (DV-006).

**Hook points.** Before-actions run synchronously in the request path of the item, upload,
download, copy, move, delete, property, repository, build-info, token and push replication
services (a background push asks them per item; see Replication gates); their result (`{status, message}`) decides whether the request proceeds, is
refused (409 with the message) or proceeds with a warning header. Every `STOP` answers 409
Conflict, as 7.161.26 answers it: `UnifiedEventServiceImpl.dispatchUnifiedEvent` turns a
response that does not proceed into a 409, which `DownloadServiceImpl`, `RepoFilter`,
`RemoveRepositoryServiceImpl` and `WorkerStopExceptionMapper` keep
([#2505](https://github.com/weaveplatform/artifactweave/issues/2505)). This replaces the
403 of P17 baseline rule 8 ([#2239](https://github.com/weaveplatform/artifactweave/issues/2239)).
The token actions keep 403 **[I]**: Access, which dispatches them in 7.x, is closed. After-actions are
dispatched from the event bus that also feeds webhooks
([0011](0011-webhooks.md)), with retries, except the download after-actions: a
download commits nothing and has no event, so the download routes hand their outcome
to the workers module directly, which queues the same durable work items (Download
after-actions). `BEFORE_REMOTE_INFO`, `BEFORE_REMOTE_DOWNLOAD` and `AFTER_REMOTE_DOWNLOAD`
run in the remote fetcher itself, around its upstream requests (Remote gates), and so
do `ALT_REMOTE_PATH`, `ALT_ALL_RESPONSES`, the deprecated `ALT_RESPONSE` and
`ALT_REMOTE_CONTENT` ([0007](0007-remote-repositories.md)). These answer proceed,
refuse or warn, and `ALT_REMOTE_PATH` may also name another path. 7.x's workflow page
says the response actions can replace the response or its content, but their
documented results carry only `status` and `message`, so artifactweave supports no
replacement content, status or headers **[I]**.
The workload-state actions require a runtime-workload event source that P17 does not
yet supply. P27 owns that integration contract and producer; accepting their names is
not complete support. P20 maps every advertised action to an owning producer and test.
`GENERIC_EVENT` workers run from `POST /worker/api/v1/execute/{workerKey}` in the P17 design.

**Download gates.** Since HOOK-01 the artifacts module asks a gate, the `Gate` contract in
`internal/artifacts/api` (`hooks.go`), before it sends an item's content; the workers
module implements it (`internal/workers/core/gate`) and `internal/app` registers it, so
artifacts never imports workers (decision 0044). `Wants` answers from an in-memory index
of the enabled workers by action, refreshed when a definition changes (the definitions
`Observe` hook) and every 10 s **[I]**, so a download no worker selects costs no store
query and no runtime; a worker blocked on another instance can still run here until the
next refresh. `Before` runs the selected workers one after another in worker-key order
**[I]**: the first `STOP` refuses and the rest do not run; `WARN` messages are joined
with `"; "`, an empty one reading `Worker '<key>' returned a warning` **[I]**; the first
`modifiedRepoPath` wins. A worker that fails (script error, timeout, limit, blocked)
lets the download through, logged at WARN with its trace ID and recorded as any failed
execution **[I]**. A refusal is 409 with the worker's message in the envelope of the API
called (the Artifactory errors list, a protocol's own error, the registry's `DENIED`, whose
code is **[I]** since 7.x's Docker support is closed); an
empty message reads `Download of '<repo>/<path>' was refused by worker '<key>'` **[I]**. A
warning proceeds and sets `X-JFrog-Worker-Warning` **[I]**. 7.x enforces a
`BEFORE_DOWNLOAD` or `BEFORE_DOWNLOAD_REQUEST` `STOP` only with a JAS or Curation
entitlement; artifactweave always enforces it (DV-215).

`BEFORE_DOWNLOAD` runs where an item's content is served: the item route's file serving
before the 304, the redirect, the blob open and the download count; a remote file's
stream after it is fetched and before any of it is sent **[I]**; an archive entry; the
registry's manifests and blobs; a P2 site archive's files; VCS archives and files. A
virtual repository's download is gated as the member's file, with
`metadata.originalRepoPath` naming the virtual path **[I]**. `HEAD` is gated as `GET`
with `metadata.headOnly` true **[I]**. Indexes, metadata and other documents
artifactweave computes, and checksum sidecars, are not artifact downloads and are not
gated **[I]**, and neither are folder listings **[I]**; `TestUnitDownloadSitesAreGated`
keeps the inventory. `BEFORE_DOWNLOAD_REQUEST` runs on the item route before the
repository is resolved, and its `modifiedRepoPath` (`{key, path}` or `"repo/path"`
**[I]**) re-reads the item from there, authorised again; on the protocol and registry
routes it runs before `BEFORE_DOWNLOAD`, and a `modifiedRepoPath` that differs is ignored
with a WARN log **[I]**. The payloads follow the catalogue's samples; the user context's
`realm` reads `internal` **[I]** and the request payload carries no metadata **[I]**, so
the catalogue's `BEFORE_DOWNLOAD_REQUEST` sample has none either (QUA-04).

**Write gates.** Since HOOK-03 ([#2258](https://github.com/weaveplatform/artifactweave/issues/2258))
the item service (`internal/artifacts/core/item`, `gate.go`) asks the same gate before it
creates an item, with the same combination, failure, refusal and warning rules; a refusal
without a message reads `Upload of '<repo>/<path>' was refused by worker '<key>'` or
`Creation of …` **[I]**. 7.x enforces a `BEFORE_UPLOAD` or `BEFORE_CREATE` `STOP` only with
a JAS or Curation entitlement; artifactweave always enforces it (DV-215).
`BEFORE_UPLOAD` (and its alias `BEFORE_UPLOAD_REQUEST`, which a worker saved under
behaves exactly as it **[I]**) runs once per client deploy before any of
its body is streamed: a REST or native deploy, a checksum deploy, an explode's archive and
a registry manifest. A package upload whose path comes from its content asks no
`BEFORE_UPLOAD`, only `BEFORE_CREATE` once the path is known **[I]**. On a REST deploy its
`modifiedRepoPath` moves the deploy to a local or federated repository that exists, passes
the edge rule and on whose path the caller holds deploy (and delete to replace a file);
anything else is 403 and nothing is stored **[I]**. It is not asked again at the new path,
and a write that cannot move (a protocol's two-step upload, an explode, a manifest) is
refused when a worker moves it **[I]**. `BEFORE_CREATE` runs per item about to be
created, after its content is committed and before the metadata transaction: a deploy,
a checksum deploy, each folder `MakeFolder` creates (parents first; an existing folder
is not created), each entry of an explode in its validation pass (one refusal writes no
entry), each item of a trash restore before its first batch (one refusal restores
nothing), each file of an archive restore unit (a refusal fails the unit at once, without
retries) and a registry blob's commit or a manifest's file in each folder it is pushed to
**[I]**. A chunked registry blob learns its path only at commit, so it asks
`BEFORE_CREATE` alone **[I]**; a file deploy's implied parent folders are not asked about
**[I]**. No write gate runs inside a metadata transaction (baseline rule 13): a caller
that writes in its own (a package publish, a Terraform state, a Hugging Face or ML
commit, a manifest push, a trash restore) asks first and marks the transaction, and a gate
asked inside one is an error. Server writes (`artifactevents.WithServerWrite`: a
build-info document, a virtual registry's import, generated package metadata), release
bundle writes, federated applies and remote cache fills ask nothing **[I]**. The markers
only exempt a write from these gates: its events are unchanged, so a server write or a
cache fill still runs `AFTER_CREATE` as After-actions describe; a
push-replication target receives ordinary deploys, which are asked **[I]**; copies and
moves are `BEFORE_COPY` and `BEFORE_MOVE`'s ([#2259](https://github.com/weaveplatform/artifactweave/issues/2259)).
The payloads follow the catalogue's samples (`metadata`, `headers`, `userContext`,
`artifactProperties` for an upload; `metadata`, `itemInfo`, `userContext` for a create),
with `Authorization`, `Cookie`, `Proxy-Authorization` and the API key headers removed.

**Copy, move and delete gates.** Since HOOK-04 ([#2259](https://github.com/weaveplatform/artifactweave/issues/2259))
the item service (`gate_transfer.go`) asks the same gate, with the same combination,
failure and warning rules, before a copy, a move or a delete. `BEFORE_COPY` and
`BEFORE_MOVE` run while the transfer is planned, once per item of the plan (each file and
folder), and their filter matches the source's repository and path **[I]**. A `STOP`
becomes that item's planning error, `<repo>:<path>: <message>`, so the item and the
subtree below it are skipped and the rest lands, or, with `failFast`, the transfer ends
there; the answer stays the transfer's usual 200 report **[I]**. A `WARN` adds a
`WARNING` message to the report and the warning header. A dry run asks no worker, and a
move asks `BEFORE_MOVE` only, not `BEFORE_DELETE` of its source **[I]**. `BEFORE_DELETE`
runs before the delete's transaction for the target and each file below it (folders
below are not asked), and the first `STOP` refuses the whole delete with 409, deleting
nothing **[I]**. A file added between that listing and the transaction is deleted
without being asked **[I]**. It covers a REST delete (`DELETE /{repo}/{path}`, a remote
repository's cache included), an AQL `items.delete()` (one refused row refuses every row
**[I]**), the protocol deletes that go through the kit (`DeleteTree`, npm unpublish,
NuGet delete) and a Terraform workspace delete; a caller that deletes in its own
transaction asks first and marks it, as the write gates do. System deletions ask nothing
**[I]** ([0010](0010-retention-trash-and-gc.md)): trash emptying, garbage collection,
retention and cleanup policies, cache maintenance, a move's removal of its sources,
generated package metadata and archive moves. As for the write gates, the markers only
exempt them from these gates: their events are unchanged, so they still run
`AFTER_DELETE` (and a move's `AFTER_MOVE`) as After-actions describe. Registry deletes and promotions, build
promotions and deletes, federated applies, release bundle writes and the CRAN archive
layout migration are not asked either **[I]**. A refusal without a message reads
`Copy of '<repo>/<path>' was refused by worker '<key>'`, `Move of …` or `Delete of …`
**[I]**. The payloads follow the catalogue: `metadata` (the source's upload metadata),
`targetRepoPath`, `properties` and `userContext` for a copy or move; `metadata` (a delete's,
with `skipTrashcan` true when the repository keeps no trash), `userContext` and `itemInfo`
for a delete.

**Property gates.** Since HOOK-05 ([#2260](https://github.com/weaveplatform/artifactweave/issues/2260))
the property APIs ask the same gate, through the item service (`gate_property.go`), with
the same combination, failure and warning rules. The unit is an item and a key **[I]**:
`BEFORE_PROPERTY_CREATE` runs once for each key an edit sets, new or replaced, and
`BEFORE_PROPERTY_DELETE` once for each key it removes that the item holds; removing a key
the item lacks removes nothing and runs no worker, as it answers 204 **[I]**. Both run
before the edit's transaction for the target and, for a recursive edit of a folder, each
item below it, listed with the paging the transaction uses. An edit is one transaction,
so it is all or nothing: the first `STOP` refuses the whole request with 409 and nothing
changes **[I]**. An item added below the folder between that listing and the transaction
is changed without being asked **[I]**; its creation was gated. The producers are
`PUT` and `DELETE /api/storage/{repo}/{path}?properties=` (`jf rt sp` and `jf rt delp`,
which send one request per file they find, so each file is refused or changed on its
own), `PATCH /api/metadata/{repo}/{path}` (a key with values creates, `null` deletes, and
a patch of `stats` alone asks nothing) and AQL `properties.update` (each row's changed
keys, every row before any change; one refusal refuses the request **[I]**). Only these
property APIs ask **[I]**: a property change that is part of another action is that
action's to gate, so a deploy's matrix parameters (`BEFORE_UPLOAD` carries them), the
properties a copy or move carries, restores, the annotations of a format's own protocol
(npm dist-tags and deprecations, Cargo yanks, remote metadata synchronisation, build and
registry promotions), federated applies and server writes ask nothing. The markers only
exempt these changes from the gates: their events are unchanged, so they still run the
after-actions. A refusal without a message reads `Setting a property of '<repo>/<path>'
was refused by worker '<key>'` or `Removing a property of …` **[I]**. The payloads follow
the catalogue: `metadata` (upload metadata), `userContext`, `itemInfo` and `name` (the
key), with `values`, the values the edit sets, for a create; a delete's carries no values,
as the catalogue's type declares none **[I]**.

**Token gates.** Since HOOK-08 ([#2263](https://github.com/weaveplatform/artifactweave/issues/2263))
the access module asks a token gate, the `TokenGate` contract in `internal/access/api`
(`token_gate.go`), which the workers module implements (`internal/workers/core/gate`,
`token.go`) over the same index and `internal/app` registers, so access never imports
workers. With no enabled worker of the action, `Wants` is a map lookup and a token costs
no store query. The combination, failure and warning rules are the download gate's; a
refusal is 403 with the worker's message in the envelope of the API called **[I]** (Access is
closed, so the 409 of the other actions is not known to hold for it), an empty one
reading `Token creation was refused by worker '<key>'` or `Token revocation …` **[I]**.
`BEFORE_CREATE_TOKEN` runs once the request is validated and authorised and before the
token is signed or stored, for every token a user or client asks for: the Access and
legacy token APIs, a refresh (a new token) **[I]**, an OIDC exchange, Distribution's
token route, and the npm and Conan logins **[I]**. Its payload is the catalogue's
`tokenSpec` and `userContext`, the latter naming the token's own user when the request is
unauthenticated (a login) **[I]**. Whatever else the worker returns, the token issued is
the one asked for **[I]**. The tokens the platform makes for itself ask nothing **[I]**: a
worker's `platformToken`, the encrypted password, service and peer tokens, the registry's
bearer tokens (nothing is stored) and a browser login's session token. Token issue runs
inside transactions, so a caller that issues in its own wraps it in `GateCreates`: the
first pass stops before any write and rolls back, the gate decides outside it, and the
transaction runs again with that decision, asking again only if a later pass would issue a
broader token (at most three passes) **[I]**; a gate asked inside a transaction is an
error. `BEFORE_REVOKE_TOKEN` runs before a user's revocation by id, by value, through the
legacy, Distribution and npm logout routes, with the token as a `generic` `token`
**[I]**; a refresh's revocation of the token it replaces, expiry clean-up and a user's
deletion ask nothing **[I]**. `BEFORE_TOKEN_EXPIRY` runs from the access module's
`access:token-expiry` schedule, hourly (`0 0 * * * ?`) **[I]**: each sweep takes up to 100
unannounced tokens that expire within the next day, issued here (not a peer's), marks them
announced and, in the same transaction, stages one `workers.run-after` item per worker and
batch with the system `userContext`; the runs happen after commit, so no worker runs inside
the sweep's transaction and a rollback stages and marks nothing **[I]**. Each token is
announced once **[I]**.

**Repository gates.** Since HOOK-06 ([#2261](https://github.com/weaveplatform/artifactweave/issues/2261))
the repositories API (`internal/artifacts/adapters/http`, through `repos.GateChanges` in
`internal/artifacts/core/repos`) asks the same gate, with the same combination, failure
and warning rules, before it creates, updates or deletes a repository:
`BEFORE_REPO_CREATE` for each repository a create or batch create stores, the P2 remotes a
P2 virtual repository plans included **[I]**, and for those an update plans;
`BEFORE_REPO_UPDATE` for each repository an update or batch update changes; and
`BEFORE_REPO_DELETE` for each existing repository a delete or batch delete names. Each is
asked once the change is validated and authorised (`PrepareCreate`, `Merge`,
`CheckMembers`), so the worker sees the stored form of the configuration ([0003](0003-repository-model.md)).
The handlers validate inside their authority transaction, so they run as HOOK-08's
`GateCreates` does: a first pass that finds a change a worker wants rolls back before any
write, the gate decides outside it, and the transaction runs again with that decision,
asking again only for a change that came out differently (at most three passes); a gate
asked outside that wrapper is an error. Following JFrog's 7.x documentation
([workers code samples](https://docs.jfrog.com/administration/docs/workers-code-samples.md),
[worker event types](https://docs.jfrog.com/administration/docs/worker-event-types.md)),
one `STOP` refuses the whole request, 409 with the worker's message in the envelope of the
API called (the Artifactory errors list, or the removal report of a delete, whose `statusMsg`
reads `Cannot delete repository: '<key>', Reason: <message>` as 7.161.26's
`RemoveRepositoryServiceImpl.triggerRepoConfigChangeInterceptors` reports it): a batch create
or update writes nothing. A batch delete is best effort, as 7.161.26's
`RemoveRepositoryServiceImpl.removeRepositoriesInternal` is: a `STOP` fails its own key in
the report and the other keys are still deleted, so the batch answers 207, or 409 when every
key was stopped ([#2505](https://github.com/weaveplatform/artifactweave/issues/2505)).
An empty message reads `Creation of repository '<key>' was refused by worker '<worker>'`,
`Update of …` or `Deletion of …` **[I]**. The payloads are JFrog's samples: `context.actor`,
`metadata` (`repositoryKey`, `repositoryType` in lower case, `packageType`, `isFederated`,
`project` or null, `hasSharedProjects` and `hasReplication` always false **[I]**, and
`environments`) and `userContext` with `triggerSource` `REST_API` **[I]**; a create adds
`config`, the configuration as an administrator's read answers it (the repositories API's
JSON, not JFrog's internal model **[I]**), and an update `changeAttributes`, each changed
member of that JSON flattened with `»`, its old and new values as text or null, a password
or sensitive header's reading `***` **[I]**. No payload carries a credential. The filter's
`repoKeys` and `any*` switches select the changed repository, and its include and exclude
patterns do not apply **[I]**. Since [#2301](https://github.com/weaveplatform/artifactweave/issues/2301)
`BEFORE_REPO_CREATE`'s repository filter is mandatory (`mandatoryFilter` true in the
catalogue), as the 7.x code samples say a worker for it "must be configured with a
repository filter". A create or update of an enabled one without a filter, or with one
naming no repository, answers 400 with the messages every mandatory filter gives
(`filterCriteria.artifactFilterCriteria is required for BEFORE_REPO_CREATE`, or `… must
name a repository key or set anyLocal, anyRemote or anyFederated`) and saves nothing. The
status is the Workers API's 400 for invalid input; the text is ours **[I]**. The docs say it of no other repository action, so the other five keep an optional
filter **[I]**. Startup does not refuse an enabled `BEFORE_REPO_CREATE` worker stored
without a filter before that: the gate leaves it out of its index with one WARN line, so
it runs for no repository, rather than for every one, until it is saved with a filter
**[I]**. The repositories the server creates for itself (a
project's build-info repository, Distribution's auto-created repositories, federated
member sync and configuration federation applies) and the YAML configuration ask nothing
**[I]**, as JFrog excludes system-managed repositories. `AFTER_REPO_CREATE`,
`AFTER_REPO_UPDATE` and `AFTER_REPO_DELETE` join the `workers.after-actions` consumer from
the `repository.created`, `repository.updated` and `repository.deleted` events
([0011](0011-webhooks.md)), which `repositories.Create`, `Update` and `Remove` stage in
the change's transaction for every caller, the server's own included (but not the
first-start seed, which nothing can subscribe to yet), so they run once per committed change and never for one that rolled back. They are matched by the class
the event records, since a deleted repository is gone. `AFTER_REPO_CREATE`'s `config` is
read when the worker runs, and is absent once the repository is gone **[I]**;
`AFTER_REPO_UPDATE`'s `changeAttributes` are the event's; `AFTER_REPO_DELETE` carries
`statusCode` 200 and `partial` false **[I]**. These are distinct from `AFTER_DELETE`,
which still runs once per file a repository's removal deletes, matched by repository key.

**Build-info gates.** Since HOOK-07 ([#2262](https://github.com/weaveplatform/artifactweave/issues/2262))
the build service (`internal/artifacts/core/build`, `gate.go`) asks the same gate, with the
same combination, failure and warning rules, before a build-info document is published
(`PUT /api/build`, `jf rt bp`). `BEFORE_BUILD_INFO_SAVE` runs once the document is parsed,
its duplicate entries and `buildRetention` checked and the caller authorised, so an invalid
or unauthorised publish keeps its 400 or 403 and reaches no worker, and before the
publish's transaction. A `STOP` (or `2`) refuses with 409 and the worker's message in the
Artifactory errors list, and no run, document item or retention is stored, so a run with
the same identity that was published before stays as it was; an empty message reads
`Saving build '<name>' number '<number>' was refused by worker '<key>'` **[I]**. A `WARN`
publishes and sets the warning header. JFrog enforces this `STOP` only with an Advanced
Security or Curation entitlement and otherwise logs it; artifactweave always enforces it
(DV-215). Only a publish is a save **[I]**: an append (a server-side rewrite of the
document), a rename, a promotion, a deletion and a retention discard run neither
build-info action. The document item's write is a server write, so it asks no
`BEFORE_UPLOAD` or `BEFORE_CREATE`, and it still runs `AFTER_CREATE` as After-actions
describe. Following JFrog's 7.x samples
([workers code samples](https://docs.jfrog.com/administration/docs/workers-code-samples.md))
and its catalogue's `AfterBuildInfoSaveRequest`, both actions' payload is `{build}`, a
`DetailedBuildRun`, and carries no `userContext`. It is derived from the document
(`artifacts/api.NewDetailedBuildRun`), not the document itself, so members JFrog's type
lacks (`vcs`, `issues`, environment properties) are not sent: `buildAgent` and `agent`
read `name/version`, an artifact's `remotePath` is its `originalDeploymentRepo` and `path`
joined by `/`, an artifact's `properties` and a dependency's `requestedBy` are JSON text,
`scopes` are joined by `,`, `promotionStatuses` are the document's `statuses` with
`releaseStatus` the last one's status, and `buildRepo` is the build-info repository; every
member is sent, empty when the document lacks it **[I]**. A payload over
`workers.payload_limit` fails its execution with `WORKER_PAYLOAD_TOO_LARGE`, recorded as
any failure, and the publish proceeds as for any failed worker **[I]**: a large build is
published without being checked. Both actions run for every published build:
`AFTER_BUILD_INFO_SAVE` refuses a filter at save, and `BEFORE_BUILD_INFO_SAVE` accepts the
optional repository filter every artifactory action offers and ignores it **[I]**.
`AFTER_BUILD_INFO_SAVE` joins the `workers.after-actions` consumer from `build.uploaded`,
which only a publish stages, in its transaction, so it runs once per committed publish and
never for one that rolled back. The run reads the stored document by the identity the
event records (project, name, number and started) through `artifacts/api.BuildDocuments`
when it runs, rather than carrying it in the outbox, so a run deleted or renamed before
then sends no `build` and is recorded as any other **[I]**; a failure to read it is
retried.

**Replication gates.** Since HOOK-12 ([#2267](https://github.com/weaveplatform/artifactweave/issues/2267))
single push replication (`internal/federation/core/replication`, `push_workers.go`) asks
the same `Gate`, which `internal/app` hands the federation module when it opens push
(`PushOptions.Gate`), with the same combination and failure rules, once per item of a
run, between the item's inspection and the target mutation: `BEFORE_DIRECTORY_REPLICATION`
for a folder and `BEFORE_FILE_REPLICATION` for a file the target lacks (a target that
already holds the content is only verified, and asks nothing), `BEFORE_PROPERTY_REPLICATION`
before an item's differing properties are replaced, and `BEFORE_DELETE_REPLICATION` before
`syncDeletes` deletes a target file. A push runs in the background, outside every metadata
transaction, where it already makes its network calls; the gate runs there too, under the
run's target reservation, which is renewed while the step runs and whose loss cancels it,
and the mutation checks the ownership fence again after the gate. `Wants` answers from the
index, so a push with no enabled replication worker reads nothing more per item. A `STOP`
skips that item alone: it is settled as skipped with the reason `worker_refused` **[I]**,
as a source or target change is, and the run goes on with the next item, never retrying
it; the worker's message, free text from a script, stays in its execution history and
never reaches the replication status, which reads `warn` for a run with a skipped item. A
refused folder leaves its files, which are items of their own, to their own gate **[I]**;
a refused delete keeps the target's file; a refused property sync leaves the content
verified and the properties as they were. A `WARN` proceeds with a WARN line naming the
workers (`GateDecision.Warned`); a worker that fails proceeds, as for every gate. Nothing
records that the gate was asked, so an attempt that ends between the gate and the
mutation asks again on the next. The payload is 7.x's, the same for all five actions
([workers code samples](https://docs.jfrog.com/administration/docs/workers-code-samples.md)):
`metadata` (the source item's `repoPath` and `repoType` 1), `userContext` (the run's
restored, verified author: the configuration's schedule author or whoever started the run
**[I]**) and `targetInfo` (`instanceUrl`, the configured URL without its repository
segment or any credential **[I]**, and `repoKey`); a property replication carries no
properties. The filter matches the source repository. Pull replication and federated
mirroring run no replication worker **[I]**. 7.x enforces a directory or file `STOP` only
with a JAS or Curation entitlement; artifactweave always enforces it (DV-215).
`BEFORE_STATISTICS_REPLICATION` is accepted and runs through the gate, but statistics
replication is refused at admission (`ErrPushStatistics`), so P37, which owns statistics
synchronisation, owns its call site.

**Download after-actions.** Since HOOK-09 ([#2264](https://github.com/weaveplatform/artifactweave/issues/2264))
the artifacts module hands each download's outcome to an after-action hook, the
`AfterHook` contract in `internal/artifacts/api` (`hooks.go`), which the workers module
implements (`internal/workers/core/afteraction`, `after_download.go`) over the gate's
index and `internal/app` registers, so artifacts never imports workers. The seam is the
download gate's entry, `itemkit.Kit.GateDownload`, which records the file before it asks
`BEFORE_DOWNLOAD`, so both actions cover exactly the download gates' sites
(`TestUnitAfterDownloadSeamIsTheGate`), plus checksum files. A router middleware,
`TrackDownloads`, watches a `GET` or `HEAD` only while an enabled worker of either
action exists: otherwise a download pays two map lookups and allocates nothing.
`AFTER_DOWNLOAD` is queued as the status line goes out, for a 200, a 206 from the
first byte, a redirect to the content, a `HEAD` (`headOnly`) and a checksum file
(`checksum`) **[I]**: 7.x "triggers when an artifact download process is initiated
without waiting for it to complete" ([worker event types](https://docs.jfrog.com/administration/docs/worker-event-types.md)),
which supersedes the ticket's "after the stream completes". A 304, a 416, a later range
and a folder listing queue nothing **[I]**. `AFTER_DOWNLOAD_ERROR` ("after an error
occurs while downloading an artifact") is queued for a 404 or a 5xx answered to a
caller who may read the file (the gate ran, or the caller's read was checked on the
item route: a file missing from storage, an upstream failure through a remote
repository), and for a stream that started and did not complete, which has already
queued `AFTER_DOWNLOAD` **[I]**. A 401 or 403, a refusal hidden as a 404, a
`BEFORE_DOWNLOAD` or `BEFORE_DOWNLOAD_REQUEST` stop and a 404 through a virtual
repository (which cannot be told from a member's hidden refusal) queue nothing **[I]**
(baseline rule 12). The payloads follow JFrog's samples: `BEFORE_DOWNLOAD`'s
`metadata`, `headers` (`requestHeaders` for the error) without credentials, and
`userContext`; the error carries no status or reason, so the catalogue's sample no
longer has them, and the workflow page's claim that an error worker can "customize the
error communicated to the client" has no field in the response type, so the answer is
never changed **[I]**. The queue write is its own, off the request (a goroutine the
module's `Close` waits for), through `Dispatch`, which reads the enabled workers of
the action and matches their filter before it queues anything; a failure is a WARN
line naming the action and repository. A payload over `workers.payload_limit` or the
32 KiB a queued run holds loses its headers, largest first **[I]**; one that still does
not fit is a WARN line with `WORKER_PAYLOAD_TOO_LARGE` and runs nothing.

**Remote gates.** Since HOOK-10 ([#2265](https://github.com/weaveplatform/artifactweave/issues/2265))
a remote repository's retrieval policy (`internal/artifacts/core/remote`) asks the
`RemoteHooks` contract in `internal/artifacts/api` (`hooks_remote.go`), which the workers
module implements over the same gate index (`internal/workers/core/gate`, `remote.go`)
and `internal/app` registers. A `BEFORE_REMOTE_INFO` worker runs right before the
remote's information request (the `HEAD` preflight, or a `HEAD` the caller sent) and a
`BEFORE_REMOTE_DOWNLOAD` worker right before the content `GET`, in 7.x's workflow order
([worker event types](https://docs.jfrog.com/administration/docs/worker-event-types.md));
the transport (`internal/artifacts/adapters/upstream`) calls each just before its
exchange, so a download `STOP` follows the `HEAD` and sends no `GET`, and a
`bypassHeadRequests` remote runs only the download worker **[I]**. Each runs at most once
per read, also across a registry's auth retry; the docker registry path sends only
`GET`s, so it runs only `BEFORE_REMOTE_DOWNLOAD` **[I]**. A read the cache answers, an
offline or assumed-offline remote, a cooldown, a Smart Remote peer read and a remote
search run no remote worker **[I]**. A read a worker wants takes its own exchange
instead of joining a single flight, since another caller's workers must not decide or
change it; two such reads of one path fill side by side and the superseded one serves
the other's copy **[I]**. The payload is 7.x's `{metadata, userContext, headers}`
(`metadata` is the download metadata with `repoType` 2 and `originalRepoPath` the
remote's own path **[I]**; `headers` are the caller's, without credentials). The
response's `headers`, `{name: {value: [...]}}`, are added to that one request after
the remote's own credentials and custom headers are applied, and follow a redirect on
the same origin only; the engine also reads `requestHeaders` (research 17's spelling),
`headers` winning **[I]**. Workers combine in key order: the first `STOP` refuses, `WARN`
messages are joined into the warning header, and the first worker to set a header name
wins **[I]**; a worker may not set `Authorization`, `Proxy-Authorization`, `Cookie`,
`Host`, `Content-Length`, hop-by-hop headers, the conditional headers or `Range`, which
are dropped with a WARN line naming the worker **[I]**. A `STOP` refuses the read with 409
and the worker's message (by default `Download of '<repo>/<path>' was refused by
worker '<key>'`) in the API's own error envelope; it is not an upstream failure, so the
remote records no failure, no negative cache entry and no cached item, and serves no
stale copy, as 7.161.26's `RemoteRepoBase.getRemoteResource` rethrows the worker's stop past
its missed-retrieval and expired-cache handling. In 7.x a `STOP` is enforced only with a JAS or Curation entitlement;
artifactweave always enforces it (DV-215). A worker error proceeds, as every gate does.
`AFTER_REMOTE_DOWNLOAD` is queued once per fill after the cached copy is committed,
through Download after-actions' `Dispatch`, with `{metadata, userContext,
responseHeaders}` (the upstream's answer, without `Set-Cookie`) and the leader's
request **[I]**; 7.x's sample has no status code, so none is sent. No remote worker runs
inside a transaction. A router middleware, `TrackRemoteReads`, hands the request's facts
to the policy only while an enabled remote worker exists; otherwise a read pays seven
map lookups in the middleware and six in the policy per remote read, and allocates
nothing (`TestUnitTrackRemoteReadsWithoutWorkers`, `TestUnitRemoteHooksUnwantedAllocateNothing`,
`TestUnitRemoteAltChecksWithoutWorkersAllocateNothing`).

Since HOOK-11 ([#2266](https://github.com/weaveplatform/artifactweave/issues/2266)) the
same contract runs the four alternative actions at the same seam. A read runs, in order:
`ALT_REMOTE_PATH`, then `BEFORE_REMOTE_INFO`, then `BEFORE_REMOTE_DOWNLOAD`, then
`ALT_ALL_RESPONSES` and `ALT_RESPONSE`, then `ALT_REMOTE_CONTENT`, then the cache commit,
then `AFTER_REMOTE_DOWNLOAD` (`TestAccRemoteHooksRunInWorkflowOrder`).
- `ALT_REMOTE_PATH` runs once per read, just before its first upstream request. Its
  payload is 7.x's `{repoPath, repoType, userContext}`. The first `modifiedRepoPath`
  in key order (`{key, path}` or `"repo/path"`) becomes the path of every request of
  the read: the `HEAD`, the `GET` and a revalidation. The cache key, the item path and
  the answer keep the requested path, and the copy is cached under it **[I]**, as the
  user-plugin `altRemotePath` the action replaced did. The path is used only when it
  names the same repository and is a clean relative file path (no empty or dot
  segments, backslash, NUL or line break). It then resolves under the remote's
  configured URL, on its host, so a worker cannot reach another host or another
  repository's upstream. `workers.http_allow_list` governs a worker's own requests,
  not this one. A path that fails these checks, and one for a read whose format maps
  the path itself (Docker, Go, a Maven layout mapping, an absolute URL), is ignored
  with a WARN line naming the worker, and the requested path is fetched **[I]**. Later
  payloads name the alternative path as `metadata.repoPath` and the requested one as
  `originalRepoPath` **[I]**.
- `ALT_ALL_RESPONSES` runs on every upstream response the policy receives, whatever its
  status, and `ALT_RESPONSE` on a 200 or 206 only **[I]**. Both run before the policy acts
  on the response: before a 410 is read as a miss, before any response or failure is
  recorded. Their payload is 7.x's `{metadata, userContext, headers}`, and the headers
  are the upstream response's without `Set-Cookie` **[I]**. The `HEAD` preflight runs
  inside the transport, so a preflight followed by a `GET` is seen as the `GET`'s
  response; a `HEAD` sent as it is, or one answered with 304 or 4xx, is seen as itself
  **[I]**.
- `ALT_REMOTE_CONTENT` runs on a 200 to a content `GET`, before any of the body is read,
  with `{repoPath, repoType, userContext}`. It does not run for a `HEAD`, a 304 or a
  404. 7.x's event page says it triggers "before downloading the remote content", and
  its workflow page lists it after `AFTER_REMOTE_DOWNLOAD`. Placing it before admission
  is the only position where a refusal can still leave nothing cached **[I]**.
- A `STOP` from any of them answers 409 with the worker's message. The body is closed
  unread, and nothing is cached or recorded: no item, no negative entry, no response or
  failure state, no stale copy **[I]**. `WARN` adds `X-JFrog-Worker-Warning`, and a worker
  error proceeds. 7.x enforces an `ALT_REMOTE_PATH`, `ALT_ALL_RESPONSES` or
  `ALT_REMOTE_CONTENT` `STOP` only with a JAS or Curation entitlement; artifactweave
  always enforces it (DV-215). 7.x documents no such rule for the deprecated
  `ALT_RESPONSE`. A `modifiedRepoPath` in any other action's result is ignored, because only
  `ALT_REMOTE_PATH`'s catalogue entry declares it.
- A read any of the four selects takes its own exchange, as a read a before-remote
  worker selects does.

**After-actions** ([#2257](https://github.com/weaveplatform/artifactweave/issues/2257)).
The workers module is the event bus's first production consumer: `workers.after-actions`
subscribes to `artifact.deployed` and `artifact.cached`, since HOOK-04 to
`artifact.copied`, `artifact.moved` and `artifact.deleted`, since HOOK-05 to
`property.added` and `property.deleted`, since HOOK-06 to `repository.created`,
`repository.updated` and `repository.deleted`, since HOOK-07 to `build.uploaded`, and the
later after-action topics join the
same consumer. Inside the event's transaction its handler only reads (the
repository's class through `artifacts/api`, the enabled workers of the action, an alias
such as `AFTER_SAVE` included) and queues one self-contained `workers.run-after` work item
per matching worker, keyed `<worker>/<delivery key>`, so a redelivery merges and two
events never do ([0033](0033-persistent-work-queue.md)). No worker runs inside the
creating transaction or the event's, and a crash between commit and run loses nothing:
the event or the item is still there after a restart. Producers that are not events
(downloads) queue the same item through `workers/api.Workers.Dispatch`. `AFTER_CREATE`
fires for every created file, whether deployed, published, pushed or written by the
server (a replication apply) **[I]**, and for a remote cache fill **[I]**: the action's
filter offers `anyRemote`, which only cache writes could match. Folders and raw cache
representations do not fire it **[I]**. The work handler runs outside any transaction and
skips a worker that is gone, disabled, blocked or saved under another action since
**[I]**. A script failure or a limit breach is recorded and counted, and the item
completes: running a failing script again would only feed its back-off **[I]**. Only an
infrastructure failure the engine marks retryable (a store failure,
`WORKER_QUEUE_TIMEOUT`, the pool closing) goes back to the queue, which retries with its
back-off and parks after its attempts. Runs are not ordered across items or workers
**[I]**; one worker never runs twice at once. A worker that creates files from
`AFTER_CREATE` triggers itself, and nothing prevents it **[I]**; the back-off and the
single flight bound the damage. Setting a property emits `property.added`, so a worker
that tags the created file does not. `AFTER_COPY` and `AFTER_MOVE` run once per copied or
moved item, folders included, and their filter matches the source **[I]**; the payload's
`artifactProperties` are the target's, read when the worker runs (`{}` when it has none,
absent once the target is gone), and a failure to read them is retried **[I]**. `AFTER_DELETE` runs once per
deleted file, whoever deleted it: a client, a system deletion, a repository's removal
(matched by repository key alone, since the repository is gone) or an archive move
**[I]**; folders and raw cache representations do not fire it **[I]**. Its
`skipTrashcan` is false, since the event does not say **[I]**. `AFTER_PROPERTY_CREATE` and
`AFTER_PROPERTY_DELETE` run once per committed key transition (a key added or its values
changed, and a key removed), whatever made it: a property API, a deploy's matrix
parameters, a copy's properties, a format's annotations, a federated apply **[I]**, since
the event is the committed fact; folders and a repository's root run them too. Their
filter's repository is mandatory, as the platform provider's map requires
([J] terraform-provider-platform 2.2.11 `resource_workers_service.go:70`). A property event
carries the key but no values ([0011](0011-webhooks.md)), which keeps values out of the
outbox that also feeds webhooks, so `AFTER_PROPERTY_CREATE`'s `values` are the key's values
read when the worker runs: empty once the key or the item is gone, and the run is recorded
as any other **[I]**. A failure to read them is retried. `itemInfo.created` is 0 and its
`lastModified` the change's commit time, since the event keeps neither **[I]**.

**Filters.** `filterCriteria.artifactFilterCriteria` (repository keys, include and exclude
patterns, `anyLocal`, `anyRemote`, `anyFederated`) is evaluated before a runtime is
created, so a worker that does not match costs nothing. Include and exclude patterns are
Ant patterns, as JFrog documents them and as repository include patterns are matched
(`**` crosses directories, `*` does not).

**Scheduled workers.** A `SCHEDULED_EVENT` worker runs on `filterCriteria.schedule`
`{cron, timezone}` ([#2255](https://github.com/weaveplatform/artifactweave/issues/2255)).
The cron is the pinned client's dialect **[J]**: five fields (minute, hour, day of month,
month, day of week) with minute resolution, as `jf worker edit-schedule` validates them
with `robfig/cron/v3`, day of week 0-6 with Sunday 0, and the timezone defaults to UTC.
The schedule runs through the platform scheduler ([0033](0033-persistent-work-queue.md)),
which reads Quartz, so it is translated exactly:

- each field becomes the values it selects (`*` for all of them), day of week shifted to
  Quartz's Sunday 1;
- `robfig/cron/v3` ANDs the two day fields when either is `*` or `?` (unstepped or
  stepped by 1) and ORs them otherwise. With a starred day field that field becomes `?`
  and one Quartz expression results. With both restricted, a field that selects every
  day makes it every day; anything else, such as `0 0 1 * 1` (the 1st or a Monday),
  becomes two expressions, by day of month and by day of week, kept as the references
  `workers.scheduled/<key>` and `workers.scheduled/<key>/dow`. A minute both select runs
  once: the day-of-week handler skips it.

The schedule follows the worker's row, read under its row lock after each committed
save, enable, disable, action change or delete; an edit or a re-enable starts from now
without catching up, and a delete removes the references. A start-up reconciliation
repairs a crash between a save's commit and that observer **[I]**. An occurrence is
admitted once across instances by the scheduler's position and the queue lease, and runs
through the engine triggered by `scheduler` with the payload `{"triggerID": <id>}`
**[I]**. A missed occurrence, one whose next occurrence is already due, is skipped, so an
instance back from downtime runs a worker once, not once per missed fire **[I]**. A
disabled or blocked worker's occurrences are skipped and count nothing; a script failure
is recorded and counted and never retried; an engine failure that may be retried (a store
failure, `WORKER_QUEUE_TIMEOUT`, a pool closing) goes back to the queue, so a worker whose
instance dies mid-run may run again for that occurrence: scheduled runs are at least
once **[I]**.

**API surface.** artifactweave serves 27 Workers operations under `/worker/api`, every one
`implemented` in the [API reliability ledger](../api-reliability/operations.json):

- the 15 that JFrog's Platform REST API family publishes: the two probes, `v1/actions`,
  `v2/actions`, `scaffold/tsconfig`, the v1 create, update, list, read and delete, execute,
  rerun, the two v1 tests and `execution_history`;
- four that only the pinned `jf worker` calls (API-01,
  [#2245](https://github.com/weaveplatform/artifactweave/issues/2245)): `POST` and
  `PUT /worker/api/v2/workers` (201 and 204, no body), `POST /worker/api/v2/test/{workerKey}`
  and `GET /worker/api/v1/options`, whose `edition.maxCodeChars` is `workers.source_limit`.
  These are **[J]**, from the client's source, and **[I]** in their answers;
- the eight of JFrog's Workers API family: the seven Chains operations and List Code
  Samples, which always answers `{"data":[],"dataStatus":"unavailable","repoUrl":""}`.

`GET /worker/api/v1/workers` answers `{"workers": [...]}` as the pinned client reads it, and
not the bare array JFrog's page shows (user decision 2026-12-06; the parity baseline keeps
the difference as a divergence) **[I]**. It lists one scope, with `action` and `projectKey`
filters. `version` is stored and not returned by a read **[I]**. Every Workers failure is
answered in the Access envelope `{"errors":[{"code","message"}]}` **[I]**. Execute answers
`{data, executionStatus}`, and a failed run 400 with `"<ERROR_CODE>: <message>"` **[I]**.
A test answers its result keyed by the action in lower camel case. Rerun takes
`{"historyEntryId": <traceId>}`, the trace ID of a history entry **[I]**. The history is a
bare array, newest first, with `traceId`, `workerKey`, `workerType`, `workerProjectKey`,
`executedVersion`, `triggeredBy`, `testRun`, `startTimeMillis`, `endTimeMillis`,
`executionStatus` and, for a failure, `errorCode` and `errorMessage`. A before-action's
warning is sent as the `X-JFrog-Worker-Warning` header **[I]** (Download gates).

**Catalogue and tooling endpoints.** `/worker/api/v1/actions` and `/v2/actions` list the
actions artifactweave supports with its own sample payloads, sample code and TypeScript
type definitions; `scaffold/tsconfig` returns a configuration targeting ES2022, the level
the transpiler compiles to (`model.ScriptTarget`; a test holds the two equal). `test`
runs unsaved code against a supplied payload without side effects through
`platformHttp` (writes are refused); `rerun` replays a recorded execution's payload.
Execution history keeps the payload, result, logs, duration and status per execution,
pruned by age.

**Authoring authority.** Creation records the worker's creator. An executable
revision and every test supplying code for a saved key require a platform
administrator, or the creator admitted as an administrator of the named project,
with a credential carrying full execution scope. Any platform administrator may
change the code, as 7.x's [Update Worker](https://docs.jfrog.com/administration/reference/updateWorker)
asks only for Platform Admin ([#2505](https://github.com/weaveplatform/artifactweave/issues/2505),
which drops SEC-14's creator-only rule for them): the code still runs as the creator, whose
permissions cannot exceed a platform administrator's. Another project administrator cannot,
since they would gain the creator's permissions. A project-bound or named-role-only token
can be sufficient for metadata management and still receive 403 for authoring. Other
admitted administrators can update metadata, including resending the approved source. Shared execution and reruns run the
approved program with the creator's current permissions through the platform
handler. Keyed tests of new workers retain the pre-deploy CLI workflow. This
is the maintainer's P18 authoring decision **[I]**. [SEC-14](https://github.com/weaveplatform/artifactweave/issues/2411)

**Secrets.** Values a worker needs (for example an outbound API key) are stored as worker
secrets, sealed ([0017](0017-sealed-columns-and-master-key.md)), and exposed to the worker
as `context.secrets.get(key)`, the member JFrog's `jfrog-workers` type definitions
declare **[J]**; properties likewise as `context.properties.get(key)` **[J]**. The server
unseals a secret only when a script asks for it and sends that value alone; an unknown key
reads as `undefined` **[I]**. In a test run a staged value replaces the saved one and a
staged `markedForRemoval` hides it (RT-04). A save applies its
`secrets` list in the order sent, as `jf worker deploy` sends a changed secret as a removal
followed by its new value: a value sets the secret, `markedForRemoval` removes one that
exists, and an entry without a value keeps the stored one on update and is refused
otherwise [I]. Each value is sealed with purpose `worker_secrets.value` for row
`<worker>/<name>` in the save's transaction. A read returns secret keys alone, and no
answer, log line or error carries a value (API-03).

## Rationale

goja is mature, pure Go and used at scale for user scripts; esbuild's Go API transpiles
TypeScript without a Node toolchain. Together they keep the binary static: the helper
processes are the same binary, so no separate runtime is shipped or versioned. A
before-hook pays one pipe round trip to a warm helper, the price of the enforceable memory
cap and the crash isolation described under execution hosts. Evaluating filters before creating a runtime and creating a fresh
runtime per execution keep isolation simple: no state leaks between runs except through
`state`.

Alternatives considered (by the owner):

- *QuickJS on wazero.* Real memory limits and stronger isolation, at the cost of less
  mature bindings and slower start-up.
- *goja inside the server process with heap sampling.* No process management, but
  allocations cannot be attributed to one execution while others run, so the cap would be
  approximate and a runaway script would still pressure the server. Rejected in favour of
  helper processes.
- *A Node or Deno sidecar.* Most compatible with JFrog's runtime, but breaks the single
  binary.

## Constraints

- The memory cap is measured, not reserved: a script can overshoot by what it allocates
  in one 10 ms sampling interval before the interrupt, bounded by the hard kill at twice
  the cap. Platform calls made through the server count against the execution's time
  but not its memory.
- Each helper costs a Go runtime's baseline memory (a few MiB); helpers run only while
  at least one worker is enabled.
- goja implements ECMAScript with gaps; features esbuild cannot lower and goja does not
  support fail at save time with the compile error, and the supported subset is documented
  for authors.
- Before-actions add latency to the hooked requests. A request no enabled worker selects
  pays an index lookup and nothing else (`TestAccWorkersUnmatchedDownloadLatency`).
  `GET /artifactory/api/v1/metrics` reports executions, outcomes, duration, queue
  time, CPU time and last peak heap per worker. Each before-action gate also reports
  the operation's full wait across workers, including queueing, by action and final
  decision ([0016](0016-observability-and-health.md)). Logs and execution history
  continue to report individual runs.
- The stop and warn result statuses per action are not documented beyond
  `DOWNLOAD_PROCEED`; artifactweave defines `<FAMILY>_PROCEED`, `<FAMILY>_STOP` and
  `<FAMILY>_WARN` per action, accepts the numbers and bare names beside them, and records
  them as unverified until captured (#216).

## Verification

- A TypeScript `BEFORE_DOWNLOAD` worker refuses a download and an `AFTER_CREATE` worker
  sets a property, in the acceptance suite. The download half runs since HOOK-01:
  `TestAccWorkersBeforeDownloadOverStores` and the `jf rt dl` scenario in
  `workers_hooks.feature`, on SQLite and PostgreSQL. The upload and create gates run
  since HOOK-03: `TestAccWorkersBeforeUploadOverStores`, the `jf rt u` scenario in
  `workers_upload_hooks.feature` on SQLite and PostgreSQL, and the crane push a
  `BEFORE_CREATE` worker refuses in `docker.feature`. The property gates and
  after-actions run since HOOK-05: `TestAccWorkersPropertiesOverStores` and the
  `jf rt sp`/`jf rt delp` scenario in `workers_properties.feature`, on SQLite and
  PostgreSQL. The repository gates and after-actions run since HOOK-06:
  `TestAccWorkersRepositoryOverStores` on SQLite and PostgreSQL, and the
  `jf rt repo-create`/`repo-delete` scenario in `repositories.feature`.
- A `BEFORE_FILE_REPLICATION` worker `jf worker deploy` saves keeps a file off a push
  replication's target, and the replication gates run as Replication gates describe, since
  HOOK-12: `TestAccSinglePushWorkers*` and `workers_replication_hooks.feature`, on SQLite
  and PostgreSQL.
- An `AFTER_DOWNLOAD` worker tags a file `jf rt dl` downloads, and the download after-actions
  run as Download after-actions describe, since HOOK-09: `TestAccWorkersAfterDownloadOverStores`
  and `workers_download_hooks.feature`, on SQLite and PostgreSQL.
- A `BEFORE_REMOTE_DOWNLOAD` worker refuses a remote fetch `jf rt direct-download` asks
  for after the `HEAD`, sending no `GET`, and the remote gates run as Remote gates
  describe, since HOOK-10: `TestAccWorkersRemoteDownloadOverStores` and
  `workers_remote_hooks.feature`, on SQLite and PostgreSQL.
- An `ALT_REMOTE_PATH` worker sends a remote fetch that `jf rt direct-download` asks for
  to another path, and the copy is served, cached, at the requested path; an
  `ALT_REMOTE_CONTENT` worker's `STOP` answers 409 and caches nothing. Both run since
  HOOK-11: `workers_remote_alt_path.feature` on SQLite and PostgreSQL, and the
  `core/remote` tests in `hooks_alt_test.go`.
- An infinite loop is interrupted at the timeout and recorded as failed; ten failures
  block the worker (`TestUnitEngineBackoff`, `TestAccWorkersEngineOverStores`). Through the
  binary since QUA-02 ([#2268](https://github.com/weaveplatform/artifactweave/issues/2268)),
  in `workers_exit.feature` on SQLite and PostgreSQL: a loop awaiting `context.wait` fails
  with `WORKER_EXECUTION_TIMEOUT` within 25 s and the next execution succeeds; ten failures
  block the worker, whose next execute answers 400 "is blocked until" and is not recorded,
  while a test run neither counts nor is blocked; the worker runs again after the 2 s block;
  and ten concurrent executions of one worker run one at a time, losing no state update.
- A worker that allocates past 64 MiB fails with the memory-limit error, the server's own
  heap is unaffected, and the next execution runs on a healthy helper; a script that
  ignores the interrupt is killed and its helper replaced (`TestUnitPoolServerHeapUnaffected`,
  `TestUnitPoolKillsAfterBreach`, `TestUnitPoolReplacesExitedHelper`). Through the binary
  since QUA-02: in `workers_exit.feature`, memory past the cap, one 256 MiB native
  allocation, a timeout, a busy loop, an exception, a floating promise and a result over
  100 KiB each fail one execution with their code on the same pool, the server answers its
  ping after each, and the next execution succeeds.
- A worker that burns more than 1 s of CPU fails with the CPU-limit error (also through the
  binary in `workers_exit.feature`, before the 5 s call time).
- Outbound requests to a host outside the allow-list and to loopback are refused; since
  QUA-02, `workers_exit.feature` refuses a host off the list, `127.0.0.1` and this instance,
  and reaches an allow-listed host by its exact origin.
- An after-action is durable: a server killed after the creating transaction committed and
  before its `AFTER_CREATE` worker ran runs it exactly once after the restart, on SQLite and
  PostgreSQL (`workers_exit.feature`, QUA-02), and a download no worker selects is as fast,
  within the measurement's noise, as with no enabled download worker
  (`TestAccWorkersUnmatchedDownloadLatency`).
- `jf worker` 2.131.0 runs its native workflow against the binary on SQLite and PostgreSQL:
  `init`, `deploy` (create and update, with `--changes-*`), `add-secret`, `list`,
  `test-run`, `execute`, `execution-history`, `list-event`, `edit-schedule` and `undeploy`
  (`workers.feature`, `workers_execution.feature`).
- Every action name the catalogue accepts has a producer test or a receiving phase:
  `internal/workers/action_producers.json`, kept true by `TestUnitEveryActionHasAProducer`,
  which P20 reads.
- All 44 produced actions together, since QUA-04 ([#2326](https://github.com/weaveplatform/artifactweave/issues/2326)),
  in `workers_integrated.feature` on SQLite and PostgreSQL with jf 2.131.0: one instance
  with an enabled worker for each, and a decoy bound to an untouched repository for each
  that a repository filter selects, runs one jf session (upload, download, copy, move,
  properties, delete, a repository's create, update and delete, a build publish, a token
  create, a remote download) with a token revocation, a push replication run to a second
  instance, a `GENERIC_EVENT` execute, a `SCHEDULED_EVENT` cron and the expiry sweep. Each
  worker runs exactly once with its catalogue sample's members, and no decoy runs. With a
  `STOP` worker on each deciding before-action and each `ALT_*` action, every operation is
  refused in its documented form, nothing is written, the event stream does not move, no
  after-action is queued, and an after-action sentinel runs only for the item created
  after them.
- Terraform `platform_workers_service` applies, plans clean and destroys, with
  `jfrog/platform` 2.2.11: the [workers reference](../../../deploy/artifactweave/terraform/workers/README.md)
  saves a repository-filtered worker with secrets, a scheduled worker and an unfiltered
  one, and changes them in a second revision (QUA-01,
  [#2252](https://github.com/weaveplatform/artifactweave/issues/2252)).
- A scheduled worker's cron translates to Quartz expressions whose fires equal
  `robfig/cron/v3`'s (`TestUnitCronToQuartz`); it runs once a minute, skips a blocked
  worker, does not retry a script failure, runs once after downtime and once across two
  instances (`TestAccWorkersScheduledOverStores`, `TestAccWorkersScheduledTwoInstances`).
- `FuzzReadFrame` checks frame length bounds, distinguishes a clean end of the pipe
  from a protocol error and checks that re-encoding a decoded frame is stable.

## References

- [Research 16](../16-enterprise-products.md), section 5
- [0007](0007-remote-repositories.md), [0011](0011-webhooks.md), [0017](0017-sealed-columns-and-master-key.md)
- goja: <https://github.com/dop251/goja>
- esbuild Go API: <https://pkg.go.dev/github.com/evanw/esbuild/pkg/api>
- <https://docs.jfrog.com/administration/docs/typescript-code-for-workers.md>
- <https://docs.jfrog.com/administration/docs/workers-limitations.md>
