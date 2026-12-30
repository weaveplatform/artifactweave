# Operate the cold storage tier

ArtifactWeave keeps archive metadata in its primary SQL database and archived
bytes in a separate blob store attached to the same instance. A policy can
archive files or complete package versions. Archived item search reads
metadata, and legacy restore copies archived content back into a writable hot
repository.

## Configure and check the tier

Configure `cold_blob` alongside `blob`. This example uses separate filesystem
namespaces. With both roots omitted, the defaults are `<data_dir>/blobs` and
`<data_dir>/cold-blobs`.

```yaml
blob:
  backend: fs
cold_blob:
  backend: fs
```

For S3, use separate buckets or disjoint prefixes with credentials that allow
read, write and delete against the cold location. Use the same separation for
every mirror member, including read-only members. Start the server with the
intended configuration. The configuration reference covers S3-compatible
endpoints, GCS, Azure, mirrors and overlapping namespace checks.
[Storage configuration](configuration-reference.md#application-configuration-keys).

Use a platform administrator token for the examples. Point `AW_URL` to the
server base URL without a trailing slash, and set `AW_TOKEN` in the shell.

```sh
api="$AW_URL/artifactory/api"
curl -fsS -H "Authorization: Bearer $AW_TOKEN" "$api/retention/namespace"
```

A 200 response contains the stable `jfrogColdStorageNamespaceId`. This
confirms the instance namespace. To verify cold storage I/O, use an isolated
repository with known bytes and perform a real archive and restore. Preserve
the primary database and both blob stores in disaster recovery planning.
[Backup and restore](backup-restore.md#cold-tier).

If `cold_blob.backend` is absent, the namespace still returns HTTP 200.
Administrators can configure policies, run a legacy preview or a Smart dry
run, and query archived metadata. For an enabled policy a real legacy trigger
still returns HTTP 202, and a real Smart trigger returns HTTP 200 with its
`triggerId`. The run immediately records a failed execution with zero work
and the internal reason `cold_storage_unavailable`. A valid legacy restore that needs
the unconfigured store returns HTTP 503 with `Retry-After` and queues no work.
Previously archived metadata can still be found on an instance with the cold
backend unavailable, subject to the same visibility and expiry rules.

## Preview before a run

Use either the legacy policy endpoints under `/api/retention/archive/policies`
or the Smart endpoints under `/api/archive/v2/packages/policies`. Keys are
independent across families. Begin with a single dedicated repository and a
small selection. Archive policies select local and federated repositories.
A federated repository archive changes the executing member, and peer
copies remain where they are. Use a platform administrator for legacy policies. In the
Smart family, platform administrators can operate globally or for a project.
Project administrators manage policies and runs in the projects they
currently administer.

The following unsaved legacy preview estimates file count and size. Replace
`archive-source` with the intended local repository and use a narrow folder
or property filter when the repository is shared.

```sh
curl -fsS -H "Authorization: Bearer $AW_TOKEN" -H 'Content-Type: application/json' \
  --data-binary '{"searchCriteriaForm":{"includedRepositories":{"values":["archive-source"]}}}' \
  "$api/retention/archive/policies/preview"
```

For a saved legacy policy, POST to `/api/retention/archive/policies/{policyKey}/preview`.
The form's relative age cutoffs and the equivalent AQL `$before` predicates
are exclusive. Preview can evaluate valid Ant patterns directly.
`convertToAql` takes the form itself as plain text JSON and returns the query
as a JSON string. It returns HTTP 400 for a form that cannot be represented
exactly in the supported AQL. Use the form for preview and policy creation in
that case.

For a saved and enabled Smart policy, submit a dry run. Use the returned
`triggerId` as the summary query parameter and as `runId` when downloading
the completed CSV. Poll `policySummary.status` for terminal state before requesting the CSV.
The summary and CSV count package versions. A version with two files has one CSV row. Recheck whether eligible versions match the intended
criteria before removing `dryRun=true`.

```sh
smart="$api/archive/v2/packages/policies"
run=$(curl -fsS -X PUT -H "Authorization: Bearer $AW_TOKEN" "$smart/$POLICY/run?dryRun=true")
trigger_id=$(printf '%s\n' "$run" | jq -er .triggerId)
curl -fsS -H "Authorization: Bearer $AW_TOKEN" "$smart/runs/summaryReports?triggerId=$trigger_id"
curl -fsS -H "Authorization: Bearer $AW_TOKEN" \
  "$smart/runs/downloadReport?policyKey=$POLICY&runId=$trigger_id" -o archive-report.csv
```

A legacy trigger returns a plain-text acknowledgement. Poll
`GET /api/retention/archive/executions` for state, policy, file count and byte
progress. Narrow the history with epoch-millisecond `from` and `to`, and use
`searchStr` for policy keys. Wait for terminal status before treating selected
data as archived. For infrastructure management, the pinned Terraform
scenario shows policy apply, refresh, clean plan and destroy.
[Terraform archive policy](../../deploy/artifactweave/terraform/archive-policy/README.md).

## Find and restore archived files

Query only the archived item index. Filter and sort by the original
repository and path. The result's `repo` contains `namespace/repository`.
The returned `path` is the parent path and `name` is the file name. A root
path is `.` and can be dropped when composing a restore path. Use
`.offset()` and `.limit()` for windows and check the result range for a
limit notification. A query is limited to 6,000 characters. The search shares
the configured AQL result limits and timeout.
[Search configuration](configuration-reference.md#application-configuration-keys).

```sh
curl -fsS -H "Authorization: Bearer $AW_TOKEN" -H 'Content-Type: text/plain' \
  --data-binary 'items.find({"repo":"archive-source","path":"demo","name":"a.bin"}).include("repo","path","name")' \
  "$api/retention/search" > archived-items.json
jq -e '(.results | length) == 1' archived-items.json >/dev/null
jq --arg dest restore-local '
  {restoreType:"ARTIFACT_RESTORE", centralDestinationPath:$dest, addNamespace:false,
   itemsToRestore:[.results[] | [.repo, (if .path == "." then empty else .path end), .name] | join("/")]}
' archived-items.json > restore-request.json
curl -fsS -H "Authorization: Bearer $AW_TOKEN" -H 'Content-Type: application/json' \
  --data-binary @restore-request.json "$api/retention/restore"
```

Create the writable local destination repository before submitting. With
`addNamespace:false`, pass the namespace-prefixed path from search. The
default `addNamespace:true` takes `repository/path/file` and supplies the
current instance namespace. Use `ARTIFACT_RESTORE` for explicit files and
`PACKAGE_RESTORE` to expand archived file paths to their package versions.
Supply file paths in both modes. Folder paths are rejected. The limit is
30,000 files after expansion.

Choose one destination mode.

- `centralDestinationPath` sets the destination repository for all requested
  items while preserving their file paths.
- `restoreToOriginal:true` uses each original repository and path.
  `fallbackDestinationPath` can supply a writable repository and optional
  prefix if the original repository is missing or a destination path is
  occupied. All files of a restored package version use one destination.

Record the returned `restore_operation_id` and find it in
`GET /api/retention/restore/executions`. Check state, selected and completed
counts, and destination. When files failed, the optional `failures` list
(an artifactweave addition; JFrog reports only the counts) names each failed
artifact or package version by its archived `<repository>/<path>` items and
gives a `reason`: a refusing `BEFORE_CREATE` worker's own message, at most
256 bytes, or one of the codes `worker_refused`, `access_denied`,
`destination_changed`, `blob_unavailable`, `cold_storage_unavailable` and
`restore_failed`. The codes never carry error text. After completion, download the destination files
and compare their checksums with the originals. Restore leaves the cold
copy and archive metadata available until expiry. The legacy restore route
also restores files archived by a Smart policy.
[P16 API inventory](../implementation/p16-qualification.md#api-inventory).

### Smart package search and restore

Find Smart archived versions with `POST $api/retention/searchPackages`.
`packageType` is required. `repositories`, `name` (with `*` and `?`),
`version`, `archiveTimeFrom` and `archiveTimeTo` narrow the search. Each
result's `manifestName` identifies one archived version. Versions archived
before this release have no manifest name and are not listed.

```sh
curl -fsS -H "Authorization: Bearer $AW_TOKEN" -H 'Content-Type: application/json' \
  --data '{"packageType":"maven","name":"org.example:*"}' "$api/retention/searchPackages"
curl -fsS -H "Authorization: Bearer $AW_TOKEN" -H 'Content-Type: application/json' \
  --data '{"manifestPaths":["widget-1.0-1765960000000.json"],"newDestinationPath":"restored"}' \
  "$api/archive/v2/restore/packages"
```

`POST $api/archive/v2/restore/packages` restores whole versions. Pass the
names in `manifestPaths`, and either `newDestinationPath` or
`restoreToOriginal:true` with a `fallbackDestinationPath`. Each path starts
with an existing repository key. An unknown, expired or out-of-scope name, a
repeated name or a destination that already holds the version returns 400
and restores nothing. A selection of more than 10,000 files is answered 200,
and its run fails at once. Read the run with
`GET $api/archive/v2/packages/policies/runs/summaryReports?triggerId=<runSummaryId>`.
Without `projectKey` both routes need a platform administrator and cover
global archives. With `projectKey` a project administrator covers that
project's archives and restores only into its repositories.

## Evidence of archived files

Evidence about a file is archived and restored with it. When a run archives
a file or a package version, every evidence file about those files leaves
the hot repository in the same transaction: the documents, their
attachments, and evidence about content the file held before it was
overwritten. A read of that evidence by subject, by search or by id then
finds nothing until the file is restored. Reading the evidence of an
archived file is not offered; restore the file first.

- **Counts.** A run's file count and size, the preview and the history
  cover the selected files only. Evidence is in none of them, so the cold
  store holds more bytes than a run reports.
- **Search and restore.** No archive search, package search or restore
  selection names an evidence file, and a restore request for a path below
  `.evidence/` answers as for a path that was never archived. A restore of
  the file brings its evidence back beside it. Restored to the original
  place, the evidence has the ids it had. Restored to another repository or
  path, it is evidence about the file there and has new ids. Verdicts,
  revocations and attachments return unchanged. Evidence does not count
  towards a restore's file limit. An evidence file already at the
  destination with the same content is kept, and one with other content
  fails that unit.
- **Trash can.** A policy that keeps the trash can leaves the evidence
  there with the file, and a trash restore of the file returns both.
- **Expiry.** Evidence has its file's expiry time and is purged in the same
  sweep. The purge counts each evidence record as it counts a file's.
- **Federation.** As for the file, only the member that runs the policy
  archives the evidence. The other members keep their hot copies.

Files archived before evidence was archived with them restore as before,
without evidence.

## Expiry, recovery and evidence

Set legacy `expirationTimeInMonths` deliberately. Omitting it retains the
cold copy indefinitely. At the expiry instant an archive ceases to be
searchable or eligible to restore. The scheduled purge removes expired
archive references and deletes a cold blob only after its final reference
goes away. The purge follows the configured garbage collection cadence
in `gcConfig`. [Garbage collection schedule](configuration-reference.md#configuration-as-code). A warm copy previously restored survives expiry. The defaults
send the hot copy through the trash can when archiving. Setting
`skipTrashcan:true` releases that hot reference immediately, subject to
other references and hot garbage collection.

Capture the policy or preview, operation or trigger ID, execution state,
counts, and a bounded AQL result before retrying. For Smart, save the CSV
rows and reasons as well. Stop requests are cooperative, and already
archived content stays archived. If a transfer fails, check the backend
endpoint, credentials and storage availability. Recover the store, review
terminal progress, then start a new archive run for remaining eligible
content. Verified cold writes and SQL publication precede the removal of
hot content. If the same package version already has an archive record
under that namespace and repository, the mover keeps that copy, skips the
new move and logs the skip. For restore failures, inspect the reported progress, each
entry's `failures` reason and occupied destination paths before submitting a new
request for the failed items.

For an ambiguous HTTP result, reuse the same quoted `Idempotency-Key`
with the same credential and request on the legacy trigger, Smart trigger,
or legacy restore endpoint. The default replay window is 24 hours and the
server checks current authority. Use a fresh key for a new run or request.

Use the instance logs for purge failures and the durable purge execution
record for status. The legacy history routes report archive and restore
runs separately. To verify expiry, inspect a bounded archived-item query
before and after the cutoff and check whether the corresponding cold object
still serves another archive reference. Avoid deleting objects directly
from the archive bucket. Take the database and cold store into account
when investigating missing metadata or bytes.
[Lifecycle acceptance](../implementation/p16-qualification.md#exit-evidence).
