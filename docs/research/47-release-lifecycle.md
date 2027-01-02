# 47: Lifecycle and release bundles v2 (P24)

Audit date: **2026-12-30**. Local baseline: **ab90c79ef**. This page records what a running
JFrog platform answered for stages, lifecycles, release bundles v2, promotion and bundle
cleanup, and what it could not show; the documented and client-source facts for every
operation ("Operations" to "GraphQL"); and the register of artifactweave's choices.

Labels:

- **Captured**: recorded on the audit date, or on the day given with the fact, from a JFrog
  SaaS trial running Artifactory 7.184.0 with an **Enterprise** licence, through `jf` 2.138.1. Every test object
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
  pair's public key with `openssl dgst -sha256 -verify`. A GPG pair was not uploaded.
- With no header, creation succeeds and `keyid` is `default-lifecycle-key`, a pair the
  platform created itself. It is a pair of type `GPG` with that name as its alias: an RSA
  2048 key without expiry, made within seconds of the first bundle of the audit date.
  `sig` is the base64 of an ASCII-armoured detached signature (read 2026-12-31).
  **Documented** pages disagree on its name (`default-rsa-key` in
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
was exercised with images only, on 2026-12-31 ("Image manifests and the skip flags").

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
one file, from the repository where it was created later: the time is the storage info's
`created`, which a redeploy of the file, with the same or other content, does not move, so
a file created first and deployed last still loses (captured 2027-01-01). The same happens
when both files have the same checksum, with `fail_fast=false`, and with an AQL source. With
two files of different content the answer was not steady: the same pair answered 201 with
the later-created file in some runs and 400
`Conflicting source artifact: <path>; multiple binaries for the same package type and path`
in others, five of ten each, on create and on a draft update alike. Artifactweave takes the
400 there for a fault and always answers 201 ("Artifactweave choices"). With
`conflict_resolution=manual` creation answers 400
`Conflicting source artifacts: multiple source repositories for the same package type and path: <repo b>/<path> vs <repo a>/<path>`,
whether or not the checksums match.

**Boolean query parameters** (JFrog 7.184.0). No boolean query parameter is refused. `true` in
any letter case is true, an empty value is the parameter's default, and anything else, `1`,
`t`, `yes`, `0` and any other word, is false. So `?async=1` on a create waits and answers 201,
and `?async=perhaps` on a delete answers 204. This was captured for `async` on create, update,
finalize and delete, for `dry_run` on create and update, and for `order_asc` on the version
list and the deleted list.

**Several failures** (JFrog 7.184.0; creates with `sources` and `async=false`). With
`fail_fast=false` the answer has one entry for each failure, each with its own status, under
that status:

```json
{"errors":[{"status":404,"message":"Input source not found: release-bundles-v2/example/1"},{"status":404,"message":"Input source not found: release-bundles-v2/example/2"}]}
```

and the FAILED version has one message that holds each text after its status:
`[404] Input source not found: release-bundles-v2/example/1; [404] Input source not found: release-bundles-v2/example/2`.
Two wrong checksums in two sources answer the same way with 400 and
`Invalid source artifact: <repo>/<path>; mismatched checksums`, and two manual collisions with
400 and the collision text. A single failure, whatever `fail_fast` says, is one entry and a
message without the status before it. With `fail_fast=true` the first failure is answered
alone.

A file or a build that is missing is answered alone even with `fail_fast=false`: of two
missing files in two sources only the first is told, of two missing builds only the first, of
a missing file and a missing source version only the file, and of a missing file, a missing
source version and a missing build, in either order, only the build. Of several missing files
in one `artifacts` source the one told was the last by path, whichever order they were sent
in, and the same with `fail_fast` true, false or left out. The answer for failures of
different statuses collected together was not observed.

A source version that is missing answers 404
`Input source not found: <repository>/<name>/<version>`, and a build that is missing 404
`Build not found, name: <name>, number: <number>, repository: <build repository>, started: null`.

**Image manifests and the skip flags** (2026-12-31). A `manifest.json` or
`list.manifest.json` brings the files it refers to, and a list its platform images. Docker
and OCI images and indexes and a Helm OCI chart were tried in docker, oci and helmoci
repositories, pushed and deployed as plain files, also with `docker.manifest.type` set to the
other kind. The answer never depended on the kind. Those
forms were named as `artifacts`; `aql` was tried with an OCI image, `builds` with a Docker and
an OCI one, and `packages` with one of each:

| Source | `skip_docker_manifest_resolution` | `skip_oci_manifest_resolution` |
|---|---|---|
| `artifacts`, `aql`, `builds` | The named manifest alone, for OCI and Helm too | No effect |
| `packages` | No effect | No effect |

With `source_type` and `source` the flag is read from the top level. With `sources` it is read
from each entry, and one at the top level is ignored.

A `packages` source gave the manifest and the files it refers to.

**AQL sources** (2026-12-31). An `items.find` with any `.include(...)`, or none, gives the files it
selects; `.sort`, `.offset` and `.limit` apply. A query that does not parse, names an unknown
field or operator, is of another domain or has an action such as `.delete()` answers 400
`Invalid AQL query for Release Bundle creation`, whatever is wrong with it, and leaves a FAILED
version with that text. An `aql` that is missing, empty or blank answers 400
``Bad request: [`The 'aql' must be non-blank`]`` and leaves no version. A `.limit(-1)` is accepted
as no limit.

**Filters on a create** (JFrog 7.184.0). A create takes `filters` beside `source` or
`sources`, in the form and with the matching of a draft update's ("Drafts"). They apply to
the files of every source together before the version is recorded, and the statement holds
them as sent beside the sources as sent. For a file of a `release_bundles` source the path
matched is where that bundle stores it,
`release-bundles-v2/<name>/<version>/artifacts/<package type>/<path>`. Filters that leave no
file answer 404 `Source artifacts not found` and leave a FAILED version. A list of more than
50 answers 400 ``Bad request: [`The 'excluded' must not contain more than 50 items`]``
(`'included'` alike), and a list of strings the 400 of malformed JSON; neither leaves a
version.

**Dry run** (JFrog 7.184.0). `dry_run=true` answers 200, with `async=false` or without, and
creates nothing:

```json
{"repository_key":"release-bundles-v2","release_bundle_name":"example","release_bundle_version":"1.0.0","draft":false,"artifacts":[{"path":"example-repo/x/f.txt","sha256":"…","package_type":"generic","size":3}],"summary":{"artifact_count":1,"total_size":3}}
```

There is no `created`; `tag` is there when the request sent one; `draft` is `false` even
when the request asks for a draft. The files are those left after the filters. A version that
exists answers 409, a missing source its 404 with nothing recorded, and an unknown key pair
404.

### Drafts

**Captured** (JFrog 7.184.0). `"draft": true` in the create body (a `draft` query parameter is
ignored).

- The create answers 200 by default and 201 with `async=false`, with `draft` `true`. The
  version's `status` is `DRAFT`. An unknown key pair in the signing header is 404
  `Key-pair <name> not found`; a source that is missing leaves a FAILED version.
- **A draft is not signed.** Its folder holds `release-bundle.json.draft`
  (`application/octet-stream`) where a version holds `release-bundle.json.evd`: unsigned JSON
  with `statement` (the in-toto statement, `predicate.draft` `true`), `artifacts`, `created`,
  `createdMillis`, `draft` `true`, `origin` `RLM`, `createdBy` and `serviceId`. An entry of
  `artifacts` is
  `{"path":"x","name":"f.txt","packageType":"generic","packageArtifactRole":"STANDALONE","sourceRepoKey":"<repo>","sha256":"…","size":3,"properties":[],"sourceIds":[1],"sourceRepoPath":"<repo>/x/f.txt","pathAndName":"x/f.txt"}`.
  A file at the root of its repository has `"path":""`.
  Each update rewrites the file. The signature read of a draft answers 404
  `Path not found: <repository>/<name>/<version>/release-bundle.json.evd`; the record read
  answers 200 with the files. The file is protected like the rest of the repository: a
  client's delete is 400, and a property set 400
  `Forbidden to create properties in Release Bundles repository`.
- `PATCH /lifecycle/api/v2/release_bundle` with `add_sources` answers 200 with
  `repository_key`, `release_bundle_name`, `release_bundle_version`, `draft` and `updated`;
  with `async=false` also `added_artifacts_count`. The signing header is not read: one that
  names an unknown pair still answers 200. Two updates of one draft at once both succeeded.
- A file an update adds at a package type and path the draft holds: other content answers
  400 `Conflicting source artifact: x/f.txt; multiple binaries for the same package type and path`
  in both modes, and the held file is never replaced. Two such clashes in one update answer
  one entry each with `fail_fast=false` and the first alone with `fail_fast=true`. The same repository, path and content
  changes nothing and counts 0. The same content from another repository answers, with
  `conflict_resolution=manual`, 400
  `Conflicting source artifacts: multiple source repositories for the same package type and path: release-bundles-v2/<name>/<version>/artifacts/generic/x/g.txt vs <new repo>/x/g.txt`,
  the held file named first by where the draft stores it; with automatic resolution the file
  created later is kept, whether it is the held or the new one (a held file that loses
  counts 1, one that wins 0), also when the held file's source has since been deleted or
  deployed again. Among the new sources of one update the create's rule applies.
- `filters` is `{"included":[…],"excluded":[…]}`, each a list of at most 50 objects with
  `package_type`, `package_name`, `package_version`, `path` and `sha256`. The members of an
  object must all match and the objects of a list are alternatives; `{}` and `{"path":""}`
  match every file, as any member sent empty does. `path` is an Ant pattern, matched with
  regard to case over `<source repository>/<path>`: `**/*.log` and `<repo>/x/*` match,
  `x/*` and `*.log` do not. A pattern that starts with `/` matches nothing (`/<repo>/x/f.txt`,
  `/<repo>/x/**`); an empty segment is dropped, so `<repo>//x/f.txt` matches `x/f.txt`; and a
  pattern that ends in `/` matches only when what comes before the slash ends in `**`: `**/`
  and `<repo>/**/` match every file, `<repo>/x/`, `<repo>/` and, being no file, `<repo>/x`
  match none. `**/**/f.txt` and `<repo>/x/**/f.txt` match `x/f.txt`, and `<repo>/X/**`
  matches nothing. `package_type` is lower case. A generic file has no package
  name, so any `package_name` fails it. With a non-empty `included` only matching files are
  kept, and `excluded` wins. The filters apply only to the files the request adds, and
  before collisions: on a create, with automatic and with manual resolution, and on an
  update, where a new file that clashes with a held one and is filtered out is no clash. The
  statement's filters accumulate across updates, each object with the members it was sent
  with, and a source is listed as sent, before filtering. An update that adds no file
  records neither its source nor its filters.
- Refusals of an update: filters that leave no file, 404 `Source artifacts not found`;
  `add_sources` missing or empty, also with `filters`, 400
  `Bad request: ['Missing or empty 'add_sources' field']`, answered before the version is
  looked up, so also for a version that is not recorded and for one that is no draft; no
  name, 400 ``Bad request: [`The 'release_bundle_name' must be non-null`]``; no version, 400
  ``Bad request: [`The 'release_bundle_version' must be non-null`]``; neither, both in one
  answer, the version first:
  ``Bad request: [`The 'release_bundle_version' must be non-null`, `The 'release_bundle_name' must be non-null`]``;
  a version that is not recorded, 404 before its sources are resolved; a list of strings as
  filters, the 400 of malformed JSON; a `conflict_resolution` other than the two, 400
  ``Bad request: [`Supported values for the 'conflict_resolution' parameter include {automatic, manual}`]``.
  A refused update leaves the draft as it was: `DRAFT`, with no message.
- `POST …/release_bundle/{name}/{version}/finalize`, with `{}` or no body, answers 200 with
  `repository_key`, `release_bundle_name`, `release_bundle_version` and `updated`; the status
  becomes `COMPLETED`, and the first status read after a finalize without `async=false`
  already said so. The statement is sealed into `release-bundle.json.evd` with `draft`
  `false` and the draft's creation timestamp, and `release-bundle.json.draft` is removed (its
  path then answers 404). It succeeded after a source file had been deleted. An unknown key
  pair is 404 `Key-pair <name> not found` and leaves the draft a draft. Of two finalizes at
  once one answered 200 and the other the 403 below.
- An unknown version answers 404
  `Record not found, repository: release-bundles-v2, name: <name>, version: <version>` to an
  update and a finalize.
- A draft named as a source of another bundle answers 400
  `Cannot use a draft Release Bundle as a source bundle: release-bundles-v2/<name>/<version>`
  and leaves a FAILED version with that text.
- Promoting a draft succeeds and finalizes it.
- On a version that is not a draft: 403 `Only draft Release Bundles can be updated` and
  403 `Only draft Release Bundles can be finalized`.
- `dry_run=true` on an update added the files all the same. Artifactweave takes that for a
  fault: its dry run changes nothing ("Artifactweave choices").

### Reads

**Captured**, the list rules, refusals, tags and properties on 2026-12-31 and 2027-01-01.

- `records/{name}/{version}`: `service_id`, `created_by`, `created`, `created_millis`,
  `total_artifacts_count` and `artifacts[]` with `path`, `checksum`, `source_repository_key`,
  `package_type`, `size`, `properties`. With `limit=1&offset=1` the second file is returned and
  `total_artifacts_count` stays the whole version's. `limit=1001` answers 200 here, the one
  list that refuses no large limit. A draft answers 200 with its files. An
  unknown version, and a `FAILED` one: 404
  `Path not found: release-bundles-v2/<name>/<version>/release-bundle.json.evd`.
- `records/{name}`: `release_bundles[]` newest first, with `status`, `repository_key`,
  `draft`, `release_status`, and after a promotion `current_environment`, `current_stage`
  and `current_promotion_created`; `total`, `limit` 1000, `offset`, and no `next_offset`.
  `DRAFT` and `FAILED` versions are listed. `include=permissions` adds `permissions` with
  `create`, `promote`, `distribute`, `delete`, `annotate`; `include=messages` adds
  `messages` (`[{"text": …}]`) to a `FAILED` version and nothing to a `COMPLETED` one; an
  unknown `include` is ignored. An unknown name answers 200 with an empty list.
  - `filter_by` is a prefix of the version or of `created_by`, matched with regard to case;
    a `*` at its end is accepted.
  - `tag` is matched with regard to case. It takes several values separated by commas, and
    a value that ends in `*` matches the tags that start so (`rc-*`).
  - `release_status` is read without regard to case (`pre_release`).
  - `order_by=release_bundle_semver` is accepted although the refusal below does not name
    it; `release_bundle_name`, which the page documents, is refused with that text.
    Versions that are not semantic come last in
    both directions, ordered as text in the direction asked: descending `1.10.0`, `1.2.0`,
    `1.2.0-rc1`, `1.0.0`, `dr`, `bad`, `abc`, `2`; ascending `1.0.0`, `1.2.0-rc1`, `1.2.0`,
    `1.10.0`, `2`, `abc`, `bad`, `dr`.
- `records/{name}/latest`: the record of the newest `COMPLETED` version; `DRAFT` and `FAILED`
  ones are passed over. A name without one, and an unknown name: 404
  `Records not found, repository: release-bundles-v2, name: <name>`. `tag` and
  `release_status` changed nothing here, which the page documents as filters; artifactweave
  applies them ("Artifactweave choices").
- `statuses/{name}/{version}`: `{"status":"COMPLETED"}`; unknown: 404
  `Record not found, repository: release-bundles-v2, name: <name>, version: <version>`.
- `names`: `repository_key`, `release_bundle_name`, `draft`, `project_key` (`default` when
  none), `project_name` (`Default` when none). A name with only `FAILED` versions, or only
  drafts, is left out; a name with a draft and a completed version shows `draft` `false`,
  whether the draft is its newest version or not.
- `groups`: adds `release_bundle_version_latest` and `release_bundle_versions_count`;
  `limit` 10. `FAILED` and `DRAFT` versions count, and either can be the latest.
  `filter_by` is a prefix of the name, matched with regard to case, and an empty one filters
  nothing; a `*` at its end is accepted, and one inside it matched nothing.
  `event` is matched with regard to case. `from` and `to` changed nothing, and
  `from=x` was accepted; artifactweave applies them ("Artifactweave choices").
- `existence/{name}/{version}`: `{"exists":true}` for a `COMPLETED` version and a draft,
  `{"exists":false}` for a `FAILED` one and one that is absent. **Client** only; JFrog
  documents no page.
- `search-by-artifact`: `artifact_path` is the file's path inside its source repository
  (`x/f.txt`), matched whole and with regard to case. The path with the repository before
  it, the path in the storing repository, a pattern and the bare file name all answer an
  empty list. `sha256` matches a version holding that content, and a value that is no
  digest answers an empty list; given both, one file must have both. Drafts are returned; a `FAILED`
  version was not tried. Each item has `release_bundle_name`, `release_bundle_version`,
  `draft`, `origin`, `project_key`, `status`, `created_by`, `created`, `release_status`, and
  `current_stage` once promoted; there is no `source_project_key`. The answer has
  `release_bundles`, `limit` (1000 by default) and `offset`, which is the request's offset
  plus the number of items returned, and no `total`. `origin=both` is accepted. Without an
  order the list is by name, a name's versions downwards. `sort` takes `<member>:asc` or
  `<member>:desc` for `release_bundle_name` and `release_bundle_version`.
- Tag: `PUT …/records/{name}/{version}/tag` `{"tag":"x"}` answers 200 with the tag;
  `?tag=x` filters the list; `DELETE …/tag` answers 204, also when the version has no tag.
  A body of `{"tag":""}`, `{"tag":null}` or `{}` answers 200 without `tag` and removes it.
  `DRAFT` and `FAILED` versions can be tagged, and several versions can hold one tag.
- Properties: `PUT` and `DELETE /artifactory/api/storage/release-bundles-v2/<name>/<version>/release-bundle.json.evd?properties=…`
  answer 204 on a `COMPLETED` version. Every other path of the storing repository, a
  folder with or without `recursive` and each file of a draft included, answers 400
  `Forbidden to create properties in Release Bundles repository`. A draft has no
  `release-bundle.json.evd`, and its path answers 404 `Not Found`.
- Unknown routes under `/lifecycle` answer 404 `404 page not found` in plain text.

| Case | Answer |
|---|---|
| `limit` of 0 or less, on the version list, the deleted list, the search, the groups, the record read and the latest version | 400 ``Bad request: [`The 'limit' parameter must be a positive number`]`` |
| `limit` above 1000, on each of those but the record read | 400 ``Bad request: [`The 'limit' parameter must be less than or equal to 1000`]``; it is not cut |
| `offset=-1`, on each of those | 400 ``Bad request: [`The 'offset' parameter must be a positive number or zero`]`` |
| Unknown `order_by` of the version list, and `release_bundle_name` | 400 ``Bad request: [`Supported values for the 'order_by' parameter include {created, created_by, release_bundle_version, promotion_created}`]`` |
| Unknown `release_status` | 400 ``Bad request: [`Supported values for the 'release_status' parameter include {PRE_RELEASE, RELEASED, TRUSTED_RELEASE} (comma-separated values are allowed)`]`` |
| `order_by` of the groups other than `release_bundle_name`, `release_bundle_version_latest`, `created` | 400 ``Bad request: [`Supported values for the 'order_by' parameter include {release_bundle_name, release_bundle_version_latest, created}`]`` |
| Unknown `event` of the groups | 400 ``Bad request: [`Supported values for the 'event' parameter include {CREATED, PROMOTED, DISTRIBUTED, UPDATED, FINALIZED}`]`` |
| Search with neither `artifact_path` nor `sha256` | 400 `Either artifact_path or sha256 must be provided`, without the `Bad request` form |
| `order_by` of the search other than `release_bundle_name`, `release_bundle_version` | 400 ``Bad request: [`Supported value for the 'order_by' parameter is {release_bundle_name, release_bundle_version}`]`` |
| `origin` of the search other than `source`, `target`, `both` | 400 ``Bad request: [`Supported value for the 'origin' parameter is {source, target}`]`` |
| `sort` of the search in another form than `<member>:asc` or `<member>:desc` (`asc`, `release_bundle_name`) | 400 `Invalid order key/value: <value>` |
| `sort` of the search in that form with another member (`created:asc`) | 400 `Invalid filter option: <member>` |
| Tag with a space or another character outside letters, digits, `_`, `-`, `.` (on a create too) | 400 ``Bad request: [`Release Bundle tag must not contain spaces or special characters`]`` |
| Tag of 129 characters (on a create too) | 400 ``Bad request: [`Release Bundle tag must be less than or equal to 128 characters`]`` |
| Tag that breaks both rules | 400 ``Bad request: [`Release Bundle tag must not contain spaces or special characters`, `Release Bundle tag must be less than or equal to 128 characters`]`` |
| Tag body that is no JSON | 400 `An error has occurred while attempting to parse the sent JSON` |
| Tag set on an unknown version | 404 `Failed to update tag for Release Bundle, repository: release-bundles-v2, name: <name>, version: <version>` |
| Tag removed from an unknown version | 404 `Failed to remove tag for Release Bundle release-bundles-v2/<name>/<version>` |

### Delete and restore

**Captured.**

- `DELETE …/records/{name}/{version}?async=false` answers 204, the default 200 with an empty
  body. Again: 404 `Record not found, …`. Files that its promotions placed are removed.
- A delete that does not wait leaves the version `DELETING`, the documented status, for as
  long as its removal takes; a short one has finished by the next request, and the status
  read then answers no status and the version is out of the version list. While it lasts
  (JFrog 7.184.0) the status read answers `{"status":"DELETING"}`, and a
  delete of the version answers 400 `Invalid status: DELETING for Release Bundle deletion`.
- A delete does not parse its body: with the body `{` it answers as without one. A finalize
  does not parse its body either.
- After a restore the version is no longer in the deleted list.
- A `FAILED` version and a draft are deleted with 204 and are not listed as deleted; a
  restore of either is the 404 below. A draft's `release-bundle.json.draft` goes with its
  folder.
- A bundle created from the deleted version keeps its own copy of the files.
- `records/deleted` lists `repository_key`, `release_bundle_name`, `release_bundle_version`,
  `deleted_by`, `deleted_at`; `limit` 10. An unknown `order_by` answers 400
  ``Bad request: [`Supported values for the 'order_by' parameter include {deleted_at, name, version}`]``;
  `limit` and `offset` are refused as on the other lists ("Reads").
- `POST …/records/{name}/{version}/restore` answers 201 `{"repository_key", "release_bundle_name",
  "release_bundle_version", "created"}` with the original `created`. The restored version is
  `COMPLETED` and `PRE_RELEASE` with no `current_stage`; its `release-bundle.json.evd` is the
  same bytes, and the properties set on that file are kept. Its tag is lost.
- JFrog adds the property `trash.originalRepository` to the restored
  `release-bundle.json.evd`. Artifactweave does not: its restore does not go through the
  trash can, and the property would name a repository the file never left.
- A restore beside a live version of the name and version answers 409
  `Release Bundle version already exists: release-bundles-v2/<name>/<version>`, whether or
  not a deleted one exists. With no deleted version it answers 404
  `No deleted Release Bundle to restore: release-bundles-v2/<name>/<version>`.
- Creating a version beside a deleted one of its name and version answers 201, and the
  deleted one stays listed. Deleting the new version replaces the entry, and a restore
  then brings back the newer version. Creating the same version after a restore answers
  409.

**Documented.** The deleted list takes `order_by` `deleted_at`, `name` or `version` with
`order_asc`, and holds the versions the caller may read ("Permissions"). A restore needs
Create on the bundle. A restored version is unassigned, and its promotions do not come
back.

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
- The signing header is optional on promotion. A name that is no key pair answers 404
  `Key-pair <name> not found`.
- Stage names are compared with regard to case: `dev` is not `DEV`, on the request and on the
  read of the versions at a stage.
- A bundle of a project goes to that project's repositories only, and a bundle of no project
  only to repositories of no project.
- `included_source_paths` and `excluded_source_paths` are matched against the path inside the
  repository, without the repository, and an exclusion wins.
- A key in `excluded_repository_keys` that is no target is ignored, and the answer echoes it.
- `artifact_additional_properties` are echoed; a key the file already has takes the added
  values.
- Promotions of one version at the same time all complete: there is no refusal for a
  promotion in progress.
- A promotion makes a draft final before it looks at the stage, the targets and the
  conflicts, so a draft whose promotion is then refused stays final.

These refusals leave no record:

| Case | Answer |
|---|---|
| Body that is not JSON | 400 `An error has occurred while attempting to parse the sent JSON` |
| `operation` outside `copy` and `move` | 500 `Invalid promotion operation type: <value>` |
| `promotion_authorization_type` outside its values | 400 ``Bad request: [`Supported value for 'promotionAuthorizationType' are: {undefined, app_trust_authorized_promotion}`]`` |
| Version is `FAILED` | 400 `Invalid Release Bundle status: FAILED for promotion` |
| A key both included and excluded | 400 `Invalid included repository key: <key>; not assigned to stage: <stage>` |
| The source path patterns leave no file | 400 `Promotion needs at least 1 artifact to start -> Cannot promote with all contents excluded` |
| Stage not in the project's lifecycle | 400 `Stage: <name> is not a part of project: <key> lifecycle` (`default` with no project) |
| No stage | 400 `Parameter stage must be provided` |
| Repository not assigned to the stage | 400 `Invalid included repository key: <key>; not assigned to stage: <stage>` |
| Unknown version | 404 `Record not found, repository: release-bundles-v2, name: <name>, version: <version>` |
| Only repositories of another package type are named or assigned | 400 `Invalid target stage: <stage>; no repositories assigned` |

These leave a `FAILED` record with the text as its message. A request with `async=false` is
answered with them; one that does not wait is answered 200 and the record then ends
`FAILED`, except for the strategy, which is refused in both modes:

| Case | Answer |
|---|---|
| `overwrite_strategy` outside its values | 400 `Invalid promotion overwrite strategy type was provided: <value>` |
| Target holds other content at the path, `overwrite_strategy` absent, `disabled` or `latest` | 409 `Target artifact already exists, path: <repo>/<path>, can't be overwritten due to overwrite strategy: DISABLED` (or `LATEST`) |
| Caller may not write a target path | 403 `No permission to write an artifact in path: <repo>/<path>` |
| Caller may not annotate a target path that holds the file | 403 `Promotion blocked: user '<user>' lacks ANNOTATE permission on '<repo>/<path>'. Existing artifact properties would be cleared. Grant ANNOTATE permission or use an account with sufficient privileges.` |

- With `overwrite_strategy: all` the target file is replaced (201). That held when the
  replaced file had been placed by another version's promotion. The replaced file gets the
  property `promotion.overwrittenBy` with the value `<project key or default>/<name>:<version>`.
  The earlier promotions keep their rows with the SHA-256 they placed: their details and the
  read by path still list it.
- A target that already holds the same content is accepted (201) under every strategy, and
  its properties are replaced: afterwards it has the version's recorded properties and the
  added ones only. While the promotion stands that file is protected like a placed one (409).
- `?operation=move` copies to the new stage and removes the files the version's previous
  promotion placed. The source repository's files are not touched. The earlier promotion's
  record gets the status `MOVED`, in the lists and in its status read; its details list no
  file, the read by path does not list it, and it does not count as the current stage. All
  its files are taken, also when the source path patterns select fewer for the new stage.

Reads:

- `promotion/records/{name}/{version}` and `promotion/records/{name}`: `promotions[]` newest
  first with `status`, `repository_key`, `release_bundle_name`, `release_bundle_version`,
  `environment`, `stage`, `source_environment`, `service_id`,
  `created_by`, `created`, `created_millis`, `xray_retrieval_status` (`RECEIVED`); `total`,
  `limit` 1000, `offset`. Unknown name: 200, empty. `filter_by` is a prefix, with regard to
  case, of the version, the stage or the creator, and a trailing `*` is accepted. `order_by`
  takes `created`, `created_millis`, `created_by`, `environment`, `stage` and, on the list of
  a name only, `release_bundle_version`; another value answers 400
  ``Bad request: [`Supported values for the 'order_by' parameter include {created, created_millis, created_by, environment, stage, release_bundle_version}`]``,
  without the last value on the list of a version. `limit` and `offset` are refused as on the
  version lists.
- `promotion/records/{name}/{version}/{created_millis}`: `environment`, `stage`, `created_by`,
  `created`, `created_millis`, `artifacts[]` with the target `path`, `checksum`,
  `package_type`. It takes no window, and a `FAILED` promotion lists no file. Unknown: 404
  `Promotion record not found, repository: <repository>, name: <name>, version: <version>, created: <millis>`.
- `promotion/statuses/{name}/{version}/{created_millis}`: `{"status":"COMPLETED"}`, and
  `{"status":"FAILED","messages":[{"text":"<message>"}]}` for a failed one; unknown: 404
  `No audit record was found`; unknown version: 404
  `Record not found, repository: <repository>, name: <name>, version: <version>`.
- On both of those a `created` that is not a number answers 404 `Not Found`.
- `promotion/release-bundles-by-environment/{stage}` and `promotion/{repository path}`: an
  object with `promotions[]` (the reference describes an array), each entry holding
  `repository_key`, `release_bundle_name`, `release_bundle_version`, `environment`, `stage`,
  `created`, `created_millis`, `created_by` and `project_key` (`default` for a global
  bundle), and `offset` equal to the request's offset plus the number of entries returned; no
  `total` or `limit`. A `limit` of 0 or less answers 400
  ``Bad request: [`limit must be a positive number`]``. An unknown stage, and a path that is
  unknown, a folder or a repository, answer 200 with no entry. A caller without Read on a
  bundle does not get its entries, but JFrog's `offset` still counts them.

### Protection of promoted files

**Captured.** A file a promotion placed cannot be deleted or overwritten:

```json
{"errors":[{"status":409,"message":"The artifact <repo>/<path> is protected by Release Bundle v2 <name>:<version> and cannot be deleted directly. Delete that promotion."}]}
```

A deploy over it answers 409 with the same text prefixed
`org.artifactory.exception.CancelException: `. A source file that no promotion placed is not
protected.

**Captured**, on JFrog 7.184.0:

- A deploy of identical content is refused as other content is. When several promotions list
  the path, the text names the newest.
- A delete of a folder that holds such a file, or of a repository's whole content, answers 409
  `Undeploy of path: '<repository>/<path>' was canceled: ` followed by the delete text, and
  nothing is removed.
- Move and copy answer 409 in their own shape,
  `{"messages":[{"level":"ERROR","message":"…"}]}`. A move of the file carries the delete
  text. A move of a folder that holds one, and a copy or move onto one, identical content
  included, carry `Failed to <move or copy> from src=<repository>/<path> to target=/<repository>/<path>: `
  before the delete text.
- The missing right comes first where a file would be replaced or deleted: without Delete on it
  a deploy, a delete, and a copy or move onto it answer 403 and do not name the bundle. A move
  of the promoted file itself answers 409 whether the caller has Delete or not, and also when
  the target's patterns reject it. Here a move without Delete on its source answers 403, and a
  delete without it answers `Forbidden`, where JFrog says `Artifact deletion error: Not enough
  permissions to delete/overwrite all artifacts under '<repository>/<path>' (user: '<user>'
  needs DELETE permission).`
- A copy or move of a folder that reaches such a file stops there and keeps what it wrote before
  it, and its dry run answers 200. Here it writes nothing and the dry run answers 409
  ([research 02](02-artifactory-core-api-inventory.md#copy-and-move-refusals)).
- A copy from a promoted file, a copy into its folder beside it, and setting or deleting a
  property are allowed.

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

**Captured**, on JFrog 7.184.0, of a delete:

- It answers 204 with `async=false`. An unknown version answers as an unknown promotion, and
  a creation time that is not a number 404 `Not Found`. A `FAILED` record can be deleted.
- After `overwrite_strategy: all` two promotions list one path with different content.
  Deleting the older leaves the file; deleting the one that placed the present content
  removes it.
- Deleting a promotion made with `operation=move` leaves the earlier record `MOVED`, so the
  version has no current stage when no `COMPLETED` promotion is left.
- It needs Delete on the bundle, asked before the promotion is looked up: 403
  `No permission to delete a Release Bundle in path: <repository>/<name>`. When a file cannot
  be deleted JFrog leaves the record with the status `DELETION_FAILED`.

And of a rollback:

- `from_stage` and `from_environment` are both accepted; with neither, 400
  `Parameter from_stage must be provided`. Stage names are compared with regard to case.
- An unknown version, and a version without a promotion, answer 400
  `No promotions found to rollback Release Bundle: <repository>/<name>/<version>`; an
  `overwrite_strategy` outside `skip`, `all` and `latest` 400
  `Failed to rollback from <stage> Release Bundle: <repository>/<name>/<version>`.
- The body may be absent, which is `skip`. Without `async=false` the answer is 200 with the
  same body. A rollback to no stage answers empty strings in the two `rollback_to_` members.
- `latest` acts as `skip`: other content at a path the move took the file from stays, and the
  earlier promotion no longer lists the path. `all` replaces it, also when another version's
  promotion holds it, and the file gets `promotion.overwrittenBy`.
- The earlier record returns from `MOVED` to `COMPLETED`.
- It needs Read, Distribute and Delete on the bundle, refused in that order. When a file
  cannot be changed: 403
  `Failed to rollback from <stage> Release Bundle: <repository>/<name>/<version>`.

### Promotion evidence

**Captured.** Each promotion writes `promotion-<created millis>.json` under the storing
repository's `.evidence/<sha256>/<sha256 of release-bundle.json.evd>/`. After nine
promotions and seven creations the folder held nine files, all promotion records: creating a
version wrote no evidence file, although **Documented** pages say each create does. The record's fields
are in [46-evidence.md](46-evidence.md#storage-and-generated-evidence).

**Captured on JFrog 7.184.0.** The statement's `predicateType` is
`https://jfrog.com/evidence/promotion/v1`, and beside its subject and predicate it carries
`createdAt`, `createdBy` and `stage`. The envelope's `keyid` is the pair's name. The predicate:

```json
{
  "timestamp": "2027-01-01T10:00:00.000Z",
  "createdBy": "user",
  "serviceId": "jfrt@<id>",
  "baseUrl": "https://platform.example.com",
  "operationType": "COPY",
  "target": {
    "environment": "DEV",
    "includedRepositoryKeys": ["example-dev-local"],
    "excludedRepositoryKeys": [],
    "pathMappings": []
  },
  "mutable": false
}
```

`timestamp` is the promotion's `created`. Deleting a promotion removes its evidence file, and a
restored version has no promotions and no evidence.

### Evidence about a version

**Captured on JFrog 7.184.0.** Attaching evidence could not be observed: the licence of the
instance refused it.

- `POST /evidence/api/v1/evidence/prepare` with the subject type `release_bundle`,
  `release_bundle_name` and `release_bundle_version`: 200, `post_url` is the subject route of
  `<repository>/<name>/<version>/release-bundle.json.evd`, and the statement carries the
  version's current `stage`.
- Without the name or the version: 400
  `release_bundle_name and release_bundle_version are required for release_bundle subject type`.
- An unknown version and a draft: 404
  `File not found: <repository>/<name>/<version>/release-bundle.json.evd`.
- `GET /evidence/api/v1/entity/release-bundle-version/<name>/<version>` answers 200, also with
  the slash escaped and with `project=default`. An unknown version and a draft answer 200 with
  an empty list.
- An id that is not two segments: 400
  `release-bundle-version entity id must be {name}/{version}`.
- `repo` or `application`: 400 `use project= (or omit for default); repo and application are
  not allowed for entity type "release-bundle-version"`.
- The GraphQL search for the entity type `release-bundle-version` refuses the same scopes and
  ids with the same texts. Without an `entityId` it selects every version of the project, and an
  empty one is refused with `entity id must not be empty`. A caller without Read on the version
  gets `subject not found` and `data` is null.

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
  `Undefined environment '<name>' in the project '<key>'`. A repository of no project takes
  global stages only, and `<key>` is `default` there (decision 0013).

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

## Operations

The 52 operations P24 specifies: 42 Lifecycle operations and 8 stage and lifecycle
operations the reference documents, and two Lifecycle operations only the client calls.
**Documented** statuses are those the operation's reference page lists, as
`api/oracle-inventory.json` records them. "Captures add" holds a status the trial answered
that the page does not list; the sections above give the case. An empty cell means the
captures added none, which for distribution, export, import and the received reads is
because none could be captured.

| Operation | Route | Documented statuses | Captures add | Source |
|---|---|---|---|---|
| `getLifecycle` | `GET /access/api/v2/lifecycle` | 200, 401, 403, 404 |  | Documented: [getlifecycle-1](https://docs.jfrog.com/governance/reference/getlifecycle-1.md) |
| `updateLifecycle` | `PATCH /access/api/v2/lifecycle` | 200, 400, 401, 403, 404 |  | Documented: [updatelifecycle-1](https://docs.jfrog.com/governance/reference/updatelifecycle-1.md) |
| `getLifecycleStages` | `GET /access/api/v2/stages` | 200, 400, 401, 403, 404 |  | Documented: [getlifecyclestages](https://docs.jfrog.com/governance/reference/getlifecyclestages.md) |
| `createLifecycleStage` | `POST /access/api/v2/stages` | 201, 400, 401, 403, 404, 409 |  | Documented: [createlifecyclestage-1](https://docs.jfrog.com/governance/reference/createlifecyclestage-1.md) |
| `deleteLifecycleStage` | `DELETE /access/api/v2/stages/{stageName}` | 204, 401, 403, 404, 409 |  | Documented: [deletelifecyclestage-1](https://docs.jfrog.com/governance/reference/deletelifecyclestage-1.md) |
| `getLifecycleStage` | `GET /access/api/v2/stages/{stageName}` | 200, 401, 403, 404 |  | Documented: [getlifecyclestage](https://docs.jfrog.com/governance/reference/getlifecyclestage.md) |
| `updateLifecycleStage` | `PATCH /access/api/v2/stages/{stageName}` | 200, 400, 401, 403, 404, 409 |  | Documented: [updatelifecyclestage](https://docs.jfrog.com/governance/reference/updatelifecyclestage.md) |
| `renameLifecycleStage` | `POST /access/api/v2/stages/{stageName}/rename` | 200, 400, 401, 403, 404, 409 |  | Documented: [renamelifecyclestage](https://docs.jfrog.com/governance/reference/renamelifecyclestage.md) |
| `abortDistribution` | `PUT /lifecycle/api/v2/distribution/abort/{release_bundle_name}/{release_bundle_version}` | 202, 204, 401, 403, 404 |  | Documented: [abortdistribution](https://docs.jfrog.com/governance/reference/abortdistribution.md) |
| `distributeBundleVersion` | `POST /lifecycle/api/v2/distribution/distribute/{release_bundle_name}/{release_bundle_version}` | 200, 400, 401, 403, 404, 409 |  | Documented: [distributebundleversion](https://docs.jfrog.com/governance/reference/distributebundleversion.md) |
| `deleteExportArchive` | `DELETE /lifecycle/api/v2/distribution/export/delete/{release_bundle_name}/{release_bundle_version}` | 200, 401, 403, 404 |  | Documented: [deleteexportarchive](https://docs.jfrog.com/governance/reference/deleteexportarchive.md) |
| `getExportStatus` | `GET /lifecycle/api/v2/distribution/export/status/{release_bundle_name}/{release_bundle_version}` | 200, 400, 401, 403, 404 |  | Documented: [getexportstatus](https://docs.jfrog.com/governance/reference/getexportstatus.md) |
| `exportBundleVersion` | `POST /lifecycle/api/v2/distribution/export/{release_bundle_name}/{release_bundle_version}` | 202, 400, 401, 403, 404, 409 |  | Documented: [exportbundleversion](https://docs.jfrog.com/governance/reference/exportbundleversion.md) |
| `propagateSigningKey` | `POST /lifecycle/api/v2/distribution/key/propagate/{key_name}` | 200, 401, 403, 404 |  | Documented: [propagatesigningkey](https://docs.jfrog.com/governance/reference/propagatesigningkey.md) |
| `remoteDeleteDistribution` | `POST /lifecycle/api/v2/distribution/remote_delete/{release_bundle_name}/{release_bundle_version}` | 202, 401, 403, 404 |  | Documented: [remotedeletedistribution](https://docs.jfrog.com/governance/reference/remotedeletedistribution.md) |
| `getDistributions` | `GET /lifecycle/api/v2/distribution/trackers/{release_bundle_name}/{release_bundle_version}` | 200, 401, 403, 404 |  | Documented: [getdistributions](https://docs.jfrog.com/governance/reference/getdistributions.md) |
| `getDistributionDetails` | `GET /lifecycle/api/v2/distribution/trackers/{release_bundle_name}/{release_bundle_version}/{distribution_id}` | 200, 401, 403, 404 |  | Documented: [getdistributiondetails](https://docs.jfrog.com/governance/reference/getdistributiondetails.md) |
| `getPromotions` | `GET /lifecycle/api/v2/promotion/records/{name}` | 200, 401, 403, 404 |  | Documented: [getpromotions](https://docs.jfrog.com/governance/reference/getpromotions.md) |
| `getPromotionsByVersion` | `GET /lifecycle/api/v2/promotion/records/{name}/{version}` | 200, 401, 403, 404 |  | Documented: [getpromotionsbyversion](https://docs.jfrog.com/governance/reference/getpromotionsbyversion.md) |
| `createPromotion` | `POST /lifecycle/api/v2/promotion/records/{name}/{version}` | 200, 201, 400, 401, 403, 404, 409 |  | Documented: [createpromotion](https://docs.jfrog.com/governance/reference/createpromotion.md) |
| `deletePromotion` | `DELETE /lifecycle/api/v2/promotion/records/{name}/{version}/{created}` | none: no page | 200, 404 | Client: github.com/jfrog/jfrog-client-go `lifecycle/services/delete.go` |
| `getPromotionDetails` | `GET /lifecycle/api/v2/promotion/records/{name}/{version}/{created}` | 200, 401, 403, 404 |  | Documented: [getpromotiondetails](https://docs.jfrog.com/governance/reference/getpromotiondetails.md) |
| `getBundlesByEnvironment` | `GET /lifecycle/api/v2/promotion/release-bundles-by-environment/{environment}` | 200, 401, 403, 404 |  | Documented: [getbundlesbyenvironment](https://docs.jfrog.com/governance/reference/getbundlesbyenvironment.md) |
| `rollbackPromotion` | `POST /lifecycle/api/v2/promotion/rollback/{name}/{version}` | 200, 201, 401, 403, 404 | 400 | Documented: [rollbackpromotion](https://docs.jfrog.com/governance/reference/rollbackpromotion.md) |
| `getPromotionStatus` | `GET /lifecycle/api/v2/promotion/statuses/{name}/{version}/{created}` | 200, 401, 403, 404 |  | Documented: [getpromotionstatus](https://docs.jfrog.com/governance/reference/getpromotionstatus.md) |
| `getPromotionsByArtifact` | `GET /lifecycle/api/v2/promotion/{repositoryPath}` | 200, 401, 403, 404 |  | Documented: [getpromotionsbyartifact](https://docs.jfrog.com/governance/reference/getpromotionsbyartifact.md) |
| `updateBundleVersion` | `PATCH /lifecycle/api/v2/release_bundle` | 200, 400, 401, 403, 404 |  | Documented: [updatebundleversion](https://docs.jfrog.com/governance/reference/updatebundleversion.md) |
| `createBundleVersion` | `POST /lifecycle/api/v2/release_bundle` | 200, 201, 400, 401, 403, 404, 409 |  | Documented: [createbundleversion](https://docs.jfrog.com/governance/reference/createbundleversion.md) |
| `getBundleVersionExistence` | `GET /lifecycle/api/v2/release_bundle/existence/{name}/{version}` | none: no page | 200 | Client: github.com/jfrog/jfrog-client-go `lifecycle/services/is_exists.go` |
| `deleteAirGapExport` | `DELETE /lifecycle/api/v2/release_bundle/export/{name}/{version}` | 204, 400, 401, 403, 404, 500 |  | Documented: [deleteairgapexport](https://docs.jfrog.com/governance/reference/deleteairgapexport.md) |
| `triggerAirGapExport` | `POST /lifecycle/api/v2/release_bundle/export/{name}/{version}` | 202, 400, 401, 403, 404, 500, 501 |  | Documented: [triggerairgapexport](https://docs.jfrog.com/governance/reference/triggerairgapexport.md) |
| `getAirGapExportStatus` | `GET /lifecycle/api/v2/release_bundle/export/{name}/{version}/status` | 200, 400, 401, 403, 404, 500, 501 |  | Documented: [getairgapexportstatus](https://docs.jfrog.com/governance/reference/getairgapexportstatus.md) |
| `getBundleGroups` | `GET /lifecycle/api/v2/release_bundle/groups` | 200 |  | Documented: [getbundlegroups](https://docs.jfrog.com/governance/reference/getbundlegroups.md) |
| `importAirGapReleaseBundle` | `POST /lifecycle/api/v2/release_bundle/import` | 200, 400, 401, 403, 404, 409, 500 |  | Documented: [importairgapreleasebundle](https://docs.jfrog.com/governance/reference/importairgapreleasebundle.md) |
| `getBundleNames` | `GET /lifecycle/api/v2/release_bundle/names` | 200, 401, 403 |  | Documented: [getbundlenames](https://docs.jfrog.com/governance/reference/getbundlenames.md) |
| `getReceivedBundles` | `GET /lifecycle/api/v2/release_bundle/received` | 200, 401, 403 |  | Documented: [getreceivedbundles](https://docs.jfrog.com/governance/reference/getreceivedbundles.md) |
| `getReceivedBundleVersions` | `GET /lifecycle/api/v2/release_bundle/received/{release_bundle_name}` | 200, 401, 403, 404 |  | Documented: [getreceivedbundleversions](https://docs.jfrog.com/governance/reference/getreceivedbundleversions.md) |
| `deleteReceivedBundleVersion` | `DELETE /lifecycle/api/v2/release_bundle/received/{release_bundle_name}/{release_bundle_version}` | 200, 204, 400, 401, 403, 404 |  | Documented: [deletereceivedbundleversion](https://docs.jfrog.com/governance/reference/deletereceivedbundleversion.md) |
| `getReceivedBundleVersionArtifacts` | `GET /lifecycle/api/v2/release_bundle/received/{release_bundle_name}/{release_bundle_version}/artifacts` | 200, 401, 403, 404 |  | Documented: [getreceivedbundleversionartifacts](https://docs.jfrog.com/governance/reference/getreceivedbundleversionartifacts.md) |
| `getReceivedBundleVersionStatus` | `GET /lifecycle/api/v2/release_bundle/received/{release_bundle_name}/{release_bundle_version}/status` | 200, 401, 403, 404 |  | Documented: [getreceivedbundleversionstatus](https://docs.jfrog.com/governance/reference/getreceivedbundleversionstatus.md) |
| `getDeletedBundles` | `GET /lifecycle/api/v2/release_bundle/records/deleted` | 200, 400, 401, 403 |  | Documented: [getdeletedbundles](https://docs.jfrog.com/governance/reference/getdeletedbundles.md) |
| `getBundleVersions` | `GET /lifecycle/api/v2/release_bundle/records/{name}` | 200, 401, 403, 404 |  | Documented: [getbundleversions](https://docs.jfrog.com/governance/reference/getbundleversions.md) |
| `getBundleVersionLatest` | `GET /lifecycle/api/v2/release_bundle/records/{name}/latest` | 200, 400, 401, 403, 404, 500 |  | Documented: [getbundleversionlatest](https://docs.jfrog.com/governance/reference/getbundleversionlatest.md) |
| `deleteBundleVersion` | `DELETE /lifecycle/api/v2/release_bundle/records/{name}/{version}` | 200, 204, 400, 401, 403, 404 |  | Documented: [deletebundleversion](https://docs.jfrog.com/governance/reference/deletebundleversion.md) |
| `getBundleVersion` | `GET /lifecycle/api/v2/release_bundle/records/{name}/{version}` | 200, 400, 401, 403, 404 |  | Documented: [getbundleversion](https://docs.jfrog.com/governance/reference/getbundleversion.md) |
| `restoreBundleVersion` | `POST /lifecycle/api/v2/release_bundle/records/{name}/{version}/restore` | 201, 400, 401, 403, 404, 409 |  | Documented: [restorebundleversion](https://docs.jfrog.com/governance/reference/restorebundleversion.md) |
| `deleteBundleTag` | `DELETE /lifecycle/api/v2/release_bundle/records/{name}/{version}/tag` | 204, 401, 403, 404 |  | Documented: [deletebundletag](https://docs.jfrog.com/governance/reference/deletebundletag.md) |
| `setBundleTag` | `PUT /lifecycle/api/v2/release_bundle/records/{name}/{version}/tag` | 200, 403, 404 |  | Documented: [setbundletag](https://docs.jfrog.com/governance/reference/setbundletag.md) |
| `getBundlesByArtifact` | `GET /lifecycle/api/v2/release_bundle/search-by-artifact` | 200, 400, 401, 403, 500 |  | Documented: [getbundlesbyartifact](https://docs.jfrog.com/governance/reference/getbundlesbyartifact.md) |
| `getBundleVersionSignature` | `GET /lifecycle/api/v2/release_bundle/signatures/{name}/{version}` | 200, 400, 401, 403, 404, 500 |  | Documented: [getbundleversionsignature](https://docs.jfrog.com/governance/reference/getbundleversionsignature.md) |
| `getBundleVersionStatus` | `GET /lifecycle/api/v2/release_bundle/statuses/{name}/{version}` | 200, 400, 401, 403, 404, 500 |  | Documented: [getbundleversionstatus](https://docs.jfrog.com/governance/reference/getbundleversionstatus.md) |
| `finalizeBundleVersion` | `POST /lifecycle/api/v2/release_bundle/{name}/{version}/finalize` | 200, 401, 403, 404, 409 |  | Documented: [finalizebundleversion](https://docs.jfrog.com/governance/reference/finalizebundleversion.md) |

The reference pages name the stage in `/access/api/v2/stages/{stageName}` and its
`project_key` as parameters of the path, not of the operations; the route is the same
(**Captured**, "Stages and lifecycle").

## Permissions

**Documented.** Each operation's reference page states what it needs, in one sentence. The
pages are `https://docs.jfrog.com/governance/reference/<page>.md`.

| Page | Sentence |
|---|---|
| `createbundleversion` | "Requires Read permissions to source artifact repository paths; requires Read and Create permissions to the Release Bundles." |
| `updatebundleversion` | "Requires Read and Create permissions to the Release Bundles; requires Read permissions to source artifact repository paths." |
| `finalizebundleversion` | "Requires Read and Create permissions to the Release Bundles." |
| `getbundleversion`, `getbundleversionlatest`, `getbundleversions`, `getbundleversionsignature`, `getbundleversionstatus`, `getpromotions`, `getpromotionsbyversion`, `getpromotiondetails`, `getpromotionstatus`, `getpromotionsbyartifact` | "Requires Read permissions to the target Release Bundle path." |
| `getbundlenames` | "Requires Read permissions to Release Bundle paths. Forbidden Release Bundles are excluded from the results." |
| `getbundlegroups` | "Requires Read permissions to each target Release Bundle path. Release Bundles that are not permitted are excluded from the response." |
| `getbundlesbyartifact` | "Requires Read permissions to the Release Bundle paths." |
| `getbundlesbyenvironment` | "Requires Read permissions to the target Release Bundle paths." |
| `getdeletedbundles` | "Requires Read permissions on each listed Release Bundle. Unreadable versions are dropped from the response." |
| `setbundletag`, `deletebundletag` | "Requires Annotate permissions on the Release Bundle." |
| `deletebundleversion` | "Requires Delete permissions on the Release Bundle." |
| `restorebundleversion` | "Requires Create (write) permissions on the Release Bundle." |
| `createpromotion`, `rollbackpromotion` | "Requires Read and Promote permissions for the Release Bundles; requires Deploy/Cache permissions to target artifact repository paths." |
| `distributebundleversion` | "Requires permissions to distribute Release Bundles; requires destination permissions to the target Release Bundle path." |
| `abortdistribution`, `getdistributions`, `getdistributiondetails` | "Requires permissions to distribute Release Bundles." |
| `remotedeletedistribution` | "Requires permissions to delete Release Bundles; requires destination permissions to the target Release Bundle path." |
| `propagatesigningkey`, `deleteexportarchive` | "Requires Admin permissions." |
| `exportbundleversion`, `getexportstatus` | "Requires Release Bundle distribute permissions." |
| `triggerairgapexport` | "Requires Distribute permission on the Release Bundle path." It adds "License: Requires Enterprise+. Not available on Edge." |
| `getairgapexportstatus` | "Requires Read permission on the Release Bundle path." It carries the same licence line. |
| `deleteairgapexport` | "Requires Delete permission on the Release Bundle path. Allowed on Edge." |
| `importairgapreleasebundle` | "Requires Admin. Requires Write permission on the target Release Bundle path. Allowed on Edge." |
| `getreceivedbundles`, `getreceivedbundleversions`, `getreceivedbundleversionartifacts`, `getreceivedbundleversionstatus`, `deletereceivedbundleversion` | The page states no permission. |
| `createlifecyclestage-1`, `getlifecyclestages`, `getlifecyclestage`, `updatelifecyclestage`, `deletelifecyclestage-1`, `renamelifecyclestage` | "Requires Platform Admin privileges for global stages, or Project Admin privileges for the requested project" |
| `getlifecycle-1`, `updatelifecycle-1` | "Requires Platform Admin privileges for the global lifecycle, or Project Admin privileges for the requested project" |

**Documented**, `https://docs.jfrog.com/administration/docs/permissions`: the release bundle
actions of a permission target are Read, Annotate, Create, Delete, Distribute, Manage Xray
Data and Manage. There is no Promote action, although the promotion pages name one, and
**Captured** `include=permissions` returns a `promote` member ("Reads"), which is true
exactly when `distribute` is.

**Captured**, on JFrog 7.184.0. Promoting needs Read and Distribute on the release bundle,
not Create, both asked before the version is looked up: without Read 403
`No permission to read a Release Bundle in path: <repository>/<name>`, without Distribute 403
`No permission to distribute a Release Bundle in path: <repository>/<name>`. Each target path
needs write and annotate (the two 403 texts are under "Promotion"), and replacing other
content at one needs delete as well: 403
`No permission to overwrite an artifact in path: <repository>/<path>`. Deleting a promotion
needs Delete on the bundle. The owner replaced decision 79 with these rules, and added that a
rollback needs Read, Distribute and Delete on the bundle.

**Client.** `deletePromotion` and `getBundleVersionExistence` have no page, so no documented
sentence: github.com/jfrog/jfrog-client-go `lifecycle/services/delete.go` and
`lifecycle/services/is_exists.go`.

## Distribution, export and import

None of this section could be captured ("What the trial could not show"). Every answer here
is **[I]** when built (decision 74), and the ticket that builds it adds its rows to
"Artifactweave choices".

### Distribution through Lifecycle

**Documented**, the pages of "Operations".

| Operation | Request | Answer |
|---|---|---|
| `distributeBundleVersion` | `POST /lifecycle/api/v2/distribution/distribute/{name}/{version}`, body `auto_create_missing_repositories`, `distribution_rules[]` (`site_name`, `city_name`, `country_codes[]`), `modifications` (`default_path_mapping_by_last_promotion`, `mappings[]` of `input` and `output`) | 200 with `id` and `sites[]`; 400, 404, 409 |
| `getDistributions` | `GET …/distribution/trackers/{name}/{version}` | 200, an array of trackers: `distribution_tracker_friendly_id`, `type`, `release_bundle_name`, `release_bundle_version`, `storing_repository`, `status`, `distributed_by`, `created`, `finish_time`, `targets[]` |
| `getDistributionDetails` | `GET …/distribution/trackers/{name}/{version}/{distribution_id}` | 200 with `distribution_id`, `distribution_friendly_id`, `type`, `status`, `distributed_by`, `start_time`, `finish_time`, `duration`, `distribution_rules[]`, `sites[]`; 404 |
| `abortDistribution` | `PUT …/distribution/abort/{name}/{version}` | 202 with the trackers aborted, or 204 when there is nothing to abort |
| `remoteDeleteDistribution` | `POST …/distribution/remote_delete/{name}/{version}`, body `distribution_rules[]` | 202 with `id` and `sites[]` |
| `propagateSigningKey` | `POST …/distribution/key/propagate/{key_name}` | 200 with `status` and `details[]` |

**Client**, github.com/jfrog/jfrog-client-go `lifecycle/services/distribute.go`: `jf` sends
`dry_run`, `distribution_rules[]`, `auto_create_missing_repositories`, `priority`,
`modifications.mappings[]` and `include_evidence`, and then polls the tracker.
`lifecycle/services/remote_delete.go`: with rules it posts `remote_delete` and expects 202;
with no rule or site `*` it sends `DELETE …/release_bundle/records/{name}/{version}` with
`dry_run` and `distribution_rules[]` as a JSON body and expects 200 (decision 80).

### Distribution through the Distribution service

**Documented**, `https://docs.jfrog.com/artifactory/reference/<page>.md`. The eight
operations under `/distribution/api/v2/distribution` are specified already, in
`api/src/distribution`, and answer 501 until their tickets.

| Operation | Request | Answer |
|---|---|---|
| `distributeReleaseBundleV2Version` | `POST …/distribute/{name}/{version}`, body `dry_run`, `distribution_rules[]`, `auto_create_missing_repositories`, `priority`, `modifications`, `include_evidence`, `insecure_tls` | 200 with `id` and `sites[]`; 400, 409 |
| `getReleaseBundleV2DistributionTrackers` | `GET …/trackers/{name}/{version}` | 200, an array |
| `getDistributionStatusDetailsByTrackerId` | `GET …/trackers/{name}/{version}/{distribution_tracker}` | 200 with `distribution_id`, `type`, `status`, `priority`, `distributed_by`, `started`, `edge_nodes[]` |
| `updateReleaseBundleV2DistributionPriority` | `PUT …/trackers/{name}/{version}/{distribution_tracker}/priority`, body `priority`, `distribution_rules[]` | 200 with the tracker's ids, `priority` and `edges[]`; 400, 404 |
| `abortReleaseBundleV2Distribution` | `PUT …/abort/{name}/{version}` | 202 or 204 |
| `remoteDeleteReleaseBundleV2Distribution` | `POST …/remote_delete/{name}/{version}`, body `dry_run`, `distribution_rules[]`, `auto_create_missing_repositories`, `priority` | 200 or 202, with `id` and `sites[]` |
| `propagatePublicSigningKey` | `POST …/key/propagate/{key_name}` | 200 with `report` |
| `getPublicSigningKeyForDistribution` | `GET …/key/{key_name}` | 200, the public key as text |

### Export

Two families write an archive of a version.

**Documented**, the one `jf release-bundle-export` calls:

| Operation | Request | Answer |
|---|---|---|
| `exportBundleVersion` | `POST /lifecycle/api/v2/distribution/export/{name}/{version}`, body `modifications` | 202; 400, 404, 409 |
| `getExportStatus` | `GET …/distribution/export/status/{name}/{version}` | 200 with `status`, `relative_download_url`, `download_url`, `exported_by`, `exported_at`; 404 |
| `deleteExportArchive` | `DELETE …/distribution/export/delete/{name}/{version}` | 200; 404 |

**Client**, github.com/jfrog/jfrog-client-go `lifecycle/services/export.go`: `jf` reads
`status`, `relative_download_url` and `download_url`, and downloads the archive from the
second.

**Documented**, the air-gap family:

| Operation | Request | Answer |
|---|---|---|
| `triggerAirGapExport` | `POST /lifecycle/api/v2/release_bundle/export/{name}/{version}` | 202 with `export_id`; 400, 404, 500, and 501 on an edge |
| `getAirGapExportStatus` | `GET …/release_bundle/export/{name}/{version}/status` | 200 with `status` (`STARTED`, `IN_PROGRESS`, `COMPLETED`, `FAILED`, `NOT_TRIGGERED`), `message`, `relative_download_url`, `download_url` |
| `deleteAirGapExport` | `DELETE …/release_bundle/export/{name}/{version}` | 204; 400, 404, 500 |

### Import

**Documented.**

| Operation | Request | Answer |
|---|---|---|
| `importReleaseBundleVersion` (`https://docs.jfrog.com/artifactory/reference/importreleasebundleversion.md`) | `POST /artifactory/api/release/import`, the archive as `application/octet-stream` | 202; 400, 500 |
| `getReleaseBundleVersionImportStatus` | `GET /artifactory/api/release/import/{name}/{version}/status` | 200 with `status` and `message`; 404 |
| `importAirGapReleaseBundle` | `POST /lifecycle/api/v2/release_bundle/import?project=`, a multipart form with `file`, the archive, and an optional `options` part: `mode` (`path_mapping` or `unpromoted`), `path_mappings[]`, `auto_create_missing_repositories` | 200 with `name`, `version`, `project_key`, `mode`; 400, 404, 409, 500 |

The first two exist in `api/src/artifactory/paths-releasebundles.yaml` and serve v1 archives
today. **Client**: `jf release-bundle-import` posts the first and expects 202 ("Clients").

### Received versions

**Documented.** What an edge holds after a distribution or an import.

| Operation | Request | Answer |
|---|---|---|
| `getReceivedBundles` | `GET /lifecycle/api/v2/release_bundle/received`, with `source_project_key`, `pattern`, `order_by`, `order_asc`, `offset`, `limit` | 200 with `release_bundles[]` and `total` |
| `getReceivedBundleVersions` | `GET …/received/{name}` | 200 with `versions[]` and `total`; 404 |
| `getReceivedBundleVersionArtifacts` | `GET …/received/{name}/{version}/artifacts` | 200 with `artifacts[]` and `total`; 404 |
| `getReceivedBundleVersionStatus` | `GET …/received/{name}/{version}/status` | 200 with `status` and `messages[]`; 404 |
| `deleteReceivedBundleVersion` | `DELETE …/received/{name}/{version}`, with `async` | 200 with `message` while the delete continues, 204 when `async=false`; 400, 404 |

**Captured**: the list answers 200 `{"release_bundles":[],"total":0}` on an instance that
received nothing ("What the trial could not show").

## Webhooks

**Documented**, `https://docs.jfrog.com/integrations/docs/webhook-event-types`, and
**Captured** on 7.184.0 (2027-01-01) through a custom webhook whose payload is `{{json .data}}`.

| Domain | Event types | `data` members on the page | Further members, captured |
|---|---|---|---|
| `release_bundle_v2` | `release_bundle_v2_started`, `release_bundle_v2_failed`, `release_bundle_v2_completed` | `repository_key`, `release_bundle_name`, `release_bundle_version`, `created` | `created_by`, `project_key`, `draft`; `message` in a failed event |
| `release_bundle_v2_promotion` | `release_bundle_v2_promotion_started`, `release_bundle_v2_promotion_failed`, `release_bundle_v2_promotion_completed` | `repository_key`, `release_bundle_name`, `release_bundle_version`, `environment`, `created`, `created_millis` | `created_by`, `project_key`; `message` in a failed event |

The page says a subscription to these domains can be scoped to a project from 7.125.3.
Both samples on it are broken JSON. Captured of the members:

- `created` is UTC with milliseconds and `Z`, and `created_millis` a JSON number. In a
  promotion's event both are the promotion's. There is no `stage` member.
- `project_key` is `default` for a bundle of no project, and `draft` is a boolean.
- `message` is the text of the error, such as
  `Release Bundle source artifact not found: libs-local:none.txt`.
- The captured template sorts the members, so their order in a predefined webhook's body is
  not known.

What is sent, **Captured**, and sent here too (PRO-04,
[#2848](https://github.com/weaveplatform/artifactweave/issues/2848)). The capture replaces
ruling R27, by which drafts and restores were silent:

| Change | Events |
|---|---|
| A version is created | `release_bundle_v2_started` when it is recorded, `release_bundle_v2_completed` when its files are in place. A request that waits has caused both before it is answered. |
| A create fails and leaves a `FAILED` version | `release_bundle_v2_started`, then `release_bundle_v2_failed` |
| A draft is created | `release_bundle_v2_started` with `draft` true. One that fails also sends `release_bundle_v2_failed` with `draft` true. |
| A draft is updated | none |
| A draft is made final | `release_bundle_v2_started` and `release_bundle_v2_completed` with `draft` false. Their `created` is the time of the finalize; the record and the statement keep the draft's. |
| A version is promoted | `release_bundle_v2_promotion_started`, then `release_bundle_v2_promotion_completed` or `release_bundle_v2_promotion_failed`, alike for both values of `async`. A move sends the same two, and nothing for the promotion it marks `MOVED`. |
| A draft is promoted | the two events of its finalize, then the two of the promotion |
| A promotion is refused and leaves a `FAILED` record | `release_bundle_v2_promotion_started`, then `release_bundle_v2_promotion_failed` |
| A promotion or a create is refused without a record | none |
| A deleted version is restored | `release_bundle_v2_completed` alone, with the creation time the version had |
| A version or a promotion is deleted, a promotion is rolled back | none |

JFrog does not keep the order of a start and a failure between two subscriptions.

```json
{"repository_key":"release-bundles-v2","release_bundle_name":"app","release_bundle_version":"1.0.0","created":"2026-12-17T10:00:00.000Z","created_by":"alice","project_key":"default","draft":false}
{"repository_key":"release-bundles-v2","release_bundle_name":"app","release_bundle_version":"1.0.0","environment":"DEV","created":"2026-12-17T10:00:00.091Z","created_millis":1797501600091,"created_by":"alice","project_key":"default"}
```

These are the `data` objects of the two domains, in the envelope every predefined webhook has.
`selectedReleaseBundles` is a map from the storing repository's key to bundle names
(**Client**, the Terraform provider: `{"release-bundles-v2": ["fixture-bundle"]}`), and
`selectedEnvironments` a list of stages. **Captured** of the criteria:

- Bundle names and stages are compared with regard to case. A stage in another case is
  accepted and never matches.
- A repository key with an empty list of names is accepted (201) and matches nothing.
- `release_bundle_v2` with neither `anyReleaseBundle` true nor a `selectedReleaseBundles`
  entry is 400 `invalid input: bundles criteria cannot be empty., Misleading criteria
  structure. Reason: bundles criteria cannot be empty.`
- `release_bundle_v2_promotion` with an empty `selectedEnvironments` is 400 `invalid input:
  promotion criteria cannot be empty or contains null value., Misleading criteria structure.
  Reason: promotion criteria cannot be empty or contains null value.`
- `includePatterns` or `excludePatterns` in a `release_bundle_v2` subscription, also as empty
  lists, answer 500 `failed to parse validation errors: json: cannot unmarshal object into
  ValidationError.errors.0 of type string`. That is a fault around a refusal and is not
  copied: artifactweave accepts both and applies them to the bundle's name.

A subscription stored with empty criteria before they were refused is still read, and matches
nothing.

## GraphQL

**Documented**, `https://docs.jfrog.com/integrations/docs/release-lifecycle-management-graphql`.

- The query is `releaseBundleVersion.getVersion(name, version, repositoryKey, projectKey)`,
  sent to `POST /onemodel/api/v1/graphql`; `name` and `version` are required. It needs Read
  on the release bundle.
- The repository: with neither argument it is `release-bundles-v2`; `projectKey` alone gives
  `<projectKey>-release-bundles-v2`; `repositoryKey` alone gives that repository, and the page
  derives the project from its name; when both are sent they must agree, or the request is
  rejected. An empty or `default` `projectKey` is ignored.
- The version has `createdBy`, `createdAt`, `artifactsConnection(where: {hasEvidence}, first,
  after)`, `evidenceConnection(first, after)` and `fromBuilds`.
- An artifact has `path`, `name`, `sha256`, `sourceRepositoryPath`, `packageType`,
  `packageName`, `packageVersion`, `size`, `properties` (`key`, `values`) and its own
  `evidenceConnection`.
- A build has `name`, `number`, `startedAt`, `repositoryKey` and `evidenceConnection`.
- A page holds 100 entries by default and at most.

**Captured on JFrog 7.184.0**, by introspection and by queries:

| Type | Members |
|---|---|
| `Query` | `releaseBundleVersion: ReleaseBundleVersionQueries!` |
| `ReleaseBundleVersionQueries` | `getVersion(repositoryKey: String, projectKey: String, name: String!, version: String!): ReleaseBundleVersion` |
| `ReleaseBundleVersion` | `createdBy: String`, `createdAt: Date`, `artifactsConnection(first: Int, after: Cursor, where: ReleaseBundleVersionArtifactWhereInput): ReleaseBundleVersionArtifactConnection`, `evidenceConnection(first: Int, after: Cursor, where: ReleaseBundleVersionToEvidenceWhereInput): EvidenceConnection`, `fromBuilds: [ReleaseBundleVersionBuild!]` |
| `ReleaseBundleVersionArtifactWhereInput` | `hasEvidence: Boolean` |
| `ReleaseBundleVersionToEvidenceWhereInput`, `ReleaseBundleVersionArtifactToEvidenceWhereInput`, `ReleaseBundleVersionBuildToEvidenceWhereInput` | `includeRevoked: Boolean = false` |
| `ReleaseBundleVersionArtifactConnection` | `edges: [ReleaseBundleVersionArtifactEdge!]`, `pageInfo: PageInfo!`, `totalCount: Int!` |
| `ReleaseBundleVersionArtifactEdge` | `node: ReleaseBundleVersionArtifact`, `cursor: Cursor` |
| `ReleaseBundleVersionArtifact` | `path: String`, `name: String`, `sha256: Sha256`, `sourceRepositoryPath: String`, `packageType: String`, `packageName: String`, `packageVersion: String`, `size: Int`, `properties: [ReleaseBundleVersionArtifactProperty!]`, `evidenceConnection(first: Int, after: Cursor, where: ReleaseBundleVersionArtifactToEvidenceWhereInput): EvidenceConnection` |
| `ReleaseBundleVersionArtifactProperty` | `key: String`, `values: [String]` |
| `ReleaseBundleVersionBuild` | `name: String`, `number: String`, `startedAt: Date`, `repositoryKey: String`, `evidenceConnection(first: Int, after: Cursor, where: ReleaseBundleVersionBuildToEvidenceWhereInput): EvidenceConnection` |

`EvidenceConnection`, `PageInfo` and the scalars are those of the
[evidence queries](46-evidence.md#graphql). None of the three `evidenceConnection` fields takes
`orderBy`.

- Every refusal is HTTP 200 with the field `null` and an error whose `extensions` are
  `"serviceName": "jfevd"` and `"code": "DOWNSTREAM_SERVICE_ERROR"`. The evidence queries answer
  the same two.
- The repository is chosen as documented. An empty `repositoryKey` is ignored like an empty
  `projectKey`. Keys of two projects:
  `repositoryKey and projectKey refer to different projects`. An unknown key, that of an unknown
  project and `<projectKey>-application-versions`: `Repository <key> not found`.
- An empty `name`: `subject path contains invalid path segments`.
- Without Read on the version:
  `no read permission for the repository: <repository>, path: <name>/<version>`, whether or not
  the version exists.
- An unknown version and a FAILED one are `null` with an error. A draft is returned.
- A cursor of the artifacts is the base64 of a word, a colon and a count, as in the client's
  `artifact:0`. The word is not checked, and an empty cursor is the start. Anything else:
  `failed parsing pagination cursor`. Past the end `hasNextPage` is false and `hasPreviousPage`
  true.
- `fromBuilds` is `null` for a version without builds.
- `edges` of `artifactsConnection` was `null` for every version that has files. That is a fault
  and is not copied; the order and the values of a file's members were not seen.

**Client.** `jf evd get --release-bundle` asks for the version's evidence, its artifacts with
`hasEvidence: true` from the cursor `artifact:0`, each with `evidenceConnection(first: 0)`, and
`fromBuilds` with the evidence of each.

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

## Decisions taken with the owner

| # | Decision |
|---|---|
| 73 | P24 serves the release bundle queries over GraphQL as well as REST |
| 74 | Distribution to edges, both export families and import are built from the documented and client facts, each answer marked **[I]** |
| 75 | Both export and import families are built, on one archive engine |
| 76 | No qualification record: each task carries its proof in CI |
| 77 | A promotion record omits `xray_retrieval_status` until P26; `promotion_authorization_type: app_trust_authorized_promotion` is refused with 400 naming P25 |
| 78 | A path supplied by two sources is resolved as captured: the later-deployed file by default, 400 and a FAILED version with `conflict_resolution=manual` |
| 79 | Promoting needs Read and Distribute on the release bundle, write and annotate on each target path, and delete on a target path to replace other content; rolling back needs Read, Distribute and Delete on the bundle, and deleting a promotion needs Delete on it (replaced after the capture on JFrog 7.184.0) |
| 80 | A version delete that carries distribution rules removes the version from the matching edges and keeps the source's version **[I]** |
| 81 | A deleted version is kept for the trash can's retention period, then purged **[I]** |
| 82 | The five Distribution v1 key operations decision 0023 gave to P24 are not planned |

The numbers continue the owner decisions of earlier phases. Captured behaviour is followed
as seen: unenforced stage order, protection of promoted files, the storing repository's
refusals, and stages and environments as one record.

## Artifactweave choices

The register of rulings R13 and R44: every answer P24 gives that no 7.x source settles.
Each row is also listed on [#216](https://github.com/weaveplatform/artifactweave/issues/216).
The ticket that chooses an answer adds its row here; the answers decision 74 makes **[I]**
come with the DST tickets that build them, and distribution evidence with DST-02b.

| Point | Rule | Source | Ticket |
|---|---|---|---|
| Bytes of a statement and its envelope | The statement is written as compact JSON with its members in the order of the example in "What a version is", a subject's properties ordered by key, and every empty list as `[]`. The envelope is compact JSON with `payload`, `payloadType`, `signatures` in that order and one signature. JFrog's stored spacing is not known; the order is fixed so that two instances write equal bytes for equal input. | [I] | [RB-01](https://github.com/weaveplatform/artifactweave/issues/2839) |
| Sources other than `ARTIFACTS` in a statement | Only an `ARTIFACTS` source was captured. An `AQL` source holds the query as sent in `aql`. A `BUILDS` source holds `builds`, each with `buildName`, `buildNumber`, `buildRepository`, `buildStarted` (UTC, as `2026-12-30T19:20:00.000+0000`) and the `sha256` of its build-info document. A `RELEASE_BUNDLES` source holds `releaseBundles`, each with `releaseBundleName`, `releaseBundleVersion` and `repositoryKey`. A `PACKAGES` source holds `packages`, each with `packageName`, `packageVersion`, `packageType` and `repositoryKey`. Each has `upstreamSourceIds`, always empty. | [I] | [RB-01](https://github.com/weaveplatform/artifactweave/issues/2839) |
| Key pair that cannot sign a release bundle | RSA and GPG key pairs sign. A pair of another type answers 400 `Key-pair <name> of type <type> cannot sign a Release Bundle`, a GPG pair whose key has expired 400 `Key-pair <name> has expired`, and a pair whose stored key fails to sign (a wrong stored passphrase, unreadable key text) 400 `Key-pair <name> cannot sign a Release Bundle`. Each text names the pair alone. | [I] | [RB-01](https://github.com/weaveplatform/artifactweave/issues/2839) |
| Contents of the default key pair | The pair created on first use has no passphrase, its key's user ID is `default-lifecycle-key`, and the key has no encryption subkey. Type, size, expiry and alias are captured ("Signing"). | [I] | [RB-01](https://github.com/weaveplatform/artifactweave/issues/2839) |
| Signature read without the file | `GET /lifecycle/api/v2/release_bundle/signatures/{name}/{version}` answers the stored bytes of `release-bundle.json.evd` unchanged. For a caller with Read, a version without the file answers 404 `Path not found: <repository>/<name>/<version>/release-bundle.json.evd`: the text is captured on the record read ("Reads"), its use here is the choice. | [I] | [RB-01](https://github.com/weaveplatform/artifactweave/issues/2839) |
| Caller refused by a Lifecycle operation | Read on the bundle is asked before anything is looked up, so the refusal is the same for a version that exists and one that does not: 403 for a user without the permission, 401 for a request without a user (anonymous access included), the split the other routes of this server make. | [I] | [RB-01](https://github.com/weaveplatform/artifactweave/issues/2839) |
| Envelope a receiver refuses | An envelope is trusted only when its one signature verifies against the trusted key stored under its `keyid`, and that key's type alone decides the algorithm. No signature, more than one, another `payloadType`, an unknown `keyid`, a GPG signature made by another trusted key and a trusted key that is neither RSA nor GPG are refused. | [I] | [RB-01](https://github.com/weaveplatform/artifactweave/issues/2839) |
| Members of a create body that are not known | They are ignored: a body with an unknown member creates the version as if it were absent. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Refusals of a create's form that were not captured | Each follows the captured form ``Bad request: [`…`]`` with 400: no version, `The 'release_bundle_version' must be non-null`; a version that is not `^\w[\w\-.+]*$`, `Release Bundle version must begin with a {letter \| _ \| digit} and consist of {letters \| _ \| . \| - \| + \| digits}`. All are checked before anything is read or written, so none leaves a FAILED version. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |

| Repository that cannot be a source | A named file of a repository that is not local or federated, or that stores release bundles, answers 400 `Invalid source artifact: <repository>/<path>; only local and federated repositories can be a source` to a caller who may read in that repository, and as a missing file to one who may not. A file an AQL source selects from such a repository is refused with the same text as one failing source; a remote's cached file is named `<remote>-cache/<path>`. The rule is documented; the text and its use for AQL are the choice. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Empty `artifacts` list | 404 `Source artifacts not found`, the captured answer of an AQL source that matches nothing. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Answer with `fail_fast=false` | Captured ("Several failures"), with these choices where the capture is silent or is not followed. Failures of different statuses answer under the first one's status, each entry with its own. A missing file or build ends the check at the first one in the request's order and is answered alone, dropping what was collected before it: JFrog told the last of several missing files of one source by path order, and a missing build in preference to a missing file named before it, and neither is copied. Every other failure is collected: a source version that is missing or a draft, a wrong checksum, a repository that cannot be a source, a package, an entry of a build found as no file, a linked file of a manifest, a query and a collision. `fail_fast` and `is_remote_delete_by_distribution` are read as the captured booleans are. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Collision of two source files | Two files collide when their package type and path are equal. A file named twice from one repository with the same content is one file. When the creation times are equal, automatic resolution keeps the one named later. Two new files of different content always resolve so, where JFrog answered 400 in half of the runs. A file of a release bundle source has no creation time and loses to a repository's file. Manual resolution names first the repository automatic resolution would keep (ruling R32). | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Sources of a create that does not wait | Sources are resolved, as the caller, before the 200 of a create without `async=false`: a refusal of the sources is the request's answer, and only the copy of the files is left to the queue. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| `dry_run=true` on a create | The body is captured ("Create", "Dry run"). What it leaves is the choice: it checks the form, the permission, the key pair, the sources and the filters and writes nothing: no version, FAILED or other, no storing repository and no key pair. It does not report an unknown project. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840), [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Create in a project that does not exist | 404 `Project '<key>' does not exist`, the text the repositories API gives an unknown project. Nothing is recorded. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Create with a `repository_key` that is not the scope's own | A `repository_key` other than `release-bundles-v2`, or `<project>-release-bundles-v2` for the request's project, is used only when it is already a local or federated repository that stores release bundles; it is never created. Otherwise 404 `Release Bundles repository <key> not found`. The key of the scope's own repository held by another kind (the FND-03 row) answers 409 `Repository <key> exists and cannot store this Release Bundle`. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| What a refused create leaves behind | The storing repository and the default key pair are made on first use before the version is recorded, each in a transaction of its own. A create that is refused afterwards (other than a dry run) leaves them, and for a refusal of its sources the captured FAILED version. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Copy of a version's files that cannot finish | A source file whose content is no longer stored when the copy runs fails the version: FAILED with `Release Bundle source artifact content is no longer stored: <repository>/<path>`, and the files already copied are removed. A copy that still fails on the queue's last attempt marks the version FAILED with the failure's text. A FAILED version can be deleted and then created again. A create with `async=false` whose copy fails answers 500 and leaves the version STARTED for the queue, or FAILED when content was gone. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| `tag` in the answer of a create | The captured body has no `tag`; a create that sets one answers with `tag` added, and one that sets none answers the captured body. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Cleanup policy without criteria | An empty or incomplete cleanup `searchCriteria` answers 400, not JFrog's 500 ("Cleanup policies"): the contract is mirrored, not its bugs. | [I] | [CLN-01b](https://github.com/weaveplatform/artifactweave/issues/2856), [CLN-02](https://github.com/weaveplatform/artifactweave/issues/2858) |
| Create over a failed version | A failed create leaves a FAILED version that answers 409 to a new create until it is deleted. | [I] | [RB-02](https://github.com/weaveplatform/artifactweave/issues/2840) |
| Build source: which run, and where it is read | Without `build_started` the latest run of the number is taken. `build_started` is read in the build-info form `yyyy-MM-dd'T'HH:mm:ss.SSSZ` or as epoch milliseconds; any other value answers 400 ``Bad request: [`Invalid 'build_started': <value>`]``. A `build_repository` names the project whose builds are read, whatever `?project=` says; without one the request's project is read. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Build source that cannot be used | A build or run that does not exist, a `build_repository` that is no project's build-info repository and a build the caller may not read all answer the captured 404 of a missing build ("Several failures"), where the repository is the one the request names or the one its project implies, and a `build_started` that was sent is told in the build-info form, in UTC, which was not observed. A run with an artifact, or with `include_dependencies` a dependency, that has checksums and is found as no file the caller may read answers 404 `Release Bundle source artifact not found: <name>/<number>:<artifact name or dependency id>`. A run that yields no file, and an empty `builds` list, answer 404 `Source artifacts not found`. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Files of a build source | They are found as a build promotion finds them (decision 0014). An entry without checksums is skipped, as there. A second entry for a file another entry of the run already gave, as two modules that list one artifact are, adds nothing and fails nothing. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Build document of a version | The document of each build is copied to `builds/<build repository>/<name>/<number>-<started millis>.json` after the version's files and before it is COMPLETED, by the SHA-256 the `BUILDS` source records. A document whose content is no longer stored fails the version as a file's does. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Release bundle source | The files are those the source version recorded, in its order, each with its source repository, checksum, properties and package; its build documents are not carried over, and a manifest among them is not resolved again. A version that does not exist, one that is not COMPLETED and one the caller may not read all answer the captured 404 `Input source not found: <repository>/<name>/<version>`, except a draft the caller may read, which answers the captured 400 ("Drafts"). An entry's repository is its `repository_key`, else the storing repository of its `project_key` or, as the JFrog CLI sends it, `project`, else the global one. An empty `release_bundles` list answers 404 `Source artifacts not found`. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Package source | The files are those the package index links to the version the package's lead file belongs to, in the repository that holds the lead file, so a virtual repository gives its member's files. When the lead file belongs to several versions the one spelled as the request spells it is taken, else the first. A lead file of no indexed version is the package alone. The stored rows carry the name and version as the index spells them; the statement's source keeps the request's. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Package source that cannot be used | A package that is not found, a repository that does not exist and a package with a file the caller may not read answer 404 `Release Bundle source package not found: <repository_key>:<name>/<version>`. A `package_type` that is not the type of the repository holding the package answers 400 `Invalid source package: <repository_key>:<name>/<version>; repository package type is <type>`, told only once the package was found there. A package type without a lead file answers 400 `Invalid source package: <repository_key>:<name>/<version>; package type <type> cannot be a source`. A package in a remote repository's cache is refused as a file of that repository is. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Entries of a source without a required member | 400 in the captured form: ``Bad request: [`The '<member>' must be non-null`]`` for `build_name`, `build_number`, `package_name`, `package_version`, `package_type`, a package's `repository_key`, and a source bundle's `release_bundle_name` and `release_bundle_version`. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| `sources` beside `source_type` | A body with `sources` and also `source_type` or `source` answers 400 ``Bad request: [`Only one of 'sources' and 'source_type' may be given`]``; an empty `sources` list answers 400 ``Bad request: [`The 'sources' must not be empty`]``. An entry of `sources` with an unknown or missing `source_type` answers the captured 400 of an unknown `source_type`. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Manifest resolution | A `manifest.json` or `list.manifest.json` of a docker, oci or helmoci repository, supplied by any source but another release bundle, brings its config and layers and, for a list, each platform manifest with its own, placed right after it under the same `sourceId`. The skip flags are captured ("Create"). A linked file that is missing, or that the caller may not read, answers 404 `Release Bundle source artifact not found: <repository>:<path it would have>`. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Collision with a file of a release bundle source | A release bundle source records no deployment time for its files, so under automatic resolution a file from a repository wins over a release bundle source's file of the same package type and path from another repository, and of two such files of release bundle sources the one named later is kept. The same holds within one repository when the contents differ, as when two versions recorded a file before and after it changed; manual resolution then names that repository twice. | [I] | [RB-03](https://github.com/weaveplatform/artifactweave/issues/2841) |
| Read by a caller without Read | Each of the nine reads and tag operations asks Read before it tells anything. One that names a bundle answers 403 for a version that exists and one that does not (ruling R41). The names, the groups and the search answer 401 without a user, 403 to a user who may read none of the repository's names, and otherwise leave out what the caller may not read. A group is shown to a caller with Read on its name, and counts every version of it. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Checks of a read's parameters | A refused parameter answers its 400 before the permission is asked, so the answer does not depend on the caller. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Record read without `limit` | Every file from `offset` on is written, a store page at a time. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Record of a version that is not finished | A `STARTED` or `DELETING` version answers its files as a completed one does; only `FAILED`, unknown and deleted versions answer the captured 404. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Parts of the version list that were not tried | `release_status=TRUSTED_RELEASE` matches nothing. Under `promotion_created` a version never promoted comes last in both directions. A `*` at a tag value's end never matches a version without a tag. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Filters of the latest version | `tag` and `release_status` narrow the versions the latest is taken from, as documented, where the capture showed them ignored; `filter_by`, `order_by` and `order_asc` do not apply. A `STARTED` version is passed over as a draft is. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Groups: range, event and order | `from` and `to` (RFC 3339 or epoch milliseconds) keep the groups with a version whose event time is in the range, where the capture showed them ignored; a value that is neither answers 400 ``Bad request: [`Invalid '<parameter>': <value>`]``. `event` picks the time: `CREATED` the creation, `UPDATED` and `FINALIZED` the last update, `PROMOTED` the latest promotion, and `DISTRIBUTED` matches nothing until distribution records a time; without `event` it is the creation. `order_by=release_bundle_version_latest` orders by the latest version as text. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Search by a file | A `FAILED` version is left out. A version is not found by where a promotion placed its files. `sort` wins over `order_by` and `order_asc`, and a value whose direction is neither `asc` nor `desc` gets the refusal of a value in another form. `origin` of a version created here is `source` and of a received one `target`; `project_key` is the storing repository's project, `default` when none. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Tag: members and permission | Members other than `tag`, as the JFrog CLI's `exist`, are ignored. A tag operation needs Annotate, asked again when the tag is written. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Properties of a version's signed statement | The storage API's property set and delete, and the property part of a metadata `PATCH`, are open on `release-bundle.json.evd` of a `COMPLETED` version to a caller with Read and Annotate on the release bundle; the artifact permission on the storing repository is not asked (ruling R10). Without Read the answer is 403 for any version, asked before the file is looked up; an unknown version, a `FAILED` one and a draft are then 404, having no such file, and a version that is `STARTED` or `DELETING` 400 `Properties can be set only on a completed Release Bundle version`. The file's download statistics stay under the artifact permission, and an AQL `properties.update` stays refused. | [I] | [RB-04](https://github.com/weaveplatform/artifactweave/issues/2842) |
| Protected file in a policy run | Cleanup policies, archive policies and trash operations skip a file a promotion placed and report it: a policy run records it as skipped. | [I] | [CLN-03](https://github.com/weaveplatform/artifactweave/issues/2857) |
| Deleting a whole repository | Deleting a whole repository is allowed and removes its promoted files. For a storing repository it drops its versions, promotions and protection. | [I] | [CLN-03](https://github.com/weaveplatform/artifactweave/issues/2857), [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Limits on stages | Stages and environments are one record in the existing `environments` table, and the existing limits on environments stay. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Edge on peer protocol 1.3 | v2 distribution entries need peer protocol minor 1.4. An edge on 1.3 is not a valid v2 target: its tracker site fails with a clear message. | [I] | [DST-02b](https://github.com/weaveplatform/artifactweave/issues/2851) |
| Version delete with distribution rules | A `DELETE /lifecycle/api/v2/release_bundle/records/{name}/{version}` that carries a `distribution_rules` body removes the version from the matching edges, keeps the source's version and answers 200 (decision 80). | [I] | [DST-03](https://github.com/weaveplatform/artifactweave/issues/2852) |
| Retention of a deleted version | A deleted version is kept for the trash can's retention period (`TrashRetentionDays`, default 14), whether or not the trash can is enabled, then purged (decision 81). A pass every hour purges what is due, so a version goes within an hour of its retention running out, and a retention of zero purges at the next pass. A purged version answers the captured 404 to a restore, and its content is collected when nothing else refers to it. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Known path, method it does not take | A known `/lifecycle` path sent a method it does not take answers the 404 `404 page not found` an unknown path does ("Reads"), not 405. | [I] | [FND-01](https://github.com/weaveplatform/artifactweave/issues/2833) |
| Project of a `repository_key` | A request's project is its `project` parameter. It is never derived from `repository_key`, since a project key may hold a hyphen; a handler that needs the repository's project reads it from the repository. | [I] | [FND-01](https://github.com/weaveplatform/artifactweave/issues/2833) |
| Class of a federated storing repository | A bundle's permissions are asked of its storing repository as a local repository, whatever its class: a federated storing repository is judged as a local one, so a target on any local repository covers it. | [I] | [FND-02](https://github.com/weaveplatform/artifactweave/issues/2834) |
| Settings of the global storing repository | `release-bundles-v2`, created on first use, takes the settings captured for a project's: local, `releasebundles`, layout `simple-default`, not indexed by Xray; it has no project and no environment. | [I] | [FND-03](https://github.com/weaveplatform/artifactweave/issues/2835) |
| First use of a storing repository by several callers | The storing repository is created in a transaction of its own, before the caller opens one. A caller whose create finds the key taken reads the winner's repository in a new transaction and uses it. | [I] | [FND-03](https://github.com/weaveplatform/artifactweave/issues/2835) |
| Key of a storing repository held by another kind | A repository of the key that is local or federated, `releasebundles` and of the project asked for (none for the global one) is used as it is. Any other holder (a generic repository, or one of another project or of none) answers 409. | [I] | [FND-03](https://github.com/weaveplatform/artifactweave/issues/2835) |
| Folder create and folder delete in a storing repository | A folder create answers as the captured deploy does. A folder delete, of an empty folder too, answers as the captured file delete does, before any item is looked at. | [I] | [FND-03](https://github.com/weaveplatform/artifactweave/issues/2835) |
| Path in the delete refusal | Both places of `<path>` in the captured delete text are the repository key, `/` and the path of the request. | [I] | [FND-03](https://github.com/weaveplatform/artifactweave/issues/2835) |
| Property delete and AQL property update in a storing repository | Both answer as the captured property set does: 400 `Forbidden to create properties in Release Bundles repository`. | [I] | [FND-03](https://github.com/weaveplatform/artifactweave/issues/2835) |
| Copy in and move with a storing repository | A copy into a storing repository and a move in either direction answer as the captured copy out does. A move out gets the transfer's text, not the delete's. | [I] | [FND-03](https://github.com/weaveplatform/artifactweave/issues/2835) |
| Deleting `release-bundles-v2` | Deleting the global storing repository answers 200 and removes its content, as the captured delete of a project's does: neither key is a protected repository. | [I] | [FND-03](https://github.com/weaveplatform/artifactweave/issues/2835) |
| One key space for cleanup policies | Cleanup policy keys are one key space across the package, build and release bundle policies (ruling R29). Creating a policy with a key a policy of another type holds answers the same 409 as a duplicate of its own type. | [I] | [CLN-01a](https://github.com/weaveplatform/artifactweave/issues/2855) |
| Subject removed with paths kept | A release bundle version or build run removed with paths left in place is recorded with reason `removed_with_kept_paths`, and its report row names the kept paths after the reason (ruling R46). | [I] | [CLN-01a](https://github.com/weaveplatform/artifactweave/issues/2855) |
| Report of a subject run | A release bundle or build run's downloaded report keeps the six package columns, one row per version or build run: `repository` is the storing or build-info repository, `path` is `<name>/<version>` (bundle name and version, or build name and number), `size` the bytes its removal frees, `sha256` empty, then the outcome and the reason. Its summary's target carries only `includeAllProjects` and `projectsIncluded`, and its criteria only `createdBefore`. | [I] | [CLN-01a](https://github.com/weaveplatform/artifactweave/issues/2855) |
| Trailing slash on the stage list | `/access/api/v2/stages/` answers as `/access/api/v2/stages` does. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Stage list without a project | Without `project_key` the list is the global stages. `scope=global` and `category` filter it, `DEV` and `PROD` included, and `scope=project` is `[]`. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| `scope=global` with a project | With `project_key`, `scope=global` keeps only the global stages. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Unknown list filter | An unknown `scope` or `category` answers 400 `Error occurred when parsing the json input`, as an unknown category in a body does. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Repositories of a stage | Without `project_key`, `repositories` and `total_repository_count` cover every repository that names the stage, whatever its project. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Times of a stage without any | `DEV` and `PROD`, and an environment stored before stages had times, show the time the installation was seeded as `created` and `modified`. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Category `release` | A create or update with the category `release` answers 400 ``Stage category `release` is not enabled``: `PROD` is the only release stage. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| One stage more than the limit | 400 `at most 10 global environments may exist` or `at most 10 project environments may exist`, the texts of the environment operations. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Unknown project of a stage | An unknown `project_key` answers 404 ``Could not find project `<key>` ``. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Change of `DEV` or `PROD` | An update, rename or delete answers 400 ``Stage `<name>` is built in and can not be modified``. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Delete of an assigned stage | A stage a repository or a role names, a project's role included, cannot be deleted (Documented: [Delete a Custom Environment](https://docs.jfrog.com/administration/docs/delete-a-custom-environment)). The text is the choice: 409 ``Stage `<name>` is assigned to repository `<key>` and can not be deleted``, or `to role`, with the first found. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Who manages stages | A platform administrator manages global stages, and an administrator of the project its own, reads included, as on the environment operations. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Stage of category `none` | A repository may name a stage of category `none`. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Global stage with a project's prefix | A stage created without `project_key` is global, whatever its name starts with. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Global stage through a project | An update, rename or delete of a global stage with a `project_key` answers the 404 of an unknown stage, so a project administrator cannot change it. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Update that changes no category | A PATCH without `category` answers the stage unchanged. One whose `name` is another name answers 400 `Stage/Environment name can not be changed by an update. name: <name>`. | [I] | [STG-01](https://github.com/weaveplatform/artifactweave/issues/2836) |
| Trailing slash on the lifecycle | `/access/api/v2/lifecycle/` answers as `/access/api/v2/lifecycle` does, for `GET` and `PATCH`. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Default and empty lifecycle | A lifecycle that was never set reads as `DEV` then `PROD`, the global one too. One set to an empty list is stored and reads as `PROD` alone. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Body without `promote_stages` | A lifecycle change without the member, or whose body is not a JSON object, answers 400 `Error occurred when parsing the json input`. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Members beside `promote_stages` | `categories` and a body `project_key` are ignored: the query names the project. `release_stage` may be absent, empty or `PROD`; another stage answers 400 ``Release stage `<name>` can not be assigned; the release stage is `PROD` ``. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| `none` stage in a lifecycle | 400 ``Can not assign stage `<name>` with type `none` to lifecycle category `promote` ``. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Project stage in the global lifecycle | 404 ``Could not find stage `<name>` ``: the global lifecycle takes global stages only. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| First fault of a lifecycle | The stages are checked in the order given, and the first at fault gives the answer. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Name in the 409 of a stage in a lifecycle | ``Stage `<name>` is used in lifecycles and can not be modified`` prints the stage's name where JFrog prints an internal identifier. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Category of a stage in a lifecycle | A change of its category answers the 409 of a rename; the category it has already is no change. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Environment operations on a stage in a lifecycle | The v1 rename and delete refuse as well, with 400 `environment "<name>" is used in a lifecycle: in use`, the status they give an environment in use. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Lifecycles of a stage without a project | Without `project_key`, `used_in_lifecycles` holds every project whose lifecycle names the stage, the default ones included, in ascending order. The global lifecycle has no key and adds none. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Who manages a lifecycle | A platform administrator the global one, and an administrator of the project its own, reads included. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Lifecycles and Access Federation | A lifecycle is each member's own. An environment that a federated change deletes leaves the lifecycles that name it. | [I] | [STG-02](https://github.com/weaveplatform/artifactweave/issues/2837) |
| Filter matching that was not captured | `package_name`, `package_version` and `sha256` are compared whole and with regard to case; the name and version are those of the package the file belongs to in its source. In a `path`, `?` is one character of a segment, and a pattern of slashes alone matches nothing. A member the schema does not know is ignored, so an object with such members alone matches every file, as `{}` does. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Unsigned document of a draft | `release-bundle.json.draft` is compact JSON with the captured members in the captured order. `sourceIds` is always filled. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Key pair of a draft | A create of a draft checks the pair its header names and creates none. An update reads no header, as captured. A finalize signs with the pair its header names, or else the pair the draft's create named, or else the default pair, which it creates when it is not there. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Finalize that does not wait | A finalize answers once the statement is signed and stored; the version is `STARTED` until the queue has copied every file, then `COMPLETED`, where JFrog's first status read already said `COMPLETED`. With `async=false` it is `COMPLETED` when the request is answered. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Copy of a draft's files | The files of a draft are copied when they are added, by the queue or before the answer with `async=false`, so a source deleted while the draft is open is held. A draft whose copy cannot finish becomes FAILED as a version does ("Copy of a version's files that cannot finish"). | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Update and finalize at once | An update or a finalize waits up to 30 seconds for a draft another request holds, and then answers 409 `Release Bundle <repository>/<name>/<version> is being updated` and changes nothing. The draft is taken twice: first alone, to check it, and again to change it. The sources are resolved in between, so they hold no lock. The limit is on each taking of the draft: a request that holds it is not cut off. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Answer and effect of an update | `added_artifacts_count` is in the answer of an update with `async=false`, as captured, and of a dry run. `dry_run=true` resolves the sources, meets the held files and writes nothing, where JFrog added the files. With `fail_fast=false` every collision with a held file is an entry of the answer, as captured, also on a dry run and for a collision with `conflict_resolution=manual`. `updated` is the time of the draft's last change, so an update that adds nothing answers the earlier one. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Refusals of an update's and a finalize's form that were not captured | An entry of `add_sources` is checked as an entry of a create's `sources`. The order is: the body, the name, the version, `add_sources`, its entries, `filters`, `conflict_resolution`. A create's `conflict_resolution` other than the two answers the text captured on the update. All come before the permission is asked. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Caller of an update or a finalize | Both need Read and Write on the bundle, as a create does, asked before anything is looked up, so the refusal is the same for a draft and for a version that does not exist. An update's sources are read as the caller: one the caller may not read answers as one that is not there. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Held file against a new one with no order | When a held file and a new one of the same content were created at the same instant, the new one is kept, as among a create's own sources. A held file that came from a release bundle source has no creation time and loses to a repository's file. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Draft in a dry run of a create | A dry run whose source is a draft answers the captured 400 and records nothing, as every refused dry run. | [I] | [RB-05](https://github.com/weaveplatform/artifactweave/issues/2843) |
| Delete of a version that is being copied | A delete of a `STARTED` version answers 400 `Invalid status: STARTED for Release Bundle deletion`, with or without `async`: the text and status captured for `DELETING`, which was not observed for `STARTED`. The status does not last: the copy ends the version as `COMPLETED` or `FAILED`. | [I] |
| Delete that the queue gives up on | The queue tries a delete that was not waited for ten times, and stops at once on a failure that cannot pass. The version then gets back the status it had before the delete, and the failure is logged, so that it does not stay `DELETING`, which no request could end: a new delete is accepted and is tried anew. What JFrog does with a delete that cannot finish was not observed. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Version during a delete that is not waited for | The version reads `DELETING`, as captured, with its files in place, until the queue has removed it; it is listed as deleted only then, and it stays in the version list until then. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Form of a delete | The body is not parsed, as captured, so a delete that carries `distribution_rules` deletes the version on this instance, and `is_remote_delete_by_distribution` is read as a boolean and not acted on, until DST-03 serves the delete from edges (decision 80). A body over the limit on a management request's size is still refused with 413. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| What is kept of a deleted version | A `COMPLETED` version is kept whole: its record, its file rows, the properties of its signed statement, and a hold on the content of each file, of the statement and of each build-info document, so that garbage collection keeps the content with no file left. Only the newest deleted version of a name and version is kept, as captured; the content that only an older one held is released when it is replaced. A `COMPLETED` version whose signed statement is no longer in its folder is deleted without being kept, since nothing could be restored from it. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Caller of the deleted list | The list needs a signed-in user and answers the deleted versions that user may read, as documented, with `total` counting those alone. A user who may read none gets an empty list and not 403, although the reference lists 403 for the operation. A parameter's form is checked before the caller. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Caller of a delete and of a restore | Delete, and Create for a restore, are asked on the bundle before anything is looked up, and again inside the transaction, so a caller without the permission is refused with 403 for a version that is there and for one that is not alike. Both also need Read, as every operation on a bundle does. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Restore that is interrupted | A restore records the version `STARTED`, puts its statement and documents back, copies its files as a create does and answers when the version is `COMPLETED`. The deleted version and its holds go in the transaction that completes it. If the request ends before that, the queue finishes the copy, and until then the version reads `STARTED` and is still listed as deleted. Content that was lost all the same fails the version as it fails a create. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Deleted storing repository | Deleting a storing repository forgets, in the same transaction, its versions with their files, promotions and promoted-file rows and its deleted versions, whose holds are released. A file one of its promotions placed in another repository stays there, unprotected (ruling R38). A storing repository made again under the key starts empty. | [I] | [RB-06](https://github.com/weaveplatform/artifactweave/issues/2844) |
| Promotion: refusals not captured | `operation` outside `copy` and `move` answers 400 with JFrog's text, where JFrog answers 500. A version that is `STARTED` or `DELETING` answers the 400 captured for `FAILED`, with its own status. `promotion_authorization_type: app_trust_authorized_promotion` answers 400 `AppTrust authorized promotions are not supported yet (planned for P25)` (decision 77). The signing key is checked before the stage, and a key of a type that cannot sign answers as on a create. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Promotion: targets | Repositories of package type `releasebundles` and `buildinfo` are never targets. A target repository that is gone when the files are placed fails the promotion with `Target repository <key> does not exist`. The rights on the target paths and the content there are looked at file by file in the order of the statement, and for each file repository by repository in the order of the keys, by the request and by the work alike, so the first refusal is the same in both. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Promotion: rights on a target path | Write and annotate are asked on every target path, also one that holds nothing, by the owner's replacement of decision 79; the capture left the empty path unsettled. They are asked of the caller when the request is made, in both modes, and the work that places the files asks nobody. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Promotion: same content at a target | The file is listed by the promotion as not placed, so that it outlives the promotion, unless a live promotion that placed it still holds it. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Promotion: failure | A promotion whose work fails for good ends `FAILED` with the cause as its message; its rows are dropped and the files it placed removed, the version's stage stays, and content an `all` replacement overwrote is not put back. A failure no retry clears (other content at a target, content the blob store no longer holds, a target that refuses the file) fails it at once; any other failure fails it after the last attempt of the work queue. A request that waits is answered 409 with the first message of a promotion that failed in the work, and a server error while the queue goes on when the work met a fault. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Promotion: move without an earlier promotion | A move of a version that has no `COMPLETED` promotion is a copy. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Promotion of a draft | The work of the promotion runs the copy of the draft's files itself, so a request that waits does not depend on the queue. A copy that fails leaves the version `FAILED`, fails the promotion with the version's message and places nothing. A version another request is still creating is refused as `STARTED`. The promotion's record names the key pair that signed the statement: the request's, or else the draft's own. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Promotion: creation time | Two promotions of one version in the same millisecond get creation times one millisecond apart, since the time names the record. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Promotion lists: what was not captured | An unknown version answers 200 with an empty list, as an unknown name does. `include` takes a comma separated list, of which `messages` adds the messages of a promotion that has any. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Reads that name no bundle | `promotion/release-bundles-by-environment/{stage}` and `promotion/{repository path}` take a `limit` of 1000 when none is sent and refuse none as too large. Their `offset` counts only entries the caller may read, where JFrog's also counts hidden ones and so tells how many there are. On the read by stage `order_by` is accepted and not read, and `order_asc` orders by the promotion's time. A path whose first segment is `records`, `statuses`, `rollback` or `release-bundles-by-environment` and that is none of those operations answers the router's 404, since no repository can be told from the word. | [I] | [PRO-01](https://github.com/weaveplatform/artifactweave/issues/2845) |
| Protection: which row holds a file | A row protects its path while its promotion is `COMPLETED` or `STARTED`, no move took the file, no later promotion replaced it, and the file still has the SHA-256 the row names. A `STARTED` promotion protects what it has placed so far. A caller who may not replace or delete the file is refused for the missing permission first, as captured except for the source of a move ([#2883](https://github.com/weaveplatform/artifactweave/issues/2883)). | [I] | [PRO-02](https://github.com/weaveplatform/artifactweave/issues/2846) |
| Protection: what the server writes itself | An index or metadata file that a format derives is rewritten and removed without asking, as the consequence of a write that was admitted; a client's own deploy over it is refused. An archive that Nix holds at `nar/` until its narinfo is published is a client's upload and no derived file: when a promotion holds it, the publication succeeds and leaves it there beside the copy in the store path's folder. A format's cleanup, such as Maven's of old unique snapshots, leaves a promoted file and removes the others. A format's move of one reports it as not moved. | [I] | [PRO-02](https://github.com/weaveplatform/artifactweave/issues/2846) |
| Protection: federation | A change that arrives from a federation member is applied to a promoted file, so that the members cannot diverge (ruling R22). | [I] | [PRO-02](https://github.com/weaveplatform/artifactweave/issues/2846) |
| Protection: other paths to a file | A restore from the trash can over a promoted file is refused with the deploy text. An archive policy cannot take one out of its path: the whole unit stays. A package manager's delete or publish answers the same 409 in the envelope of its route, also where the format itself never replaces a published file. | [I] | [PRO-02](https://github.com/weaveplatform/artifactweave/issues/2846) |
| Promotion delete: refusals and effect | Delete on each path that is removed is asked as well: 403 `No permission to delete an artifact in path: <repository>/<path>`. The delete is one transaction, so a refusal changes nothing and the status `DELETION_FAILED` does not occur. A promotion that is `STARTED` answers 409 `Promotion of Release Bundle <repository>/<name>/<version> is in progress`. The rows of earlier promotions that the deleted promotion's move marked go with it, and folders it emptied are removed. | [I] | [PRO-02](https://github.com/weaveplatform/artifactweave/issues/2846) |
| Rollback: refusals and effect | The latest promotion is the newest `COMPLETED` one. When a newer promotion to the requested stage is still `STARTED`, 409 as on a delete; one to another stage is no reason to refuse. Write is asked on each path a file is put back at, and write and delete where it replaces other content, with the captured 403. Only what the reversed move itself took is put back. A repository that was deleted since gets nothing back, and the earlier promotion no longer lists its paths. Like a delete it is one transaction, finished before the answer. | [I] | [PRO-02](https://github.com/weaveplatform/artifactweave/issues/2846) |
| Evidence about a version: where it may go | Only a version's signed statement takes evidence. Any other path of a storing repository answers 400 `Evidence can be attached only to the release-bundle.json.evd of a Release Bundle version`, and so does a free entity scoped to a storing repository. Reads of such a path are an empty list. | [I] | [PRO-03](https://github.com/weaveplatform/artifactweave/issues/2847) |
| Evidence about a version: drafts and unknown versions | A create about a draft answers 400 `Evidence cannot be added to a draft Release Bundle` (that a draft takes none is **Documented**). A create about a version that does not exist answers the 404 of the route: `File not found: <repository>/<path>` by subject, `subject not found` by entity. | [I] | [PRO-03](https://github.com/weaveplatform/artifactweave/issues/2847) |
| Evidence about a version: permissions | The release bundle permissions on the statement's path: Read to read and to prepare, Read and Annotate to create, Read and Delete to revoke, as for every other subject. A caller without them is refused with 403 before the version is looked up, so the answer is the same for a version that does not exist (ruling R41). | [I] | [PRO-03](https://github.com/weaveplatform/artifactweave/issues/2847) |
| Promotion evidence: predicate | `operationType` is `MOVE` for a move. `baseUrl` is the configured base URL, and an empty string without one. | [I] | [PRO-03](https://github.com/weaveplatform/artifactweave/issues/2847) |
| Promotion evidence: signing | The pair the promotion's record names signs. When it has been deleted since, `default-lifecycle-key` does. A promotion whose evidence cannot be signed or stored fails. | [I] | [PRO-03](https://github.com/weaveplatform/artifactweave/issues/2847) |
| Promotion evidence: judgement | The record carries a stored flag that only the server sets. It stays `verified: false` when the pair's key becomes a trusted key, and a revocation that is undone keeps it so (ruling R42). `provider_id: jfrog` from a client gives no such standing. Evidence that another federation member generated gets no record here, since a member's word may not exempt a document from judgement. | [I] | [PRO-03](https://github.com/weaveplatform/artifactweave/issues/2847) |
| Promotion evidence: removal | A rollback and a delete of the promotion remove it in their own transaction. The delete of a version removes all evidence about it, attached and generated, at once. A promotion that a move superseded keeps its evidence with its record. | [I] | [PRO-03](https://github.com/weaveplatform/artifactweave/issues/2847) |
| Webhooks: order of the members | The documented members come first, in the page's order, then `created_by`, `project_key`, `draft` and `message`. The capture shows which members there are and not their order. | [I] | [PRO-04](https://github.com/weaveplatform/artifactweave/issues/2848) |
| Webhooks: patterns of `release_bundle_v2` | The include and exclude patterns are accepted and applied to the bundle's name, as the build domain applies them to a build's. JFrog answers 500 to them (captured), a fault that is not copied. | [I] | [PRO-04](https://github.com/weaveplatform/artifactweave/issues/2848) |
| Webhooks: `message` | The text the request was or would be answered with. A fault of the server, whose own text may name a path on disk or a database statement, is sent as `Release Bundle <repository>/<name>/<version> could not be created` or `Promotion of Release Bundle <repository>/<name>/<version> failed`; the record keeps the cause. A long text is cut so that the event stays within 32 KiB, which a webhook can still send; the record and the answer keep all of it. | [I] | [PRO-04](https://github.com/weaveplatform/artifactweave/issues/2848) |
| Webhooks: a restore that fails | Nothing is sent, since no event said that it began. | [I] | [PRO-04](https://github.com/weaveplatform/artifactweave/issues/2848) |
| Webhooks: a storing repository that changes project | The events of its versions go to the subscriptions of the project the repository belongs to now, as the rights on them do, whether the project changed through the projects API (attach, detach, or the deletion of the project), an update of the repository, a configuration received from a federation member or `config apply`. In no project, they go to subscriptions of no project alone. The change is not refused. Events sent before it are not sent again. | [I] | [PRO-04](https://github.com/weaveplatform/artifactweave/issues/2848) |
| GraphQL: version that is not found | `Release bundle version <name>/<version> not found`, for an unknown version and one that is STARTED, FAILED or being deleted. JFrog's text names an internal path of another service. An empty `version` is refused as an empty `name` is. | [I] | [GQL-01](https://github.com/weaveplatform/artifactweave/issues/2859) |
| GraphQL: key that is no storing repository's | `Repository <key> not found`, decided from the key alone, so the answer does not tell whether another repository has it. A server without release bundles v2 refuses every version with `Release bundles are not supported by this server`. | [I] | [GQL-01](https://github.com/weaveplatform/artifactweave/issues/2859) |
| GraphQL: order and cursors of artifacts | By path, then source repository, then package type, compared byte by byte. The cursor of an entry is the base64 of `artifact:<n>`, `n` being how many entries of the same query come up to and including it. | [I] | [GQL-01](https://github.com/weaveplatform/artifactweave/issues/2859) |
| GraphQL: members of an artifact | `path` is the path in the source repository, `name` its last segment and `sourceRepositoryPath` `<source repository>/<path>`. `properties` is an empty list for a file without one. A `size` of 2 GiB or more is an error on that field, because an `Int` has 32 bits. | [I] | [GQL-01](https://github.com/weaveplatform/artifactweave/issues/2859) |
| GraphQL: evidence of an artifact | The evidence about the source path with the SHA-256 the version holds, newest first, as far as the caller may read it. `first: 0` is a page of 100. | [I] | [GQL-01](https://github.com/weaveplatform/artifactweave/issues/2859) |
| GraphQL: `hasEvidence` | `true` keeps the files with evidence the caller may read that is not revoked, and `false` the others. It is decided before the page is cut, and `totalCount` counts what it keeps. | [I] | [GQL-01](https://github.com/weaveplatform/artifactweave/issues/2859) |
| GraphQL: evidence inside evidence | `subject.evidenceConnection` is refused inside each of the three `evidenceConnection` fields, as it is in a search. | [I] | [GQL-01](https://github.com/weaveplatform/artifactweave/issues/2859) |
| GraphQL: cost of a query | The reads of a version, its files, its builds and their evidence count towards the 250 of one request, with one for each 100 files `hasEvidence` decides. The evidence of a page or group of files is read together and costs one for every started 100 records, and the records answered from it one for every started 100 of them over the whole request; together they may have 10,000 records. Past these limits the evidence queries' message answers. So `hasEvidence` is refused on a version with more than 24,900 files, and on a smaller one whose files have much evidence: the query `jf` sends about a version with 100 files and five builds is answered for up to about 80 evidence records per file, or about 60 with the predicates. | [I] | [GQL-01](https://github.com/weaveplatform/artifactweave/issues/2859) |
