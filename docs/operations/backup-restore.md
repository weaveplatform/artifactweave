# Backup and restore

## Status and scope

This is the P18 recovery guide. The [restore drill](../testing/ci.md#restore-drill)
covers SQLite and PostgreSQL with filesystem hot and cold stores. The
[recovery-point rules](../research/recovery-point-rules.md) define the supported
procedure. [P36](../implementation/plan.md#p36-migration-backup-and-recovery)
owns the backup command and the completeness check.

## What a backup holds

Keep the database and the bytes it references together with the configuration and
the recorded key versions.

| Store or path | What to keep |
| --- | --- |
| SQLite database, normally `<data_dir>/artifactweave.db` | The resolved database file and any matching `-wal` and `-shm` sidecars remaining after the last connection closes. Keep their basenames together. |
| PostgreSQL database | A complete dump of the application database. |
| Hot filesystem root, normally `<data_dir>/blobs` | All content under the resolved root, including files and encrypted Terraform state. |
| Named hot stores and mirror members | Each configured filesystem root or bucket prefix. Keep member names, layouts and the placement records from the same database. The default parent for named filesystem stores is `<data_dir>/blob-stores`. |
| Cold filesystem root, normally `<data_dir>/cold-blobs` | All archived bytes when configured. Include named stores and mirror members. The default parent for named filesystem stores is `<data_dir>/cold-blob-stores`. |
| `<data_dir>/multipart` | Local upload parts if you need to resume active multipart sessions. Keep the associated backend staging and database records. |
| `distribution.import_dir`, default `<data_dir>/import` | ZIPs needed by admitted imports and any operator inputs you need to retain. |
| `<data_dir>/export/release_bundles` | Completed ZIPs if you need to restore previously exported bundles and their recorded status. |
| `<data_dir>/initial-admin-password` | Keep separately as a secret only if you still use this generated credential. Principal records are in the database. |
| Configuration and deployment overrides | The configuration file, service flags and environment overrides. Protect credentials and retain the secret references or protected contents of files such as GCS credentials or a CloudFront signing key. |
| Master key | Escrow the active key and any previous key still in use. Keep the version identifiers with the backup and the key material in your secret manager. |

[Stores and directories](../research/recovery-point-rules.md#stores-and-directories).

## Before you start

Record the deployed release with `artifactweave version`. Identify the
configuration, all filesystem roots, service overrides, and the active master
key version. During rotation record the previous version as well. The master
key is stored in neither the database nor the blob stores. Keep it in the
secret manager that supplies `ARTIFACTWEAVE_MASTER_KEY`, away from the backup.

The examples use Bash and a systemd service. Use your deployment's stop and
start operations when you use another supervisor. Set the following shell
variables and array before running the commands. Use absolute paths and
restrict access to the backup, the deployment inputs and any verification
files.

| Bash input | Set to |
| --- | --- |
| `backup` | A new protected directory outside the directories you will copy. Transfer it securely to the restore host. |
| `binary`, `config_file`, `unit` | The installed executable, its YAML configuration and its actual service unit name. |
| `key_versions` | The escrowed key version identifiers. Keep their secret material out of shell output and the backup inventory. |
| `roots` | A Bash array of the complete, nonoverlapping filesystem roots and the ancillary directories you chose to preserve. Resolve symlinks to their actual targets. |
| `sqlite_file` | The resolved SQLite filename, including any override. |
| `database` | The PostgreSQL database name. Set libpq connection options for the current source or restore host, and use a protected credential. |
| `release_binary`, `escrow_env`, `service_env` | The verified release binary, the protected input file provisioned with the recorded environment and secrets, and the environment file read by the restored service. |

Define these functions in the shells you will use for backup and restore. If a
command fails, resolve the failure before continuing.

```bash
set -euo pipefail
umask 077
record() {
    mkdir -m 700 -- "$backup"
    "$binary" version > "$backup/release"
    cp -p -- "$config_file" "$backup/artifactweave.yaml"
    printf '%s\n' "$key_versions" > "$backup/key-versions"
}
copy_roots() {
    test "${#roots[@]}" -gt 0
    mkdir -- "$backup/roots"
    printf '%s\0' "${roots[@]}" > "$backup/root-paths"
    for i in "${!roots[@]}"; do
        test -d "${roots[i]}"
        mkdir -- "$backup/roots/$i"
        rsync -a -- "${roots[i]}/" "$backup/roots/$i/"
    done
}
restore_roots() {
    local i=0 root
    while IFS= read -r -d '' root; do
        mkdir -p -- "$root"
        rsync -a -- "$backup/roots/$i/" "$root/"
        i=$((i + 1))
    done < "$backup/root-paths"
}
```

The drill exercises a stopped process, the copy order and fresh process startup.
The systemd commands, deployment-specific overrides and copying ancillary
directories are not drilled (P36).
[Prescribed procedure](../research/recovery-point-rules.md#prescribed-procedure).

## Back up a stopped instance

1. Run `record`. Retain the deployment settings and any referenced credentials
   through their protected inventory.
2. Run `systemctl stop "$unit"` and wait for every Artifactweave process using
   these stores to stop. For SQLite, wait for the last connection to close.
   Copying a running SQLite instance's files can mix different database states.
3. Copy the SQLite database and any remaining sidecars.

   ```bash
   mkdir -- "$backup/sqlite"
   cp -p -- "$sqlite_file" "$backup/sqlite/db"
   for suffix in -wal -shm; do
       if test -e "$sqlite_file$suffix"; then
           cp -p -- "$sqlite_file$suffix" "$backup/sqlite/db$suffix"
       fi
   done
   ```

4. With Artifactweave still stopped, run `copy_roots` to copy both tiers.
5. Once the copies finish, resume the original service with `systemctl start "$unit"`
   if it will remain the active instance.

Proven by: A stopped instance restores into a fresh instance

## Back up PostgreSQL with Artifactweave stopped

1. Run `record` and retain the same deployment inputs as for SQLite.
2. Run `systemctl stop "$unit"` and wait for every Artifactweave process using
   these stores to stop. Keep PostgreSQL running.
3. Dump the application database. Wait for the command to succeed.

   ```bash
   pg_dump --format=custom --file="$backup/metadata.dump" "$database"
   ```

4. Keep Artifactweave stopped and run `copy_roots` for both tiers.
5. Once the copies finish, resume the original service with `systemctl start "$unit"`
   if it will remain the active instance.

Proven by: A stopped instance restores into a fresh instance

## The garbage-collection window

The default [`gc.grace_period`](configuration-reference.md#application-configuration-keys)
is one hour. An indexed hot blob whose last reference drops can be collected
once its creation time is at least that old. Unindexed hot bytes age from
the collector's first observation. A cold sweep can delete the last copy of
expired archived content. These rules offer no guaranteed time for a live
database-and-blob backup. Keep Artifactweave stopped through the database
snapshot and both blob copies.

The control `An unreferenced young hot blob survives manual collection` keeps
the original bytes in a deliberately mixed recovery point. The control
`An old hot blob can be collected immediately after overwrite` removes those
bytes. Its restored file's storage information answers 200, but an
unconditional download returns 500.
[Garbage-collection rules](../research/recovery-point-rules.md#garbage-collection-window).

## Restore into a fresh instance

1. Keep the new instance isolated and stopped. A restore is a replacement
   unless you prepare it as a clone: the original and a replacement must never
   run at the same time. To run the copy beside the original, follow
   [Restore as an independent clone](#restore-as-an-independent-clone) before
   step 5. Install the recorded release and verify it before continuing.

   ```bash
   install -m 0755 -- "$release_binary" "$binary"
   "$binary" version | cmp - "$backup/release"
   ```

2. Run `restore_roots` to restore both tiers and the retained ancillary
   directories. Match the named store paths, ownership and permissions.
3. Restore the database from this same recovery point. For SQLite, use a new
   filename with no existing sidecars.

   ```bash
   mkdir -p -- "$(dirname -- "$sqlite_file")"
   cp -p -- "$backup/sqlite/db" "$sqlite_file"
   for suffix in -wal -shm; do
       if test -e "$backup/sqlite/db$suffix"; then
           cp -p -- "$backup/sqlite/db$suffix" "$sqlite_file$suffix"
       fi
   done
   ```

   For PostgreSQL, point libpq to the restore host. Use an empty dedicated
   database owned by the restore role.

   ```bash
   createdb "$database"
   pg_restore --exit-on-error --no-owner --dbname="$database" "$backup/metadata.dump"
   ```

   Restore the whole database: starting the server on a copy without its projects
   table's rows clears the project of every assigned repository.

4. Restore the configuration and provision the recorded environment and
   referenced credentials. Supply the escrowed `ARTIFACTWEAVE_MASTER_KEY` and
   `ARTIFACTWEAVE_MASTER_KEY_PREVIOUS` if the recorded recovery point needs both.
   Verify the restored database destination and bind or mount paths before startup.

   ```bash
   cp -p -- "$backup/artifactweave.yaml" "$config_file"
   install -m 0600 -- "$escrow_env" "$service_env"
   ```

5. Run `systemctl start "$unit"` in isolation. A restored instance configured
   with a different master key exits before serving, as covered by
   `A fresh instance with another master key does not serve`.
6. Run the checks below. Compare security and external state before allowing
   normal clients, peers or outbound traffic.

Proven by: A stopped instance restores into a fresh instance

## Check the restored instance

Use the recorded pre-backup values for comparisons. Set `AW_URL` to the
isolated instance's base URL without a trailing slash and `AW_TOKEN` to an
administrator token. The paths below use the drill's repository and item
names. Replace them with your recorded values. Store expected files under a
protected `expected` directory. Put output in a separate protected directory.
Keep credentials and raw state out of the evidence transcript.

1. Download a known local file without a conditional header. The response
   must be 200. Compare the bytes and check that `X-Checksum-Sha256` agrees
   with the independently computed hash.

   ```bash
   curl -fsS -D download.headers -o download.bin -H "Authorization: Bearer $AW_TOKEN" \
     "$AW_URL/artifactory/drill-local/docs/a.bin"
   cmp -- download.bin "$expected/local.bin"
   sha256sum download.bin
   grep -i '^X-Checksum-Sha256:' download.headers
   ```

2. Use a live token issued before the backup and a still-unexpired token revoked
   before it. Set `live_token` and `revoked_token` from protected values. Expect
   200 followed by 401.

   ```bash
   for token in "$live_token" "$revoked_token"; do
       curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $token" \
         "$AW_URL/artifactory/api/storage/drill-local/docs/a.bin"
   done
   ```

3. Fetch a path from a controlled authenticated remote repository that did
   not cache that path before the backup. Expect 200, matching bytes and a
   successful upstream request under the expected identity.

   ```bash
   curl -fsS -o upstream.bin -H "Authorization: Bearer $AW_TOKEN" \
     "$AW_URL/artifactory/drill-remote/cold.bin"
   cmp -- upstream.bin "$expected/upstream.bin"
   ```

4. Run a known generic Worker that checks its stored secret and returns
   only a boolean. Keep the controlled input in a protected
   `worker-request.json`. Expect 200 and `data.matches` equal to `true`.

   ```bash
   curl -fsS -H "Authorization: Bearer $AW_TOKEN" -H 'Content-Type: application/json' \
     --data-binary @worker-request.json "$AW_URL/worker/api/v1/execute/drill-secret" |
     jq -e '.data.matches == true' >/dev/null
   ```

5. Download the known encrypted Terraform state. Set `state_version` to its
   recorded version ID. Expect 200 and the recorded content, including the
   serial and lineage.

   ```bash
   curl -fsS -o restored-state.json -H "Authorization: Bearer $AW_TOKEN" \
     "$AW_URL/artifactory/api/terraform/remote/v2/state-versions/$state_version/download"
   cmp -- restored-state.json "$expected/state.json"
   ```

6. Request a restore of an unexpired archived file into its empty original
   destination. Expect 202 and a `restore_operation_id`. Find it in the
   executions response and wait for successful completion. Download the
   destination file and compare its bytes and checksum as in step 1.

   ```bash
   api="$AW_URL/artifactory/api"
   curl -fsS -H "Authorization: Bearer $AW_TOKEN" -H 'Content-Type: application/json' \
     --data-binary '{"restoreType":"ARTIFACT_RESTORE","restoreToOriginal":true,"itemsToRestore":["drill-local/archive/c.bin"]}' \
     "$api/retention/restore"
   curl -fsS -H "Authorization: Bearer $AW_TOKEN" "$api/retention/restore/executions"
   curl -fsS -D cold.headers -o cold.bin -H "Authorization: Bearer $AW_TOKEN" \
     "$AW_URL/artifactory/drill-local/archive/c.bin"
   cmp -- cold.bin "$expected/cold.bin"
   sha256sum cold.bin
   grep -i '^X-Checksum-Sha256:' cold.headers
   ```

7. Compare the service ID and archive namespace ID. Both endpoints must
   return 200 with the recorded identities. On a
   [clone](#restore-as-an-independent-clone) both must differ from them and
   match the clone report instead.

   ```bash
   curl -fsS -H "Authorization: Bearer $AW_TOKEN" "$AW_URL/artifactory/api/system/service_id" |
     cmp - "$expected/service"
   curl -fsS -H "Authorization: Bearer $AW_TOKEN" "$AW_URL/artifactory/api/retention/namespace" |
     cmp - "$expected/namespace"
   ```

These checks come from `A stopped instance restores into a fresh instance`.
Investigate any unexpected 500 or failed archive unit. The response from
`GET /artifactory/api/storageinfo` reports recorded totals and mirror status.
It does not scan every blob to validate a backup.

## What comes back older

Use an independently retained audit trail to reapply post-backup revocations,
account and group deletions, membership changes, password changes, permission
and API restriction changes. Reconcile signing, verification and repository key
rotations with consumers and peers. A still-unexpired token revoked after the
snapshot can become usable again. An expired token stays expired. Verify that
an allowed credential works and a revoked one fails before reopening access.
This reconciliation is not drilled (P36).
[Security state that moves backwards](../research/recovery-point-rules.md#security-state-that-moves-backwards).

## Work that runs again

Pending jobs can run again, interrupted work becomes eligible when its saved
lease expires, and parked work stays parked until re-enqueued. Review overdue
schedules and external outcomes before enabling traffic. Compare the following
observable effects with your external receipts and audit trail. This
reconciliation is not drilled (P36, with cross-instance work in P37).

- SMTP can send another project or storage quota warning. An upstream service
  can see another Maven companion read or a duplicated download-count increment.
- A peer can see repeated blob fetches or status probes. Replayed stream
  delivery, pulls, pruning, membership changes, resync or Access broadcast can
  disagree with the peer's current state. Sharing old verification keys can
  restore trust for retired keys. Check pending distribution streams as well.
- Scheduled or retried replication can transfer, replace or delete content a
  peer already processed. A resumed federated cleanup can encounter different
  peer exclusions or recorded outcomes.
- An admitted bundle import whose ZIP is gone fails unless its receipt reads
  `COMPLETED` with the version placed, which a replay keeps; restore the ZIP
  of an import you need to resume. Previously observed
  distribution receipts and deletion outcomes can be newer than the restored
  tracker.
- An after-action or scheduled Worker can run again and repeat an existing
  outside action. An archive restore can repeat the outside action of its
  before-create Worker.

[Work queue replay](../research/recovery-point-rules.md#work-queue-replay).

## Restore as an independent clone

A clone is a restored copy that runs beside its original, for example as a
staging copy of production. `artifactweave instance clone` gives the copy an
identity of its own before it first starts, so it never reaches the
original's peers as the original. Without it, a restore is a replacement and
keeps the original's identity.

1. Restore the copy as in [Restore into a fresh instance](#restore-into-a-fresh-instance)
   steps 1 to 4, with its own data directory, database and blob stores. Never
   point a clone at the original's buckets or cold store: the two expire and
   collect each other's bytes whatever their archive namespaces. Keep the
   untouched backup until the clone is verified.
2. With the copy stopped and never started since the restore, run the
   command under the copy's configuration and master key. Give `--from` the
   original's instance id, the `service_id` recorded with the backup. Give
   `--base-url` the clone's own address. The command refuses to run without
   it when the copy stores a `urlBase` or `federatedRepoUrlBase`. A
   `base_url` read from the file or the environment never stands in for it.
   Run it once with `--dry-run` first: that run prints the same report and
   changes nothing.

   ```bash
   "$binary" instance clone --config "$config_file" --from "$original_service_id" \
     --base-url "$clone_url" --dry-run
   "$binary" instance clone --config "$config_file" --from "$original_service_id" \
     --base-url "$clone_url"
   ```

3. Start the clone. Its log has one INFO line,
   `instance <new id> was prepared as a clone of <old id> at <time>`. Check
   that `GET /artifactory/api/system/service_id` and
   `GET /artifactory/api/retention/namespace` answer the new values that the
   report printed.
4. Pair the clone with the peers it should have, as a new instance, and turn
   back on the replications and Workers it should run.

The command checks, before it changes anything, that the master key opens the
stored identity, that `--from` is the stored instance id, that no process
holds a lease or a leased work item on the database, and that `--base-url` is
given when needed. A failed check exits 1 with a message that starts
`instance clone:`. Every change then runs in one database transaction. A failure
part way leaves the copy as it was restored: fix the cause, do not start
the copy, and run the command again. A run on a copy that is already
prepared reports `this copy was already prepared as <new id> from <old id>
at <time>; nothing changed` and exits 0.

| State | On the clone |
| --- | --- |
| Instance id, peer key pair, archive namespace | New. Archived items move to the new namespace, so the clone restores the archive it copied. |
| Users, groups, permissions, projects and their tokens | Kept. Pre-backup tokens work on the clone, and their owners still list and revoke them. |
| Token signing key | Rotated. The inherited key verifies the kept tokens until they expire. |
| Tokens and token keys from peers | Discarded. |
| Peers, pairings, federation members, Access Federation, platform federations, topologies, distribution streams | Discarded. |
| Peer streams, cursors, applied positions, snapshots, full-sync runs and failed fetches | Discarded. The clone's streams start afresh. |
| Module events and their consumers' positions | Moved to the new identity. No local event is lost. |
| Repositories and their content | Kept. A federated repository keeps its type and only its own member. |
| Replications, and scheduled and after-action Workers | Kept, disabled. The report names each. |
| Queued peer, replication and distribution work | Dropped. |
| Open distributions | A source job that was not final ends `Failed` with `Instance was cloned` **[I]**. A received job not yet finished is discarded. Finished ones are kept as history. |
| Stored `urlBase` and `federatedRepoUrlBase` | Set to `--base-url`. |
| Files on disk | Not touched. |

The clone still shares with the original the master key, the release bundle
and repository signing keys, the credentials of users made before the backup,
and every external system its configuration names, such as cloud buckets,
LDAP and SMTP. Give it its own where that matters. The report prints the hot
and cold store locations the configuration names.

Proven by: TestAccFederatedCloneSQLite, A stopped instance's backup restores as an independent clone

## Federation members and clones

1. Preserve unique files and compare peer trust in both directions. Once a
   peer can respond, an idle restored sender checks the recorded position
   even without a new write. It retries after downtime. For the diverged
   peer, the legacy status endpoint
   `GET /artifactory/api/federation/status/repo/{repoKey}` shows `OUT_OF_SYNC`
   on both sides. The v2 endpoint
   `GET /artifactory/api/v2/federation/status/repo/{repoKey}` shows
   `ERROR_OUT_OF_SYNC`. The sender and receiver, respectively, log these
   WARN messages with the actual stream, peer and entry values.

   ```text
   stream %s has diverged from peer %s: the peer holds entry %d (%s) of stream id %s, which this instance never sent; run a full sync of the stream
   stream %s from peer %s has diverged: this instance applied entry %d (%s) of stream id %s, which the peer does not hold; run a full sync of the stream
   ```

2. **Use ordinary full sync on full members.** Running `forceFullSync` on the
   restored member can remove peer files still absent from that member. Omit
   `mirror` so all affected members can take part.
3. On one healthy full member, run the following for each affected repository.
   Set `healthy_url`, `healthy_token` and `repo_key` for that member. Expect
   200 and wait for the restored member's full sync to complete. Confirm the
   restored member now has the files it lost.

   ```bash
   curl -fsS -X POST -H "Authorization: Bearer $healthy_token" \
     "$healthy_url/artifactory/api/federation/fullSync/$repo_key"
   ```

4. Set `AW_URL` and `AW_TOKEN` for the restored member and run the same
   operation on it. Its peers adopt its renewed stream. A pull-only member
   can adopt it on its next pull even when the sender cannot reach it.

   ```bash
   curl -fsS -X POST -H "Authorization: Bearer $AW_TOKEN" \
     "$AW_URL/artifactory/api/federation/fullSync/$repo_key"
   ```

5. Check both status endpoints on both members. Healthy full members report
   `SYNC` in v1 and `HEALTHY` in v2. Deploy a new file on the restored
   member and download it from a peer to verify delivery.

Do not remove and re-add a diverged member in place of the full sync.
A full sync or full broadcast requested before a restart of the restored
member must be requested again.

If you run step 4 alone, the peers keep their files and adopt the new stream,
but the restored member still lacks what it lost. Step 3 recovers those files.
For a member in receiver mode, a healthy v2 row reports `READ_ONLY`. Review the
effect of its authoritative snapshot before starting a reset.

| Topology | Recovery | What is lost |
| --- | --- | --- |
| A restored sender with receiver-mode members | Recover every post-backup file from a receiver and deploy it again to the sender. Run ordinary `fullSync` from that sender and verify the files on the receivers. | Receiver files still absent from the sender when it supplies the snapshot. |
| A restored Access Federation source | Compare and recreate later users, groups and permissions on the source. Issue a replacement for each required post-backup token. Submit `full_broadcast` for each target and verify the recovered entities on each side. | Later source entities the restored source still lacks. A replacement token has a new value. |

For Access Federation, use the same WARN diagnostics and review Grid
`targets[].statusDescription` when an entity has a pending failed delivery.
Set `server_name` to the registered target, then send the request from the
restored source. A 202 indicates it is queued, and a 204 indicates the target
accepted the request. The request result alone does not verify recovery.

```bash
curl -fsS -X PUT -H "Authorization: Bearer $AW_TOKEN" \
  "$AW_URL/access/api/v1/system/federation/$server_name/full_broadcast"
```

`TestAccAccessFederationRestoreSQLite` and its PostgreSQL counterpart verify
group recovery. Recovery of users, permissions and replacement tokens is
not drilled (P37).

A detected divergence leaves data in place until an operator authorizes
recovery. A backup must come from a release that records the stream and entry
identifiers for position checks. Removal and re-addition after detection keeps
the divergence marker. Removal and re-addition before detection can make a
receiver or Access target take an automatic authoritative snapshot. Request
the reset again after the sender restarts, or if an earlier request predates
the backup. If authorization is lost between pages, changes on already
committed pages can remain. Compare the surviving data before requesting
another reset.

The following limits apply.

- After `federation.outbox_retention` expires, a healthy peer with a lost
  acknowledgement can need a full sync. A peer with no recorded acknowledgement,
  or a backup that predates pairing, can escape detection at a pruned position.
- A copy restored as a replacement keeps the original's identity, and a silent
  one stays undetected. If both copies send conflicting histories, peers can
  refuse the stream but cannot identify the original. Prepare a copy that must
  run beside its original with
  [`artifactweave instance clone`](#restore-as-an-independent-clone).
- Only one prior stream ID is retained. A healthy peer absent through two resets
  needs another full sync.
- Reset authority is tied to the sender process's start time. Coordinating
  authorization across several processes belongs to P35.
- A restored host with an earlier clock can honor a saved request. Keep the
  clocks synchronized.
- A diverged Distribution stream reports `this stream cannot be resynchronised`.
  That job's stream stays refused. Recover it as
  [Distribution jobs after a restore](#distribution-jobs-after-a-restore)
  describes.

Trust changes and URL replacement are not drilled by this procedure (P37).
[Peer position and full sync rules](../research/decisions/0021-peer-trust-and-sync-protocol.md#decision).

Proven by: TestAccFederatedRestoreSQLite

## Distribution jobs after a restore

Each distribution job has its own stream, one per tracker and edge, which is
never snapshotted. A source restored from a backup taken while a job was
open can find that the edge holds an entry the backup lacks, usually an
abort sent after the backup. Both instances log the divergence message,
ending `; this stream cannot be resynchronised`, and the stream carries
nothing more. Other jobs, other edges and new distributions use other
streams and keep working.

Until an operator acts, the job reads as it did at the backup, `In queue`
or `In progress`. It then fails by itself with `Distribution stream lost`:
at the retention window (`federation.outbox_retention`, seven days by
default) if the edge had not acknowledged every entry, otherwise after
twice that window. A restored edge needs no action. The source's job is
final already, and both sides forget the stream within the retention
window.

To end the job sooner and deliver the version again, act on the source:

1. List the job. `GET /distribution/api/v1/maintenance/stuck_distributions`
   lists its tracker at once, whatever its age, as `IN_PROGRESS` or
   `QUEUED` as the tracker reads.
2. Compare. On the edge, `HEAD /distribution/api/v1/release_bundle/{name}/{version}`
   answers the signed manifest's SHA-256 in `X-Checksum-Sha256` when the
   edge completed the version. Check the files under its target paths.
3. Unlock. Get a token with
   `GET /distribution/api/v1/maintenance/generate_token/UNLOCK_STUCK`. Send
   it as the plain-text body of
   `POST /distribution/api/v1/maintenance/execute/UNLOCK_STUCK`, a dry run
   by default that lists what it would end. Repeat with a new token and
   `?dryRun=false`. Each diverged job fails with `general_error`
   `Distribution stream diverged`. The source forgets its stream and sends
   the edge nothing. The tracker's other jobs keep running, unless the
   tracker is also stuck by age, when they fail with
   `Unlocked by maintenance`.
4. Redistribute. `POST /distribution/api/v1/distribution/{name}/{version}`
   with distribution rules naming that edge, or
   `POST /distribution/api/v1/maintenance/distributeByLastDays` for every
   recent version to it. The new tracker sends the same signed manifest on
   a new stream. An edge that already holds the version with that manifest
   completes again without change. An edge holding another manifest under
   the same name and version fails the job with
   `Release bundle {name}/{version} already exists on this instance`.
5. Verify that the new tracker reads `Completed` and the edge serves the
   files.

`STOP_ALL` also ends a diverged job at once, as part of stopping every
unfinished distribution: the job fails with `Distribution aborted` and its
stream is forgotten, with no abort sent. Use it only when every
distribution is to stop.

Only an administrator with a fresh token can unlock. Anonymous callers get
401 and other users 403. A missing, used, expired or other-action token
gets 400. A refused request, a dry run and a run that fails part way leave
every job and stream as they were. Only a dry run or a completed run spends
the token, and a failed run can be repeated with it within its three
minutes.

The edge's own job of the forgotten stream ends at its idle bound, which
releases anything it staged. The source refuses its late status, and the
edge then forgets the stream. Nothing staged there is ever served.

Proven by: TestAccDistributionResetSQLite and TestAccDistributionResetStopAllSQLite

## Master key versions

Keep the exact active key and any previous version needed by the backup for
the lifetime of the backup, including after production rotates them out.
Restore isolated under the recorded pair if current keys cannot open the
saved state. A missing key, an unknown version and different material at a
known version produce distinct startup errors. The drill proves refusal
when the restored SQLite instance uses a different key. Diagnosing the other
key cases and a restore across a key rotation are not drilled (P36).

The database and Terraform state blobs must come from the same recovery
point. `artifactweave keys rotate` re-seals both columns and encrypted state,
updating the recorded digest for the state.
[Master key rules](../research/recovery-point-rules.md#master-key).

## Cold tier

Copy the cold store after the same database snapshot as the hot store, with
Artifactweave stopped through both copies. Keep the configured store names
and layouts paired with the archive and placement records. Verify the
recorded namespace ID, then run a representative archive restore and compare
downloaded bytes. Check failed units for `cold_storage_unavailable` or
`blob_unavailable`. Archive search alone verifies metadata. Those failure
controls in a backup restore are not drilled (P36).
[Cold tier rules](../research/recovery-point-rules.md#cold-tier).

## Not provided yet

| Missing capability | Rule today | Owner |
| --- | --- | --- |
| Coordinated live backup or a GC pause | Stop all Artifactweave writers through both copies. | P36 |
| Backup command and completeness check | Inventory roots, keys and credentials and verify representative reads. | P36 |
| Replaying security changes | Reapply later changes from an independent audit trail. | P36 |
| External effects and ancillary files | Compare external outcomes and preserve staged inputs for work you need to resume. | P36 |
| Several nodes sharing a database | Stop all writers before copying. Multi-node recovery is not drilled. | P35 |
| Scheduled backups, Artifactory import/export and Access backup | Use the stopped manual procedure. The import/export and Access backup APIs currently answer `501`. | P36 |
| Cloud object stores | Apply the stopped, database-first rules. Bucket snapshot and restore are not drilled. | P36 |
| Mirrors | Preserve each member and the database placements. Mirror recovery is not drilled. | P36 |
| Cross-instance recovery | Follow the supported federation resets above. Independent transfers and broader interoperability are not drilled. | P37 |
| Expanded disaster-recovery qualification | Use the documented scope of this recovery drill. | P41 |

[Open items and owners](../research/recovery-point-rules.md#open-items-and-owners).
