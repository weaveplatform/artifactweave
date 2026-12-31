# 47: Lifecycle and release bundles v2 (P24)

Audit date: **2026-12-30**. Local baseline: **ab90c79ef**. This page records what a running
JFrog platform answered for stages, lifecycles, release bundles v2, promotion and bundle
cleanup, and what it could not show. FND-01 of the P24 backlog adds the documented and
client-source facts for every operation and the register of artifactweave's choices.

Labels:

- **Captured**: recorded on the audit date from a JFrog SaaS trial running Artifactory
  7.184.0 with an **Enterprise** licence, through `jf` 2.138.1 (`jf api`). Every test object
  was deleted afterwards. The host, account and tokens are not recorded.
- **Documented**: read on 2026-12-30 from JFrog's public documentation. The reference has
  one page per operation, `https://docs.jfrog.com/governance/reference/<lower-case
  operationId>.md`; guides are under `https://docs.jfrog.com/governance/docs/`.
- **Client**: read from the default branches of `github.com/jfrog/jfrog-client-go`
  (`lifecycle/services`), `jfrog-cli-artifactory` (`lifecycle`), and the
  `terraform-provider-artifactory` and `terraform-provider-platform` repositories.
- **[I]**: inferred; no 7.x source settles it. Listed on
  [#216](https://github.com/weaveplatform/artifactweave/issues/216) when P24 implements it.

The published operation lists and schemas are in
[14-data-model-inventory.md](14-data-model-inventory.md), sections
`governance-release-lifecycle-management-api`, `governance-jfrog-platform-lifecycle-and-stages-api`
and `administration-storage-and-archive`.

## What the trial could not show

**Captured.**

- The trial has no Distribution service. `POST /lifecycle/api/v2/distribution/distribute/…`,
  `GET …/distribution/trackers/…`, `POST …/distribution/export/…` and
  `GET /distribution/api/v1/system/ping` answer 404 `404 page not found`.
- Air-gap export and its status answer 403
  `{"errors":[{"status":403,"message":"Export requires an Enterprise+ license"}]}`.
- `GET /lifecycle/api/v2/release_bundle/received` answers 200 `{"release_bundles":[],"total":0}`.

So distribution to edges, both export families, import and the received reads are built from
**Documented** and **Client** facts, and every answer for them is **[I]**. Three more areas
were not captured: changing the global lifecycle and deleting a built-in stage (they would
alter the trial itself), the answers a non-admin user gets, and creating a build cleanup
policy (`GET /artifactory/api/cleanup/builds/policies` answers 404 `Not Found`).

artifactweave has no licence tiers, so it serves these operations to everyone their
permissions allow.

## Release bundle versions

### What a version is

**Captured.** A version is one DSSE envelope, stored in a repository of package type
`releasebundles` at `<repository>/<name>/<version>/release-bundle.json.evd`.
`GET /lifecycle/api/v2/release_bundle/signatures/{name}/{version}` returns the same envelope:
`payload`, `payloadType` `application/vnd.in-toto+json`, and one signature with `keyid` and
`sig`. The payload is an in-toto Statement v1:

```json
{
  "_type": "https://in-toto.io/Statement/v1",
  "subject": [
    {
      "uri": "artifacts/generic/app/a.txt",
      "digest": {"sha256": "7372b75d…"},
      "annotations": {
        "size": 14,
        "packageType": "generic",
        "sourceRepoKey": "src-local",
        "artifactRole": "STANDALONE",
        "properties": [{"key": "build.name", "values": ["example"]}]
      }
    }
  ],
  "predicateType": "https://jfrog.com/evidence/release-bundle/v1",
  "predicate": {
    "timestamp": "2026-12-30T19:24:33.091Z",
    "createdBy": "<user>",
    "serviceId": "<service id>",
    "origin": "RLM",
    "draft": false,
    "sources": [
      {
        "sourceId": 1,
        "sourceType": "ARTIFACTS",
        "artifacts": [{"path": "src-local/app/a.txt"}],
        "upstreamSourceIds": []
      }
    ],
    "filters": {"included": [], "excluded": []}
  }
}
```

A build source is recorded as `sourceType` `BUILDS` with `buildName`, `buildNumber`,
`buildRepository`, `buildStarted` and the build-info file's `sha256`.

### Snapshot and storing repository

**Captured.**

- Each file is copied to `<repository>/<name>/<version>/artifacts/<package type>/<path>`, the
  path without its source repository. A build source also stores the build-info JSON at
  `<name>/<version>/builds/<build repository>/<build name>/<number>-<started millis>.json`.
- The repository is `release-bundles-v2`. With `?project=<key>` it is
  `<key>-release-bundles-v2`, created on first use; a read without `project` then answers 404.
  The project's repository reads back as local, package type `releasebundles`, with the
  project's key and the environment `DEV`. Deleting it with a version inside answers 200.
- The repository refuses clients:

| Request | Answer |
|---|---|
| Deploy | 400 `org.artifactory.exception.CancelException: Forbidden to deploy artifacts to Release Bundles repository` |
| Delete | 400 `Undeploy of path: '<path>' was canceled: Forbidden to delete artifacts from Release Bundles repository <path>` |
| Set a property on a stored file | 400 `Forbidden to create properties in Release Bundles repository` |
| Copy out | 400 `{"messages":[{"level":"ERROR","message":"Forbidden to copy/move artifacts from/to Release Bundles repository"}]}` |

- Deleting a source file answers 204. Afterwards the version's record, status and stored
  files are unchanged, it can still be promoted, and a new bundle can be created from it.

### Signing

**Captured.**

- `X-JFrog-Signing-Key-Name` names a key pair created through
  `POST /artifactory/api/security/keypair`. The envelope's `keyid` is the pair's name. With an
  RSA 2048 pair, `sig` is the base64 of a 256-byte RSASSA-PKCS1-v1_5 signature with SHA-256
  over the DSSE pre-authentication encoding
  (`DSSEv1 <len> application/vnd.in-toto+json <len> <payload>`); it verified against the
  pair's public key with `openssl dgst -sha256 -verify`. A GPG pair was not exercised.
- With no header, creation succeeds and `keyid` is `default-lifecycle-key`, a pair the
  platform created itself. **Documented** pages disagree on its name (`default-rsa-key` in
  the reference, `default-lifecycle-key` from 7.101.2 in the setup guide).
- An unknown name answers 404 `Key-pair <name> not found`.
- A key pair that signed bundles can be deleted (200).

### Create

**Captured.** `POST /lifecycle/api/v2/release_bundle`. `?async=false` answers 201, the default
answers 200, both with:

```json
{"repository_key":"release-bundles-v2","release_bundle_name":"example","release_bundle_version":"1.0.0","draft":false,"created":"2026-12-30T19:24:33.091Z"}
```

Sources `artifacts`, `builds`, `aql` and `release_bundles` each produced a version. `packages`
was not exercised.

| Case | Answer |
|---|---|
| Version exists, same or different content | 409 `Release Bundle version already exists: release-bundles-v2/<name>/<version>` |
| Source file missing | 404 `Release Bundle source artifact not found: <repo>:<path>` |
| `sha256` does not match | 400 `Invalid source artifact: <repo>/<path>; mismatched checksums` |
| AQL matches nothing | 404 `Source artifacts not found` |
| Unknown `source_type` | 400 ``Bad request: [`Supported values for 'source_type': {aql, builds, artifacts, release_bundles, packages}`]`` |
| No name | 400 ``Bad request: [`The 'release_bundle_name' must be non-null`]`` |
| Bad name | 400 ``Bad request: [`Release Bundle name must begin with a {letter \| _ \| digit} and consist of {letters \| _ \| . \| - \| digits}`]`` |
| Malformed JSON | 400 `An error has occurred while attempting to parse the sent JSON` |

A create that fails on its sources still leaves a version record with `status` `FAILED` and
the refusal in `messages[].text`; it appears in `release_bundle/groups` and has to be deleted.

**Same path from two sources.** Two repositories each held `x/f.txt`, and a bundle named
both. By default (`conflict_resolution=automatic`) creation answers 201 and the version holds
one file, from the repository where it was deployed later; the same happens when both files
have the same checksum, with `fail_fast=false`, and with an AQL source. With
`conflict_resolution=manual` creation answers 400
`Conflicting source artifacts: multiple source repositories for the same package type and path: <repo b>/<path> vs <repo a>/<path>`,
whether or not the checksums match.

### Drafts

**Captured.** `"draft": true` in the create body (a `draft` query parameter is ignored).

- The version's `status` is `DRAFT` and `draft` is `true`.
- `PATCH /lifecycle/api/v2/release_bundle` with `add_sources` answers 200 with
  `draft`, `updated` and `added_artifacts_count`.
- `POST …/release_bundle/{name}/{version}/finalize` answers 200 with `updated`; the status
  becomes `COMPLETED`.
- Promoting a draft succeeds and finalizes it.
- On a version that is not a draft: 403 `Only draft Release Bundles can be updated` and
  403 `Only draft Release Bundles can be finalized`.

### Reads

**Captured.**

- `records/{name}/{version}`: `service_id`, `created_by`, `created`, `created_millis`,
  `total_artifacts_count` and `artifacts[]` with `path`, `checksum`, `source_repository_key`,
  `package_type`, `size`, `properties`. Unknown version: 404
  `Path not found: release-bundles-v2/<name>/<version>/release-bundle.json.evd`.
- `records/{name}`: `release_bundles[]` newest first, with `status`, `repository_key`,
  `draft`, `release_status`, and after a promotion `current_environment`, `current_stage`
  and `current_promotion_created`; `total`, `limit` 1000, `offset`. `include=permissions`
  adds `permissions` with `create`, `promote`, `distribute`, `delete`, `annotate`. An unknown
  name answers 200 with an empty list.
- `statuses/{name}/{version}`: `{"status":"COMPLETED"}`; unknown: 404
  `Record not found, repository: release-bundles-v2, name: <name>, version: <version>`.
- `names`: `repository_key`, `release_bundle_name`, `draft`, `project_key` (`default` when
  none), `project_name`.
- `groups`: adds `release_bundle_version_latest` and `release_bundle_versions_count`;
  `limit` 10.
- `existence/{name}/{version}`: `{"exists":true}`. **Client** only; JFrog documents no page.
- `search-by-artifact?artifact_path=<source path>` returned an empty list for a file that was
  in four versions; what it matches is not settled.
- Tag: `PUT …/records/{name}/{version}/tag` `{"tag":"x"}` answers 200 with the tag;
  `?tag=x` filters the list; `DELETE …/tag` answers 204.
- Unknown routes under `/lifecycle` answer 404 `404 page not found` in plain text.

### Delete and restore

**Captured.**

- `DELETE …/records/{name}/{version}?async=false` answers 204, the default 200. Again: 404
  `Record not found, …`. Files that its promotions placed are removed.
- A bundle created from the deleted version keeps its own copy of the files.
- `records/deleted` lists `repository_key`, `release_bundle_name`, `release_bundle_version`,
  `deleted_by`, `deleted_at`; `limit` 10.
- `POST …/records/{name}/{version}/restore` answers 201 with the original `created`.
  Creating the same version afterwards answers 409.

## Promotion

**Captured.** `POST /lifecycle/api/v2/promotion/records/{name}/{version}`. `?async=false`
answers 201, the default 200:

```json
{"repository_key":"release-bundles-v2","release_bundle_name":"example","release_bundle_version":"1.0.0","environment":"DEV","stage":"DEV","included_repository_keys":["dev-local"],"excluded_repository_keys":[],"artifact_additional_properties":[],"created":"2026-12-30T19:25:58.255Z","created_millis":1798658758255,"source_environment":""}
```

- The body takes `stage` or `environment`; both come back. When both are sent, `stage` wins.
- Files are copied to `<target repository>/<path>` with their properties. With no
  `included_repository_keys`, the targets are the repositories assigned to the stage that have
  the file's package type, the source repository included: with two generic repositories and
  one npm repository on the stage, a generic file went to the two generic ones. The
  answer's `included_repository_keys` then lists the repositories that were resolved.
- **Stage order is not enforced.** A version went straight to the release stage, then to an
  earlier stage. Promoting to the same stage twice succeeds and adds a record;
  `source_environment` is the previous stage.
- `release_status` is `PRE_RELEASE` until the current stage is the release stage, then
  `RELEASED`, and `PRE_RELEASE` again after a promotion to an earlier stage.
- The signing header is optional on promotion.

| Case | Answer |
|---|---|
| Stage not in the project's lifecycle | 400 `Stage: <name> is not a part of project: <key> lifecycle` (`default` with no project) |
| No stage | 400 `Parameter stage must be provided` |
| Repository not assigned to the stage | 400 `Invalid included repository key: <key>; not assigned to stage: <stage>` |
| Unknown version | 404 `Record not found, repository: release-bundles-v2, name: <name>, version: <version>` |
| Only repositories of another package type are named or assigned | 400 `Invalid target stage: <stage>; no repositories assigned` |
| Target holds other content at the path, `overwrite_strategy` absent, `disabled` or `latest` | 409 `Target artifact already exists, path: <repo>/<path>, can't be overwritten due to overwrite strategy: DISABLED` (or `LATEST`) |

- With `overwrite_strategy: all` the target file is replaced (201). That held when the
  replaced file had been placed by another version's promotion.
- A target that already holds the same content is accepted (201) under every strategy. While
  the promotion stands that file is protected like a placed one (409).
- `?operation=move` copies to the new stage and removes the files the version's previous
  promotion placed. The source repository's files are not touched.

Reads:

- `promotion/records/{name}/{version}` and `promotion/records/{name}`: `promotions[]` newest
  first with `status`, `repository_key`, `release_bundle_name`, `release_bundle_version`,
  `environment`, `stage`, `source_environment`, `service_id`,
  `created_by`, `created`, `created_millis`, `xray_retrieval_status` (`RECEIVED`); `total`,
  `limit` 1000, `offset`. Unknown name: 200, empty.
- `promotion/records/{name}/{version}/{created_millis}`: `environment`, `stage`, `created_by`,
  `created`, `created_millis`, `artifacts[]` with the target `path`, `checksum`,
  `package_type`.
- `promotion/statuses/{name}/{version}/{created_millis}`: `{"status":"COMPLETED"}`; unknown:
  404 `No audit record was found`.
- `promotion/release-bundles-by-environment/{stage}` and `promotion/{repository path}`: an
  object with `promotions[]` (the reference describes an array), each entry holding
  `repository_key`, `release_bundle_name`, `release_bundle_version`, `environment`, `stage`,
  `created`, `created_millis`, `created_by` and `project_key` (`default` for a global
  bundle), and `offset` equal to the number of entries returned; no `total` or `limit`.

### Protection of promoted files

**Captured.** A file a promotion placed cannot be deleted or overwritten:

```json
{"errors":[{"status":409,"message":"The artifact <repo>/<path> is protected by Release Bundle v2 <name>:<version> and cannot be deleted directly. Delete that promotion."}]}
```

A deploy over it answers 409 with the same text prefixed
`org.artifactory.exception.CancelException: `. A source file that no promotion placed is not
protected.

### Delete promotion and rollback

**Captured.**

- Deleting a promotion removes the files it placed and lifts their protection. A file that
  was already at the target with the same content before the promotion stays, and can then
  be deleted (204).
- Deleting a promotion made with `operation=move` does not put back the files the move
  removed from the earlier stage; only a rollback does.
- `DELETE …/promotion/records/{name}/{version}/{created_millis}` answers 200 with an empty body; unknown: 404
  `Promotion record not found, repository: release-bundles-v2, name: <name>, version: <version>, created: <millis>`.
  **Client** only; JFrog documents no page.
- `POST …/promotion/rollback/{name}/{version}?from_environment=<stage>&async=false` answers
  201 with `repository_key`, `release_bundle_name`, `release_bundle_version`,
  `rollback_from_environment`, `rollback_from_stage`, `rollback_to_environment`,
  `rollback_to_stage`. When the latest promotion is at another stage: 400
  `Invalid rollback request for Release Bundle release-bundles-v2/<name>/<version>: the latest promotion is at the stage <stage>, not <requested>`.
  Rollback reverses the latest promotion only: its record is gone from
  `promotion/records`, the files it placed are removed, and the files a `move` took from the
  earlier stage are put back. Files an earlier promotion to the same stage placed stay.

### Promotion evidence

**Captured.** Each promotion writes `promotion-<created millis>.json` under the storing
repository's `.evidence/<sha256>/<sha256 of release-bundle.json.evd>/`. After nine
promotions and seven creations the folder held nine files, all promotion records: creating a
version wrote no evidence file, although **Documented** pages say each create does. The record's fields
are in [46-evidence.md](46-evidence.md#storage-and-generated-evidence).

## Stages and lifecycle

**Captured.**

- A stage and an environment are one record: a stage created through
  `/access/api/v2/stages` is listed by `GET /access/api/v1/environments`, and project stages by
  `/access/api/v1/projects/{key}/environments`.
- Stage: `name`, `scope` (`global` or `project`), `category`, `repositories`,
  `total_repository_count`, `used_in_lifecycles`, `created`, `modified` (milliseconds), and
  `project_key` on a project stage. Built in: `DEV` (`promote`) and `PROD` (`release`), both
  global.
- `category` defaults to `promote`.
- A project stage's name must start with `<project key>-`, and it is found only with
  `?project_key=`.
- A list with `?project_key=<key>` holds the global stages and that project's; adding
  `scope=project` keeps only the project's. In it `repositories` counts that project's
  repositories only, and `used_in_lifecycles` holds project keys: `["<key>"]` for a stage in
  that project's lifecycle, the built-in ones included.
- Rename answers 200 `{"name":"<new>"}`; update answers 200 with the stage; delete 204.
- A repository takes a stage through its `environments` field; an unknown one answers 400
  `Undefined environment '<name>' in the project '<key>'`.

| Case | Answer |
|---|---|
| Name exists | 409 `CONFLICT` ``Could not insert/update stage/environment with name `<name>`; stage/environment with the same name already exists`` |
| Unknown category | 400 `BAD_REQUEST` `Error occurred when parsing the json input` |
| Category `code` | 400 `BAD_REQUEST` ``Stage category `code` is not enabled`` |
| Bad name | 400 `BAD_REQUEST` ``Stage/Environment name must start with a letter and contain letters, digits and `-` character. name: <name>`` |
| Project stage without the prefix | 400 `BAD_REQUEST` `Stage/Environment name must have project key as prefix : <key> name: <name>` |
| Unknown stage | 404 `NOT_FOUND` `Stage/Environment not found: <name>` |
| Delete an unknown stage | 404 `NOT_FOUND` ``Could not delete stage/environment with name `<name>`; stage/environment with the name does not exist`` |
| Rename or delete a stage used in a lifecycle | 409 `CONFLICT` ``Stage `<internal id>` is used in lifecycles and can not be modified`` |

Access errors use `{"errors":[{"code":"…","message":"…"}]}`; Lifecycle errors use
`{"errors":[{"status":…,"message":"…"}]}`.

Lifecycle, `GET` and `PATCH /access/api/v2/lifecycle?project_key=`:

```json
{"project_key":"example","release_stage":"PROD","categories":[{"category":"promote","stages":[{"name":"DEV","scope":"global"}]},{"category":"release","stages":[{"name":"PROD","scope":"global"}]}]}
```

- A new project's lifecycle is `DEV` then `PROD`. Without `project_key` the global lifecycle
  is returned, with no `project_key` field.
- `PATCH {"promote_stages":["DEV","example-QA"]}` answers 200 with the new lifecycle, in the
  order given.

| Case | Answer |
|---|---|
| Unknown stage | 404 `NOT_FOUND` ``Could not find stage `<name>` `` |
| Release stage listed | 400 `BAD_REQUEST` ``Can not assign stage `PROD` with type `release` to lifecycle category `promote` `` |
| A stage listed twice | 400 `BAD_REQUEST` `Stages for category PROMOTE must be unique` |

## Cleanup policies

**Captured**, release bundle policies only.

- `POST /artifactory/api/cleanup/bundles/policies/{key}` answers 201 with the policy. A
  request with `createdBeforeInMonths: 24` comes back with `createdBeforeInDays: 720` as well.
- `PUT …/{key}/run?dryRun=true` answers 202 `{"triggerId":1}`.
- `DELETE …/{key}` answers 200 `Bundle Cleanup Policy <key> was deleted successfully.`;
  unknown: 404 `Policy '<key>' does not exist`.
- An empty `searchCriteria` answers 500 with a Java null-pointer message.

## Clients

**Client.** `jf` sends `--sync` (default true) as `async=false` and expects 201; without it
200 or 202. The commands and their calls:

| Command | Call |
|---|---|
| `release-bundle-create` | `POST api/v2/release_bundle` with `source_type` and `source`, or `sources[]`, and `draft` |
| `release-bundle-update` | `PATCH api/v2/release_bundle` with `add_sources[]` |
| `release-bundle-finalize` | `POST api/v2/release_bundle/{name}/{version}/finalize` |
| `release-bundle-promote` | `POST api/v2/promotion/records/{name}/{version}?async=&operation=` |
| `release-bundle-distribute` | `POST api/v2/distribution/distribute/{name}/{version}`, then polls the tracker |
| `release-bundle-delete-local` | `DELETE api/v2/release_bundle/records/{name}/{version}`; with a stage, `DELETE` each matching promotion record |
| `release-bundle-delete-remote` | With rules: `POST api/v2/distribution/remote_delete/{name}/{version}`, expecting 202, then the trackers. With no rule or site `*`: `DELETE api/v2/release_bundle/records/{name}/{version}` with the rules as a JSON body, expecting 200 |
| `release-bundle-export` | `POST api/v2/distribution/export/{name}/{version}`, polls its status, downloads the archive |
| `release-bundle-import` | `POST /artifactory/api/release/import/` as `application/octet-stream`, expects 202 |
| `release-bundle-annotate` | The tag route; properties through `/artifactory/api/storage/<repo>/<name>/<version>/release-bundle.json.evd?properties=` |
| `release-bundle-search` | `GET api/v2/release_bundle/groups` and `…/records/{name}` |

Terraform: `artifactory_release_bundle_v2`, `artifactory_release_bundle_v2_promotion` and
`artifactory_release_bundle_v2_cleanup_policy` (`jfrog/artifactory`), and
`platform_lifecycle_stage` and `platform_lifecycle` (`jfrog/platform`, which requires Access
7.155.0 or later for the lifecycle).

## Artifactweave choices

Answers the trial could not capture, marked **[I]** and listed on #216.

| Ticket | Choice |
|---|---|
| CLN-01a | Cleanup policy keys are one key space across the package, build and release bundle policies (ruling R29). Creating a policy with a key a policy of another type holds answers the same 409 as a duplicate of its own type |
| CLN-01a | A release bundle version or build run removed with paths left in place is recorded with reason `removed_with_kept_paths`, and its report row names the kept paths after the reason (ruling R46) |
| CLN-01a | A release bundle or build run's downloaded report keeps the six package columns, one row per version or build run: `repository` is the storing or build-info repository, `path` is `<name>/<version>` (bundle name and version, or build name and number), `size` the bytes its removal frees, `sha256` empty, then the outcome and the reason. Its summary's target carries only `includeAllProjects` and `projectsIncluded`, and its criteria only `createdBefore` |

## Decisions taken with the owner

| # | Decision |
|---|---|
| 73 | P24 serves the release bundle queries over GraphQL as well as REST |
| 74 | Distribution to edges, both export families and import are built from the documented and client facts, each answer marked **[I]** |
| 75 | Both export and import families are built, on one archive engine |
| 76 | No qualification record: each task carries its proof in CI |
| 77 | A promotion record omits `xray_retrieval_status` until P26; `promotion_authorization_type: app_trust_authorized_promotion` is refused with 400 naming P25 |
| 78 | A path supplied by two sources is resolved as captured: the later-deployed file by default, 400 and a FAILED version with `conflict_resolution=manual` |
| 79 | Promoting, rolling back and deleting a promotion need Read and Create on the release bundle, and deploy permission on each target path |
| 80 | A version delete that carries distribution rules removes the version from the matching edges and keeps the source's version **[I]** |
| 81 | A deleted version is kept for the trash can's retention period, then purged **[I]** |
| 82 | The five Distribution v1 key operations decision 0023 gave to P24 are not planned |

The numbers continue the owner decisions of earlier phases. Captured behaviour is followed
as seen: unenforced stage order, protection of promoted files, the storing repository's
refusals, and stages and environments as one record.
