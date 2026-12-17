# Workers

Workers are TypeScript functions that an administrator saves through the
Workers API. They run before or after a platform action, on an HTTP call or
on a schedule (decision
[0026](../research/decisions/0026-workers-runtime.md)). P17 implemented them
and qualified them on merged main
([P17 qualification record](../implementation/p17-qualification.md)).

This guide is in three parts:

- the API: the catalogue and tooling, saving workers, Chains, and running
  workers;
- what each action does: [How a worker runs](#how-a-worker-runs), the
  schedule and each hook, from [Download hooks](#download-hooks) to
  [Replication hooks](#replication-hooks);
- [Operating Workers](#operating-workers) (settings, the allow-list, the
  helper pool, limits and error codes, back-off, history, project workers,
  `jf worker` and Terraform, troubleshooting) and
  [Authoring workers](#authoring-workers).

## Catalogue and tooling

These operations are served ([#2247](https://github.com/weaveplatform/artifactweave/issues/2247)):

| Operation | Who may call it | Answer |
|---|---|---|
| `GET /worker/api/v1/system/liveness` | anyone, no credentials read | `OK` while the process serves requests |
| `GET /worker/api/v1/system/readiness` | anyone, no credentials read | `OK` while the workers store answers; 503 otherwise |
| `GET /worker/api/v1/actions` | platform administrators | the 43 action names, sorted |
| `GET /worker/api/v2/actions` | platform administrators; with `projectKey`, that project's administrators | one entry per action: its application, filter, whether it runs asynchronously, and a sample payload, sample code and TypeScript type definitions for it. A project administrator sees only the actions a project worker may use |
| `GET /worker/api/v1/scaffold/tsconfig` | as `v2/actions` | the TypeScript settings `jf worker init` writes: ES2022, strict, no output |
| `GET /worker/api/v1/options` | as `v2/actions` | the settings `jf worker deploy` reads; `edition.maxCodeChars` is `workers.source_limit` |

See [health probes](monitoring.md#health-probes) and [Worker metrics](monitoring.md#workers) for monitoring the service.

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

These operations are served ([#2249](https://github.com/weaveplatform/artifactweave/issues/2249)).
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

The server records the creator when it saves a new worker. On update, any
platform administrator can change the executable source, as in Artifactory
7.x; a project administrator can change it only as that creator. Either
credential must carry its full execution permissions. A project-bound or named-role-only
token can manage metadata if its project role allows it. Another authorized
administrator can also update metadata and may resend the same source, even
in a different wire encoding. A source change without authoring authority
returns 403.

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
  Each repository in `repoKeys` must belong to the project or be shared
  with it; a key no repository has yet is accepted.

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
operations are served, in the Access error envelope:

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

These operations are served ([#2254](https://github.com/weaveplatform/artifactweave/issues/2254)).
A failure is answered in the Access error envelope.

| Operation | Who may call it | Answer |
|---|---|---|
| `POST /worker/api/v1/execute/{key}` | A platform administrator; a project administrator naming the worker's project with `projectKey`; any signed-in user for a worker saved with `shared: true` | `{"data": <the script's value>, "executionStatus": "STATUS_SUCCESS"}` |
| `POST /worker/api/v1/rerun/{key}` | As execute | As execute |
| `POST /worker/api/v1/test` | A platform administrator | The result keyed by the action |
| `POST /worker/api/v1/test/{key}` and `POST /worker/api/v2/test/{key}` | For a saved worker, a platform administrator, or its creator with named-project administrator access, with full execution permissions. For a new key, a platform administrator or an administrator of the named project | The result keyed by the action |
| `GET /worker/api/v1/execution_history` | A platform administrator; a project administrator naming the project with `projectKey` | A bare array of entries, newest first |

**Execute** runs a `GENERIC_EVENT` worker with the request body as its
`data` (`{}` when there is none) and answers the value the script returned,
unchanged; `data` is absent when it returned nothing. Another user gets 403
for a worker that is not shared, whether or not it exists. A worker of
another action, a disabled or a blocked worker, a script error, a limit
(`WORKER_EXECUTION_TIMEOUT`, memory) and a worker that cannot run because it is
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
A saved-worker test always supplies executable code and requires the same
authority as a source change. Shared execute and rerun calls take
caller input and run the saved program with its creator’s current permissions.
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
[test, execute and rerun](#running-workers) are described above, the schedule
under [Scheduled workers](#scheduled-workers), and the platform actions in the hook
sections that follow, from [Download hooks](#download-hooks) to
[Replication hooks](#replication-hooks).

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
  Records keep the input for rerun. The engine masks secret values in recorded results,
  errors and debug console lines. Entries are cut to `workers.history_max_entry_size`
  and pruned after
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

- **Answers.** `DOWNLOAD_STOP` (or `2`) refuses the download with 409 Conflict and the
  worker's message, in the error format of the API called: the Artifactory errors list, a
  package client's own format, or `DENIED` for Docker. Every worker `STOP` answers 409, as
  Artifactory 7.x does, except the token actions, which answer 403.
  A `BEFORE_DOWNLOAD` worker runs after a remote repository has fetched and cached the
  file, as in 7.x, so the cache keeps a file it refuses. `DOWNLOAD_WARN` (or `3`) lets it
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
  worker, refuses with 409 and the worker's message in the error format of the API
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
  anything is deleted. `BEFORE_DELETE_STOP` (or `2`) refuses the whole delete with 409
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
  refuses the whole request with 409 and the worker's message, and no property changes,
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

- **Answers.** `BEFORE_REPO_*_STOP` (or `2`) refuses with 409 and the worker's message,
  and nothing is written. A refused delete reports `Cannot delete repository: '<key>',
  Reason: <message>`. `BEFORE_REPO_*_WARN` (or `3`) goes ahead with the
  `X-JFrog-Worker-Warning` header. Several workers and failures behave as for downloads.
- **Batches.** One `STOP` refuses the whole request of a batch create or a batch update,
  which writes nothing. A batch delete (`/api/v2/repositories/batch`) tries every key, as
  7.x does: a `STOP` fails only its own key in the report, the others are deleted, and the
  batch answers 207, or 409 when every key was stopped. The P2 remote repositories a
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
- **Answers.** `STOP` (or `2`) refuses the read with 409 and the worker's message. The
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
- **Answers.** `STOP` refuses with 409 and the worker's message. The response is
  discarded unread, and nothing is cached or recorded: no file, no remembered miss, no
  upstream failure. `WARN` adds `X-JFrog-Worker-Warning`. Artifactory enforces these
  `STOP`s only with an Advanced Security or Curation entitlement; artifactweave always
  does (DV-215). Workers cannot replace the response or its content, because JFrog's
  documented results carry only `status` and `message`.

## Build-info hooks

Enabled `BEFORE_BUILD_INFO_SAVE` workers decide whether a build-info document is published
(`PUT /api/build`, `jf rt bp`), and `AFTER_BUILD_INFO_SAVE` workers run once it has been
([#2262](https://github.com/weaveplatform/artifactweave/issues/2262)):

- **Answers.** `STOP` (or `2`) refuses with 409 and the worker's message, and no run or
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

## Operating Workers

Before granting project worker administration, review the helper’s operating-system
privileges and the permissions each script inherits from its creator in the
[Workers sandbox threat register](../security/threat-model.md#workers-sandbox).

### Enabling Workers

Workers need no switch: every instance serves the Workers API at
`<base_url>/worker/api/` on its usual listener, with the same authentication
and request limits as the rest of the platform. Nothing runs until a worker
is saved with `enabled: true`. The helper processes that run workers start
when the first worker is enabled and stop when the last one is disabled or
deleted. A test run while no worker is enabled starts a helper for that run.
An instance with no enabled worker pays a map lookup per hooked operation
and starts no process.

The two probes, `GET /worker/api/v1/system/liveness` and
`GET /worker/api/v1/system/readiness`, need no credentials. Readiness
answers 503 while the Workers store cannot answer or the helper pool reports repeated startup failures.

Workers keep their definitions, state, secrets, properties, chains and
history in the instance's database, in the `workers` schema migrations.
Worker and chain secret values are sealed with the master key, and
`artifactweave keys rotate` re-seals them with the other sealed columns
([rotating the master key](configuration-reference.md#rotating-the-master-key)).

### Settings

Every `workers.*` key is optional, and the defaults are JFrog's documented
Workers defaults. Each key is also an `ARTIFACTWEAVE_WORKERS_*` environment
variable. The
[configuration reference](configuration-reference.md#application-configuration-keys)
gives each key's full rules.

| Key | Default | What it bounds |
|---|---|---|
| `workers.timeout` | `20s` | One execution, the calls it awaits included |
| `workers.call_timeout` | `5s` | One contiguous run of JavaScript between awaits |
| `workers.memory_limit` | `64MiB` | Heap one execution may grow by |
| `workers.cpu_limit` | `1s` | CPU time of one execution |
| `workers.max_call_depth` | `5` | Worker executions nested through `platformHttp` |
| `workers.payload_limit` | `100KiB` | JSON an execution takes in and gives back |
| `workers.source_limit` | `100000` | Characters of source a save accepts |
| `workers.hosts` | `min(4, GOMAXPROCS)` | Helper processes, each running one execution |
| `workers.queue_timeout` | `30s` | Wait for a free helper, or for the same worker's previous run |
| `workers.host_recycle_after` | `1000` | Executions after which a helper is replaced |
| `workers.http_allow_list` | empty | Hosts `clients.axios` may reach |
| `workers.history_enabled` | off | Whether executions are recorded |
| `workers.history_max_age` | `360h` | How long a recorded execution is kept |
| `workers.history_max_entries` | `100` | Records each worker keeps |
| `workers.history_max_entry_size` | `130KiB` | Combined input, result, console and error bytes per record |

```yaml
workers:
  hosts: 8
  history_enabled: true
  http_allow_list:
    - api.example.com
    - "*.hooks.example.com"
    - https://ticketing.internal:8443
```

Settings are read at start. A value out of range refuses start, naming the
key.

### Outbound allow-list

`clients.axios` reaches only the hosts on `workers.http_allow_list`. The
list is empty by default, so outbound calls are refused until an operator
adds hosts. In the environment, separate entries with commas:
`ARTIFACTWEAVE_WORKERS_HTTP_ALLOW_LIST=api.example.com,*.hooks.example.com`.

| Entry | Allows |
|---|---|
| `api.example.com` | That host on any port |
| `api.example.com:8443` | That host on that port |
| `*.example.com` | Every subdomain of `example.com`, but not `example.com` itself |
| `https://ticketing.internal:8443` | Exactly that origin. Only this form may resolve to a private (RFC 1918) address |

Loopback, link-local and cloud-metadata addresses, and this instance's own
`base_url`, are refused even when listed. Each DNS answer is checked when the
request is sent, so a listed name that later resolves to loopback is refused
too. A worker calls this instance through `clients.platformHttp`, never
through `axios`. A refusal rejects in the script with `host is not allowed`
and sends nothing. JFrog's self-managed Workers allow any host except local
ones, so the allow-list is stricter than 7.x
([DV-006](../implementation/deviations.md)).

### The helper pool

Workers never run inside the server process. The server starts
`workers.hosts` helpers, each the same `artifactweave` binary started as a
hidden `worker-host` command. A helper runs one execution at a time in a
fresh JavaScript runtime, has an empty environment and no network, and talks
to the server over a pipe. An execution waits first in, first out for a free
helper, for up to `workers.queue_timeout`.

The pool applies the operating system's helper policy before it sends any execution
data. The helper can use its standard pipes, its private working directory, its
executable and the operating-system resources needed to load and run it. The server
handles the script's context calls, including the HTTP clients and secret lookups.

On Linux, Workers use Landlock for file access and a seccomp allowlist for system
calls. The kernel must support Landlock ABI 1 or later and enable Landlock at boot.
Landlock first shipped with Linux 5.13. A backport must provide the same ABI and
helper startup operations. Containerized deployments use the host kernel. The container's own policy must
permit Landlock and seccomp setup. The pool requires neither root nor a separate
launcher in the container image. The minimum policy also filters file truncation,
which the first Landlock ABI cannot restrict independently. The Linux ABI 1 test
uses that set of rights on the running kernel. [Linux Landlock documentation](https://docs.kernel.org/userspace-api/landlock.html)

Use the executable included in the registry image. The source and release images
copy it into the container's own filesystem. On Docker Desktop for Mac, a development
test with an individually bind-mounted executable on the `fakeowner` filesystem
failed its Landlock execute check. The same executable copied into the nonroot
container passed. A startup error mentioning the executable mount identifies this
case. The normal configuration-file and data-volume mounts are separate from the
executable. [Container installation](install.md)

On macOS, the pool starts the helper through Apple's bundled `/usr/bin/sandbox-exec`
with a deny-by-default profile. On Windows, the service account creates a disposable
AppContainer profile for each active pool. The helper receives a low-privilege
AppContainer token with no network capabilities, a read-only staged copy of its
executable, the pool's working directory and the profile's private scratch storage.
The service account needs permission to create and delete its own AppContainer
profile, and the temporary volume must support persistent Windows ACLs. The pool
reaps its helpers before deleting the profile during orderly shutdown.
[Microsoft AppContainer documentation](https://learn.microsoft.com/en-us/windows/win32/secauthz/implementing-an-appcontainer)

From the matching source checkout, run the boundary proof under the registry's
service account and the deployment's container or host policy. Set `GOWORK=off`
in the test environment and run the following command.

```sh
go test -race -count=1 -v -run '^(TestUnitHelperProcessConfinement|TestUnitHelperConfinesBeforeStart|TestUnitPoolEmptiesEnvironment)$' ./internal/workers/adapters/sandbox/
```

The test helper reads and writes its scratch fixture. Opening a separate file for
reading or writing and connecting directly to a test-owned listener must each give
a permission error. That helper then executes a script whose context call retrieves
the server fixture through its standard pipes. A policy
setup failure must prevent the helper from receiving a script. On Linux,
`TestUnitHelperRejectsUnavailableLandlock` also exercises the ordinary startup
path with the kernel feature unavailable. On Windows, `TestUnitWindowsWorkerToken`
checks the running helper's token and `TestUnitWindowsWorkerProfileCleanup` checks
profile removal. A failed launch appears in the server's
`worker-host helper failed to start` log entry with its cause. The failure affects Workers execution and the Workers readiness probe. The registry
continues serving its other operations.

The server log shows what happens to a helper. Each line is at WARN unless
marked otherwise:

| Log line | What happened | What the execution sees |
|---|---|---|
| `worker-host helper ended during an execution` (`pid`, `exit_code`) | The helper exited or was killed mid-run: exit code 4 is the hard memory ceiling, anything else a crash or an outside kill | `WORKER_MEMORY_LIMIT` for exit code 4, otherwise `WORKER_KILLED`. A new helper starts at once |
| `worker-host helper sent no result after a breach; killing it` | A limit interrupted the script, which did not stop within 100 ms (for example inside one large native call) | The limit's code. The helper is replaced |
| `worker-host helper sent no result by the deadline; killing it` | The script ran past `workers.timeout` | `WORKER_EXECUTION_TIMEOUT`. The helper is replaced |
| `idle worker-host helper exited` | A helper between executions exited | Nothing fails. It is replaced |
| `worker-host helper failed to start` | A start failed, or sent no `ready` within 10 s | Queued executions keep waiting |
| `worker-host helpers failed to start; queued executions fail with WORKER_KILLED` (ERROR) | Three starts in a row failed | Queued executions fail with `WORKER_KILLED`. The next execution tries a start again |

Recycling after `workers.host_recycle_after` executions happens once the
helper is idle, so no execution fails because of it, and nothing is logged.
A helper's standard error is copied to the server log at DEBUG, up to 64 KiB.
When the server stops, new executions fail with `WORKER_KILLED`, running ones
get until the shutdown deadline, and then every helper is killed, so none
outlives the server. A killed helper costs its one execution, never the
server: the server's heap is unaffected and the next execution runs on a new
helper.

### Limits and error codes

One execution can have eight server-side context calls in progress across all its
context services. If all eight are busy, an additional call immediately receives
`too many requests in flight`. A script can catch that error and continue. A slot
becomes available as soon as an admitted call returns, including after failure or
cancellation. An `axios.*AndForget` call uses a slot until scheduling completes.

A failed execution carries one of these codes, in its execution-history
record, in a test result and in the 400 that execute and rerun answer:

| Code | Cause |
|---|---|
| `WORKER_SCRIPT_ERROR` | The script threw, returned an invalid `status`, or passed 1,000 JavaScript stack frames. The message is the script's |
| `WORKER_EXECUTION_TIMEOUT` | Past `workers.timeout`, or one run of JavaScript past `workers.call_timeout` |
| `WORKER_CPU_LIMIT` | Past `workers.cpu_limit` of CPU |
| `WORKER_MEMORY_LIMIT` | Heap grew past `workers.memory_limit`. At twice the limit the helper exits at once |
| `WORKER_FLOATING_PROMISE` | The script returned while a promise it started was still pending |
| `WORKER_PAYLOAD_TOO_LARGE` | The input or the result was over `workers.payload_limit` |
| `WORKER_QUEUE_TIMEOUT` | No helper became free, or the same worker's previous run did not end, within `workers.queue_timeout` |
| `WORKER_KILLED` | The helper ended unexpectedly, helpers could not start, or the server was stopping |

What a failure does to the operation depends on the trigger. A failed
before-action never refuses its operation: the operation goes ahead and the
failure is logged at WARN (`before-action worker failed; the operation
proceeds`). A failed after-action or scheduled run is recorded and counted.
Only `WORKER_QUEUE_TIMEOUT`, `WORKER_KILLED` while the server stops and a
store failure are retried from the work queue. Execute and rerun answer 400
with `<CODE>: <message>`.

### Back-off and unblocking

Ten failures of one worker within ten minutes block it for 2 s. Each further
block doubles, up to 1,024 s (about 17 minutes), and a day after the last
block the count starts again from 2 s. The server logs `worker blocked after
repeated failures` at WARN with `backoff_level` and `blocked_until`. While a
worker is blocked:

- its before-actions let their operations go ahead, its after-actions and
  scheduled occurrences are skipped, and none of them is recorded or counted;
- `POST /worker/api/v1/execute/{key}` answers 400
  `worker <key> is blocked until <time>`;
- test runs still run, and never count towards a block.

No operation lifts a block early. To recover a failing worker, test the fix
with `jf worker test-run` (or `POST /worker/api/v1/test/{key}`), save it, and
let the block run out: the fixed code runs from the next trigger after
`blocked_until`. Disabling a worker stops it without waiting. A worker that
must run again at once can be deleted and saved again, which starts it with
no failures, but deleting also removes its state, secrets and history.

### Execution history and retention

The history is off by default, as in 7.x. With `workers.history_enabled: true`
an instance records:

- every failed execution;
- every execution of a worker saved with `debug: true`;
- test runs sent with `?debug=true` for a saved worker;
- reruns sent with `?forceRecord=true`.

`GET /worker/api/v1/execution_history` returns each record's `traceId`,
`workerKey`, `workerType` (the action), `workerProjectKey`,
`executedVersion`, `triggeredBy`, `testRun`, `startTimeMillis`,
`endTimeMillis` and `executionStatus` (`STATUS_SUCCESS` or `STATUS_FAIL`), and
for a failure `errorCode` and the redacted `errorMessage`. The listing reads only
metadata and the failure diagnostic. An authorized rerun passes the exact retained
input bytes, including any sensitive event data, to the worker's current code.
If truncation dropped the input, rerun returns 400.

With a storage keyring, SQL seals each new retained input for its execution ID.
Without a keyring, the input is stored in plaintext and relies on operator-managed
protection for the database and its backups. Older rows age out under normal
retention. Stored results and error messages, returned test console lines
and DEBUG console lines replace saved, staged and Chain secret values and the
execution's issued platform token with `***`. If a value changes during a run, the
value the worker received stays protected. An unreadable secret source causes the
engine to omit those output fields.

`workers.history_max_entry_size` limits the combined bytes of the input, encoded
result, encoded console lines and error message before sealing. The storage envelope
and execution metadata are outside that limit. A record over budget is marked truncated. The
engine drops the newest console lines first, shortens the result to a valid JSON
string, then drops the whole input. If the error alone exceeds the limit, the
engine keeps the prefix that fits on a UTF-8 boundary. Console
output is also capped at 100 KiB per execution, with a final
`log truncated` entry.

Every minute the server deletes records older than
`workers.history_max_age`, and keeps only each worker's
`workers.history_max_entries` newest. Deleting a worker deletes its records.
Turning the history off stops recording. It does not delete what is stored,
but the history and rerun operations answer `[]` and 404 while it is off.
Console lines of a `debug` worker are also written to the server log at
DEBUG, whether or not the history is on.

### Project workers

A project administrator may manage the workers of their project. They name
the project with `projectKey` (in the body when saving, as a query
otherwise), and may use only the actions whose `supportProjects` is true in
`GET /worker/api/v2/actions?projectKey=<project>`: every Artifactory action,
`GENERIC_EVENT` and `SCHEDULED_EVENT`, but not the three token actions. A list with `projectKey` returns only
that project's workers. A worker of another project answers 404, so a
project administrator cannot find out about other projects' workers. A
platform administrator may save a worker in any project, and without
`projectKey` saves a platform-level worker.

A project worker of a repository action runs only for its project's
repositories and the local and remote repositories shared with it, and of
those only for the ones its `artifactFilterCriteria` select: `anyLocal`,
`anyRemote` and `anyFederated` mean any of the project's. It never runs for
a platform repository or another project's unshared one. A save whose
`repoKeys` names such a repository answers 400. Build-info and token
actions are not limited this way.

A project's chains hold only that project's workers and workers with no
project (see [Chains](#chains)). A shared worker
(`shared: true`) of a project may be executed by any signed-in user, as a
platform-level shared worker may.

### `jf worker` and Terraform

The JFrog CLI's worker commands work against artifactweave with jf 2.131.0.
Configure the server with its platform URL, without `/artifactory`:

```sh
jf c add aw --url https://artifacts.example.com --access-token "$TOKEN" --interactive=false
jf worker init BEFORE_DOWNLOAD my-gate      # reads v2/actions and scaffold/tsconfig
jf worker deploy                            # create (v2 POST) or update (v2 PUT)
jf worker list
jf worker test-run                          # v2 test, before or after the first deploy
jf worker execute my-http-worker '{"a":1}'  # GENERIC_EVENT only
jf worker execution-history my-gate --with-test-runs
jf worker add-secret token                  # then deploy again
jf worker edit-schedule --cron "0 2 * * *"  # SCHEDULED_EVENT
jf worker list-event
jf worker undeploy
```

`jf worker deploy` reads `GET /worker/api/v1/options` and refuses a source
over `edition.maxCodeChars`, which is `workers.source_limit`.
`jf worker undeploy` sends no `projectKey`, so a project administrator deletes
with `DELETE /worker/api/v1/workers/{key}?projectKey=<project>` instead.
jf has no rerun command. Use `POST /worker/api/v1/rerun/{key}` with the
history entry's `traceId` as `historyEntryId`.

To manage workers as code, use the `jfrog/platform` Terraform provider's
`platform_workers_service` resource (version 2.2.11 is the pinned and
tested one). The [workers reference](../../deploy/artifactweave/terraform/workers/README.md)
saves a repository-filtered `BEFORE_DOWNLOAD` worker with secrets, a
`SCHEDULED_EVENT` worker and an `AFTER_BUILD_INFO_SAVE` worker, and plans
clean after apply. Secrets are write-only: a read never returns a value, so
the provider does not read them back and the plan stays empty.

### Troubleshooting

| Symptom | Check |
|---|---|
| A worker never runs | `enabled` is true; its `filterCriteria` select the repository and path (include patterns are Ant patterns: `*.jar` matches only the root); it is not blocked (WARN `worker blocked after repeated failures`); for a before-action, a save on another instance reaches this one within 10 s |
| An enabled `BEFORE_REPO_CREATE` worker never runs, and start logs `worker not run: its action requires a repository filter` | Save it again with a repository filter |
| A worker's `axios` call rejects with `host is not allowed` | Add the host to `workers.http_allow_list`. Loopback, link-local, metadata addresses and this instance stay refused: call this instance with `platformHttp` |
| `platformHttp` rejects with 403 | The call runs with the permissions of the worker's creator, which may have changed since the save |
| `platformHttp` rejects with `the platform token is unavailable` | The worker's creator was deleted, disabled or API-restricted: create a replacement worker under the administrator who will maintain its code |
| Executions fail with `WORKER_QUEUE_TIMEOUT` | Too few helpers for the load (`workers.hosts`), or one worker triggered faster than it runs: runs of one worker never overlap |
| Executions fail with `WORKER_KILLED` | The WARN or ERROR lines of the helper pool, above |
| A worker nested through `platformHttp` does not run, with WARN `worker call depth reached; worker not run` | The chain is deeper than `workers.max_call_depth`, or the worker is already on it |
| The history is empty | `workers.history_enabled` is off, or the runs succeeded without `debug` |
| A download or upload carries `X-JFrog-Worker-Warning` | A before-action returned `WARN`. The header holds its message |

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
