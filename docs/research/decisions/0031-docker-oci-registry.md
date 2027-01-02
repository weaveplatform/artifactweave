# 0031: Docker and OCI registry protocol and storage layout

Status: Accepted (2026-12-14)

Implementation status (2026-12-14): **implemented in P6 (Done 2026-10-16)** ([Build status](../../implementation/plan.md#build-status)).
Remote reads were implemented in P9 (Done 2026-10-22, [P9 sign-off](../../testing/phase9-signoff.md)). For virtual behaviour delivered in P10, the Build status reads “Implementation delivered; qualification in progress” ([P10 sign-off](../../testing/phase10-signoff.md)).
P19 owns the outstanding Artifactory comparisons on [#216](https://github.com/weaveplatform/artifactweave/issues/216), P26 owns Xray scanning, P28 owns the remaining Docker settings, and P41 owns broader native-client qualification.

Checked against: **Artifactory 7.161.32** on 2026-10-17 ([research 23 section 12](../23-docker-oci-registry.md#12-artifactory-7x-check), [#341](https://github.com/weaveplatform/artifactweave/issues/341)); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

## Context

Docker, `crane`, `oras`, `cosign` and Helm's OCI support speak the OCI Distribution
Specification, which grew out of the Docker Registry HTTP API V2. Artifactory serves it for
its `docker`, `oci` and `helmoci` repositories and stores each image as files in the
repository tree, which the JFrog CLI then reads with AQL and the storage API. Decision
[0003](0003-repository-model.md) fixes how a request reaches a repository and decision
[0005](0005-authentication-and-tokens.md) the registry token; this decision fixes what the
registry answers and how an image is stored. [Research 23](../23-docker-oci-registry.md)
holds the facts, and its section numbers are cited below as R23.

## Decision

### Packages and protocol version

The registry's HTTP layer is `internal/artifacts/ecosystem/docker/http`: the routes of
decision 0003, the token challenge, the protocol handlers and the error envelope, mounted
before the generated servers (decision
[0002](0002-spec-first-flat-crud-handwritten-item-paths.md)). The storage layout, manifest
parsing and validation, the properties set on manifests and the package-index hooks are
`internal/artifacts/ecosystem/docker`, which never imports the router in `internal/app`.
Upload sessions and the items they finish are `internal/artifacts/core/registry`: they
store items through the item service, which imports `internal/artifacts/core/format`, so a
format package cannot hold them without an import cycle. One code path serves the `docker`,
`oci` and `helmoci` package types.

The target is OCI Distribution Specification **v1.1.1**, the latest release, and its
conformance suite at the same tag. `end-4c`, `end-7b` and `end-14`, which exist only on the
specification's `main`, are served as below without being claimed.

### Operations and errors

A registry path is matched from its end. After the repository, the last segments are one
of `manifests/<reference>`, `blobs/<digest>`, `blobs/uploads/`, `blobs/uploads/<id>`,
`tags/list` or `referrers/<digest>`, and everything before them is `<name>`:
- `<name>` must match the specification's grammar, or the answer is 400 `NAME_INVALID`.
- A path that is no registry operation answers 404 with `UNSUPPORTED`.
- Every response carries `Docker-Distribution-API-Version: registry/2.0`.

Every registry error uses the specification's envelope,
`{"errors":[{"code","message","detail"}]}` with `Content-Type: application/json`, and sends
each code with the reference registry's status (R23 1.3):

| Code | Status | Code | Status |
|---|---|---|---|
| `BLOB_UNKNOWN` | 404 | `NAME_INVALID` | 400 |
| `BLOB_UPLOAD_INVALID` | 404, or 416 for an out-of-order chunk | `NAME_UNKNOWN` | 404 |
| `BLOB_UPLOAD_UNKNOWN` | 404 | `SIZE_INVALID` | 400, or 413 for a manifest over the limit |
| `DIGEST_INVALID` | 400 | `UNAUTHORIZED` | 401, with the challenge, or 403 for a permission refusal (below) |
| `MANIFEST_BLOB_UNKNOWN` | 400 | `DENIED` | 403 |
| `MANIFEST_INVALID` | 400 | `UNSUPPORTED` | 405, or 404 for an unknown operation |
| `MANIFEST_UNKNOWN` | 404 | `TOOMANYREQUESTS` | 429 |

Registry handlers send only these fourteen codes, with one exception, `TAG_INVALID` for the
reserved tag below; the other legacy schema-1 codes and the reference registry's
`RANGE_INVALID` are not. `message` is a short English sentence, and `detail`, when present,
names what failed (the digest, the tag, the expected and actual sizes). Four codes carry
7.x's own text:
- `MANIFEST_UNKNOWN` answers `"message":"The named manifest is not known to the registry."`
  with `"detail":{"manifest":"<image>"}`, the image as the client named it, without the tag
  ([a KB article on 7.146.10](https://jfrog.com/help/r/artifactory-404-manifest-unknown-when-retrieving-docker-manifests-from-an-artifactory-remote-repository-using-curl),
  [RTFACT-25069](https://jfrog.atlassian.net/browse/RTFACT-25069),
  [RTFACT-30468](https://jfrog.atlassian.net/browse/RTFACT-30468)). A manifest the `Accept`
  header leaves out answers the same body, as RTFACT-25069 shows. One asked for by digest,
  read or deleted, names the digest in place of the image (`"sha256:<hex>"`), as captured on
  JFrog 7.184.0 (amended 2027-01-01). **[I]** On the
  repository-path method that name begins with the repository key: the KB article's request
  to `/v2/docker/<image>` names `docker/test`, but does not say which part is the key.
- `MANIFEST_INVALID` answers `"message":"manifest invalid"` with
  `"detail":{"description":"<what failed>"}`
  ([RTFACT-29656](https://jfrog.atlassian.net/browse/RTFACT-29656),
  [RTFACT-22236](https://jfrog.atlassian.net/browse/RTFACT-22236)). 7.x puts its server's
  exception text there; the description here is a sentence of its own.
- `BLOB_UNKNOWN` answers `"message":"blob unknown to registry"` with
  `"detail":{"blobSum":"<digest>"}`, the digest as the client wrote it
  ([RTFACT-27328](https://jfrog.atlassian.net/browse/RTFACT-27328), 7.33.8).
- `NAME_UNKNOWN` answers `"message":"Repository name not known to registry."` with
  `"detail":{"name":"<image>"}`, the image as the client named it
  ([RTFACT-29193](https://jfrog.atlassian.net/browse/RTFACT-29193), 7.46.11), for an unknown
  image and an unknown repository alike. **[I]** On the repository-path method that name
  begins with the repository key, as for `MANIFEST_UNKNOWN`, and a catalog of an unknown
  repository names the key.

The JFrog REST
operations under `/artifactory/api/docker/<repo>/v2/` that are not registry operations
(`promote`, `parentManifests`, `delete`) keep the Artifactory envelope.

So does a pull the download policy refuses (amended 2026-11-11, #1251). It answers 404 with
the blackout's or the patterns' message as `{"errors":[{"status":404,"message":...}]}`,
under no registry code, because the Docker client printed `unknown: <message>` for 7.x's
pattern refusal ([RTFACT-27234](https://jfrog.atlassian.net/browse/RTFACT-27234)). Decision
[0032](0032-package-format-handlers.md) lists which pulls and listings it refuses.

So does a remote repository's failure to fetch (amended 2026-11-12, #1248): its upstream's
401, 403, 429 or 5xx, which the remote relays (the
[retrieval contract](../../implementation/remote-retrieval-contract.md)), and the 502, 503 or
504 it answers when the upstream is unreachable or answers something unusable, when the
remote's configuration changes during the fetch, or when the upstream does not answer in
time. The status and any `Retry-After` are kept, and the message is the status's text,
except for the 401. When 7.x's upstream refused its credentials, docker pull printed
`unknown: Invalid username/password configured for Remote Docker repository: <key>: Error
in getting information for '<path>' (java.lang.IllegalStateException: Can't fetch token
...)` ([a KB article of 2022](https://jfrog.com/help/r/artifactory-docker-pull-fails-via-artifactory-when-2fa-is-enabled-on-docker-hub-account),
[RTFACT-30467](https://jfrog.atlassian.net/browse/RTFACT-30467)), as it printed `unknown:`
for the pattern refusal. So the 401's message is `Invalid username/password configured
for Remote Docker repository: <key>`, naming the remote. The rest of 7.x's text is its Java
exception's detail and is left out **[I]**. JFrog's
[AI Catalog troubleshooting](https://docs.jfrog.com/ai-ml/docs/troubleshoot-models-in-ai-catalog)
gives the same message when the remote's NVIDIA NGC key "is missing or incorrect", so it
does not depend on credentials being configured. Every capture is a refusal at the
upstream's token endpoint; the 401 takes the message for every upstream refusal the
remote relays as a 401 **[I]**. The 403, 429 and 5xx follow the 401's envelope **[I]**.

That 401 carries the registry's challenge with `error="invalid_request"` (amended
2026-11-12, [#1277](https://github.com/weaveplatform/artifactweave/issues/1277)). A 401 must
carry a challenge (RFC 9110, 15.5.2), but the caller's credentials were never the problem.
Without an `error` parameter containerd keeps its token and sends the request again until
five attempts are spent (`retryRequest` and `AddResponses` in `core/remotes/docker`), and
each attempt reaches the upstream with the refused credentials, since the retrieval contract
keeps no negative entry for an upstream's 401. With one, it fetches a token once and gives
up on the second 401 (`invalidAuthorization`), so one client request reaches the upstream
twice, not five times. `invalid_token` would stop it as well, but Docker's registry client
reads that as `UNAUTHORIZED` and prints "authentication required" in place of the body's
message; it ignores any other value and prints the body as `unknown: <message>`, as docker
printed 7.x's (`HandleErrorResponse` in distribution's registry client). No capture shows
7.x's status or challenge for this refusal **[I]**. A caller whose own permission the
remote finds gone during the fetch answers as the next paragraph says.

A request the caller's permissions refuse answers 403 with the code `UNAUTHORIZED` and 7.x's
message, not the reference registry's `DENIED` (amended 2026-11-12,
[#1276](https://github.com/weaveplatform/artifactweave/issues/1276)). Docker printed 7.x's
refused pulls as `unauthorized: The client does not have permission for manifest: Download
request for repo:path '<repo>:<path>' is forbidden for user: '<user>'.`
([RTFACT-27049](https://jfrog.atlassian.net/browse/RTFACT-27049) on 7.37.14,
[RTFACT-27228](https://jfrog.atlassian.net/browse/RTFACT-27228) on 7.38.8, logged as a 403,
[RTFACT-30133](https://jfrog.atlassian.net/browse/RTFACT-30133),
[RTFACT-30774](https://jfrog.atlassian.net/browse/RTFACT-30774)). The Docker daemon prints
`DENIED` as "pull access denied ... may require 'docker login'", which 7.x keeps for an Xray
block, "Artifact download request rejected" since 7.29.8
([RTFACT-26140](https://jfrog.atlassian.net/browse/RTFACT-26140), RTFACT-30133).
- A pull names what it reads: `manifest`, and by the same rule `blob` and `referrers`
  **[I]**. A tags list, and a signed-in caller's pull by digest, are not refused: see
  "Permissions".
- `<repo>` is a remote's cache, `<key>-cache`, as every capture of a remote names it, and
  any other repository's own key.
- `<path>` is the file the pull reads in this decision's layout: `<image>/<tag>/manifest.json`
  by tag; by digest `<image>/sha256__<hex>/manifest.json` in a remote's cache (RTFACT-30133)
  and `<image>/sha256:<hex>/manifest.json` in a local repository **[I]**; `<image>/sha256__<hex>`
  for a blob, and the image for referrers **[I]**. 7.x names
  `list.manifest.json` for an index (RTFACT-27049), which only a lookup tells; the caller
  may not read the image, so none is made **[I]**.
- `<user>` is the user's name, `token:<name>` for a token whose user need not be stored, a
  transient or synthetic identity (RTFACT-27228, RTFACT-30774), and `anonymous`.
- A push answers "The client does not have permission to push to the repository.", the
  distribution specification's description of `UNAUTHORIZED` for a manifest PUT, which
  docker printed for 5.5.1 to 6.5.2
  ([RTFACT-15115](https://jfrog.atlassian.net/browse/RTFACT-15115),
  [RTFACT-17727](https://jfrog.atlassian.net/browse/RTFACT-17727),
  [RTFACT-17858](https://jfrog.atlassian.net/browse/RTFACT-17858),
  [RTFACT-21122](https://jfrog.atlassian.net/browse/RTFACT-21122)) **[I]**, and a delete
  "The client does not have permission to delete from the repository." **[I]**.
- An anonymous caller, which reaches the permissions only while anonymous access is on,
  gets the same 403 with the user `anonymous` and no challenge. 7.161.26 sends a manifest
  read through its download with a response whose authorization-required answer is a 403,
  not a challenge (`DockerManifestResponse.sendAuthorizationRequired`) **[S]**; 6.19 and 6.20
  answered an anonymous pull so ([RTFACT-21825](https://jfrog.atlassian.net/browse/RTFACT-21825),
  [RTFACT-22867](https://jfrog.atlassian.net/browse/RTFACT-22867)), and a 401 would only
  make containerd fetch another anonymous token and ask again.
- A refused manifest or blob pull answers 404 in place of the 403 while
  `hideUnauthorizedResources` is on globally, or, through a virtual repository, while that
  virtual's own flag is on (amended 2026-12-16,
  [#2498](https://github.com/weaveplatform/artifactweave/issues/2498)). 7.161.26's download
  replaces a read refusal with its 404 under either flag
  (`DownloadServiceImpl.shouldHideUnauthorisedResponse`, `respondResourceNotFound`)
  **[S]**. The 404 is the registry's own for what it does not hold, `MANIFEST_UNKNOWN` or
  `BLOB_UNKNOWN` **[I]**: the envelope 7.x writes is closed code. A blob is hidden as a
  manifest is (owner decision), so a pull answers the same whichever file it reads first.
  Referrers, a push and a delete keep the 403: their 7.x handlers are closed
  code and nothing shows them reading through the download.

A 401, 403 or 429 written with no registry code, by the request limiter or the
authentication middleware for example, carries the code the table gives its status:
`UNAUTHORIZED`, `DENIED` or `TOOMANYREQUESTS`, never the JAX-RS name, such as `FORBIDDEN`
or `TOO_MANY_REQUESTS`, that the other surfaces' codes take (amended 2026-11-12, #1248).
The authentication middleware's 403s, for a locked account, an expired password or an API
restriction, keep `DENIED`: they refuse the caller whatever it asks for, not a path its
permissions cover, and 7.x answers `DENIED` for a refusal that is no permission's, the Xray
block (RTFACT-26140, RTFACT-30133). No capture shows 7.x's answer to them under `/v2`
**[I]**.
Docker's client reads a code the specification does not name as unknown, and the Docker
daemon retries a layer that failed with unknown but gives up at once on these three. A
status the table gives no single code keeps its JAX-RS name: a 400 that is no registry
operation's, such as an `Idempotency-Key` refusal, is `BAD_REQUEST`, and a server error is
`INTERNAL_ERROR`, `BAD_GATEWAY`, `SERVICE_UNAVAILABLE` or `GATEWAY_TIMEOUT`. The
specification constrains only a 4xx's body, and Docker's registry client reports a 5xx by
its status alone.

Registry handler and v1/v2 config lookup errors pass through the shared request-aware
error boundary ([#1851](https://github.com/weaveplatform/artifactweave/issues/1851)).
An error wrapping cancellation of that same HTTP request aborts without publishing
a replacement 500, with the cause retained in an aborted access record (decision
0016). Independent backend cancellation still returns 500 in the endpoint's existing
profile; registry errors and format policy refusals keep their codes and envelopes.

### Authentication on the registry

- A request with no credentials to any registry path answers 401 `UNAUTHORIZED` with the
  challenge of decision 0005, **including `GET /v2/` when anonymous access is on**. An
  anonymous client then fetches an anonymous token and pulls; a client with credentials
  learns at once that it must send them. Valid Basic or Bearer credentials on `GET /v2/`
  answer 200; invalid ones answer 401.
- On every repository operation the effective actions are those the token grants,
  intersected with what the caller's permissions allow at the time of the request, so a
  removed permission takes effect without waiting for the token to expire. The permissions
  are asked first (amended 2026-11-12, #1276): a caller they refuse gets the 403 above,
  where the token endpoint's dropped scope would otherwise answer a docker pull 401 and
  containerd would ask again, and only a caller they allow whose token lacks the action
  gets 401 `UNAUTHORIZED` with the challenge for the scope it needs.

### Blobs

- **Existence.** A blob is in `<repo>/<name>` when one of the image's own folders (a tag
  folder, a digest folder or `_uploads/`, each a direct child of `<name>/`) holds
  `sha256__<hex>` with its digest. `GET` and `HEAD` go through the server's file download:
  `GET` streams the whole blob from the blob store and goes through
  the download redirect policy of decision [0029](0029-cdn-delivery-and-download-redirect.md),
  which Artifactory applies to Docker too (research 19). `HEAD` never redirects. Both send
  `Docker-Content-Digest` and the headers of a file download: `Content-Length`,
  `Accept-Ranges: bytes`, `Last-Modified`, `X-Artifactory-Filename: sha256__<hex>`,
  `Content-Disposition: attachment; filename="sha256__<hex>"`, the quoted name alone with no
  `filename*` part, `X-Checksum-Md5`, `X-Checksum-Sha1`, `X-Checksum-Sha256`, and the bare
  SHA-1 as `ETag`, equal to `X-Checksum-Sha1`, as 7.x answers a blob `GET` on a local and a
  remote repository ([RTFACT-29977](https://jfrog.atlassian.net/browse/RTFACT-29977) on
  7.55.8, [RTFACT-30157](https://jfrog.atlassian.net/browse/RTFACT-30157) on 7.71.4) and a
  `HEAD` since RTFACT-29977's fix (amended 2026-11-12, #1317, #1336). Neither capture shows
  `X-Artifactory-Docker-Registry` on a blob, so a blob does not send it. The item route on the
  same file keeps its `filename*` part, as 7.55.8 sent it on a Maven download. A blob or a
  manifest of a repository that allows content browsing sends no `Content-Disposition`, as
  7.161.26's `DockerManifestResponse` writes it only from `RequestResponseHelper.setBasicHeaders`,
  which leaves it out there; no capture shows such a repository **[I]** (amended 2026-11-15,
  [#1579](https://github.com/weaveplatform/artifactweave/issues/1579), decision
  [0032](0032-package-format-handlers.md)). `If-None-Match`
  takes that SHA-1 bare, quoted, weak or in a list, as on the item route. A blob's `GET` and
  `HEAD`, local or remote, answer `If-None-Match` and `If-Modified-Since` with 304, as 6.20's
  download does, and ignore `If-Match` and `If-Unmodified-Since`, which that download does
  not evaluate (6.20's `DownloadServiceImpl.isNotModified`;
  [RTFACT-17259](https://jfrog.atlassian.net/browse/RTFACT-17259), deferred), so neither
  answers 412 **[I]** (amended 2026-11-13, #1314, #1437). A remote repository's blob, on its
  first fetch and from the cache, carries the same `ETag`, checksums and file headers.
- **`Range`.** A `GET` of a local blob, a remote blob or a local manifest answers `Range` with
  206 and the part, or 416 with `Content-Range: bytes */<size>` past the end, and a remote
  manifest answers 200 whole. An `If-Range` that does not name the file gets 200 whole. All of
  it was captured on JFrog 7.184.0, and replaces the rule of 2026-11-12 (#1337) that a pull
  ignores `Range`, which rested on 7.71.4's answer
  ([RTFACT-30157](https://jfrog.atlassian.net/browse/RTFACT-30157)). The remote blob was
  captured from the cache; that its first fetch answers alike is **[I]**. An `If-Range` naming
  the blob's SHA-1 gets the part, as on the item route **[I]**. A download in parts is counted
  once, by the part that starts at byte 0, as on the item route **[I]**. A `HEAD` with `Range`
  answers 200 with the whole length, also captured (#1338).
- **Uploads.** `POST .../blobs/uploads/` opens a session in `internal/platform/blob/session`
  recorded in the `uploads` store, and answers 202 with an absolute `Location` from the
  base-URL resolver, `Range: 0-0` and `Docker-Upload-UUID`. `OCI-Chunk-Min-Length` is sent
  only when the blob backend needs a minimum part size. With `?digest=` and a body the upload
  is monolithic and answers 201. `PATCH` appends: with `Content-Range` the chunk must start
  at the current offset or the answer is 416 `BLOB_UPLOAD_INVALID`; without it the body is
  streamed. `PUT ?digest=` (with an optional final chunk) verifies the digest, answering 400
  `DIGEST_INVALID` and discarding the session on a mismatch, and otherwise 201 with the
  blob's `Location` and `Docker-Content-Digest`. `GET` on a session answers 204 with `Range`;
  `DELETE` cancels it with 204. A whole layer is never held in memory.
- **Where a finished blob lives.** A finished upload becomes the item
  `<name>/_uploads/sha256__<hex>`, as on Artifactory. A manifest push links the blobs it
  references into its own folder, by reference to the stored content, never by copying
  bytes, so the manifest no longer needs the `_uploads/` item. The garbage-collection task
  removes `_uploads/` items 24 hours after their upload, as it reaps stale sessions
  (decision [0010](0010-retention-trash-and-gc.md)); a later push that reuses the blob
  finds it in a tag or digest folder.
- **Digest algorithm.** Only `sha256` is accepted. `digest-algorithm=sha256` or no
  parameter opens a session; any other algorithm answers 400 `DIGEST_INVALID`.
- **Mounts.** `?mount=<digest>&from=<other name>` names the source as the client addresses
  it (on the repository-path method `<repo>/<image>`). When the caller can read the source
  and the blob is there, the mount answers 201 and links the blob into the target's
  `_uploads/`; otherwise it falls back to 202 with a new session. A `POST` with `mount` and
  no `from` opens a session (202): nothing is mounted automatically, so a client learns
  nothing about blobs in repositories it cannot name.
- **Deleting a blob** in a local or federated repository answers 405 `UNSUPPORTED`. A virtual returns 400 with an empty body (DKR-02). A blob's life follows the manifests that
  reference it: deleting a tag or manifest removes its folder, and the content is reclaimed
  by garbage collection when no item references it.

### Manifests

- **Accepted types.** OCI image manifest and image index, Docker image manifest v2
  schema 2 and Docker manifest list. A schema-1 manifest
  (`application/vnd.docker.distribution.manifest.v1+json` or `+prettyjws`) answers 400
  `MANIFEST_INVALID` whatever `blockPushingSchema1` says; the setting is stored and read
  back as configured. Any other type answers 400 `MANIFEST_INVALID`, and so does a
  `schemaVersion` other than 2, which keeps schema 1 out whatever `Content-Type` claims.
- **Validation.** The body must parse, and a `mediaType` in it must equal `Content-Type`.
  Every referenced blob (config and layers) must be in the image, and every child of an
  index must be a manifest in the image, or the answer is 400 `MANIFEST_BLOB_UNKNOWN`, one
  error per missing digest. Each of those descriptors' `size` must equal the stored
  content's size, read from the stored item rather than the content, or the answer is 400
  `MANIFEST_INVALID`, one error per descriptor, naming the digest, the declared size and the
  stored size in `detail.description`; missing content is reported first. This is stricter than the
  reference registry, which checks presence only: the image specification says content
  whose length differs from `size` should not be trusted, so the registry refuses to store
  a manifest that would mislead every client reading it (research 23, section 1.2; whether
  Artifactory refuses it too is on the live-capture list). Layers of the non-distributable
  and foreign media types are not required to be present. A `subject` that names no manifest is accepted. Manifests up to
  4 MiB are accepted; a larger one answers 413 with `SIZE_INVALID`. An image manifest's
  labels are read from its config blob.
- **Where a manifest lives.** The stored file holds the exact bytes the client sent.
  - Pushed by tag: `<name>/<tag>/manifest.json` for an image, `<name>/<tag>/list.manifest.json`
    for an index or list, with the image's config and layers linked into the tag folder
    as `sha256__<hex>`.
  - Pushed by digest: `<name>/sha256:<hex>/manifest.json` (or `list.manifest.json`), the
    digest with its colon as the folder's name, with its blobs linked beside it as
    `sha256__<hex>`. Platform manifests of a multi-architecture image live here, as a 7.x
    local repository keeps them: `jf docker push` finds them in any folder of the image by
    their `sha256`, and `jf docker build` searches only this exact path (R23 5.1;
    jfrog-cli-artifactory `docker_dependencies.go`;
    [RTFACT-30432](https://jfrog.atlassian.net/browse/RTFACT-30432)). A folder named
    `sha256__<hex>` is Artifactory's remote-cache form (R23 5.1). The initial P9 adapter
    keeps the unambiguous `sha256:<hex>` form so a legal tag named `sha256__<hex>`
    cannot collide with immutable content; this storage compatibility difference is
    tracked with the remote index filename in the operations guide and #216.
  - Pushing over an existing tag needs Delete, as Artifactory's Strict Tag Overwrite
    does, and a different manifest replaces the folder's contents in one transaction.
    Unless Tag Retention keeps it, the manifest the tag had goes to the trash can when it is
    on, at its path in the tag folder and without the image's layers, as captured on
    JFrog 7.184.0.
    Pushing the identical manifest to the tag again changes nothing, so the build
    properties `jf` set on the layers stay, and it needs Delete all the same, as 7.184.0
    refuses it without (amended 2027-01-01). Repeating a push by digest needs only
    Deploy **[I]**.
  - A list overwritten by an image or by another list leaves its platform manifests in
    their digest folders, as captured on JFrog 7.184.0 (amended 2027-01-02,
    [#2881](https://github.com/weaveplatform/artifactweave/issues/2881)), and no right on
    them is asked. JFrog's page says an image takes "all of the sub-manifests related to the
    original revision" along
    ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information.md), "Overwriting List
    Manifests with a Manifest and Vice-Versa";
    [RTFACT-29681](https://jfrog.atlassian.net/browse/RTFACT-29681)), which the capture does
    not show. Under Tag Retention the previous revision is kept whole, as the same page says.
    The "Complete list manifest image overwrite" setting is not currently offered (DV-084;
    P28).
  - One tag is reserved and answers 400 `TAG_INVALID`, though the tag grammar allows it:
    `_uploads`, which would collide with the uploads folder, as on Artifactory. A digest
    folder needs no reservation, since no tag may hold a colon, and a tag starting with
    `sha256__` is an ordinary tag, as the tags list of a 7.x local repository shows it
    (R23 8).
- **Platform tags.** A list or index pushed to a tag `T` adds `T` and no other tag, as
  captured on JFrog 7.184.0: the tags list shows `T` alone, minutes later and after a
  `docker buildx` push with or without attestations too (amended 2027-01-02,
  [#2881](https://github.com/weaveplatform/artifactweave/issues/2881)). JFrog's page still
  describes a tag `T-<os>-<architecture>` for each platform
  ([docker-repositories](https://docs.jfrog.com/artifactory/docs/docker-repositories.md), "Multi-Architecture Tagging"),
  which artifactweave wrote until then, where
  [RTFACT-27249](https://jfrog.atlassian.net/browse/RTFACT-27249) and
  [RTFACT-26859](https://jfrog.atlassian.net/browse/RTFACT-26859) report them gone.
  - **The digest folder.** Each manifest the list names is stored in
    `<name>/sha256:<hex>/` in the transaction that stores the list, linked from a folder
    that holds it when a client pushed it by tag alone, as captured. It is written before
    the list replaces `T`, so a platform that only `T` held stays. Write on that folder is
    not asked, as a push by digest does not ask it; Delete is, when other files lie in it
    **[I]**.
  - **A user's tag for one platform** is a tag like any other, whatever its name. It keeps
    its manifest when the list is pushed, overwritten, deleted or promoted.
  - **No list loses a platform.** A list stored before this amendment may name a manifest
    that a tag alone holds. When the registry removes or replaces the last folder that holds
    a manifest, it first stores the manifest in its digest folder if a list left in the image
    names it: on a push, each delete, Max Unique Tags, Tag Retention and a promotion. A
    version that Tag Retention kept for a tag is the manifest's own again once a list names
    it, and is not trimmed.
  - **What that costs.** A removal runs under the store's write lock. It skips every list
    pushed to the image since this amendment, which its `artifactory.content-type` and
    `docker.repoName` show. Lists from before, and lists that the item API copied from an
    image of another name, are read ahead of the transaction, each manifest once, when a
    folder that goes is the last that holds its manifest; the transaction asks only which
    lists the image then has.
  - **What stays open.** A list whose tag folder the item API copied alone to an image of the
    same name in another repository looks like one that was pushed there. Deleting a tag that
    alone holds one of its platforms there then loses that platform, as it did before.
  - **Digest folders stay** when a list is deleted by tag or by digest, when the tags of its
    platforms are deleted after it, and when something is pushed over it, also those nothing
    names any more, as captured. Max Unique Tags, the trimming of Tag Retention, a move and
    the multi-architecture delete remove the ones that only the removed list named.
  - **Misplaced folders.** A digest folder that holds another manifest, as the item API can
    leave it, is put right when it is in the way, and every list is read to see whether what
    it holds is needed. When the other manifest's own folder is taken too, as when two
    folders hold each other's, the push or delete answers 409 `DENIED`, a JFrog REST
    operation 409 in its own envelope, and nothing changes. The message names the manifest to
    push to a new tag, after which the operation works **[I]**.
  - **Tags written before** stay until Max Unique Tags removes their list ("Package index").
- **Properties** set on every stored manifest, in the same transaction:
  `docker.manifest` (the folder's name, the tag or `sha256:<hex>`),
  `docker.manifest.digest` (`sha256:<hex>`), `docker.manifest.type` (the media type),
  `docker.repoName` (`<name>`) and `sha256` (the hex digest). An image manifest's config
  labels become `docker.label.<label>` properties. A manifest with a `subject` also gets
  `oci.subject` (the subject digest) and `oci.artifactType` (the descriptor's
  `artifactType` as the referrers API reports it).
- **Types to search by**, set on a push to a local repository as captured on JFrog 7.184.0
  (amended 2027-01-02, [#2881](https://github.com/weaveplatform/artifactweave/issues/2881)).
  An image manifest gets `docker.config.media.type`, its config's media type.
  `oci.artifact.type` is the manifest's own `artifactType` or, without one, its config's media
  type, on a referrer too; an index gets it only when it gives an `artifactType`. A manifest
  or index with a `subject` gets `subject`, the subject's digest. Manifests pushed before keep
  the properties they have.
- **Content type.** A manifest pushed to a local repository, `manifest.json` or
  `list.manifest.json`, also gets `artifactory.content-type`, its own media type, as captured
  on JFrog 7.184.0 for both. The item route serves the file with that type, as there; the
  registry's answer keeps the pushed media type and `Accept` match, and the storage API's
  `mimeType` stays the path's. **[I]** A remote repository's cached manifest gets no such
  property, as no source shows one; a Helm OCI push gets it as an OCI push does (amended
  2026-11-14, #1396, and 2027-01-02, #2881).
- **Platform properties.** An image manifest also gets `docker.os` and `docker.architecture`,
  the config's `os` and `architecture`, as 7.x sets them on `manifest.json` from 7.125.4:
  - **Variant.** A platform `variant` (arm's `v7`, arm64's `v8`) goes into neither property:
    `docker.architecture` is the config's `architecture` exactly, as an index's `platform`
    names it. **[I]** No source says whether 7.x appends the variant.
  - **Index.** An image index or manifest list (`list.manifest.json`) names many platforms
    and gets neither. **[I]** The release note names only `manifest.json`.
  - **No value.** A config without the field, an artifact's config (a signature, a Helm
    chart), or a config that cannot be read sets neither, so a search for the platform never
    matches an image that names none.
  - **Copies.** A promoted, copied or moved manifest keeps both, as it keeps its other
    properties.
  - **Remote caches.** A manifest cached by a remote repository gets the same two properties
    through P9's verified config ingestion, as 7.x sets them "after pushing or caching".
    Manifests stored before this change are not updated.
- **Push response.** 201 with `Location` (`.../manifests/<digest>`), `Docker-Content-Digest`,
  and `OCI-Subject` when the manifest has a `subject`.
- **`end-7b`.** `PUT .../manifests/<digest>?tag=a&tag=b` stores the manifest by digest and
  each tag, and answers 201 with an `OCI-Tag` header for each tag accepted.
- **Reads.** `GET` and `HEAD` by tag read the tag folder's manifest; by digest they read the
  manifest with that SHA-256 in any of the image's own folders. `Content-Type` is
  `docker.manifest.type`, and `Docker-Content-Digest` carries the digest. `ETag` is the
  `manifest.json` file's bare SHA-1, as 7.5.7 answered a local manifest `GET`
  ([RTFACT-23106](https://jfrog.atlassian.net/browse/RTFACT-23106)) and 7.33.12 a `HEAD`
  ([RTFACT-27199](https://jfrog.atlassian.net/browse/RTFACT-27199)), and conditional requests
  take it as a blob's do (amended 2026-11-12, #1317). A remote repository's manifest keeps
  its digest as `ETag`, since no capture shows a remote one's **[I]**. A manifest, local,
  redirected or remote, `GET` or `HEAD`, answers conditional requests as a blob does: 304 for
  `If-None-Match` and `If-Modified-Since`, and `If-Match` and `If-Unmodified-Since` ignored,
  never 412. 7.19.4 answered a local manifest `GET` with `If-Modified-Since` with 304, and
  JFrog fixed a remote and a virtual one to do the same
  ([RTFACT-26059](https://jfrog.atlassian.net/browse/RTFACT-26059)), as its file download
  answers; no capture shows a manifest's answer to `If-Match` or `If-Unmodified-Since`
  **[I]** (amended 2026-11-13, #1437). That download decides `If-None-Match` one header
  line at a time, less a `W/` prefix and every quote, against the file's SHA-1, or its MD5
  when `X-Artifactory-If-None-Match-MD5` is true, and reads `If-Modified-Since` only
  without it (`DownloadServiceImpl.isNotModified`, 7.161.26 OSS sources). So `*` and a list
  of tags on one line answer as the plain request, and a matching second line answers 304,
  for a local manifest as for every other file; a redirecting repository decides before it
  signs a URL (amended 2026-11-14, #1483).
  `Content-Type` stays the pushed media type when the manifest file carries
  `artifactory.content-type`: 7.x's `DockerManifestResponse` drops the type the download
  would send and the add-on sets its own; whether that one ever reads the property is
  **[I]** (R23 5.2.1, #1396).
  `X-Artifactory-Docker-Registry` names the repository that holds the manifest, by its
  stored key, which `jf docker push` and `pull` read (R23 6). A manifest also sends the
  headers of a file download, as 7.33.12 answered a local manifest `HEAD` (RTFACT-27199)
  and 7.5.7 a `HEAD` from containerd (RTFACT-23106): `X-Checksum-Md5`, `X-Checksum-Sha1`,
  `X-Checksum-Sha256`, `X-Artifactory-Filename` with the stored file's name
  (`manifest.json`, or `list.manifest.json` for an index or list),
  `Content-Disposition: attachment; filename="<name>"` and `Cache-Control: no-store`. A
  redirected `GET`'s 302 keeps the checksums and the name, as a blob's does. A remote
  repository's manifest sends the same, named by its media type, on its first fetch and from
  the cache: 6.11.3 sent a remote manifest's checksums
  ([RTFACT-19842](https://jfrog.atlassian.net/browse/RTFACT-19842)), and no 7.x capture
  shows the rest **[I]** (amended 2026-11-12, #1336). A
  manifest is never converted: a request whose `Accept` lists manifest types but not the
  stored one answers 404 `MANIFEST_UNKNOWN`, and no `Accept` or a wildcard gets the stored
  type. A reference that is neither a valid
  tag nor a valid digest answers 404 `MANIFEST_UNKNOWN` on reads and deletes, and 400
  `MANIFEST_INVALID` on a push.
- **Redirects.** A manifest `GET` goes through the download redirect policy of decision
  [0029](0029-cdn-delivery-and-download-redirect.md), as a blob `GET` does, since 7.x
  redirects a manifest at or above the minimum size: "Pulling from a local works fine" at
  0 MB ([RTFACT-29705](https://jfrog.atlassian.net/browse/RTFACT-29705)). Manifests are
  small, so at the 1 MB default they stream. The signed URL answers with the manifest's
  media type as `Content-Type`, which Docker parses the body by and go-containerregistry
  compares exactly; every client hashes the body, so none needs `Docker-Content-Digest`
  from storage. A `HEAD` is always answered here, since containerd and oras resolve a tag
  with it and a URL signed for `GET` refuses a `HEAD`.

### Tags, catalogs and referrers

- **Tags list.** The tags of `<name>` are its tag folders that hold a manifest; digest
  folders are not tags. They are sorted as the specification says, case-insensitively, with
  ties broken by byte order, limited by `n`, continued after `last`, with a `Link` header
  (`<...>; rel="next"`) when more follow. An image with no tags but stored manifests
  answers `{"name","tags":[]}`; an unknown image answers 404 `NAME_UNKNOWN`.
  - **Remote pages.** A remote repository's tags list is its upstream's, cached as one
    document. The registry keeps it decoded, sorted and without repeats, by the document's
    SHA-256, in memory within a fixed budget, so a later page reads none of the document
    and checks the caller's Read on the tags from `last` to the one after the page, not on
    every tag; the answers are byte for byte those of the whole list filtered and cut
    (amended 2026-11-14, #1423).
- **Catalogs.** Image names are the folders that hold at least one manifest, sorted the
  same way and paginated the same way. A repository lists every image to a caller with Read
  on any path in it, images outside the caller's paths included: "Any user with read access
  to a repository can view its metadata, which includes the list of package, image, or
  artifact names it holds. This includes users whose access is scoped to a specific path"
  ([docker-repositories](https://docs.jfrog.com/artifactory/docs/docker-repositories.md), "Repository Metadata and
  Permissions"). Pulling an image still needs Read on it. A repository the caller can read
  nothing in is left out. The registry-wide catalog prefixes each with its repository key
  (decision 0003). The verified official 7.161.26 OSS distribution sets
  `artifactory.docker.filter.catalog.by.user.permission` to false
  (`ConstantValues.java:753`), settling the former [I] default (DKR-03).
- **Referrers.** `GET .../referrers/<digest>` answers 200 with an OCI image index of the
  manifests in `<name>` whose `oci.subject` is the digest, each descriptor carrying
  `mediaType`, `digest`, `size`, `artifactType` and the manifest's annotations. An unknown
  digest gives an empty index. `artifactType` filtering is supported and announced with
  `OCI-Filters-Applied: artifactType`. No `referrers.json` file is written; the answer
  comes from the properties.

### Deletes

The following operations apply to local and federated repositories. A virtual refuses manifest and blob deletion and `DeleteDockerTag` as described under DKR-02.

- `DELETE .../manifests/<tag>` removes the tag folder and answers 202, for a list as for an
  image. JFrog 7.184.0 answers 404 for a list's tag, as captured, since it looks for
  `manifest.json` alone; that is a fault artifactweave does not copy.
- `DELETE .../manifests/<digest>` removes every tag folder and the digest folder holding
  that manifest and answers 202; an index's platform manifests stay, as they are manifests
  of their own.
- `DELETE /artifactory/api/docker/<repo>/v2/delete` with `{dockerRepository, tag}` removes a
  multi-architecture tag with the digest folders of its platforms that no other list in the
  image names, and answers 200 with the text `Deletion`. A platform's own tag stays and holds
  its manifest. Where the caller may delete the tag and not a platform's folder, the tag goes,
  that folder stays and the answer is 206 with JFrog's text. All of it is as captured on
  JFrog 7.184.0, where a caller held either all of the platform folders or none; that each is
  asked for itself is **[I]**.
- Every delete needs Delete, sends the removed items to the trash can when it is on
  (decision 0010), and updates the package index in the same transaction.

### Permissions

| Operation | Needs |
|---|---|
| `HEAD`/`GET` a manifest by tag | Read on the tag's folder, asked at `<name>/<tag>/manifest.json`, the file 7.184.0 names when it refuses |
| `HEAD`/`GET` a manifest by digest, or a blob | Read on one folder of the image that holds it |
| Tags list | Read on a tag's folder lists that tag; with none the image is unknown, 404 `NAME_UNKNOWN` |
| Referrers | Read on anything in the image; a manifest is listed when a folder holding it is readable **[I]** |
| `parentManifests` | Read on `<name>/` |
| Catalogs | Read on any path of the repository, which lists all of its images |
| Upload a blob | Deploy on `<name>/` |
| Push a manifest by digest or to a new tag | Read and Deploy on `<name>/`. Without Read the blob uploads succeed and the manifest is refused with 400 `MANIFEST_INVALID`, `Failed to copy blob <hex> to <name>/<tag>/sha256__<hex>`, directly and through a virtual repository, as captured on JFrog 7.184.0 |
| Push a manifest to an existing tag | Read and Deploy on `<name>/`, and Delete on the tag's folder and its manifest, as deleting the tag asks, whether or not the tag holds that manifest. Nothing is asked about the digest folders of a list's platforms, whether the list is pushed or replaced |
| Mount | Read on `<name>/` of the source and Deploy on the target |
| Delete a tag, a manifest or a multi-architecture tag | Delete on every tag folder the delete removes, and by digest on every folder; one that is refused refuses the delete whole **[I]**. The multi-architecture delete also asks it on each platform folder, and leaves one that is refused |
| Promote | Read on every tag and platform folder it copies, and Delete on every one a move removes; Deploy on `<target>/`, Annotate on each target tag, and Delete on a target tag that holds a different manifest. One that is refused refuses the promotion whole, one of every tag included ([research 23](../23-docker-oci-registry.md#permissions-compared-with-71840)). A request that names no tag is asked the source's rights on every tag first, and that refusal names none **[I]** |

The properties the registry sets on manifests need no Annotate. Anonymous callers act as
the anonymous user.

The reads were captured on JFrog 7.184.0 with a user who has Read on `<name>/1.0/**` alone
(amended 2027-01-01). Tag `1.0`, its manifest's digest and its blobs answered 200, tag `2.0`
403 `UNAUTHORIZED`, and the tags list held `1.0` alone, in a local and a virtual repository,
with Basic credentials and with a registry token. Without Read in the image the tags list
answered 404 `NAME_UNKNOWN`. The rest follows from that:

- A digest or blob that no readable folder holds answers as one that does not exist, 404
  `MANIFEST_UNKNOWN` or `BLOB_UNKNOWN`, to every signed-in caller, as captured. A tag
  without Read answers 403. An anonymous caller keeps the 401 challenge, and with anonymous
  access on the 403.
- The tags are filtered before a page is cut, so `n`, `last` and `Link` count readable tags.
- A platform manifest is read by its own folder. Read on the folder of an index that names
  it is not enough, as captured: pulling a multi-architecture tag needs Read on
  `<name>/sha256:*/` as well.
- A remote's cache keeps every layer in `<name>/_uploads/`. A caller without Read there is
  served a layer when a cached manifest they may read lists it **[I]**. Filling the cache
  still needs Deploy at the layer's own path.
- The patterns of a virtual repository judge the path of the copy a digest is served from,
  as the member's own patterns do.

### JFrog REST operations

- **Promote** (`POST /artifactory/api/docker/<repo>/v2/promote`): copies or moves a tag, or
  every tag of the image when `tag` is absent, to `targetRepo` under
  `targetDockerRepository` and `targetTag`, which default to the source's names. Each tag
  folder is copied with its blobs linked, never copied as bytes; a multi-architecture tag
  takes along each platform manifest the target image does not hold in its digest folder
  yet, as after an earlier promotion (RTDEV-42905), from its digest folder in the source or
  from a tag that alone holds it. Answers 200 with a plain-text message, 400 for a malformed
  body, 404 for an unknown repository, image or tag. Local and federated sources and targets
  of the same package type.
  - The promotion goes through the item service's copy and move, so the trash can, the
    package index and events follow; a move keeps the items' history, and the platform
    manifests nothing left in the source image names go with it, those the target held
    already included. One that another source list names is then in both images, as captured
    on JFrog 7.184.0.
  - A target tag holding a different manifest is replaced as a push replaces it, kept under
    Tag Retention; one holding the same manifest is left as it is. The target image's Max
    Unique Tags then applies.
  - The landed manifest's `docker.repoName` and `docker.manifest` name the target image and
    tag.
  - No tag is written at the target for a platform, as 7.111.4 stopped renaming
    sub-manifest tags by architecture on promotion (RTDEV-55450,
    [7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed)),
    and a move leaves a tag that holds one in the source, as captured on JFrog 7.184.0.
  - `targetTag` without `tag` answers 400: promoting every tag keeps their names. A
    promotion onto itself (same repository, image and tag) answers 400.
- **Parent manifests** (`POST .../v2/parentManifests`): the indexes in the repository that
  list the manifest the tag names, as `{dockerRepository, digest, tags}`. A push stores an
  index only where its platforms already are, so the tag's image is searched; each index
  appears once, ordered by digest, with the tags it sits under (a digest folder adds none).

### Package index

Decision [0018](0018-package-index.md) applies with an image as the package, a tag as the
version, the tag folder's items as the version's files and the push time as the order. Max
Unique Tags and Tag Retention follow Artifactory's documented rules (R23 5.3):
- after each push, the pushed image's oldest tags beyond `maxUniqueTags` are removed,
  `latest` included, with their retained versions. A tag whose manifest a list that stays
  names stays too and is not counted, whatever its name; every other tag counts by its age,
  as captured on JFrog 7.184.0 (amended 2027-01-02,
  [#2881](https://github.com/weaveplatform/artifactweave/issues/2881)). A list older than a
  tag it names makes that tag's place free again **[I]**. JFrog also counts digest folders
  that no list names, so a push by digest can remove a tag there; that is a likely fault, and
  artifactweave never counts a digest folder;
- a tag `T-<os>-<architecture>` whose own manifest is for that platform and was stored before
  2027-01-02, when artifactweave still added such tags itself, is not counted while a list or
  an image stands at `T`. One pushed after what stands at `T`, and that no list there names,
  is its user's own build and counts. The tag goes when the limit removes `T`, unless a list that stays names
  its manifest. So the next push to `T` removes no image that the limit has room for. A
  manifest pushed since counts, which its `docker.config.media.type` shows **[I]**. After `T`
  is deleted its old platform tags count as any tag does, so the next push to an image with a
  limit can remove older tags. Delete the platform tags together with `T` to avoid that;
- with `dockerTagRetention` at 2 or more, an overwritten tag's previous manifest stays in
  its digest folder, `<name>/sha256:<hex>/`, and the oldest such versions beyond the
  setting minus one are removed. 7.x copies the tag before the overwrite, "renamed
  according to its SHA2 hash", and keeps it outside the Trash Can **[D]**; its cleanup finds
  kept versions by `docker.manifest=<tag>` ordered by modified time and calls them
  "by-digest named tags" (RTFACT-26259, RTFACT-26238) **[J]**. Only the folder name's
  separator is **[I]**, following the digest folders above (R23 8);
- a list manifest is removed with the platform manifests no other tag references, as
  captured on JFrog 7.184.0. There every digest folder went when an image was the newest tag,
  those no removed list had named included; artifactweave leaves those;
- a tag's digest twin, the digest folder that a push by digest left holding the tag's
  manifest, as Helm 3.18 and later leave one for every chart, goes with the tag that Max
  Unique Tags removes, and becomes the tag's retained version when a push replaces the
  manifest under Tag Retention of 2 or more; one that another tag holds or a list names
  stays. A push to an existing tag is an overwrite of the tag's files for evidence
  (P23, [research 46](../46-evidence.md)): the evidence about the replaced image stays,
  hidden, and a retained version takes a copy of it, whether the tag folder moved to its
  digest folder or a twin was adopted. A delete of the tag removes the evidence about
  every path below its folder ([#2782](https://github.com/weaveplatform/artifactweave/issues/2782)). Decision [0039](0039-helm.md#helm-oci) sets these rules, and a tag of a Helm
  chart records the chart's name, version and `appVersion` as the version's metadata.

## Rationale

Matching from the end of the path is the only rule that accepts every name the grammar
allows. Sending each code with the reference registry's status keeps the clients' error
handling on the paths it was written for.

The layout is the one the JFrog CLI reads: tag folders, `sha256__` files, `sha256:<hex>`
digest folders for platform images and the five manifest properties. Linking blobs by reference keeps the
layout without storing a layer once per tag.

Four choices depart from Artifactory and are in the
[deviations register](../../implementation/deviations.md): schema 1 is refused (DV-034),
Strict Tag Overwrite has no switch (DV-035), referrers come from properties rather than
a `referrers.json` (DV-036), and the "Complete list manifest image overwrite" setting is not
offered (DV-084). That setting is global, the descriptor's
`repositoriesGeneralConfig.docker.completeListManifestOverwrite`, not a repository field.
The register also records where JFrog's pages and the registry disagree: the catalog and
tags list pages give their errors the Searches pages' shared body, where the registry
answers its own envelope (DV-153).

**Alternatives considered:**
- *Accepting schema 1, honouring `blockPushingSchema1`*: Docker has removed schema 1 from
  its engine, so no supported client pushes or pulls it, and accepting it means verifying
  signed JWS manifests for nothing.
- *`GET /v2/` answering 200 to anonymous callers when anonymous access is on*: one of
  JFrog's walk-throughs reads that way, and the same article says such a client then never
  sends its credentials. A challenge on every unauthenticated probe keeps `docker login`
  checking the password and pushes authenticating; anonymous pulls still work through the
  anonymous token.
- *Blob `DELETE` with 202*: a blob a manifest still references would then either stay
  readable after a successful delete, which the conformance suite rejects, or break the
  manifest. Artifactory's own deletes are by tag and image. 405 is accepted by the suite
  and by every teardown in it.
- *Automatic mounting without `from`*: would answer 201 for a blob found anywhere the
  caller can read, telling clients about content outside the repository they named.
- *A `referrers.json` file, as Artifactory keeps*: a read-modify-write file under
  concurrent pushes, in a format no source shows, that no client reads. Properties answer
  the same question in the transaction that stores the manifest.
- *A separate table for finished uploads*: `_uploads/` items reuse the item tree and match
  what Artifactory shows; `jf` already excludes the folder from its searches.

## Artifactory 7.x check

The decision stands against 7.161.32
([research 23 section 12](../23-docker-oci-registry.md#12-artifactory-7x-check)), with three
additions:
- **`docker.os` and `docker.architecture`** go on each image manifest, as 7.x sets them from
  7.125.4 ([#352](https://github.com/weaveplatform/artifactweave/issues/352)); see
  "Platform properties" above.
- **A digest mismatch is always refused,** where 7.x accepts it unless an administrator sets
  the flag added in 7.111.4 (DV-061).
- **Digest folders keep the colon.** A manifest pushed by digest, every platform manifest of
  a multi-architecture push among them, lives in `<name>/sha256:<hex>/`, as in a 7.x local
  repository, where `jf docker build` searches only that path (jfrog-cli-artifactory
  `docker_dependencies.go`, [RTFACT-30432](https://jfrog.atlassian.net/browse/RTFACT-30432);
  [#387](https://github.com/weaveplatform/artifactweave/issues/387)); see "Where a manifest
  lives" above.

The referrers hardening of 7.161.16 (403 without Read on the subject) matches the permission
table above.

The audit of 2026-10-18 against KB, Jira and client sources ([#378](https://github.com/weaveplatform/artifactweave/issues/378)) found where
7.x differs from this decision. Research 23 sections 7 and 12 give the evidence in full.
- Each platform of a list push got a descriptive `<tag>-<os>-<arch>` tag, as
  [docker-repositories](https://docs.jfrog.com/artifactory/docs/docker-repositories.md),
  "Multi-Architecture Tagging", describes from 7.21.2. The capture on 7.184.0 shows none, and
  the push adds none since 2027-01-02; see "Platform tags" above.
- Overwriting a list-manifest tag with an image manifest is documented to remove the old
  list's platform manifests. The capture on 7.184.0 shows that they stay ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information.md),
  "Overwriting List Manifests with a Manifest and Vice-Versa"); see "Where a manifest lives".
- The Package Settings option "Complete list manifest image overwrite", off by default
  ([7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed)),
  is a global setting and is not currently offered (DV-084); P28 owns the cleanup
  behavior together with its configuration surface (#1904).
- 7.x differs: a promotion with `copy:false` by a caller without Delete on the source
  copies the image and answers 206
  ([7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed),
  RTDEV-54091). `jf rt docker-promote` fails on 206 and 403 alike, and this decision keeps
  the 403 (maintainer decision, 2026-10-18), a deviation registered by [#378](https://github.com/weaveplatform/artifactweave/issues/378).
- 7.x differs: a stored OCI manifest answers 404 when `Accept` does not name its type, and
  a stored schema-2 manifest is converted to schema 1 for a client that sends no `Accept`
  ([RTFACT-25069](https://jfrog.atlassian.net/browse/RTFACT-25069),
  [RTFACT-20795](https://jfrog.atlassian.net/browse/RTFACT-20795)); a deviation registered
  by [#378](https://github.com/weaveplatform/artifactweave/issues/378).
- `_catalog` lists every image of a repository to a user with Read on any path in it
  ([docker-repositories](https://docs.jfrog.com/artifactory/docs/docker-repositories.md),
  "Repository Metadata and Permissions"); see "Catalogs" above.
- `MANIFEST_UNKNOWN`, `MANIFEST_INVALID`, `BLOB_UNKNOWN` and `NAME_UNKNOWN` carry JFrog's
  own `message` and a `detail` object ([a KB article on 7.146.10](https://jfrog.com/help/r/artifactory-404-manifest-unknown-when-retrieving-docker-manifests-from-an-artifactory-remote-repository-using-curl),
  [RTFACT-29656](https://jfrog.atlassian.net/browse/RTFACT-29656),
  [RTFACT-27328](https://jfrog.atlassian.net/browse/RTFACT-27328),
  [RTFACT-29193](https://jfrog.atlassian.net/browse/RTFACT-29193)); see "Operations and
  errors" above.
- A manifest at or above the minimum size redirects like a layer
  ([RTFACT-29705](https://jfrog.atlassian.net/browse/RTFACT-29705)); see "Reads" above.
- 7.x differs: self-managed 7.x still documents Docker V1 repositories, which this
  decision does not serve ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information#use-docker-v1),
  "Use Docker V1"). Its exclusion is now limited by the explicit Docker V1-to-V2
  supersession and migration evidence under "Owned follow-up", not a general v1 cut.

## P9 shared retrieval contract

Remote implementation follows the [shared retrieval contract](../../implementation/remote-retrieval-contract.md)
(#613): metadata-only zap, cache aliases with no upstream traffic, bounded synchronous
refresh, typed source errors and transient no-store responses. Retain raw upstream
metadata independently of local indexes, rewrite only the client representation and
preserve signed bytes. Its adapter/field matrix assigns this format's P9 tickets and
P10/later handoffs. #624 implements Docker/OCI/Helm OCI remote reads; the
[operations guide](../../operations/registry-remote.md) records verified content,
foreign-layer policy, native-client evidence and the remote cache filename distinction.
Tags remain metadata even though their manifests use native item/package indexing;
raw tags/referrer listings remain independent of that index. Local behavior is unchanged.

## Constraints

- A manifest larger than 4 MiB is refused.
- A tag folder of `team` and the image folder of `team/app` are the same path when both
  exist, as on Artifactory: a folder is a tag because it holds a manifest file, and an
  image because a child of it is a tag.
- Under the subdomain method `from` in a mount carries no repository key, so mounts cross
  images of one repository only.
- What Artifactory answers for blob and manifest deletes and schema-1 pushes, the label
  prefix, the separator in Tag Retention's folder name and the `referrers.json` format are
  inferred (R23 section 10) and on the live-capture list (#216). The anonymous probe's 401
  with the challenge is settled ([RTFACT-9121](https://jfrog.atlassian.net/browse/RTFACT-9121),
  [RTFACT-9659](https://jfrog.atlassian.net/browse/RTFACT-9659),
  [RTFACT-26596](https://jfrog.atlassian.net/browse/RTFACT-26596)).

## Owned follow-up

P28 owns port-per-repository routing (DV-009), complete list-manifest overwrite
cleanup (DV-084) and discovery/implementation of any additional target digest
algorithms, each with its global setting (#1904). P12 supplied native anonymous-access proof (#303);
P9 supplies remote reads. The virtual repository sections below cover pulls, pushes, listings, referrers and foreign layers. P41 broadens supported native clients.

Docker documents [Registry V1 removal and schema-1 removal](https://docs.docker.com/engine/deprecated/)
with V2 and schema-2/OCI replacements. These specific old wire contracts may stay
excluded; migrate images to the supported manifest formats and registry endpoint.
Preserve the existing V1 auth-configuration shim and configuration round-trip where
clients still use them. This does not exclude classic Helm or other OCI artifacts.

The [capability roadmap](../../implementation/capability-roadmap.md) records the
phase boundaries under decision [0042](0042-capability-scope-and-supersession.md).

## Verification

- Unit tests per operation for each error code and status in the table, the headers named
  above, chunk ordering, resumed sessions after a restart, digest mismatches, mounts with
  and without read permission, and a streamed upload that never buffers a layer.
- Layout tests: after `docker push`, a multi-architecture `buildx` push and a push by digest,
  AQL finds the files and properties `jf` searches for (R23 6).
- The OCI conformance job (decision [0015](0015-testing-and-acceptance.md)) with all four
  categories. Of the suite's 79 specifications at v1.1.1, 73 pass and these 6 are skipped
  by design:
  - "Get tag name from environment" and "Populate registry with test tags (no push)" run
    only when the job pulls or discovers without pushing; it pushes.
  - "Cross-mounting without from", with automatic content discovery on and off, run only
    with `OCI_AUTOMATIC_CROSSMOUNT` set; a mount without `from` opens a session instead.
  - "GET request to test digest within cross-mount namespace" follows only a mount that
    answered 201. The suite asks for tokens scoped to the target repository alone, so the
    mount falls back to an upload session (202), which the specification allows, and the
    suite runs its 202 follow-up instead.
  - "GET request to deleted blob URL should yield 404" follows only a blob `DELETE` that
    succeeded; blob `DELETE` answers 405 here.
- Acceptance: `docker`, `crane`, `oras` and `cosign` round trips, `jf docker push` and
  `jf docker pull` with `--build-name` and `--build-number` followed by
  `jf rt build-publish`, `jf rt build-docker-create` for an image pushed by `crane`,
  `jf rt docker-promote`, and a `docker buildx` multi-architecture push followed by
  `jf docker build` with `JFROG_RUN_NATIVE` set, whose build-info takes the base image's
  layers and the pushed platform layers from the exact paths `<name>/sha256:<hex>`
  (R23 5.1). `crane pull` of an image whose manifest and layers redirect to the fake
  CloudFront edge of decision 0029. `jf docker buildx build` runs the same command.
- **Not delivered (owner: P26).** `jf docker scan` calls the Xray scanning stub and has no registry round-trip proof.

## References

- [Research 23](../23-docker-oci-registry.md)
- OCI Distribution Specification v1.1.1: <https://github.com/opencontainers/distribution-spec/blob/v1.1.1/spec.md>
- `distribution/distribution` v3.0.0 (`678b095af9c9`), `registry/api/errcode/register.go`
- jfrog-cli-artifactory `4a0f3827cfa0`, `artifactory/commands/ocicontainer`
- <https://docs.jfrog.com/artifactory/docs/additional-docker-information.md>
- <https://docs.jfrog.com/integrations/reference/promotedockerimage.md>


## P10 virtual pulls (DKR-01)

Manifest and blob GET/HEAD work through Docker, OCI and Helm OCI virtuals.
The Docker format obtains `virtual.Members` in resolve order: priority local/
federated members, priority remote caches and upstreams, then the same groups for
other members. Nested virtuals flatten once, their path filters included. The
first readable member holding the resource wins; a priority member's miss does
not end the walk. Tag pulls use this order unless the virtual enables timestamp selection (DKR-04). Tags are never location-cache keys.

The original virtual image scope is validated before member resolution. Read on
real members makes the image readable through the virtual, as the shared engine
permits; a permission target cannot name a virtual repository. Each candidate then
requires the member's direct read permission on `<image>/`, including the exact
file-permission semantics of the existing registry. A narrow descendant permission
cannot widen to a whole-image pull. Token scopes remain
`repository:<virtual>/<image>:pull`; a member does not require another token scope.
A caller who cannot read the virtual is refused as a local pull is. An unreadable,
blacked-out, excluded or unavailable member is passed over, and an exhausted walk
answers 404 `MANIFEST_UNKNOWN` or `BLOB_UNKNOWN`.

The virtual's download patterns apply first, including to administrators. Local
members preserve their existing manifest/blob lookup and download headers. Remote
cache steps use cache-only reads and the shared `remote.Fresh` rule against
matching current-source cache entries. Expired online content passes to the
upstream step; offline and origin-restricted reads retain stale-cache reuse.
Upstream steps use that remote's source service,
retaining its credentials, refresh/offline/no-store policy and delivery fence.
A chosen remote result uses the existing remote response path. No content is
written to the virtual, and `X-Artifactory-Docker-Registry` names the serving member
on manifests as it does on a direct read. Blob responses retain their existing
absence of that header.

A bounded in-process cache remembers digest locations for 24 hours, up to 10,000
entries, using separate manifest/blob keys within the budget. A hint still checks
current membership, permission and policy. A miss drops the hint and walks again.
A configuration fingerprint includes the virtual, nested virtuals and real members;
changes to membership or patterns invalidate all hints for that virtual before
reuse. Revision metadata is bounded by live entries. In-flight older reads cannot
turn a hint into authority: the next request checks its current revision again.

`FindParentManifestLists` selects the first member holding the tag and searches
only that member for parents. A remote contributes its retained manifest tree,
without enumerating unknown upstream tags; transient child reads are closed and
are not counted as downloads. Existing direct REST behavior is retained.
DKR-02 covers publishing and deletion refusals. DKR-03 serves virtual tags and catalogs, and DKR-04 merges referrers. Promotion to a virtual target returns 400.

Primary sources checked 2026-11-17:
[Additional Docker Information](https://docs.jfrog.com/artifactory/docs/additional-docker-information)
confirms virtual pull and normal resolution-order behavior;
[Find Parent Manifest Lists](https://docs.jfrog.com/artifactory/reference/findParentManifestLists)
requires repository Read and defines the REST response. The verified official
7.161.26 OSS archive's `ConstantValues` 802–809 confirms the cache defaults.
**[I], #216/P19:** public sources do not settle serving-member registry headers,
tag-keyed manifest caching, or virtual parent-list selection. The implementation
uses DKR-01's explicit fallbacks: serving-member header, digest-only keys and the
first holding member. Remote parent lookup is limited to retained metadata because
upstream registries expose no reverse-parent enumeration API. No trial/live
Artifactory capture was used.

`registry_virtual.feature` qualifies pinned crane 0.22.1, ORAS 1.3.6 and Helm 4.3.1
with local and remote members, tag/digest resolution and exact artifact/chart bytes.
The Docker daemon scenario uses the existing Linux-only harness. Controlled-upstream
server tests cover all three types, nested members, duplicates, permissions,
priority misses, policies, cache counts/invalidation, token scopes and parent lists.

The following results compare `dbd75b7f7` with DKR-01, before DKR-02 to DKR-04.

| Request | Main | DKR-01 |
|---|---|---|
| Manifest GET/HEAD by local tag | 405 | 200, serving member `first` |
| Manifest GET/HEAD by digest | 405 | 200, same local bytes/digest |
| Blob GET/HEAD | 405 | 200, same member bytes/digest |
| Remote-only manifest GET/HEAD | 405 | 200, serving member `remote` |
| Missing manifest | 405 | 404 `MANIFEST_UNKNOWN` |
| Only unreadable local holds the tag | 405 | 404 `MANIFEST_UNKNOWN` |
| Pull token issuance | 200 | Same 200; virtual token now pulls |
| Push / catalog / tags / referrers | 405 | Same 405 and refusal text |
| DeleteDockerTag | 405 | Same 405 and refusal text |
| FindParentManifestLists, local child without parents | 405 | 200, empty parent list |

## P10 virtual pushes (DKR-02)

Docker, OCI and Helm OCI uploads and manifest PUT map through ENG-09's existing
`virtual.DeployTarget` to an existing local/federated DDR. Write and overwrite
Delete are checked on that member's image. The original virtual URL, realm and
token scope remain in use; upload status/cancel and every `Location` keep that
address. A virtual without a valid DDR answers 405 `UNSUPPORTED`, `Allow: GET`,
with the shared R6 message. Runtime mapping retains ENG-09's class/existence
contract; configuration saving enforces membership.

Virtual patterns apply before DDR patterns, including to administrators, against
the image name. `ImageWriteConfig` then supplies a per-request configuration copy
whose already-checked patterns cannot reject generated `_uploads`/digest files.
No persisted descriptor changes, and ordinary REST item writes still check their
full paths. Blackout and all other repository settings remain in effect.

Blob/tag HEAD uses the existing read walk. A caller authorized only to push into
the DDR receives not found for an otherwise unauthorized HEAD, including when an
unreadable member holds the tag; GET retains its authorization refusal. Only
401/403 authorization failures may become this probe miss; lookup faults remain
server errors. A push token grants only the requested virtual image's push action
with DDR Write alone, and grants neither member scopes nor read disclosure.

Before committing a manifest, missing referenced content is imported through the
same readable-member walk. Stored local/cache items are linked by checksum;
remote streams are verified as uploads, with the source revalidated at publication.
Remote cache-fill, offline, origin and download policies remain the remote's own.
Failed/forbidden imports leave the existing `MANIFEST_BLOB_UNKNOWN` check to refuse
the manifest. 7.x copies a layer held elsewhere into the target too, as the pushing user
([RTFACT-22486](https://jfrog.atlassian.net/browse/RTFACT-22486),
[RTFACT-27094](https://jfrog.atlassian.net/browse/RTFACT-27094)) **[J]**; that it also
imports a remote-only blob not yet cached is **[I]**. Index children already visible through HEAD are recursively imported
by digest with their references; the existing child/blob presence and size checks
are retained. Optional subjects and foreign layers retain their direct-push rules.
Import traversal is bounded to eight levels and 256 distinct references, with the
budget checked for every addition. A virtual `from` mount resolves through its
members; a virtual mount destination stores the blob in its DDR.

Manifest/blob DELETE through a virtual returns 400 with no body and changes no
member. `DeleteDockerTag` returns Artifactory's 400 envelope with
`Unable to delete a manifest from a virtual repository`.

Primary research and unresolved **[I]** choices are recorded in
[research 23](../23-docker-oci-registry.md#p10-virtual-pushes-dkr-02-2026-11-17) and
[#216](https://github.com/weaveplatform/artifactweave/issues/216): virtual locations,
registry no-DDR envelope, current deletion bodies, remote-only imports, index-child
import details, and write-only push/probe behavior. No live/trial capture was used.

The following results compare `75090fe97` with DKR-02, before DKR-03 and DKR-04.

| Request | Main | DKR-02 |
|---|---|---|
| Upload POST | 405 | 202; virtual Location |
| Upload GET / PATCH / PUT | 405 / 405 / 405 | 204 / 202 / 201; virtual Locations |
| Upload cancellation DELETE | 405 | 204 |
| Tag HEAD before final PUT | 404 `MANIFEST_UNKNOWN` | Same 404 |
| Manifest PUT, blobs in another member | 405 | 201; complete image in DDR |
| Manifest HEAD after PUT | 404 | 200, registry header names DDR |
| Manifest / blob DELETE | 405 / 405 | 400 / 400, empty bodies |
| DeleteDockerTag | 405 | 400, Artifactory refusal |
| Mount from virtual to local | 202 upload fallback | 201 mounted |
| Push with no DDR | 405 generic virtual refusal | 405 R6 message, `Allow: GET` |
| Existing pull / catalog / tags / referrers | 200 / 405 / 405 / 405 | Same statuses and bodies |

## P10 virtual listings (DKR-03)

Docker, OCI and Helm OCI virtual repositories merge sorted member tag and image
streams in `Compare` order, keeping each name once. Each merger retains one pending
name per member. A page reads only the names it returns and the next visible name;
filtered/invalid folders can require additional store rows. Long pages keep the
existing bounded buffering and reopen streams after the buffered cursor. `Link`
retains the virtual address. Zero-sized pages and beyond-end tag cursors return
empty arrays; image existence is independent of the cursor, and probes stop after
the first qualifying member. Direct local response semantics remain unchanged.

Virtual and member patterns filter names before paging. Catalog permission is Read
on any path of each real member, including a caller whose Read is scoped to another
image; catalog names are metadata, while pulls retain their own permission checks.
Virtual tag candidates retain per-tag member authorization and canonical manifest
pattern checks. A member that no longer permits delivery is omitted before headers;
a real storage fault remains 500. Registry token scopes retain the original virtual
image, and catalog requests require `registry:catalog:*`.

A remote's own `_catalog` now reads its upstream through the normal source policy,
root-folder Read scope, cache and late authority fences. The upstream transport
allows an empty image only for GET `_catalog`, under a separate catalog bearer
scope; repository pull scopes cannot reuse its token. Upstream pages are bounded
and joined as existing remote tags pages are (16 MiB/128 pages). The decoded immutable
catalog shares the 64 MiB listing budget, keyed separately from tags by source-body
digest. A remote `dockerProjectId` is a pull namespace: only matching catalog names
are exposed, with the project prefix removed, using logarithmic interval/cursor
seeks rather than per-page scans. It does not create a merged virtual-list cache.

The registry-wide catalog now includes virtual images under `<virtual>/<image>`;
remotes remain addressable through their own catalog and stay out of that aggregate
[I]. Remote failures contribute no names to a virtual; with no qualifying tag
member, tags answer 404 `NAME_UNKNOWN` [I]. No local cache-item enumeration replaces a
failed upstream catalog. Source-policy behavior for cached metadata remains intact.

Primary sources and remaining inferences are in research 23's DKR-03 section and #216.
Cold/refresh cache-fill permissions retain the intended contract recorded in
#1587: the cold scoped-Read test grants separate cache-fill authority, while the
fresh-cache test grants only path-scoped Read after an administrator primes it.
The separate PyPI cache-publication defect in #1670 was fixed in [#1694](https://github.com/weaveplatform/artifactweave/pull/1694).

### P10 timestamp selection, referrers and foreign layers (DKR-04)

A virtual with `resolveDockerTagsByTimestamp: true` chooses the readable local or
federated tag manifest with the greatest modified time, breaking ties in effective
member order. Only when no such member holds the tag does it try remote cache and
upstream steps in their existing order. A remote-owned failure passes to the next
member. Digest pulls retain their normal walk and member-location hints.
[Resolve Latest Docker Image](https://docs.jfrog.com/artifactory/docs/additional-docker-information)
settles the local-before-remote choice; the remote-cache grouping and tie rule
remain **[I]** for #216.

Virtual referrers now require image Read and the original virtual token scope
before any member search. They merge readable local/federated results in effective
order, first digest wins, retaining `artifactType`, annotations,
`OCI-Filters-Applied` and the empty OCI index's 200. This follows the subject
permission hardening in [CVE-2026-66380](https://docs.jfrog.com/releases/docs/jfrog-security-advisories#cve-2026-66380---authenticated-users-may-access-private-oci-referrer-metadata).
Remote cache/upstream contributions remain absent under 7.161.26's default
`oci.fetch.referrers.from.remote.cache.enabled=false`; merge order is **[I]**.

`cachingLocalForeignLayersEnabled` enables the inferred local-manifest foreign
blob fallback only after the ordinary member walk misses. The current eligible
local/federated manifest supplies its descriptor and first URL. Its full path
must remain visible through root/nested/member policy before it can authorize a
fetch. The first allowed remote retains its source identity, cache policy,
authority and publication fences. The existing sanitized foreign transport
checks URL patterns, DNS and redirects, strips same-origin credentials/custom
headers/cookies, and pins digest plus exact size. A flag-off pull is unchanged;
already cached blobs still use the ordinary walk. The exact selection is **[I]**
from the [XSD](https://docs.jfrog.com/installation/docs/artifactory-configuration-xsd)
and [remote settings](https://docs.jfrog.com/artifactory/docs/remote-repositories),
recorded in research 23 and #216. No new global policy bypass is introduced.
