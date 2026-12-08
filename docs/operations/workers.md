# Workers

Workers are TypeScript functions that an administrator saves through the
Workers API. They run before or after a platform action, on an HTTP call or
on a schedule (decision
[0026](../research/decisions/0026-workers-runtime.md)). Workers are being
built in P17. The Workers API serves its probes, the action catalogue, the
tooling documents, saving, reading, listing and deleting workers, and
[running workers](#running-workers) (test, execute and rerun) with the
execution history, all below. The `workers.*` limits are in the
[configuration reference](configuration-reference.md#application-configuration-keys);
[How a worker runs](#how-a-worker-runs) covers the engine and the history and
[Download hooks](#download-hooks) the download workers; the
rest of the operator part (troubleshooting) arrives with the rest of P17.

## Catalogue and tooling

These operations answer now ([#2247](https://github.com/weaveplatform/artifactweave/issues/2247)):

| Operation | Who may call it | Answer |
|---|---|---|
| `GET /worker/api/v1/system/liveness` | anyone, no credentials read | `OK` while the process serves requests |
| `GET /worker/api/v1/system/readiness` | anyone, no credentials read | `OK` while the workers store answers; 503 otherwise |
| `GET /worker/api/v1/actions` | platform administrators | the 43 action names, sorted |
| `GET /worker/api/v2/actions` | platform administrators; with `projectKey`, that project's administrators | one entry per action: its application, filter, whether it runs asynchronously, and a sample payload, sample code and TypeScript type definitions for it. A project administrator sees only the actions a project worker may use |
| `GET /worker/api/v1/scaffold/tsconfig` | as `v2/actions` | the TypeScript settings `jf worker init` writes: ES2022, strict, no output |
| `GET /worker/api/v1/options` | as `v2/actions` | the settings `jf worker deploy` reads; `edition.maxCodeChars` is `workers.source_limit` |

`jf worker init <ACTION> <name>` scaffolds a worker from these, and
`jf worker list-event` prints the action names. The sample payloads, sample
code and type definitions are artifactweave's own. Four older action names,
`AFTER_SAVE`, `BEFORE_UPLOAD_REQUEST`, `BEFORE_REMOTE_INFO_REQUEST` and
`AFTER_WORKLOAD_STATE_CHANGE_REQUEST`, are not listed. A worker may still be
saved with one: it keeps the name it was saved with, is listed under either
name, and is bound to `AFTER_CREATE`, `BEFORE_UPLOAD`, `BEFORE_REMOTE_INFO`
or `AFTER_WORKLOAD_STATE_CHANGE`. Nothing raises `AFTER_WORKLOAD_STATE_CHANGE`
until P27 or `BEFORE_STATISTICS_REPLICATION` until P37.

### Code samples

`GET /worker/api/v1/code-samples` answers platform administrators, and with
`projectKey` that project's administrators
([#2318](https://github.com/weaveplatform/artifactweave/issues/2318)). There
is no samples marketplace to fetch from, so the answer is always the one
JFrog documents for a server without one:

```json
{"data":[],"dataStatus":"unavailable","repoUrl":""}
```

Anonymous callers get 401 and anyone else, a project administrator without
`projectKey` included, 403. The per-action sample code is in
`v2/actions` above.

## Saving, listing and deleting workers

These operations answer now ([#2249](https://github.com/weaveplatform/artifactweave/issues/2249)).
Platform administrators may call each of them. A project administrator may
call them for their own project's workers by naming the project, as shown
in the table. Anyone else is refused with 403, or 401 without credentials,
before anything is read.

| Operation | How a project administrator names the project | Answer |
|---|---|---|
| `POST /worker/api/v1/workers` | `projectKey` in the body | 201, no body |
| `POST /worker/api/v2/workers` | `projectKey` in the body | 201, no body |
| `PUT /worker/api/v1/workers` | `projectKey` in the body | 200, no body |
| `PUT /worker/api/v2/workers` | `projectKey` in the body | 204, no body |
| `GET /worker/api/v1/workers` | `projectKey` query | `{"workers": [...]}`, ordered by key |
| `GET /worker/api/v1/workers/{key}` | `projectKey` query | the worker |
| `DELETE /worker/api/v1/workers/{key}` | `projectKey` query | 204 |

A create may also send `projectKey` as a query. It must then equal the
body's, or the save is refused with 400.

The list returns one scope at a time. Without `projectKey` it returns the
workers that belong to no project, and with it, that project's workers.
`action` keeps only the workers bound to one action. An alias and the name
it stands for select the same workers. A worker outside the project named
answers 404, so a project administrator cannot learn about other projects'
workers.

`jf worker deploy` creates the worker in its directory's `manifest.json`,
or updates it when it exists. `jf worker list` prints the workers, and
`jf worker undeploy` deletes the worker. `jf worker undeploy` sends no
`projectKey`, so only a platform administrator can undeploy with it. A
project administrator deletes with `DELETE` and the `projectKey` query.

### What a save checks

A save that fails any of these checks answers 400 with a message that names
the field, and nothing is stored:

- **`key`**: 1 to 255 characters, without `/`. A key that exists is refused
  on create. An unknown key answers 404 on update.
- **`action`**: an action from the catalogue, or one of the four aliases.
  On v2, `action.application` must be the catalogue's application for the
  action.
- **`filterCriteria`**, by the action's filter in
  `GET /worker/api/v2/actions`:
  - an action without a filter takes no `filterCriteria` members;
  - a repository action takes `artifactFilterCriteria` and no `schedule`;
    `SCHEDULED_EVENT` takes `schedule` and no `artifactFilterCriteria`;
  - when the filter is mandatory and the worker is enabled, the member must
    be sent. A repository filter must then name a repository in `repoKeys`
    or set `anyLocal`, `anyRemote` or `anyFederated` to true. A disabled
    worker may be saved without one. The repository filter is mandatory
    for `AFTER_CREATE`, `AFTER_DOWNLOAD`, `AFTER_MOVE`,
    `AFTER_PROPERTY_CREATE`, `AFTER_PROPERTY_DELETE`, `BEFORE_CREATE`,
    `BEFORE_DELETE`, `BEFORE_DOWNLOAD`, `BEFORE_MOVE`,
    `BEFORE_PROPERTY_CREATE`, `BEFORE_PROPERTY_DELETE`,
    `BEFORE_REMOTE_INFO`, `BEFORE_REPO_CREATE` and `BEFORE_UPLOAD` (and
    their aliases), and the schedule for `SCHEDULED_EVENT`. A missing one
    answers 400, for example
    `filterCriteria.artifactFilterCriteria is required for BEFORE_REPO_CREATE`;
  - `includePatterns` and `excludePatterns` must not hold an empty pattern;
  - `schedule.cron` has five fields (minute, hour, day of month, month, day
    of week), each `*`, `?`, a value, a range `a-b` or a step `/n`, with
    month and day names allowed. `schedule.timezone` is an IANA name such as
    `Europe/London`, and is `UTC` when none is sent.
- **`sourceCode`**: compiled on every save that sends it (see
  [Size and compile errors](#size-and-compile-errors)). A source sent as
  `base64:<encoded>` is decoded first, and must be valid base64. The source
  is stored as sent, so a read returns it exactly as it was saved.
- **`version`** (v2): `versionNumber`, `commitSha` and `description` at most
  64, 128 and 256 characters. The version is stored but not returned by a
  read.
- **`projectKey`**: the project must exist, and the action must be one a
  project worker may use (`supportProjects` in `GET /worker/api/v2/actions`).

An update changes only the fields it sends. Every other field keeps its
value.

### Secrets and properties

`secrets` and `properties` are lists of `{key, value}`. Each entry is
applied in the order sent:

- an entry with a value sets that key;
- an entry with `"markedForRemoval": true` removes the key, which must
  exist;
- on update, an entry without a value keeps the stored one. On create, or
  for a key that does not exist, it is refused.

Lists that are not sent leave the stored secrets and properties as they
are. A read returns each secret's key and never its value. Secret values are
sealed with the master key before they are stored (decision
[0017](../research/decisions/0017-sealed-columns-and-master-key.md)), and no
answer, log line or error contains one. Properties are stored and returned
in clear.

Deleting a worker deletes its state, secrets, properties and execution
records. A worker that belongs to a chain cannot be deleted: the delete
answers 409 "Worker belongs to a Chain" until it leaves the chain (see
Chains).

## Chains

A Chain groups workers that share properties and secrets
([#2311](https://github.com/weaveplatform/artifactweave/issues/2311)). These
operations answer now, in the Access error envelope:

| Operation | Answer |
|---|---|
| `POST /worker/api/v1/chains` | 201 with the chain |
| `GET /worker/api/v1/chains` (`?projectKey=`) | A bare array of chains, ordered by key |
| `GET /worker/api/v1/chains/{chainKey}` | The chain |
| `PUT /worker/api/v1/chains/{chainKey}` | 200 with the chain |
| `DELETE /worker/api/v1/chains/{chainKey}` | 204; its workers are kept |
| `POST /worker/api/v1/chains/{chainKey}/members` (`{"workerKey": ...}`) | 204 |
| `DELETE /worker/api/v1/chains/{chainKey}/members/{workerKey}` | 204 |

Platform administrators may call all of them. A project administrator may
create a chain in their project and call the others for a chain of their
project; for any other chain they get 403, whether or not it exists. A
platform administrator gets 404 for a chain that does not exist. Every
chain belongs to one existing project.

A chain is created from existing workers (`workers`, at least one). Each
must be in the chain's project or in no project, and only a platform
administrator may add a worker with no project. A worker is in one chain
at most: adding one that is in another chain answers 409, and adding a
member again changes nothing. Removing the last member deletes the chain.
While a worker is a member, `PUT /worker/api/v1/workers` cannot move it to
another project (400), and `DELETE /worker/api/v1/workers/{key}` answers
409 "Worker belongs to a Chain"; remove it from the chain first. A worker's
reads name its chain in `chainKey`.

`properties` and `secrets` are lists of `{"key", "value"}` entries, at most
50 keys between them (400 beyond). A property's value must not be empty.
On update the lists merge with the stored keys, as a worker's do: an entry
with a value sets the key, `"markedForRemoval": true` deletes it (a key the
chain does not hold changes nothing), and for a secret a later
`"markedForRecovery": true` entry keeps a key an earlier entry of the same
body removed. A concurrent update of the same chain answers 409; send it
again. Reads return each secret's key and never its value; values are
sealed with the master key as a worker's are.

When a member runs, every property and secret of its chain reaches it
through `context.properties.get` and `context.secrets.get`, and a key the
worker holds itself wins. The chain is read for each run, so a change
reaches the next run of every member. A v1 test's `chainKey` must name the
worker's own chain when it is a member, and otherwise a chain of the
worker's project, or any chain for a worker with no project; anything else
answers 400. A member's test without `chainKey` still takes its chain.

## Running workers

These operations answer now ([#2254](https://github.com/weaveplatform/artifactweave/issues/2254)).
A failure is answered in the Access error envelope.

| Operation | Who may call it | Answer |
|---|---|---|
| `POST /worker/api/v1/execute/{key}` | A platform administrator; a project administrator naming the worker's project with `projectKey`; any signed-in user for a worker saved with `shared: true` | `{"data": <the script's value>, "executionStatus": "STATUS_SUCCESS"}` |
| `POST /worker/api/v1/rerun/{key}` | As execute | As execute |
| `POST /worker/api/v1/test` | A platform administrator | The result keyed by the action |
| `POST /worker/api/v1/test/{key}` and `POST /worker/api/v2/test/{key}` | A platform administrator; a project administrator naming the project with `projectKey` | The result keyed by the action |
| `GET /worker/api/v1/execution_history` | A platform administrator; a project administrator naming the project with `projectKey` | A bare array of entries, newest first |

**Execute** runs a `GENERIC_EVENT` worker with the request body as its
`data` (`{}` when there is none) and answers the value the script returned,
unchanged; `data` is absent when it returned nothing. Another user gets 403
for a worker that is not shared, whether or not it exists. A worker of
another action, a disabled or a blocked worker, a script error, a limit
(`WORKER_TIMEOUT`, memory) and a worker that cannot run because it is
already in the call chain answer 400 with the error code and message.
`jf worker execute <key> <payload>` calls it.

**Rerun** replays a recorded execution: send `{"historyEntryId": "<traceId>"}`,
the `traceId` the history lists, and the worker's current code runs again on
the recorded payload, as a real execution. `?forceRecord=true` records the
rerun even when it succeeds. It works for any action. While the history is
off, and for an entry of another worker, it answers 404. jf has no rerun
command.

**Test** runs code without saving it, in a test run: `platformHttp`
writes are refused, state, properties and the failure count are left as
they were, and staged secrets (`stagedSecrets`, with `markedForRemoval` to
hide a saved one) and properties replace the saved ones for that run only.
The answer is keyed by the action in lower camel case, for example
`{"genericEvent": {"data": {...}, "executionStatus": "STATUS_SUCCESS"}}`.
A script error answers 200 with `STATUS_FAIL`, `errorCode` and
`errorMessage` inside it; code that does not compile, an import, and a
limit answer 400. With `?debug=true` the result also holds `logs`
(`level`, `message`, `time`) with secret values replaced by `***`, and the
run of a saved worker is recorded as a test run. A keyed test of a key not
saved yet runs as an unsaved test, so `jf worker test-run` works before the
first `jf worker deploy`; it sends `debug` from `manifest.json`. The v1
tests also take `chainKey`, the JFrog Chain whose shared properties and
secrets the run takes; which chains a test may name is set out under Chains,
and a chain that does not exist answers 400.

**History** lists a worker's recorded executions (`workerKey`), newest
first. Test runs are listed only with `showTestRun=true`
(`jf worker execution-history <key> --with-test-runs`). `start` and `end`
are epoch milliseconds, each included, and `maxItems` defaults to 100,
which is also the most returned. While the history is off it answers `[]`.
Rerun and history need `workers.history_enabled: true`; see
[How a worker runs](#how-a-worker-runs).

## How a worker runs

Every trigger runs a worker through one engine
([#2253](https://github.com/weaveplatform/artifactweave/issues/2253)); the triggers
[test, execute and rerun](#running-workers) answer now, the schedule is described
under [Scheduled workers](#scheduled-workers), and the download hooks under [Download hooks](#download-hooks); the other hooks arrive with the rest of P17.

- **Filters.** A worker whose `filterCriteria` do not select the artifact costs nothing.
  Include and exclude patterns are Ant patterns: `**/*.jar` matches every jar, `*.jar`
  only those at the root.
- **One at a time.** An instance runs one execution of a worker at a time; another
  waits within `workers.queue_timeout` and then fails with `WORKER_QUEUE_TIMEOUT`.
- **Nesting.** A worker that triggers another through `platformHttp` nests one level;
  past `workers.max_call_depth`, or for a worker already on the chain, the nested worker
  is not run, the action proceeds and a WARN names the chain.
- **Back-off.** Ten failures within ten minutes block a worker for 2 s, then 4 s, and
  so on up to 1,024 s; a day after the last block it starts again from 2 s. Each block is
  logged at WARN. While blocked, its events proceed without it. Test runs never count.
- **History.** The execution history is off by default, as in 7.x. Set
  `workers.history_enabled: true` (or `ARTIFACTWEAVE_WORKERS_HISTORY_ENABLED=true`) to
  record every failed execution and every execution of a worker saved with `debug`.
  Records keep the payload, result and console logs with every secret value replaced by
  `***`, are cut to `workers.history_max_entry_size`, and are pruned after
  `workers.history_max_age`, each worker keeping its `workers.history_max_entries`
  newest. Console lines of a `debug` worker are also written to the server log at DEBUG.

## Scheduled workers

A `SCHEDULED_EVENT` worker runs on the cron in `filterCriteria.schedule`
([#2255](https://github.com/weaveplatform/artifactweave/issues/2255)):

```json
"filterCriteria": { "schedule": { "cron": "0 9 * * 1-5", "timezone": "Europe/Paris" } }
```

- **Dialect.** Five fields, minute, hour, day of month, month and day of week, as
  `jf worker edit-schedule` writes them: `*`, `?`, values, ranges, lists, steps, and
  month and weekday names. Day of week runs from 0 (Sunday) to 6; there are no seconds.
  The timezone is an IANA name and defaults to `UTC`; reads return both as saved.
- **Either day.** When both day fields are restricted, the worker runs on either, as
  `jf` and JFrog read them: `0 0 1 * 1` runs at midnight on every 1st and every Monday,
  once when the 1st is a Monday. A `*` or `?` in one day field leaves only the other.
- **Changes.** Saving, enabling, disabling, changing the action or deleting the worker
  takes effect at the next occurrence. Enabling starts from now: occurrences missed
  while disabled do not run.
- **Once per occurrence.** Each occurrence runs once, on one instance, triggered by
  `scheduler`, with the payload `{"triggerID": "<occurrence id>"}`; with
  `workers.history_enabled` a `debug` worker's runs are recorded.
- **Downtime.** After a restart or a long pause, a worker runs once for the latest
  missed occurrence, not once per missed one.
- **Failures.** A blocked worker's occurrences are skipped. A script failure is recorded
  and counts towards the back-off, and is not retried. A run cut short by the instance
  stopping, or one that waited past `workers.queue_timeout`, is retried, so a worker
  may run twice for one occurrence when an instance dies mid-run.

## Download hooks

Enabled `BEFORE_DOWNLOAD` and `BEFORE_DOWNLOAD_REQUEST` workers decide whether a
download goes ahead ([#2256](https://github.com/weaveplatform/artifactweave/issues/2256)):

- **Answers.** `DOWNLOAD_STOP` (or `2`) refuses the download with 403 and the worker's
  message, in the error format of the API called: the Artifactory errors list, a
  package client's own format, or `DENIED` for Docker. `DOWNLOAD_WARN` (or `3`) lets it
  through with the `X-JFrog-Worker-Warning` header. A `HEAD` runs the worker too, with
  `metadata.headOnly` true.
- **What is hooked.** Every artifact download: the item route, package clients' files,
  remote files once fetched, archive entries, Docker manifests and blobs, VCS archives
  and P2 archive files. A download through a virtual repository runs the workers of the
  member that holds the file, with `metadata.originalRepoPath` naming the virtual path.
  Indexes, metadata, checksum files and folder listings are not hooked.
- **Several workers.** They run in key order; the first refusal stops the rest, and
  warnings are joined with `; `.
- **Failures.** A worker that fails, times out or is blocked never refuses: the download
  goes ahead, and the failure is logged at WARN and counts towards the back-off.
- **Rewrites.** On the item route, a `BEFORE_DOWNLOAD_REQUEST` worker's
  `modifiedRepoPath` serves another item instead, after the caller's read permission on
  it is checked. Package clients' routes ignore a rewrite and log it at WARN.
- **Changes.** A save takes effect at once on its instance and within 10 s on the others.

## Upload hooks

Enabled `BEFORE_UPLOAD` (or its alias `BEFORE_UPLOAD_REQUEST`) and `BEFORE_CREATE`
workers decide whether an item is stored
([#2258](https://github.com/weaveplatform/artifactweave/issues/2258)):

- **Answers.** `UPLOAD_STOP` (or `2`) from an upload worker, or `STOP` from a create
  worker, refuses with 403 and the worker's message in the error format of the API
  called (`DENIED` for Docker), and nothing is stored. `UPLOAD_WARN` or `WARN` stores the
  item with the `X-JFrog-Worker-Warning` header. Several workers, failures and changes
  behave as for downloads.
- **When they run.** `BEFORE_UPLOAD` runs once per deploy, before the body is read: a
  `PUT` deploy from the REST API, `jf rt u` or a package client, a checksum deploy, an
  archive explode and a Docker manifest push. `BEFORE_CREATE` runs for each file or
  folder about to be created, after its content is received: deploys, checksum deploys,
  new folders, each entry of an explode, each item restored from the trash or from cold
  storage, and Docker blobs and manifests. A refusal of one entry, or of one restored
  item, stores none of them. A refused cold-storage restore unit is not retried; the
  worker's message is its reason in the restore history's `failures`
  ([Cold storage](cold-storage.md)).
- **Not hooked.** Cache fills of remote repositories, build-info documents, generated
  package metadata, virtual registry imports, release bundle and federation writes, and
  copies and moves (which have their own actions).
- **Moving an upload.** A `BEFORE_UPLOAD` worker on the REST deploy route may return
  `modifiedRepoPath` to store the file elsewhere. The new place must be a local or
  federated repository on which the caller may deploy; otherwise the deploy is refused
  with 403. Uploads that cannot move (package clients' two-step uploads, explodes and
  Docker pushes) are refused when a worker moves them.
- **Payloads.** The worker sees the request's headers without `Authorization`, cookies or
  API keys, and the matrix parameters as `artifactProperties`.

## Copy, move and delete hooks

Enabled `BEFORE_COPY`, `BEFORE_MOVE` and `BEFORE_DELETE` workers decide whether items are
copied, moved or deleted, and `AFTER_COPY`, `AFTER_MOVE` and `AFTER_DELETE` workers run
once they have been
([#2259](https://github.com/weaveplatform/artifactweave/issues/2259)):

- **Copy and move.** The worker runs once for each file and folder the copy or move would
  write, and its filter is matched against the source. `STOP` (or `2`) skips that item
  and everything below it, reported as an error in the copy or move answer
  (`<repo>:<path>: <message>`); the rest is copied or moved, unless `failFast` is set,
  which ends the operation there. `WARN` (or `3`) goes ahead with a `WARNING` message and
  the `X-JFrog-Worker-Warning` header. A dry run runs no worker, and a move runs no
  `BEFORE_DELETE` worker for its source.
- **Delete.** The worker runs for the item named and for each file below a folder, before
  anything is deleted. `BEFORE_DELETE_STOP` (or `2`) refuses the whole delete with 403
  and the worker's message, and nothing is deleted. `BEFORE_DELETE_WARN` deletes with
  the warning header. This covers `DELETE /{repo}/{path}` and `jf rt del`, AQL
  `items.delete()` (one refused row refuses them all), npm unpublish, NuGet delete,
  package clients' version deletes and Terraform workspace deletes.
- **Not hooked.** Deletions the server makes itself: emptying the trash, garbage
  collection, retention and cleanup policies, cache maintenance, a move's removal of its
  sources and archive moves. Docker deletes and promotions, build promotions and deletes,
  federation and release bundle writes are not hooked either.
- **After-actions.** `AFTER_COPY` and `AFTER_MOVE` run once per copied or moved file or
  folder, filtered on the source, and see the target's properties as they are when the
  worker runs. `AFTER_DELETE` runs once per deleted file, whoever deleted it, including a
  repository's removal. They run after the operation has committed, from the work queue,
  and never for an operation that failed.

## Property hooks

Enabled `BEFORE_PROPERTY_CREATE` and `BEFORE_PROPERTY_DELETE` workers decide whether a
property is set or removed, and `AFTER_PROPERTY_CREATE` and `AFTER_PROPERTY_DELETE`
workers run once it has been
([#2260](https://github.com/weaveplatform/artifactweave/issues/2260)). All four need a
repository filter: a worker saved without `artifactFilterCriteria` is refused with 400.

- **When they run.** `BEFORE_PROPERTY_CREATE` runs once per item for each key set, new or
  replaced, and `BEFORE_PROPERTY_DELETE` once per item for each key removed that the item
  has; removing a key an item does not have runs nothing. A recursive edit of a folder
  asks about the folder and every item below it, before anything changes. This covers
  `PUT` and `DELETE /api/storage/{repo}/{path}?properties=`, `jf rt sp` and `jf rt delp`,
  `PATCH /api/metadata/{repo}/{path}` (a patch of `stats` alone runs nothing) and AQL
  `properties.update`.
- **Answers.** `BEFORE_PROPERTY_CREATE_STOP` or `BEFORE_PROPERTY_DELETE_STOP` (or `2`)
  refuses the whole request with 403 and the worker's message, and no property changes,
  on any item. `jf rt sp` and `jf rt delp` send one request per file they find, so a
  refused file keeps its properties while the others change. `…_WARN` (or `3`) changes
  the property with the `X-JFrog-Worker-Warning` header.
- **Not hooked.** Properties that come with another operation: a deploy's matrix
  parameters (`BEFORE_UPLOAD` sees them), the properties a copy or move carries,
  restores, the annotations package clients make (npm dist-tags, Cargo yanks), build and
  Docker promotions, remote metadata synchronisation, federation and server writes.
- **Payloads.** `name` is the key; a create's `values` are the values being set.
- **After-actions.** `AFTER_PROPERTY_CREATE` and `AFTER_PROPERTY_DELETE` run once per key
  changed, whichever operation changed it, matrix parameters and copies included, after
  the change has committed and never for one that failed. `AFTER_PROPERTY_CREATE`'s
  `values` are the key's values when the worker runs, which is after the change: a key
  removed since, or an item deleted since, runs with `values: []`.

## Token hooks

Enabled `BEFORE_CREATE_TOKEN`, `BEFORE_REVOKE_TOKEN` and `BEFORE_TOKEN_EXPIRY` workers see
access tokens ([#2263](https://github.com/weaveplatform/artifactweave/issues/2263)):

- **Answers.** `CREATE_TOKEN_STOP` or `REVOKE_TOKEN_STOP` (or `2`) refuses with 403 and the
  worker's message, and no token is created or revoked. `*_WARN` (or `3`) goes ahead with
  the `X-JFrog-Worker-Warning` header. The token created is always the one requested:
  other fields a worker returns are ignored. Several workers and failures behave as for
  downloads.
- **When they run.** `BEFORE_CREATE_TOKEN` runs for tokens that users and clients ask
  for: the Access and legacy token APIs, refreshes, OIDC exchanges, Distribution's token
  route, and npm and Conan logins. `BEFORE_REVOKE_TOKEN` runs for revocations by id or
  value, from the legacy and Distribution routes and from `npm logout`.
- **Not hooked.** Tokens the platform makes for itself: a worker's `platformToken`, the
  encrypted password, service and peer tokens, registry bearer tokens and browser
  logins. Expired-token clean-up, user deletion and the revocation of a refreshed token
  run no revoke worker.
- **Expiry.** Every hour the server collects tokens that expire within the next day and
  have not yet been announced. It runs each `BEFORE_TOKEN_EXPIRY` worker after the fact
  with up to 100 of them in `tokens` and the `system` user context. Each token is
  announced once. Its result is a message only.

## Repository hooks

Enabled `BEFORE_REPO_CREATE`, `BEFORE_REPO_UPDATE` and `BEFORE_REPO_DELETE` workers decide
whether a repository is created, changed or deleted, and `AFTER_REPO_CREATE`,
`AFTER_REPO_UPDATE` and `AFTER_REPO_DELETE` workers run once it has been
([#2261](https://github.com/weaveplatform/artifactweave/issues/2261)):

- **Answers.** `BEFORE_REPO_*_STOP` (or `2`) refuses with 403 and the worker's message,
  and nothing is written. `BEFORE_REPO_*_WARN` (or `3`) goes ahead with the
  `X-JFrog-Worker-Warning` header. Several workers and failures behave as for downloads.
- **Batches.** One `STOP` refuses the whole request: a batch create, a batch update and a
  batch delete (`/api/v2/repositories/batch`) write nothing. The P2 remote repositories a
  P2 virtual repository plans are asked about as creates.
- **Filters.** `repoKeys` and the `any*` switches select the repository being changed.
  Include and exclude patterns address paths and do not apply. As in 7.x, an enabled
  `BEFORE_REPO_CREATE` worker must have a repository filter: a create or update without
  one answers 400 and saves nothing
  ([#2301](https://github.com/weaveplatform/artifactweave/issues/2301)). The other five
  repository actions take an optional filter, and without one they run for every
  repository. An enabled `BEFORE_REPO_CREATE` worker stored without a filter before this
  rule does not run. The server starts anyway and logs one warning naming the worker.
  Save it with a filter to bring it back.
- **Payloads.** As JFrog's samples give them: `context`, `metadata` (the repository's key,
  type, package type, project and environments) and `userContext`. A create also has
  `config`, the configuration as a read answers it. An update has `changeAttributes`,
  each changed field with its old and new value, where a password or sensitive header
  reads `***`. No payload holds a credential.
- **Not hooked.** Repositories the server creates for itself (a project's build-info
  repository, Distribution's auto-created repositories, federated member sync) and the
  YAML configuration. They still run the after-actions.
- **After-actions.** They run once per committed change, from the work queue, and never
  for a change that rolled back. `AFTER_REPO_CREATE`'s `config` is read when the worker
  runs. `AFTER_REPO_DELETE` has `statusCode` 200. A deleted repository's files still run
  `AFTER_DELETE` each, as before.

## Download after-actions

Enabled `AFTER_DOWNLOAD` and `AFTER_DOWNLOAD_ERROR` workers run after a download
([#2264](https://github.com/weaveplatform/artifactweave/issues/2264)):

- **When.** `AFTER_DOWNLOAD` runs once a download starts: a 200, a 206 from the first
  byte, a redirect to a signed or CDN URL, a `HEAD` (with `metadata.headOnly` true) and a
  checksum file (with `metadata.checksum` true). As in 7.x, it does not wait for the
  download to finish. A 304, a 416, a later range of a split download and a folder
  listing run nothing.
- **Errors.** `AFTER_DOWNLOAD_ERROR` runs once when a download fails for a caller who may
  read the file: a 404, a 5xx (a file missing from storage, or an upstream failure
  through a remote repository), and a stream that started and did not finish. That last
  one has already run `AFTER_DOWNLOAD`. A refusal (401 or 403) and a `BEFORE_DOWNLOAD`
  stop run nothing, so a worker never learns about a path the caller may not read. A
  404 through a virtual repository runs nothing either.
- **What is hooked.** The same downloads as the download hooks, and checksum files.
  Through a virtual repository, `metadata.repoPath` names the member and
  `metadata.originalRepoPath` the virtual path.
- **Payloads.** As JFrog's samples give them: `metadata`, `headers` (`requestHeaders`
  for `AFTER_DOWNLOAD_ERROR`) and `userContext`. Credentials are removed from the
  headers. If the payload is larger than `workers.payload_limit`, or than the 32 KiB a
  queued run holds, headers are dropped, largest first, until it fits. A payload that
  still does not fit is logged at WARN with `WORKER_PAYLOAD_TOO_LARGE` and not run.
- **Effect on the download.** None. The runs are queued after the response has gone out
  and run from the work queue, so the download's status, headers and bytes are the same
  with or without workers. A worker's message is only logged. A failure to queue is
  logged at WARN with the action and repository.
- **Cost.** With no enabled worker of either action, a download pays two map lookups and
  writes nothing.

## Remote download hooks

Enabled `BEFORE_REMOTE_INFO` (also saved as `BEFORE_REMOTE_INFO_REQUEST`),
`BEFORE_REMOTE_DOWNLOAD` and `AFTER_REMOTE_DOWNLOAD` workers run around a remote
repository's own requests to its upstream
([#2265](https://github.com/weaveplatform/artifactweave/issues/2265)):

- **When.** Only when a read goes upstream. `BEFORE_REMOTE_INFO` runs right before the
  remote asks about the file (its `HEAD`), and `BEFORE_REMOTE_DOWNLOAD` right before it
  fetches the content (its `GET`). A remote with `bypassHeadRequests` sends no `HEAD`, so
  only the download worker runs. A read the cache answers, an offline remote, a remote
  in its retry cooldown, a Smart Remote peer read and a remote search run none of them.
  Docker remotes run only `BEFORE_REMOTE_DOWNLOAD`.
- **Answers.** `STOP` (or `2`) refuses the read with 403 and the worker's message. The
  remote sends no further request, caches nothing, records no upstream failure and
  serves no stale copy. A `STOP` from the download worker comes after the `HEAD`.
  `WARN` (or `3`) goes ahead with the `X-JFrog-Worker-Warning` header. Artifactory
  enforces these `STOP`s only with an Advanced Security or Curation entitlement;
  artifactweave always does (DV-215). Several workers and failures behave as for
  downloads.
- **Headers.** A worker may return `headers` as `{"X-Name": {"value": ["v"]}}`. They are
  added to that one upstream request, after the remote's own credentials and custom
  headers, which they never replace. They follow a redirect on the same host only.
  When several workers set one header, the first in key order wins. `Authorization`,
  `Proxy-Authorization`, `Cookie`, `Host`, `Content-Length`, hop-by-hop headers, the
  conditional headers and `Range` are dropped and logged at WARN.
- **Payloads.** As JFrog's samples give them: `metadata` (with `repoType` 2), the
  caller's `headers` without credentials, and `userContext`. `AFTER_REMOTE_DOWNLOAD`
  has `responseHeaders`, the upstream's answer without `Set-Cookie`, and no status.
- **After the download.** `AFTER_REMOTE_DOWNLOAD` runs once the fetched file is cached,
  once per fill, from the work queue, so it never changes the answer.
- **Concurrency.** Reads a worker selects do not share one upstream fetch, since each
  caller's workers decide its own. Two such reads of one path may both fetch it.
- **Cost.** With no enabled worker of these actions, a remote read pays a few map
  lookups and allocates nothing.

## Alternative remote hooks

Enabled `ALT_REMOTE_PATH`, `ALT_ALL_RESPONSES`, `ALT_RESPONSE` and `ALT_REMOTE_CONTENT`
workers run at the same points of a remote read
([#2266](https://github.com/weaveplatform/artifactweave/issues/2266)), in this order:
`ALT_REMOTE_PATH`, the before-remote workers, `ALT_ALL_RESPONSES` and `ALT_RESPONSE`,
`ALT_REMOTE_CONTENT`, the cache commit, then `AFTER_REMOTE_DOWNLOAD`.

- **Another path.** `ALT_REMOTE_PATH` runs once, before the remote's first request to its
  upstream. A `modifiedRepoPath` such as `{"key": "libs-remote", "path": "new/a.jar"}`
  makes every request of that read (`HEAD`, `GET`, revalidation) ask for `new/a.jar`.
  The copy is cached and served under the path the client asked for. The key must be
  the same remote repository, and the path a plain file path (no `..`, `.`, empty
  segment, backslash or line break). Otherwise the path is ignored, a WARN line names the
  worker, and the requested path is fetched. The path always resolves under the
  remote's URL, so a worker cannot send the remote to another host. It is also ignored
  for formats that compute their own upstream address, such as Docker and Go.
- **Responses.** `ALT_ALL_RESPONSES` sees every upstream response, with the upstream's
  response headers (without `Set-Cookie`) as `headers`. `ALT_RESPONSE`, deprecated in
  Artifactory 7.119.0 and still accepted, sees only a 200 or 206. A `HEAD` preflight
  followed by a `GET` is seen as the `GET`'s response.
- **Content.** `ALT_REMOTE_CONTENT` runs on a 200 to a download `GET` before any of the
  body is read. It does not run for a `HEAD`, a 304 or a 404.
- **Answers.** `STOP` refuses with 403 and the worker's message. The response is
  discarded unread, and nothing is cached or recorded: no file, no remembered miss, no
  upstream failure. `WARN` adds `X-JFrog-Worker-Warning`. Artifactory enforces these
  `STOP`s only with an Advanced Security or Curation entitlement; artifactweave always
  does (DV-215). Workers cannot replace the response or its content, because JFrog's
  documented results carry only `status` and `message`.

## Build-info hooks

Enabled `BEFORE_BUILD_INFO_SAVE` workers decide whether a build-info document is published
(`PUT /api/build`, `jf rt bp`), and `AFTER_BUILD_INFO_SAVE` workers run once it has been
([#2262](https://github.com/weaveplatform/artifactweave/issues/2262)):

- **Answers.** `STOP` (or `2`) refuses with 403 and the worker's message, and no run or
  document is stored; a run published earlier with the same identity stays as it was.
  `WARN` (or `3`) publishes with the `X-JFrog-Worker-Warning` header. Several workers and
  failures behave as for downloads. Artifactory enforces this `STOP` only with an Advanced
  Security or Curation entitlement; artifactweave always does (DV-215).
- **Order.** An invalid document (400) or a caller without deploy (403) is refused first
  and runs no worker.
- **What is a save.** Only a publish. Appending modules, renaming, promoting, deleting and
  retention discards run neither action.
- **Filters.** Neither action is narrowed: both run for every published build.
  `AFTER_BUILD_INFO_SAVE` refuses a filter when it is saved, and a filter on
  `BEFORE_BUILD_INFO_SAVE` is accepted and ignored.
- **Payloads.** `{build}`, JFrog's `DetailedBuildRun`: the run's name, number, started,
  agents, principal, URL, parent, build-info repository, modules with their artifacts and
  dependencies, and promotions. It is derived from the document, so the document's `vcs`,
  issues and environment properties are not in it. An artifact's `remotePath` is
  `<repository>/<path>`, ready for `platformHttp`. There is no `userContext`.
- **Large builds.** A payload over `workers.payload_limit` (100 KiB) fails the worker with
  `WORKER_PAYLOAD_TOO_LARGE`, and the build is published unchecked, as for any failed
  worker. The same limit applies to the after-action.
- **Item hooks.** The document file the publish writes to the build-info repository asks no
  `BEFORE_UPLOAD` or `BEFORE_CREATE` worker; it still runs `AFTER_CREATE`.
- **After-actions.** They run once per committed publish, from the work queue, never for
  one that rolled back, with the run as it is stored when the worker runs. A run deleted
  or renamed before then sends no `build`.

## Replication hooks

Enabled `BEFORE_DIRECTORY_REPLICATION`, `BEFORE_FILE_REPLICATION`,
`BEFORE_PROPERTY_REPLICATION` and `BEFORE_DELETE_REPLICATION` workers decide whether push
replication changes its target, item by item
([#2267](https://github.com/weaveplatform/artifactweave/issues/2267)):

- **When.** In the background run, after the push has looked at the target and before it
  sends anything: a folder or a file the target lacks (a file the target already holds is
  only verified, and asks nothing), properties that differ, and a target file that
  `syncDeletes` would delete. Pull replication runs no replication worker.
- **Answers.** `STOP` (or `2`) skips that item: it is recorded as skipped with the reason
  `worker_refused`, the run goes on with the next item, and the replication status reads
  `warn`. The worker's message is kept in its execution history, not in the status. A
  refused folder skips the folder alone; its files ask their own workers. A refused
  delete keeps the target's file, and refused properties leave the target's properties as
  they were. `WARN` (or `3`) replicates the item and writes a WARN log line naming the
  worker. A worker that fails, times out or is blocked lets the item through, as for
  downloads. Artifactory enforces a directory or file `STOP` only with an Advanced Security
  or Curation entitlement; artifactweave always does (DV-215).
- **Filters.** `repoKeys` and `anyLocal` select the source repository; the patterns match
  the item's path in it.
- **Payloads.** JFrog's, the same for all four: `metadata` (`repoPath` of the source item
  and `repoType` 1), `userContext` (the user the run acts as: the schedule's author, or
  whoever started it) and `targetInfo` (`instanceUrl`, the target's URL without the
  repository key or any credential, and `repoKey`).
- **Cost.** With no enabled replication worker, a push makes no worker call and reads
  nothing more per item.
- **Statistics.** `BEFORE_STATISTICS_REPLICATION` workers can be saved, but statistics
  replication is refused when a run starts, so nothing runs them until P37.

## Authoring workers

### The worker function

A worker is one TypeScript source whose default export is the worker
function. The runtime calls it with two arguments:

- `context`, the platform services available to the worker;
- `data`, the event payload of the action the worker is bound to.

The function may be `async`. The runtime awaits the promise it returns, and
the resolved value is the worker's result.

```ts
interface Greeting {
  name?: string;
}

export default async function (context: PlatformContext, data: Greeting) {
  return { message: `Hello, ${data.name ?? "world"}` };
}
```

`PlatformContext` comes from JFrog's `jfrog-workers` type definitions.
Use them in your editor, but do not import them in the saved source (see
[What a worker cannot use](#what-a-worker-cannot-use)). `jf worker deploy` removes the leading `import` lines before
it sends the source.

### The context object

`context` has the members of JFrog's `PlatformContext`
([TypeScript code for workers](https://docs.jfrog.com/administration/docs/typescript-code-for-workers.md),
and the `jfrog-workers` 0.20.0 type definitions). Every network call a worker
makes is made by the server on its behalf; the helper process that runs the
script has no network access of its own.

| Member | What it does |
|---|---|
| `baseUrl` | This instance's `base_url`. |
| `platformToken` | An access token for the worker's creator, issued the first time the script reads it (or calls `platformHttp`) and revoked when the execution ends. It carries the creator's own permissions (`applied-permissions/user`), never more, and lives until the execution's deadline plus one minute. Its description is `worker:<key>:<action>`. If the creator no longer exists, is disabled or is API-restricted, reading it throws `the platform token is unavailable`. |
| `clients.platformHttp` | Calls this instance's own API, as the worker's creator: `get(endpoint, headers?)`, `post(endpoint, data?, headers?)`, `put`, `patch` as `post`, `delete(endpoint, headers?)` and `request(method, endpoint, headers?, data?)`. `endpoint` is a path such as `/artifactory/api/repositories`, or an absolute URL on `base_url`; any other URL rejects with `only this platform's API can be called`. The request runs inside the server, through the same authentication, permission checks and request limits as any other request. It resolves with `{status, headers, data}`; a status of 400 or more rejects with an error carrying `message` and `status`. In a test run every method but `GET`, `HEAD` and `OPTIONS` rejects with `writes are refused in a test run`. |
| `clients.axios` | Calls an outside host on `workers.http_allow_list` ([configuration reference](configuration-reference.md#application-configuration-keys)): `request(config)`, `get`, `delete` and `head(url, config?)`, `post`, `put` and `patch(url, data?, config?)`, with axios's response (`{status, statusText, headers, data, config}`) and errors: a status outside 2xx rejects with an error whose `response` holds the response, unless the config's `validateStatus` accepts it. `getAndForget`, `postAndForget`, `putAndForget`, `patchAndForget`, `deleteAndForget`, `headAndForget` and `requestAndForget` take the same arguments, resolve as soon as the request is scheduled, and need not be awaited; the request then runs for up to 20 seconds and its outcome is not reported. A host that is not allowed rejects with `host is not allowed` and nothing is sent: loopback, link-local and cloud-metadata addresses, and this instance's own `base_url`, are refused even when listed, and a name that resolves to loopback is refused when the request is sent. A request that runs out of time rejects with `timeout exceeded`; one that fails without a response, with `Network Error`. |
| `wait(ms)` | Resolves after `ms` milliseconds, or at the execution's deadline. The only timer. |
| `state` | The worker's saved state: `get(key)`, `set(key, value)`, `has(key)`, `delete(key)`, `clear()` and `getAll()`. A value that is not a string is stored as its JSON. `set` throws when the state would hold more than 10 items, a key over 40 characters or a value over 250 characters. The state is saved only when the execution succeeds. |
| `getRemainingExecutionTime()` | Milliseconds left before the execution times out. |
| `crypto` | `hash(algorithm, data, encoding?)`, `hmac(algorithm, key, data, encoding?)` and `randomBytes(size, encoding?)`. The algorithm is `sha256` or `sha512`, the encoding `hex` (the default) or `base64`, and `size` 1 to 4,096. |
| `secrets.get(key)` | The worker's secret, or `undefined` when it has none of that name. In a test run, a secret sent with the test replaces the saved one, and one marked for removal reads as `undefined`. A value is read only when the script asks for it and is never logged. |
| `properties.get(key)` | The worker's property, or `undefined`. |

A `platformHttp` or `axios` response whose body is over 8 MiB rejects with
`response too large` (DV-214 in the
[deviations](../implementation/deviations.md#api-behaviour)).

### What a worker cannot use

- **Imports.** The whole worker is one source. A save is refused with
  `imports are not allowed in worker code` when the source contains any of
  the following:
  - an `import` declaration, including `import type`;
  - an `export … from` re-export, including `export type … from`;
  - a dynamic `import()`;
  - a `require(…)` call;
  - an `import x = require(…)` declaration.

  The word `import` inside a string, a comment or a regular expression is
  allowed.
- **Node modules and the filesystem.** There is no `require`, no `fs`, no
  `process` and no `Buffer`.
- **Timers.** There is no `setTimeout` or `setInterval`. To wait, call
  `context.wait(ms)`.

### Size and compile errors

A source can be up to 100,000 characters long. The limit counts characters,
not bytes, so a character such as `é` counts once although it takes two bytes. A `sourceCode`
sent as `base64:<encoded>` is decoded before it is counted. The limit is
configurable as `workers.source_limit`
([configuration reference](configuration-reference.md#application-configuration-keys)), and
`GET /worker/api/v1/options` reports it as `edition.maxCodeChars`.

The source is compiled when the worker is saved, never at its first
execution. A source that does not compile is refused, and the worker is not
saved. Each error has a line and a column in your source, both counted from
1, with the column counted in characters. These are the errors:

| Error | Cause |
|---|---|
| `source must be 1 to 100000 characters` | The source is empty or over the limit. This error has no position. |
| `imports are not allowed in worker code` | The source imports a module (see the previous section). |
| `worker code must export a default function` | The source has no default export. This error has no position. |
| The compiler's own message, for example `Expected ";" but found "}"` | A syntax error, or a language feature that is refused (see the next section). |

The save does not check that the default export is a function. A default
export that is not a function fails at its first execution.

### Language features

esbuild compiles the TypeScript to ES2022, the level that goja, the
JavaScript engine that runs workers, executes. Types are removed without
type checking, so a type error does not refuse a save; check types in your
editor. Features newer than ES2022 are rewritten by esbuild into ES2022 where
it can do so. A feature that neither esbuild nor goja supports is refused at
save with the compiler's message. Each row below is a test fixture in
`internal/workers/adapters/sandbox/testdata/features`, which a test compiles
and then runs on goja. A test also checks that this table matches the
fixtures.

| Feature | Status | Fixture |
|---|---|---|
| Async functions and `await` | Supported | `async-await.ts` |
| Async generators and `for await…of` | Supported, rewritten by esbuild into generators | `async-generators.ts` |
| `BigInt` | Supported | `bigint.ts` |
| Class static blocks | Supported | `class-static-blocks.ts` |
| Classes, inheritance, `super` and static members | Supported | `classes.ts` |
| Decorators | Supported, rewritten by esbuild | `decorators.ts` |
| Destructuring with defaults and rest | Supported | `destructuring.ts` |
| `for…of` over arrays, strings and iterables | Supported | `for-of.ts` |
| Generators | Supported | `generators.ts` |
| `Map` | Supported | `map.ts` |
| Nullish coalescing and logical assignment | Supported | `nullish-coalescing.ts` |
| Optional chaining | Supported | `optional-chaining.ts` |
| Private fields, private methods and `#field in object` | Supported | `private-fields.ts` |
| `Promise.all`, `Promise.allSettled` and `Promise.race` | Supported | `promise-all.ts` |
| Regular-expression match indices (the `d` flag) | Refused at save | `regexp-match-indices.ts` |
| Regular-expression named groups | Supported | `regexp-named-groups.ts` |
| Regular-expression set notation (the `v` flag) | Refused at save | `regexp-set-notation.ts` |
| `Set` | Supported | `set.ts` |
| Array, argument and object spread | Supported | `spread.ts` |
| `Symbol` and custom iterators | Supported | `symbol.ts` |
| Template literals and tagged templates | Supported | `template-literals.ts` |
| Top-level `await` | Refused at save | `top-level-await.ts` |
| TypeScript annotations, interfaces, enums, namespaces and generics | Supported | `typescript.ts` |
| `using` and `await using` declarations | Supported, rewritten by esbuild | `using.ts` |

The refused features fail with these messages:

- the `d` and `v` flags: `The regular expression flag "d" is not available in
  the configured target environment ("es2022" + 2 overrides)`, with `"v"` for
  the `v` flag;
- top-level `await`: `Top-level await is currently not supported with the
  "cjs" output format`. Put the `await` inside the worker function.
