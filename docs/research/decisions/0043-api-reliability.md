# 0043: API retry safety and bounded execution

Status: Proposed

Implementation status (2026-12-15): **delivered in P18, wire confirmation owned by P19** ([#890](https://github.com/weaveplatform/artifactweave/issues/890), [operation ledger and review](../api-reliability/README.md)). Request budgets, retry handling and bounded execution have regression coverage. [P18 qualification](https://github.com/weaveplatform/artifactweave/issues/2378) remains open.

Tracked by [#890](https://github.com/weaveplatform/artifactweave/issues/890).
Source review starts at `0d628cbf073933c51af06cc9e594bbd6dafc9d47` (2026-10-28).
Amended by [#1401](https://github.com/weaveplatform/artifactweave/issues/1401)
(2026-11-12) with the rules every operation follows, under the API principles
baseline [#1395](https://github.com/weaveplatform/artifactweave/issues/1395):
see [Rules for every operation](#rules-for-every-operation).
[#1405](https://github.com/weaveplatform/artifactweave/issues/1405) to
[#1412](https://github.com/weaveplatform/artifactweave/issues/1412) implement them.
Amended by [#1597](https://github.com/weaveplatform/artifactweave/issues/1597)
(2026-11-16), which moves the telemetry sinks to `ordinary`
([Classes moved since](#classes-moved-since)), and by
[#1598](https://github.com/weaveplatform/artifactweave/issues/1598) (2026-11-16), under
which a HEAD that the router answers through a GET operation is admitted as that GET
([Matching happens before routing](#cost-classes-and-how-admission-finds-them)), and by
[#1613](https://github.com/weaveplatform/artifactweave/issues/1613) (2026-11-16), which
extends that to the hand-written GET routes.
This decision describes artifactweave's implementation. It is not a live JFrog
compatibility capture. Header support, rejection statuses and the Access page
cap need confirmation under [#216/P19](https://github.com/weaveplatform/artifactweave/issues/216).

## Standards and compatibility boundary

[RFC 9110 §9.2.2](https://www.rfc-editor.org/rfc/rfc9110.html#section-9.2.2)
defines idempotency by intended effects. It does not promise identical response
statuses, nor does it make every operation using PUT or DELETE safely repeatable
when the implementation selects changing resources or causes additional effects.
A timeout or 500 leaves completion ambiguous; a 422 is not a universal rollback
guarantee either. In particular, a key-mismatch 422 can follow a successful earlier
request.

The [Idempotency-Key draft-08](https://www.ietf.org/archive/id/draft-ietf-httpapi-idempotency-key-header-08.html),
published 2026-10-22, specifies a structured string. It remains an Internet-Draft.
The optional key extension below accepts a bounded subset of those strings.
It waits for an in-progress transaction rather than immediately returning the
draft's suggested concurrent-request conflict. No generic retry middleware is
added to generated clients. [RFC 6585 §4](https://www.rfc-editor.org/rfc/rfc6585.html#section-4)
and the [RateLimit draft-11](https://www.ietf.org/archive/id/draft-ietf-httpapi-ratelimit-headers-11.html)
are the references for incoming overload responses; the latter is also a draft.
On 2026-11-12 the IETF datatracker lists -08 and -11 as the current revisions of
both working-group drafts, so neither has moved since this record cited them. The
header syntax stays at -11 until this record is amended for a later revision.

## Rules for every operation

Every operation in the specs under `api/src` declares three classes:
`x-idempotency`, `x-cost` and, when it returns a collection, `x-pagination`. A class
describes how the operation answers now; a 501 stub declares the class it is meant
to have once served, except where that would change how it is admitted today (see
[Cost classes](#cost-classes-and-how-admission-finds-them)). The rules below hold
the server, the generated code and the [operation ledger](../api-reliability/README.md)
to those classes. Served behavior follows them: build append, build delete in both
forms and build promotion accept a key and replay it; admission takes each
request's cost class from the operation table; Get Repositories with `limit` and
the Access v2 permissions list page in the store and point to the next page; and
`complete` lists are written from store pages. Where a served list still collects
before it writes, the ledger says why ([Paging](#paging-classes-and-the-next-pointer)).

JFrog's contract comes first. On an operation JFrog defines, every documented
parameter, body and status stays. The rules add only optional extensions that
JFrog's clients never send or can ignore: the `Idempotency-Key` request header,
and the `RateLimit`, `RateLimit-Policy`, `Retry-After` and `Link` (`rel="next"`)
response headers, each marked `x-artifactweave-extension: true` in the specs. A
request that uses none of them answers as before, apart from added response headers.

### What 7.x documents

The sources are in the research section
[7.x evidence for the operation rules](../api-reliability/README.md#7x-evidence-for-the-operation-rules).
In short:

- No 7.x documentation page, release note, KB article or public Jira issue
  documents `Idempotency-Key` or any other request deduplication header. 7.x is
  retry safe only where a request names its target: a create with an existing key
  is refused, and a delete or replace names what it removes or replaces.
- 7.x documents 429 for concurrent search and AQL requests (from 7.84, per user
  from 7.146.7 self-managed, switched off by default since 7.84.16) and a rate
  limit on NuGet search (7.125.4), with no response header. 503 appears only on the
  JFConnect readiness and liveness probes and the cluster lock diagnostics. No page
  documents `Retry-After`, `RateLimit`, `RateLimit-Policy` or `X-RateLimit-*` on a
  JFrog answer.
- 7.x's lists page in five ways: `cursor` and `limit` (Access v2 users, groups,
  permissions and projects; Grid's `page_token`), `offset` and `limit` (Get
  Repositories since 7.173, the retention history, Distribution's `start_pos`,
  SCIM), page numbers (cleanup runs, federation failures), the package protocols'
  own (Docker `n` and `last`) and AQL's `.offset()` and `.limit()`. Most legacy REST
  lists have none.

So each rule reaches a JFrog operation only as an extension, and its syntax
follows the IETF drafts above rather than a JFrog convention.

### Idempotency classes

`x-idempotency` takes one of four values. The author picks the first that holds,
in this order:

1. **`safe`**: no intended effect beyond reading
   ([RFC 9110 §9.2.1](https://www.rfc-editor.org/rfc/rfc9110.html#section-9.2.1)).
   A POST that only reads (a search body, a status query, a signed part URL) is
   safe; a GET that acts, such as the CRAN archive move, is not. Effects the client
   did not ask for, such as filling a remote cache, download statistics, logs and
   rate counters, do not count.
2. **`natural`**: the request names its target, and repeating the identical request
   converges on the state one request gives, though the answer may differ (201 then
   409, 204 then 404; RFC 9110 §9.2.2). Examples: a create that refuses a
   duplicate, create-or-replace, delete, deploy to a path, setting or clearing a
   property or flag, a rename or move (a repeat finds the source gone), and
   recomputing an index. `x-idempotency-natural` lists the request elements that
   name the target, each as `<in>:<name>`: `path:repoKey`, `query:to`,
   `header:<name>`, `body:/username` (a JSON Pointer,
   [RFC 6901](https://www.rfc-editor.org/rfc/rfc6901.html), into a JSON body),
   `body:archive` (the coordinates an uploaded package declares), or the single
   entry `route` when the route itself names a singleton (the system configuration,
   the password policy, every user). An operation is not natural when the server
   picks the target as it runs (the latest run, a generated ID or name) or when each
   call adds something (appended modules, a promotion record, a new credential).
   Records of each request, such as audit entries, events and logs, do not count,
   since RFC 9110 lets a server log every request: the restriction PUT below adds
   an audit entry per call and is natural. Natural does not guard against another
   client's change between two attempts; a repeated delete removes whatever the
   name then means. A client that needs that guard reads the target to reconcile.
3. **`key`**: an action that is neither, whose whole effect commits in the metadata
   transaction (see [Replay](#replay-for-keyed-operations)) and whose answer carries
   no secret. It accepts the optional `Idempotency-Key` once it declares the shared
   `IdempotencyKey` parameter, which it does only when the server honors the key
   for it. A stub may be declared `key` as its intended class; it declares no
   parameter.
4. **`none`**: no retry protection exists, and `x-idempotency-reason` says why with
   one value from this closed list:
   - `secret-response`: the success answer carries a credential or private key
     (access and refresh tokens, legacy API keys and tokens, pairing tokens, the
     OIDC token exchange). A replay would have to store the secret or issue a second
     one, and both are refused. The client reconciles by listing its credentials and
     revoking any it did not receive.
   - `protocol-reconciliation`: a step of a multi-request protocol with recovery
     state of its own (multipart upload sessions, OCI upload offsets, Terraform
     state locks, Git LFS locks). The protocol's identifiers and status operations
     reconcile it, and its clients send no key.
   - `external-effect`: the request waits on an effect outside the metadata
     transaction that cannot roll back with it: a call to another service, peer or
     upstream (replication, distribution to edges, a webhook test, federation sync)
     or a write to the server's file system (export). Work enqueued inside the
     transaction is not external (see Replay).
   - `read-or-write`: one operation whose body chooses between a read and a write,
     so no single class fits. AQL is the case: `find` queries read, while its
     delete and update actions write. Clients retry proven reads and reconcile
     writes.
   - `record-reconciliation`: each call adds to, or reverses the newest of, a list of
     records the API serves, and the change does not fit one transaction with a
     receipt. Promoting a release bundle version places its files in transactions of
     its own while the client waits, makes a draft final even when it then refuses,
     and keeps a `FAILED` record of some refusals, which a receipt that rolls back
     with an error would take away. Rolling a promotion back reverses whichever is
     newest and removes its record, the resource a receipt would name. The client
     reads the version's promotion records before it repeats either.

   A new reason is added only for a case none of these covers, with its
   justification recorded here.

**A key where none is accepted.** A request whose `Idempotency-Key` reaches an
operation that does not declare `IdempotencyKey` answers 400 before
authentication, admission and routing, as it does today. That covers `safe`,
`natural` and `none` operations, `key` operations that do not declare the parameter
yet, hand-written aliases and native protocol routes, unknown paths, and 501 stubs:
a stub sent a key answers 400, not 501. Two or more `Idempotency-Key` fields answer
400 too. The 400 uses the path's error envelope, is not charged to any allowance
and carries no rate header. Its message named build append while append was the
only keyed operation; since delete and promotion accept a key too (#1410) it names
the rule instead, which changed only answers to requests that use the extension.
Reasons:

- It is today's answer, so no request changes.
- The draft says a client cannot assume that a server honors a key it sends
  (§2.5.1). Refusing is the only way to tell the client its retry is not protected;
  silently ignoring a key on a `none` operation would let a client repeat a
  credential issue or a replication in the belief that it was safe.
- On `safe` and `natural` operations a key adds nothing, and one rule (a key is
  accepted exactly where the spec declares the parameter) is one a guard can check.

The gate finds the operation in the generated operation table before routing (see
[Cost classes](#cost-classes-and-how-admission-finds-them)), so it needs no route.

### Replay for keyed operations

Every keyed operation uses one replay, built on build append's design below: the
receipt names the committed resource, and a per-operation reload renders the
answer. No answer is stored.

- **Scope and fingerprint.** The scope digests the authenticated credential
  reference, the operation id and the canonical resource the operation derives from
  its path and query: aliases resolved and timestamps at the store's microsecond
  precision, as append's project, name, number and started are. The fingerprint
  digests the exact body bytes. A query parameter that changes what the effect does
  without selecting its target, such as a dry-run or overwrite flag, is digested
  into the fingerprint with the body, so changing it under the same key answers
  422. A parameter that only checks consistency, such as append's `buildRepo`, is
  in neither. A key needs a credential with a stable reference; anonymous and
  registry-token callers get the operation's 401 or 403, as append's do.
- **One transaction.** The replay prunes at most 100 expired receipts, then opens
  one metadata transaction with the request's context (`tx.Runner.Tx`,
  `internal/platform/tx`). Every store call the handler and its services make with
  that context joins it, nested `Tx` calls included, so the claim, the whole effect
  and the receipt commit together or not at all. The effect returns the positive,
  stable ID of the resource it created or changed, and the receipt keeps it.
- **Receipt.** As append's: the three digests, the resource ID and the expiry, 24
  hours after the first successful request's admission. No status, header or body
  is stored.
- **Replay answer.** A retry with the same key and fingerprint finds the committed
  receipt and does not run the effect. The operation's reload locks and loads the
  resource by its stable ID, rechecks the current credential and the current
  permissions, and answers the operation's success status with headers and body
  built from the committed state. A deleted resource answers 404, one renamed or
  moved out of the scope 409, and a revoked credential or permission its 401 or
  403. When nothing changed in between, the answer equals the original. Where the
  success body reports what the effect did rather than describing a resource
  (promotion messages, copy and move results, batch reports), the effect stores that
  report with its own committed state, bounded and free of secrets, and the reload
  returns it unchanged.
- **Failures and waits.** Only a committed success has a receipt. An error rolls
  the receipt back with the effect, so a retry runs the operation again and can
  succeed or fail anew. A changed fingerprint answers 422. A duplicate that arrives
  while the original runs waits for it within the request deadline and the 30-second
  budget, then answers 503 with `Retry-After: 1`. Every retry is admitted and
  charged like any request and carries its own rate headers.
- **Where it runs.** A table that `make generate` emits lists the operations
  declared `key` that declare `IdempotencyKey`. The replay wraps a generated
  handler as strict-server middleware, which receives the operation id, and a
  hand-written override as route middleware.
- **Blobs written first.** Content-addressed blobs may be written before the
  transaction opens, as append writes its document. A rollback or crash can orphan
  them; the blob lifecycle collects them, a retry writes the same digest again, and
  no visible effect is doubled.
- **Queued work.** Work is enqueued inside the transaction
  ([decision 0033](0033-persistent-work-queue.md), "Enqueue within the change"),
  and in-process follow-ups run through `AfterCommit`, so a job exists exactly when
  its receipt does and a replay enqueues nothing. What the job then does, calls to
  peers included, the worker retries under the job's own work key.
- **External calls.** No call to another service runs inside the replay's
  transaction. An operation that must make one while the client waits is `none`
  with `external-effect`, unless the call moves behind the outbox
  ([decision 0021](0021-peer-trust-and-sync-protocol.md)) or the work queue and is
  enqueued inside the transaction.

A generic store of each answer's status, body and selected headers was rejected
because it would break three guarantees this record already makes:

- The receipt holds no serialized response, so no secret or personal data enters
  the replay store, even when an operation's answer later gains a field.
- A replay re-evaluates the current credential and permissions, so revoked access
  cannot recover an answer.
- Receipts stay small and of fixed size for 24 hours of keyed traffic.

The draft asks only for "a response consistent with the request being completed
according to the user's intent" (§2.6), not a copy of the first one. The cost is a
reload for each keyed operation; most actions are natural, so few need one.

### Cost classes and how admission finds them

`x-cost` takes one of five values:

- **`ordinary`**: the shared authentication, global and principal allowances, and
  the repository and project allowances where the boundary resolves them. Policy
  name `api`.
- **`expensive`**: ordinary admission plus the expensive allowances, permits and
  two-minute deadline described under
  [Incoming request budgets](#incoming-request-budgets-and-expensive-work). Policy
  name `expensive`.
- **`exempt`**: no admission. Only health probes that a probe handler serves: the
  GET of the Artifactory and Access ping, readiness and liveness operations (the
  router's health, readiness and liveness have no spec operation). A probe that is
  still a 501 stub, such as Distribution's ping or the Worker probes, stays
  `ordinary`: exempting it would drop its admission and rate headers, a changed
  answer with nothing gained. It becomes `exempt` with the code that serves it.
- **`recovery`**: the administrator recovery reserve described under
  [Temporary restrictions](#temporary-restrictions-and-administrative-recovery),
  for the extension's restriction and audit operations only. Policy name
  `recovery`. This fourth value is added because those operations bypass the shared
  allowances on purpose; declaring them `ordinary` or `expensive` would state an
  allowance they are never charged.
- **`telemetry`**: metrics scrapes take no process permit and spend no request budget.
  Admission still charges the authentication allowance before checking credentials.
  A permitted scrape can therefore succeed with all process permits and request budgets
  spent. Once the authentication allowance runs out, even a valid scrape receives 429.
  The telemetry sinks (`postSystemUsage` and the jfconnect metrics log) stay `ordinary`.

`x-cost-expensive-query` lists the query parameters whose presence makes an
`ordinary` operation expensive. Today that is `list` on the storage paths (the file
list, `GET /artifactory/api/storage/{repoKey}/{itemPath}?list`).

Every operation, stubs included, declares the class it was admitted under before
admission read the spec, as `expensiveRequest`, `HealthRequest` and
`APIRecoveryRequest` decided for its method and path. So taking the class from the
spec changes no policy name and no limit for any operation's own path.
Moving an operation to another class later changes its answers and needs its own
decision, recorded under [Classes moved since](#classes-moved-since).

**Matching happens before routing.** `make generate` emits a table from the bundled
specs: method, route pattern, operation id, `x-cost`, `x-cost-expensive-query` and
whether the operation accepts a key. `limitPrincipal` finds the request in a chi
tree built from that table with `chi.Mux.Find`, so the lookup applies chi's own
precedence (a static segment beats a parameter) to the same patterns and the same
escaped path the router uses. A request that no spec pattern matches (hand-written
aliases, native protocol routes and unknown paths) falls back to path rules that
`expensiveRequest` keeps for those alone. A HEAD that the router answers through a
GET route ([decision 0002](0002-spec-first-flat-crud-handwritten-item-paths.md),
"A HEAD of a GET-only route") reaches the key gate, admission, authentication and the
restriction check as that GET, so it is admitted, headed and exempted as the GET is:
the probes' HEAD is exempt and the recovery reads' HEAD takes the recovery reserve.
Before [#1598](https://github.com/weaveplatform/artifactweave/issues/1598) such a HEAD
of a generated GET answered 405, and the path rules decided its class, as they did a
HEAD of a hand-written GET route until
[#1613](https://github.com/weaveplatform/artifactweave/issues/1613). A HEAD of a JFrog
Router probe still answers 405 under the path rules. Where a hand-written route serves a spec
operation under another pattern, the two must agree, and a test over every served
operation checks that they do. The hand-written item operations are looked up under
the pattern the router serves them with, whose repository key never matches `api`,
so an unknown two-segment API path such as `PUT /artifactory/api/foo` is no deploy
and keeps the path rules' class. One answer moved with the lookup: a request that
an operation addresses by name, whose last segment is a name that happens to be
`reindex` or `move-archives` (`GET /artifactory/api/repositories/reindex`), takes
the operation's `ordinary` class, where the path suffix rule made it `expensive`.
Its status and body are unchanged; its `RateLimit-Policy` names `api` instead of
`expensive`.

Charging the expensive lane after routing was rejected:

- Admission charges every counter in one transaction, all or none. Charging the
  expensive lane after routing would split that into two charges, so a request the
  expensive allowance refuses would already have spent its ordinary one. Keeping
  one charge would mean moving all principal admission after routing.
- Principal admission runs before routing today, after authentication and the
  restriction check, so it also covers answers no operation gives: 404, 405, and
  the Helm partial reindex that a middleware serves before routing. Admitting after
  routing would need admission in every route's chain, the not-found and
  method-not-allowed handlers included, to keep those answers charged and headed
  as they are.
- The expensive permit and the two-minute deadline must be in place before the
  handler starts.
- The key gate runs before routing and before authentication, and reads the same
  table.

The cost is a radix-tree lookup in each of the two admission steps, ingress and
principal, and a tree built once per process.

#### Classes moved since

**The metrics operations, from `ordinary` to `telemetry`**
([#2351](https://github.com/weaveplatform/artifactweave/issues/2351), 2026-12-10).
`getOpenMetricsForArtifactory` can report current work while every process permit is
held. Ordinary requests return 429 when the process is at capacity. Scrapes bypass
that permit and the global and principal budgets. They still return 429 when the
authentication allowance is exhausted and 503 when its store is unavailable. A
served scrape carries no rate headers.
`getOpenMetricsForDistribution` moved on 2026-12-11 with [OBS-07](https://github.com/weaveplatform/artifactweave/issues/2371).

**The telemetry sinks, from `expensive` to `ordinary`**
([#1597](https://github.com/weaveplatform/artifactweave/issues/1597), 2026-11-16):
`POST /artifactory/api/system/usage` (`postSystemUsage`), and
`POST /jfconnect/api/v1/backoffice/metrics/log`, which no spec declares, so the path
rules decide it and carry the exception. Both were expensive as writes under `/api/`.

- **What the clients send.** The JFrog Terraform provider posts a usage report for
  every resource it creates, reads, updates or deletes (terraform-provider-shared
  `util.SendUsageResourceCreate`, `...Read`, `...Update` and `...Delete`, which provider
  12.11.14 calls in each repository operation), and the JFrog CLI posts a usage report
  and its jfconnect metrics after each command (jfrog-cli-core
  `commands.ReportUsage`, which sends both at once;
  [research 06](../06-system-configuration-and-descriptor.md)). So a refresh of N
  resources makes N reports beside its N reads. Charged as expensive, the reports of the
  virtual-repositories Terraform scenario (102 resources applied, planned twice,
  updated and destroyed in about fifteen seconds) took 465 of the 597 expensive
  admissions of the minute before its first 429, and 28 of its 102 repository deletes
  answered 429, which the provider does not retry.
- **What 7.x does with them.** 7.161.26's `UsageResource` hands a report to
  `IntegrationsFeature.addUsageData`, which adds it to an in-memory tally that the call
  home job sends later, bounded at 100 products, 100 features each, 10,000 unique
  clients and 10,000 characters of attributes. It answers 202 while call home is
  offline and 413 past a bound; it touches no database and no storage. No 7.x source
  limits it: no documentation page, release note or KB article describes a limit on
  incoming requests beyond those on AQL and searches
  ([research](../api-reliability/README.md#7x-evidence-for-the-operation-rules)), and
  the query rate limiter, off by default (`query.rate.limiter.enabled`), names neither
  path among its low-priority ones (`query.rate.limiter.low.priority.default.list`).
  Public Jira's one issue on the endpoint,
  [RTFACT-22629](https://jfrog.atlassian.net/browse/RTFACT-22629) (open), asks for it to
  accept unauthenticated calls, not to limit them. The jfconnect service is not in the
  open-source tree; no source documents a limit on it either.
- **What artifactweave does with them.** `configurationhttp.SinkHandler` reads at most
  1 MiB of either and drops it (DV-011). That is not the work the expensive allowance
  exists to bound: management writes, searches, archives, imports and exports.

So both are charged as ordinary requests: policy `api`, the principal's 6000 a minute,
no expensive permit and no two-minute deadline. Their status and body are unchanged;
their `RateLimit-Policy` names `api` instead of `expensive`, and a burst of them no
longer spends the expensive allowance the provider's repository writes need.

Raising the default expensive allowance was rejected: a refresh of a few hundred
resources would need several thousand a minute, which would loosen the bound on the
expensive work for every principal to make room for requests that do none. Leaving
the jfconnect sink expensive was rejected too: every `jf` command posts it beside its
usage report, so a pipeline running more than 600 commands a minute under one
principal would spend the expensive allowance on telemetry alone.

### Rate headers and Retry-After

`RateLimit` and `RateLimit-Policy` report the allowance admission evaluated for the
request, in draft-11 syntax. They are sent on:

- every response after principal admission, whatever its status: the operation's
  own answers, 404 and 405, a 501 stub, the 429 that refuses the request and the
  429 from the expensive permits (policy `api` or `expensive`);
- the 429 that refuses a request on the shared authentication allowance (policy
  `authentication`);
- every response on the recovery reserve, its refusals included (policy
  `recovery`).

They are not sent on:

- `exempt` probes;
- answers for which no allowance decision was reached: the key gate's 400, the 429
  for the process's 128 permits, and every 503 from admission storage (the last two
  with `Retry-After: 1`);
- answers decided after the authentication allowance admitted the request and
  before principal admission: authentication's 401, and the temporary
  restriction's 403 and 503, and the authorization step's 503 for a busy store.

Draft-11 lets a server send the fields on any status (§6) but warns against giving
untrusted parties capacity information, and notes that a 401 or 403 counted against
a quota lets one client probe another's traffic (§8.2). Before authentication the
only allowance is the shared one, so reporting it on every 401 would publish every
client's consumption to anyone. It appears only on its refusal, where the client
needs it, and shared exhaustion reports zero remaining. A permit or storage refusal
has no per-minute window to report.

`Retry-After`, in seconds and at least 1, is on every 429 and 503 that admission
writes (the rest of the window for a rate refusal, 1 otherwise), on the replay's
503, on the authorization step's 503 for a busy store and on that of an item or
package read ([Store reads beside a writer](#store-reads-beside-a-writer)). An operation's own 503
that reports a transient condition carries it too. A 503 that reports configuration,
such as a missing signing key, or a size bound is not a hint to retry. The two
handler 503s that report a transient condition, a deploy whose content garbage
collection removed and a remote fetch that a configuration change superseded, carry
`Retry-After: 1` with the status and body they had
([#1415](https://github.com/weaveplatform/artifactweave/issues/1415)). No 7.x source
documents either answer, so both are inferred until the P19 capture.

In the specs, the shared 429 response declares `Retry-After` as required and
`RateLimit` and `RateLimit-Policy` as optional (absent on the permit refusal). The
shared 503 response declares `Retry-After` as required and the two rate headers as
optional (present when the 503 follows admission, as the replay's does). No other
response declares the rate headers. Declaring a header on a response turns its
generated strict response type into a body-and-headers struct (compare
`AppendBuild503Response` in `internal/platform/gen/artifactory`), so every handler
would change, while the middleware, not the handler, writes these headers. The
header components' descriptions and this section state where else they appear.

### Paging classes and the next pointer

An operation returns a collection when its success body lists the things it names:
a top-level array, or the item array of an envelope (`users`, `results`, `tags`).
An array inside one resource (a user's groups, a role's actions, a build's modules)
or the report of an action (promotion messages, batch reports) does not make the
operation a collection. Every collection operation declares `x-pagination`, one of:

| Value | Meaning | Parameters | Next pointer |
| --- | --- | --- | --- |
| `cursor` | An opaque seek position (a keyset), not an offset. | Position `cursor` (Grid: `page_token`); size `limit`. | The envelope's field where it has one (Access v2 `cursor`, Grid `next_page_token`, the restriction audit `cursor`); otherwise `Link`. |
| `offset` | A zero-based index into a stable order. | Position `offset` (Distribution: `start_pos`; SCIM: the one-based `startIndex`); size `limit` (SCIM: `count`). | `Link`. |
| `page` | A page number in a stable order. | Position `page`; size `limit` or `pageSize`. | `Link`. |
| `native` | Paging that a wire format defines: a package protocol, or AQL's query text. | The protocol's own: Docker `n` and `last`, npm `from` and `size`, NuGet `skip` and `take`, Puppet `offset` and `limit`, AQL `.offset()` and `.limit()` in the body. | The protocol's own (Docker's `Link`, the Puppet Forge `next` field, which artifactweave answers under `pagination`) or none. Nothing is added. |
| `complete` | The whole collection in one answer, as the contract defines it. | None. | None. |

`x-pagination-parameters` names the operation's actual parameters as `position`
and `size`; either is left out where the contract has none (Distribution's
`start_pos` has no size). `x-pagination-next` names the pointer: `link`,
`body:<JSON Pointer>` (for example `body:/cursor`), or `none`, which only `native`
and `complete` may use. A size cap with no position, such as Distribution's edge
node `limit`, is not paging: the operation is `complete` and keeps the cap as JFrog
documents it. A timestamp that filters, such as the Worker history's `start`, is
not a position either.

- **JFrog's paging stays as JFrog documents it.** Its parameter names, defaults,
  bounds, headers and bodies do not change: Get Repositories keeps `limit`,
  `offset`, `X-Total-Count`, `X-Result-Offset` and `X-Result-Limit`
  ([#1367](https://github.com/weaveplatform/artifactweave/issues/1367)). A request
  without the paging parameters gets the whole list, as JFrog documents, and no next
  pointer.
- **The next pointer** is sent only when more items remain, so its absence marks
  the last page. Where the contract's envelope has a field for it, that field is
  used. Otherwise the answer carries `Link: <target>; rel="next"`
  ([RFC 8288 §3](https://www.rfc-editor.org/rfc/rfc8288.html#section-3)). The
  target is the path the client sent with its query, every parameter kept and only
  the position changed (offset plus size, the next page number, or the new cursor),
  the form the Docker catalog's link already takes. On a JFrog `offset` or `page`
  operation the `Link` is an extension (`LinkNext`, marked
  `x-artifactweave-extension`), an added header.
- **New lists, and the large collections artifactweave owns, page by `cursor`**
  with `cursor` and `limit`: default 100, maximum 1000, and 400 for a size outside
  1 to 1000 or a malformed cursor, as the restriction audit does. A cursor is a seek
  position bound to its filters and, where it matters, its caller. It is not a
  snapshot: rows added before it are not revisited, and deleted or newly hidden rows
  disappear (see [Access identity pagination](#access-identity-pagination)).
- **`offset` and `page` stay for JFrog operations that define them and for
  collections that stay small** (bounded by configuration, such as repositories or
  permission targets). The store applies the order, the caller's visibility and
  `OFFSET` and `LIMIT`, and reads one row past the page to know whether a next
  pointer is due, plus a count where the contract needs one.
- **`native` lists are classified, not rewritten.** Their bytes stay. Where their
  paging has moved into the store behind the same bytes, the research section's
  [native table](../api-reliability/README.md#native-protocols) says how far. For
  a caller who may read every path of the repository, or of the package's folder,
  npm and NuGet search, NuGet's V2 feeds without a search term and the Ansible,
  Chef and Puppet lists count and page in the store ([#1425](https://github.com/weaveplatform/artifactweave/issues/1425),
  [#1426](https://github.com/weaveplatform/artifactweave/issues/1426)). For anyone
  else they still count over every earlier candidate or version name in Go, as
  the access module decides read permission path by path, and a store count
  cannot apply it.
- **No list is collected and then sliced.** `cursor`, `offset` and `page` lists page
  in the store, and `complete` lists stream from store pages
  ([Streaming complete lists](#streaming-complete-lists)). A served `complete` list
  that still collects has its reason in the ledger's `pagination_execution` (for
  example administrator configuration the store reads whole, a list bounded by
  configuration or by the request, or one that a merge, sort or deduplication
  needs whole), and `TestAccAPIReliabilityLedger` fails one that collects without
  a reason.

### Streaming complete lists

A streamed list is written from store pages and never built whole in memory, and
its bytes equal the collected form's: the same order, encoder settings and trailing
newline.

- The handler reads and filters the first store page before writing anything, so a
  failure there still answers a normal error with its status and envelope.
- It does not flush after each element. net/http then still sets `Content-Length`
  on an answer that fits its buffer and switches to chunked transfer only for a
  larger one, as it does for the collected form, so small answers keep their
  headers.
- Once the status and any bytes are sent, the status cannot change. A store
  failure or an expired deadline after that point ends the response by aborting the
  handler (`panic(http.ErrAbortHandler)`), as streamed downloads already do
  (`internal/artifacts/adapters/http/itemkit` and `pkgroute`). Over HTTP/1.1 the
  chunked body loses its final chunk; over HTTP/2 the stream is reset. The closing
  bracket or brace is never written, so even a body delimited by the connection's
  close is not valid JSON. Every client sees a broken body, never a shorter list
  that parses, and the cause is logged.
- No error element, trailer or other in-band marker is added: it would change the
  wire format, and JFrog's clients read none of them.

Keeping the whole list in memory so that the status could still change is what this
replaces. A partial 200 that parses is ruled out, as
[decision 0012](0012-search-and-aql.md) already rules it out for transitive AQL.

### Where the declarations live

The shared declarations live in one file, `api/src/components-shared.yaml`, a
fragment that holds only `components`, beside the service directories. It holds
the `IdempotencyKey` parameter (moved from `appendBuild` with its text), the
`TooManyRequests` (429) and `ServiceUnavailable` (503) responses, and the
`RateLimit`, `RateLimitPolicy`, `RetryAfter` and `LinkNext` headers, each marked
`x-artifactweave-extension: true`.

It sits there because `BundleAll` bundles each directory under `api/src` as a
service and skips files, so the file is never bundled as a service of its own, and
the scaffold, oracle and parity tools, which walk the service directories, never
meet it. A `shared/` directory would need an exception in each of them. Its name
follows the `components-*.yaml` fragments it behaves like.

The bundler (`internal/devtools/openapibundle`, `make bundle`):

- merges the file into each bundle as one more components fragment,
  under the existing rule that a second declaration of a component fails;
- adds `'429'` referencing `TooManyRequests` and `'503'` referencing
  `ServiceUnavailable` to every operation whose `x-cost` is not `exempt` and that
  does not declare that status itself;
- leaves an operation's own 429 or 503 as it is. An operation declares its own when
  its admission errors use another envelope than its spec's `ErrorResponse`: the
  paths that `errorProfileRules` (`internal/app/router.go`) gives the OCI registry,
  npm, pub, Swift, Go, Terraform, import and export or retention profile. Its own
  429 and 503 reference the shared headers, which the guard checks;
- adds no header to any other response, and `IdempotencyKey` and `LinkNext` to no
  operation: an operation references them itself once it honors them.

The shared responses' bodies reference `#/components/schemas/ErrorResponse`, which
each service's `components-common.yaml` defines as its own envelope, so every bundle
resolves them to its own error format. The parity check skips what is marked as an
extension, so the injected statuses and headers leave `api/parity-baseline.json` as
it is.

## Optional protected build append

`POST /artifactory/api/build/append/{buildName}/{buildNumber}` is the first
operation declared `key` and the first to declare `IdempotencyKey`, before build
delete and promotion (#1410); the [replay](#replay-for-keyed-operations) for every
keyed operation follows its design. The key is optional. Unkeyed append retains its append-on-every-call
behavior. The header value is quoted and contains 1–128 ASCII letters, digits,
`.`, `_`, `:` or `-`; a quoted UUID is recommended. Multiple header values,
malformed keys, and keys on operations that do not declare the parameter return 400
before mutation. Token issuance is explicitly unsupported (`none`,
`secret-response`): no token or other response secret is stored in a replay record.

The scope is a SHA-256 digest of the authenticated credential reference, operation
and canonical build resource. The reference contains no token or password value;
its password revision prevents an old receipt being inherited by a replacement
credential. Project aliases and timestamps are normalized to the store's
microsecond precision. The key and the exact body bytes are separately digested.
Whitespace changes in JSON therefore count as different intent. Changing the
credential changes the scope: clients must keep the same credential for an
ambiguous request's retries and reconcile before rotating it.

The SQL receipt contains only these digests, the original build ID and its expiry.
It has no serialized HTTP response. Claim, append, build-info item metadata and
receipt commit in one metadata transaction. PostgreSQL uses an insert-on-conflict
claim and row locks; SQLite serializes writers. A different key also locks the
build before reading and replacing its modules, preventing lost updates.
Immutable document blobs written before a failed metadata commit can be orphaned
and remain subject to the existing blob lifecycle; they do not create a second
visible build effect. This protocol must not be used to wrap external side
effects without an outbox or equivalent recovery design.

An active duplicate waits for the original transaction, bounded by the request's
deadline and a 30-second execution budget. If the original rolls back or its
process dies, another request can execute. If it commits, a retry returns 204
without appending. A changed fingerprint returns 422. Budget expiry returns 503
with `Retry-After: 1`; it does not tell the caller whether a concurrent original
request committed. The client must retain the same key and body.

Receipts expire 24 hours after the first successful request's admission time.
At expiry a key can perform a new effect. Each protected request removes at most
100 expired receipts through an expiry index; cleanup rechecks expiry after a
concurrent renewal. There are no durable pending claims or abandoned leases.
Database failures fail the protected request rather than falling back to an
unprotected append. Replicas need synchronized clocks and the same metadata
database; in-memory stores provide no restart durability.

Replays lock and reload the original build by stable ID, refresh the credential
and evaluate current permissions before success. A newer run of the same build
number does not redirect the retry. Deleting the original gives 404; renaming it
gives 409. A recreated resource has a new ID and cannot receive the old append.
Revoked credentials and permissions cannot recover a successful replay response.

## Access identity pagination

Access v2 users and groups keep their existing name cursor and response envelope.
The default and maximum page size are 1000; explicit sizes outside 1–1000 return
400. Continuation is strictly after the last returned name, in either direction.
The cursor is the existing URL-safe base64 name, not a snapshot or query-bound
token. Clients should retain filters, sort and identity while continuing. Changing
them deliberately starts from that name in the new result set; malformed cursors
return 400, and a deleted cursor row still permits continuation. In the terms of
[Paging classes](#paging-classes-and-the-next-pointer) both are `cursor`
operations whose next pointer is the envelope's `cursor` field.

`ListSummaries` and `ListNames` push filters, authorization-derived resource grants,
ordering and `LIMIT + 1` into the store. User pages select only name, realm and
status, not password hashes or membership collections. Resource filters preserve
the previous exact-target semantics, including inherited group grants. Admin
filtering includes admin groups. Each request evaluates current permissions and
sees committed rows; inserts before the cursor are not revisited, later inserts
may appear, and deleted or newly denied rows disappear. Snapshot isolation is not
promised.

Migration 0018 adds a lowercase search projection populated with Go's Unicode
lowercasing, preserving the old literal substring semantics, including `%` and
`_`. Startup backfills it in resumable batches of 1000. All user/group writes
maintain it transactionally. Do not run older writers against the upgraded schema:
they do not maintain this projection. Plain name continuation uses the existing
name index; arbitrary substring and permission filters can still scan additional
candidate rows. Keyset pagination does not imply universally constant cost.

The representative 5000-user tests log first and late page timings and retain
EXPLAIN output. SQLite reports an indexed `name > ?` search; PostgreSQL reports an
index scan returning 11 candidates for a ten-item late page. See
[PostgreSQL LIMIT/OFFSET documentation](https://www.postgresql.org/docs/current/queries-limit.html)
for deterministic ordering and the cost of skipped offset rows. Legacy unpaginated
and offset APIs retain their existing envelopes and complete result semantics.

## Incoming request budgets and expensive work

The application enables admission controls by default. They apply to the HTTP
boundary, including native protocols and generated stubs. Embedders opt in with
`app.RouterConfig.RequestLimits`. `api.enabled=false` disables request budgeting,
not administrative restrictions. Health probes bypass admission. The existing
request-body, upload, archive, AQL and outgoing-source limits remain in force.
When a bounded request body stalls, `server.body_timeout` ends the read so
the handler returns and releases its permit.

Every ordinary request first occupies one of 128 process-local permits and charges
a shared authentication allowance of 120000 attempts per minute. After normal
authentication it atomically charges a shared global allowance of 60000 and its
principal's allowance of 6000. Anonymous and self-authenticating capability routes
share the anonymous allowance at this boundary; no unverified user name or token
claim becomes a counter label. After verifying a capability, the protocol still
checks the named owner's restriction where the capability retains that identity.

Where the boundary can resolve an existing visible repository, it also charges
12000 requests per repository and per owning project per minute. Build operations
can resolve a project directly after checking membership. An unrelated query
parameter cannot redirect a repository's project accounting. Operations spanning
several repositories use the global/principal and applicable cost allowances;
this is not a claim that every child resource has been individually charged.

Management mutations, search, build operations, archive/import/export, VCS, trash,
legacy full repository/identity collections, reindex and deep file lists receive
the expensive classification. Each specified operation declares it as `x-cost`,
which admission reads from the generated operation table
([Cost classes](#cost-classes-and-how-admission-finds-them));
`expensiveRequest` in `internal/app/limits.go` decides it from the method and path
only for a request no spec operation addresses. They have
shared limits of 6000 requests per minute globally and 1500 per principal, plus
32 concurrent requests per process and 16 per principal. These defaults allow
normal provider provisioning batches, including Terraform's ten concurrent
operations, while keeping a principal's expensive rate four times tighter than
its ordinary rate and reserving half the expensive permits for other
principals. All of these limits remain configurable; deployments can tighten
them for their load.

The per-principal expensive rate was 600 until #2043. The Terraform provider
job, one admin applying, planning and destroying 16 scenarios with JFrog's
providers, makes 766 expensive requests in about 70 seconds: repository
creates, updates and deletes, event subscription and Access writes,
configuration patches, and the 70 federated member configuration syncs the
provider sends after each federated create and update. A fixed UTC minute
can hold nearly all of them, and on a fast runner the minute that ended the
run refused its last six syncs. 1500 holds the whole run in one window with
about twice the margin. Charging the syncs as ordinary was rejected: they
queue a configuration send to every member, which is the work the expensive
class bounds, and without them the run still makes 696 expensive requests,
past 600. 7.x sets no default limit on any of these requests
([7.x evidence](../api-reliability/README.md#7x-evidence-for-the-operation-rules)),
so the tighter expensive rate stays an artifactweave extension that must not
refuse what a JFrog client's ordinary batch sends.
A request context
gets a two-minute deadline. There is no admission waiting queue. Permits remain
occupied until handlers actually return, including after cancellation; the
limiter does not pretend that cancellation has killed a goroutine. Existing
durable background jobs retain their own worker/concurrency limits: an HTTP
permit is not held for the lifetime of a queued job.

Rates use fixed UTC minute windows, counted where every process that serves the
metadata database can see them. All requested counters are charged or none are.
Rejected principal/resource requests cannot consume another counter's allowance.
On PostgreSQL, which replicas share, the counters are rows of the metadata
database, and a charge is one statement: a call of the platform stream's
`request_budget_take` function on the pool. The statement is its own implicit
transaction. It runs outside the store's root middleware, so it does not queue
for the project authority guard that every other root transaction holds until it
commits, and a caller's rollback does not refund it. The function locks the
counters it charges in key order, so two charges cannot deadlock. It then
checks every counter and charges all or none. Last, and only when it creates or
prunes a counter, it locks the one row of `request_budget_capacity`, which
counts the counters for the capacity check. Replicas must share the same policy,
database and synchronized clocks. An old window cannot reset a newer stored
counter.

Until #2060 one guard row serialized every charge of every replica, and the
charge took it from the client: lock the guard, prune, read each counter, count
the table for a new key, write each counter, commit. That is seven or more
round trips with the lock held. On a loaded host the client is not scheduled
promptly between them, so each charge held the guard for the client's
scheduling delays and every other charge queued behind it. The PostgreSQL peers
scenarios of a loaded local gate then answered 503 with `lock request budgets:
timeout` and `commit: timeout`. Measured with 64 concurrent charges on the
platform store, a held unrelated transaction and four background writers,
97% of a charge's time was waiting for the guard (mean 61 ms), against 0.8 ms of
queries and 0.13 ms of commit. A charge held the guard for about a millisecond
even unloaded, so throughput stopped at about 1,000 to 1,300 charges a second
and the queue grew with concurrency. With 16 concurrent charges while every
processor of the client process spins, 13 to 15 of 16 missed the 500 ms deadline.

The single statement holds a counter's lock only while the server runs the
function and commits. No client round trip and no client scheduling delay sits
inside it. Unloaded, the same 128-worker run went from 1,300 to 6,100 charges a
second (p99 from 290 ms to 70 ms). The spinning-client case went from 13 to 15 of 16
refused to all 16 admitted within 175 ms (`RequestBudgetUnderLoad`). The
function also sets `synchronous_commit` off for its own transaction, so a
charge does not hold its counters while the WAL flushes. A server crash can then
lose the last few hundred milliseconds of charges. That undercounts a window by
those requests and never refuses one, the same bound the SQLite restart accepts.
The budget rows are not referenced by anything else, so no other data depends on
a lost charge. Unloaded, async commit added about 10% throughput. Its value is
on a server whose disk is busy, where the flush is the slow part.

The global allowance remains one counter that every ordinary request charges, so
its row is still a point where charges wait for each other. That is the price of
an exact shared limit. The hold is now the function's execution, tens of
microseconds, and the measured ceiling is several times the default global rate
of 60000 a minute (1,000 a second). One case still degrades: a long transaction
elsewhere on the server keeps every version of the hot row alive, so each charge
walks a longer chain. With 128 workers and a held five-second transaction the
measured rate fell to 2,300 a second (p99 196 ms), and one of 11,536 charges
missed the deadline; the old guard design under the same hold managed 1,150 a
second with three misses. Sharding the global counter into slots, each holding a
fixed share of the limit and taken with `SKIP LOCKED`, would spread that row. It
was not adopted here. It needs a blocking pass over every slot to refuse
exactly. The remaining allowance in the `RateLimit` header becomes a sum read
without locks. Capacity must count slots that expire at different times. Those
costs outweigh a limit that the default policy does not reach. A deployment
that needs more than a few thousand admissions a second should revisit it.
Batching charges in each replica was rejected for the reason given below for
SQLite, and leasing allowance to replicas because one replica's leased but unused
allowance would refuse another replica's requests below the limit.

SQLite and the in-memory store are opened by one process
([decision 0004](0004-storage-sql-metadata-and-blobs.md#constraints)), so their
counters live in that process's memory, which is then the only place they could
be shared. Until #2045 SQLite kept them in the database too, and every request
took SQLite's one writer twice, once for authentication and once for admission.
On a loaded runner those charges were 95% of the write transactions, and
SQLite's lock waits are not first come, first served: with 32 concurrent
requests and no other writer, 11% of charges missed the 500 ms deadline and
answered 503, and a stream or work-queue transaction waited behind them. The
counters in memory charge in microseconds and never wait for the writer. Their
cost is that a restart forgets the current window, so a process restarted within
a minute can admit up to one more minute's allowance; the window is at most a
minute and a restart already drops every permit, so that bound was accepted
rather than writing a checkpoint. Batching the charges into periodic writes was
rejected: it would still take the writer, and it gives up the all-or-none charge
that a refused request depends on. Concurrency limits are per process and
therefore multiply with replicas. Fixed windows allow a burst across a boundary.

Counter keys are hashed and capped at 16384 by default (maximum 65536). Each
charge prunes at most 128 expired counters; capacity failures preserve cleanup
but charge nothing. Admission storage has a 500 ms deadline. Storage errors,
capacity exhaustion and deadline expiry fail closed with 503 and `Retry-After: 1`;
on SQLite only capacity exhaustion remains, since the counters are in memory.
There is no local fallback that silently gives each replica a fresh shared quota:
a PostgreSQL deployment never counts in memory, and SQLite's memory counters are
its only counters, not a fallback for a failing database.

Rate rejections return 429 and the ceiling of the remaining blocked window in
`Retry-After`. Responses after principal admission expose only the caller's
selected allowance, for example `RateLimit-Policy: "api";q=6000;w=60` and
`RateLimit: "api";r=5999;t=42`. The policy is `expensive` for expensive requests;
shared-resource exhaustion reports zero remaining without disclosing other
principals' usage. Pre-authentication rate rejection reports `authentication`.
Concurrency rejection returns 429 and `Retry-After: 1`; a rejection before rate
admission has no window metadata, since a permit is not a per-minute quota.
These fields follow draft-11 syntax, not a final RFC or captured JFrog contract.

All defaults are configurable through the `api` application configuration section;
see the [configuration reference](../../operations/configuration-reference.md).

## Temporary restrictions and administrative recovery

The explicit extension `/artifactory/api/artifactweave/api-restrictions/{userName}`
offers administrator-only GET, PUT and DELETE. PUT accepts `until` (a future RFC3339
time no more than seven days away) and a nonempty reason up to 1024 UTF-8 bytes.
DELETE records a clear event. Each change atomically replaces current state and
appends an audit entry with the verified actor, store-assigned sequence and time.
Retries may add audit entries; these routes do not support an idempotency key.
Only managed users can be restricted; there is no new tenant model or automatic
disablement heuristic. Anonymous traffic remains subject to request limits.

Self-authenticating token refresh and OIDC issuance check policy before mutating
token state; a refused refresh preserves the original refresh credential.
Subsequent verified password/token calls and `Current` credential rechecks read
current policy without a cache and return 403 while restricted. The owner checks
also fence existing multipart upload tokens/part signatures, Terraform state
upload capabilities and locally served Terraform signed downloads; signed downloads using `RestoreDownload`, including
Xet, inherit the current-credential check. Already running work is not forcibly
stopped. Previously issued cloud/CDN object-store signatures cannot be revoked by
this application and retain their existing expiry semantics. Restricting one user
does not restrict other users in their project or revoke delegated credentials
whose verified subject is another user.

The restriction middleware reads the current restriction with a deadline of its
own, 500 ms, not admission's `BudgetTimeout`, and it applies whether request
limits are on or off. A failed or late read answers 503 with `Retry-After: 1`, as
admission's storage failures do: an unread restriction may be in force, so it
fails closed. On SQLite that read missed its deadline on a loaded peers runner
(#2066), after the budget had left the database (#2045). The read itself never
waits for the writer: WAL lets it run beside an open write transaction, and with
the writer held and eight more writers queued behind it, lookups on warm
connections took at most 2 ms. What it waited for was a connection. database/sql
keeps two idle connections unless told otherwise, so each burst of more than two
statements closed the rest on return and the next burst reopened them. An open
parses the whole schema, about 1.3 ms on a laptop, and opens in one process do
not overlap: 4, 16 and 32 opened at once took 3, 20 and 42 ms, every one
finishing near the end. In a burst of sixteen readers beside held and queued
writers, the slowest lookup took 30 to 50 ms with two idle connections and 1 to
6 ms when the pool kept them; with the process held to two threads, four of its
goroutines spinning, beside 32 committing writers, it was 221 ms against 1 ms.
A loaded runner makes each open
slower, so a burst that reopens dozens of connections reaches 500 ms. The SQLite
pool now keeps 64 idle connections, half the 128 requests admission serves at
once, for five minutes. It still opens more past that rather than queue, since a
cap on open connections would queue reads behind writers waiting out the busy
timeout. This serves every SQLite statement, not only the restriction read: the
other reads and writes that ended `context canceled` on the same peer opened
connections in the same queue.

Two other fixes were rejected. A cache of restrictions would let a restriction
or its lifting reach some requests late, and every credential check reads current
policy without one, as above; the read now takes milliseconds, so the cache would
buy nothing. A longer deadline, or letting a late read through, would hide the
queue rather than remove it, and letting it through would admit a restricted
user whenever the database is slow. A restriction still takes effect on the
first request read after the change commits.

The exact restriction and audit routes retain credential verification and admin
authorization, but bypass the temporary restriction itself. With request limits
enabled they have a separate fixed allowance of two concurrent requests and sixty
authentication attempts per minute **per process**, with constant-size local
state and a five-second deadline. Ordinary quota, concurrency and budget-table
capacity exhaustion cannot block this reserve. Invalid credentials and non-admins
still fail; a broken identity/restriction database still prevents recovery. There
is no unauthenticated bypass. This is recovery from admission exhaustion, not
availability through database failure.

GET `/artifactory/api/artifactweave/api-restriction-audit` pages the durable audit
newest sequence first, optionally filtering by exact `user`. `limit` defaults to
100 and is restricted to 1–1000. SQL uses `id < cursor ORDER BY id DESC LIMIT ?`,
with a `(user_name,id DESC)` index for filtered pages. New cursors bind version,
filter and administrator name; changing that scope returns 400. They are seek
positions, not authority or snapshot tokens. New changes do not shift continuation.
Every request rechecks administration. Audit history survives user deletion;
current policy is removed, so a recreated name does not inherit the restriction.
Audit retention is currently indefinite and should be included in database
capacity planning; there is no automatic evidence deletion.

### Permission evaluation beside a writer

Every authorized request evaluates the caller's permissions over one state of the
store, under the project guard, so that it never mixes a new role definition with an
old group read. The evaluation only reads. On SQLite it nevertheless ran in an
ordinary transaction, which begins IMMEDIATE, so it waited for whichever transaction
held the writer and failed with a 500 when the busy timeout (10 s) ended first.

It now runs in a read transaction (`tx.ReadRunner`). On SQLite that is a deferred
transaction on a connection that refuses writes. WAL fixes its state at its first
read, so every read of the evaluation sees the same commits, and it neither waits for
the writer nor holds it up. It runs no storage accounting and publishes no events,
since it changes nothing. A change that commits before an evaluation begins is seen by
it, so a right taken away is gone from the next request, as before.

An evaluation called inside a transaction joins it, so a decision followed by a
publication still holds the writer from before the decision until the commit.
PostgreSQL keeps its path: read committed gives each statement its own state, and the
guard row taken `FOR UPDATE` is what holds the state still.

Two alternatives were rejected. A cache of decisions would let a change reach some
requests late. A longer busy timeout would lengthen the wait rather than remove it.

When the store is busy for as long as it waits, the authorization step has decided
nothing about the caller. It answers 503 with `Retry-After: 1` in the request's error
profile, as admission's storage failures do. Other store failures there stay 500.

### Store reads beside a writer

Store functions that only read, but need one state for several statements, ran in an
ordinary transaction too and so waited for SQLite's writer
([#2913](https://github.com/weaveplatform/artifactweave/issues/2913)). They run in
the same read transaction now:

- an item's properties, its statistics, and the item search of AQL;
- a worker, the workers' list, a worker's properties, a chain, the chains' list and a
  chain's secrets;
- a pull's and a push's item and page of items, a pull's next pending item, and the
  effect of a replication execution;
- what a service reads in one unit of its own, without a caller's transaction: the
  snapshot of a sign-in provider (Crowd, LDAP, OAuth, SAML, HTTP SSO), a user's second
  factor, a repository's share, the stages of a lifecycle, the mail server, the
  recheck before a quota warning is sent, a remote's layouts and its smart status, a
  package's index entries and downloads for cleanup, the preview of an archive policy
  that is not saved, a release bundle, its list and its retention dry run, the scope and the participants
  of a federated cleanup, a scheduled replication's author, a federated repository's
  configuration, access federation targets and the grid's monitoring.

Each ended its own transaction before it returned, so no caller outside a transaction
ever held the writer after such a read. Most callers that write what they decided from
one read inside their own transaction, which the read joins, or compare a version when
they write. Not all do: the change of an npm dist-tag reads the tags before the
transaction that writes them, and did so before this change, which neither widens nor
closes that window.

These reads keep an ordinary transaction, and so wait for the writer on SQLite:

- a read that rechecks the caller's current credential in its transaction, such as the
  administration of webhooks, retention policies and replication targets. The recheck
  may turn the internal password policy back on
  ([0005](0005-authentication-and-tokens.md)), which a read transaction refuses;
- a read that is part of a decision to write: a lease, a lock, a guard row's revision,
  or an admission that the next statement records;
- the selection of an archive run, whose transaction also writes what it selected, and
  the preview of a saved archive policy, which reads in the policy's transaction.

A read transaction holds back SQLite's checkpoint instead of its writers. While a long
search runs, the write-ahead log grows by what others commit, and the next checkpoint
after the search brings it back. Before, no one could commit in that time. For a
request of the expensive class `expensive_timeout` bounds it, two minutes by default.
The same search also serves package indexes, Docker's lists and reindexing, which that
class does not cover: a request among them ends with its client or its own deadline, and
background work with its job. PostgreSQL is unchanged.

Writes still wait their turn: the admission of a download from a local or federated
repository, a download's record and statistics, and a remote's cache entry. When the
store stays busy past its timeout, a GET or HEAD of an item or package route that has
not begun its body answers 503 with `Retry-After: 1`, as the authorization step does,
where it answered 500, 502 for a remote's cache entry, or 503 without the header for
the admission [I]. A GET of the artifacts management API, such as the list of
repositories, answers the same, because it maps its failures through the item routes'
code; every operation that is not `exempt` declares that 503. A virtual repository that
answers for a member's read keeps the member's 503, an archive entry's included.

Any other failure of the store keeps its answer, and so does a write, for which the
handler answers 500: its failure does not say whether a retry is safe. AQL is a POST and
keeps the 500. So does a Cargo read that answers in Cargo's own error envelope, which
carries the status the handler chose.

## Retained validation

- `TestAccOverloadAnswersWhilePermitsAreHeld` holds four downloads on SQLite
  and PostgreSQL. Ordinary requests receive 429 while probes, metrics and
  recovery remain available. Releasing the downloads restores admission.
- `TestAccOverloadExpensiveLane` holds AQL requests on SQLite and PostgreSQL
  to exhaust first the principal limit and then the shared limit. Ordinary
  work continues and new queries succeed once the permits return.
- `TestAccExpensiveDeadlineFreesItsPermit` holds an in-memory repository page
  until its context expires and verifies that the next page can use the permit.
- `TestAccAdmissionCountsExactlyUnderConcurrentClients` starts 64 clients in
  one fixed window against SQLite and PostgreSQL budget stores. Exactly 16
  requests succeed and 48 receive 429 on each store.
- `storetest` replay cases: concurrent identical requests, scoped keys, mismatch,
  expiry, bounded pruning, failed/nested transactions, cancellation and lock waits.
- `TestAccReplayProcessCrash`: kills a separate process after a mutation inside
  the receipt transaction; both SQLite and PostgreSQL recover without a receipt
  or effect, and the retry succeeds.
- `TestAccReplayPruneDoesNotDeleteRenewal`: waits until PostgreSQL's cleanup is
  blocked on the old row, commits a renewal and proves cleanup preserves it.
- `TestAccAppendReplayDurability`: generated client loses the TCP response after
  commit, retries through another SQL pool, restarts a server, and mixes distinct
  appends with replay requests against both databases.
- HTTP/service tests cover canonical timestamps, current authorization, unchanged
  unkeyed behavior, unsupported secret-producing routes and deadline metadata.
- Identity contract tests cover both directions, Unicode and literal filters,
  direct/inherited grants, permission changes and deleted cursor rows; SQL tests
  cover large pages, query plans and migration/backfill restart.
- Request-budget contracts cover all-or-none charging, capacity cleanup,
  cancellation, concurrent callers, a charge that a caller's rollback does not
  refund, and sixteen charges inside the 500 ms deadline while a write
  transaction holds SQLite's writer or PostgreSQL's project authority guard
  (`RequestBudgetBesideWriter`, #2045), on every backend. Sixteen concurrent
  charges of the shared global budget each finish inside the deadline while
  every processor of the test process spins and a write transaction stays open
  (`RequestBudgetUnderLoad`, #2060). The case fails on the guard-row design, where
  13 to 15 of 16 PostgreSQL charges timed out.
- Admission tests cover shared service instances, principal/resource isolation,
  429 metadata, backend failure and cancellation without leaked permits.
- Restriction tests cover audited concurrent updates, rollback, deletion/recreation,
  credential rechecks, existing signed capabilities and self-recovery while normal
  rate/concurrency capacity is exhausted. Gherkin scenarios exercise the real
  binary, its configuration, rate metadata and restriction/recovery lifecycle.
- `TestAccAPIRestrictionLookupBesideTheWriter` holds SQLite's writer, waits until
  eight writers queue behind it and makes 320 restriction lookups from sixteen
  callers. Every lookup returns while the writer still holds its transaction and
  before any queued writer commits, none waits for a pool connection and none
  uses a connection the pool had closed. The proof rests on that order rather
  than on the middleware's 500 ms deadline, which a loaded host under `-race`
  missed (#2294). `TestAccOpenDBKeepsABurstsConnections` holds the driver to
  keeping a burst's connections (#2066).
- `TestAccPermissionSnapshotBesideTheWriter` holds and queues the same writers and
  proves by the same order that `Authorize`, `For` and `Decide` return before the
  release. `TestAccPermissionSnapshotKeepsOneState` commits a role and a group change
  between two reads of one evaluation, which sees neither, and checks that the next
  evaluation sees both. The `ReadTransaction` contract runs on every store, and
  `TestAccReadTxRefusesWrites` and `TestAccReadTxLeavesAWritableConnection` hold that
  a write is refused and that the connection takes the next one.
- `TestAccAuthenticateBusyStore` holds the authorization step to 503 with
  `Retry-After: 1` for a busy store and 500 for another failure.
- `sqltest.RunReads` holds each store read named above to returning while a transaction
  holds the writer, to one state when a change commits after its first statement, and to
  seeing the changes of a transaction it joins, in a file and in the one-connection
  in-memory database. Its busy timeout is one millisecond, so a read that asks for the
  writer fails at once and no clock decides the result.
  `TestAccChecksBesideTheWriter`, `TestAccDispatchesBesideTheWriter` and
  `TestAccWarningDeliveryBesideTheWriter` hold the same for the reads that return only a
  verdict or go on to another server.
- `TestAccMailConfigurationSealedSQLAndCoherentReplacement` replaces the mail server
  between a reader's two statements, which in a SQLite file no longer waits for the
  reader: the reader returns the old host with the old password. It also holds a
  replacement to waiting for an uncommitted newer value and to keeping it.
- `TestAccReadsWhileTheWriterIsHeld` reads properties over HTTP beside a held writer and
  holds a download past the busy timeout to 503 with `Retry-After: 1`.
  `TestUnitDownloadFromABusyStore` holds another store failure to 500, and
  `TestUnitArchiveEntryFromABusyStore` holds a virtual repository to its member's 503.

These checks hold the rules for every operation:

- `TestAccAPIPrinciples`, a guard over the seven bundled specs, fails when an
  operation lacks a class, a `natural` lacks its identifiers, a `none` lacks a
  listed reason, an operation that is not `exempt` lacks its 429, its 503 or their
  headers, a collection lacks `x-pagination`, a `cursor` lacks a next pointer, an
  operation declares `IdempotencyKey` without being `key`, or a served operation's
  `x-cost` disagrees with the admission it receives; `TestUnitAPIPrinciplesFixtures`
  breaks each rule with a fixture.
- `TestAccAPILimitEveryOperation`: for every operation, with a budget of one, a
  second call answers 429 with `Retry-After`, `RateLimit` and `RateLimit-Policy`;
  `TestAccAPILimitEveryOperationUnavailable` shows every charged operation's 503
  with `Retry-After: 1` while the budget store fails, and
  `TestAccAPILimitExemptProbes` shows an `exempt` probe is never refused.
- `TestAccKeyedOperationsReplayOnce`, on SQLite and PostgreSQL: for every keyed
  operation, a retry performs one effect and answers as the first request did, and
  a changed body answers 422; `TestAccAppendReplayDurability` loses the TCP
  response after commit.
- `TestAccRepositoriesWalkVisitsEachOnce` and
  `TestAccAccessPermissionsWalkVisitsEachOnce`: following the next pointers of each
  paged list from its first page visits every item the caller may see exactly
  once, for an administrator, a partial reader and anonymous where the list
  answers them.
- `TestAccStreamedListStoreFaults`: a streamed list whose store fails after the
  first page ends in a body no JSON parser accepts.
- The Gherkin scenario
  [api_principles.feature](../../../test/acceptance/features/api_principles.feature)
  shows the three principles together through the built binary: a keyed build
  delete whose answer the test's transport drops, retried with the same key for one
  effect and the same answer; the same key with another body refused with 422; a
  partial reader's walk of Get Repositories by its `Link` that visits each visible
  repository once; and that reader driven past a configured allowance to a 429
  with the three headers. The acceptance job runs it on SQLite; it passes on
  PostgreSQL too when the binary's environment names that driver.

The [operation ledger and source review](../api-reliability/README.md) cover every
spec and the native aliases. The [generated-client retry example](../api-reliability/retrying.md)
shows bounded recovery. Focused tests alone do not establish the phase or release
gate; the PR retains the full CI result.
