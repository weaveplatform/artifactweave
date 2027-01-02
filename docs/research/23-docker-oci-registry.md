# Docker and OCI registry

Research baseline: **2026-10-16**.

Checked against: **Artifactory 7.161.32** (self-managed; SaaS 7.174.0) on 2026-10-17, by [#341](https://github.com/weaveplatform/artifactweave/issues/341); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)); [the 7.x check](#12-artifactory-7x-check) records it.

Phase P6 serves Docker and OCI images from local `docker`, `oci` and `helmoci` repositories;
[research 30](30-helm.md#6-helm-oci) checks what Helm charts need beyond it.
[Research 04](04-package-protocols.md) sketched the protocol, [research 17](17-undocumented-shapes.md)
resolved the token challenge, and decisions [0003](decisions/0003-repository-model.md),
[0005](decisions/0005-authentication-and-tokens.md), [0015](decisions/0015-testing-and-acceptance.md),
[0018](decisions/0018-package-index.md) and [0029](decisions/0029-cdn-delivery-and-download-redirect.md)
set the direction. This report collects what the specification, Artifactory and its clients
do where those leave a point open. Decision [0031](decisions/0031-docker-oci-registry.md)
records the choices.

P6's local registry and native-client/conformance exits are complete; P8 adds the
Helm OCI exit proof described in [research 30](30-helm.md). P9 now implements remote
registry fetching; P10 DKR-01 adds virtual manifest and blob reads. The upstream and Artifactory claims marked
**[I]** below remain live-comparison work even where the corresponding local handler
is implemented ([build status](../implementation/plan.md#build-status)).

**Roadmap ownership (2026-10-21).** P28 owns port-per-repository routing, complete
list-manifest overwrite cleanup and the target digest-algorithm contract, each with its
global setting (#1904); P12 supplied native anonymous access (#303). Decision
[0031](decisions/0031-docker-oci-registry.md#owned-follow-up) separates these gaps from
the specifically superseded Docker V1/schema-1 protocols. Current P6/P8 results do
not claim those planned capabilities.

Each claim is labelled:

| Label | Means |
|---|---|
| **[D]** | documented at the cited URL, read on 2026-10-16 |
| **[S]** | seen in source code at the cited commit |
| **[KB]** | stated in a JFrog knowledge-base article at the cited URL |
| **[J]** | recorded in JFrog's public Jira: an issue fixed in a 7.x release, or a JFrog staff comment or reproduction on it ([research README](README.md#target-version-and-sources)) |
| **[I]** | inferred from the documented facts; not stated by any source |

Sources:
- **The OCI Distribution Specification** v1.1.1 (`spec.md` at tag `v1.1.1`), and `main` at
  `9727462` for what was added after that release.
- **The conformance suite** in the same repository, `conformance/` at tag `v1.1.1`.
- **The reference registry** `distribution/distribution` v3.0.0 (`678b095af9c9`),
  `registry/api/errcode/register.go`, for the status each error code is sent with, and
  `registry/storage/{ocimanifesthandler,schema2manifesthandler,manifestlisthandler}.go` for
  what a manifest push checks.
- **The OCI Image Specification** v1.1.1 (`descriptor.md` at `de7a13cc5ce0`).
- **JFrog's documentation:** `docker-repositories` and `additional-docker-information` under
  `https://docs.jfrog.com/artifactory/docs/` (read with `.md` appended), and
  `https://docs.jfrog.com/integrations/reference/promotedockerimage.md`.
- **JFrog's knowledge base:** "Docker login" in *How to debug Docker configuration issues*
  (`jfrog.com/help/r/artifactory-how-to-debug-docker-configuration-issues/docker-login`),
  *How to troubleshoot Docker problems* (`.../docker-login-docker.art.local`), *How to fix
  a missing signature key Docker client error* (2021), and, read on 2026-10-18, *Artifactory
  404 MANIFEST_UNKNOWN when retrieving Docker manifests from an Artifactory remote repository
  using curl*
  (<https://jfrog.com/help/r/artifactory-404-manifest-unknown-when-retrieving-docker-manifests-from-an-artifactory-remote-repository-using-curl>).
- **JFrog's public Jira:** the issues cited by key, at `https://jfrog.atlassian.net/browse/<KEY>`,
  read through `rest/api/2/issue/<KEY>` on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).
- **The cached search definitions** in `.specoracle/artifactory-searches-api/`:
  `listDockerRepositories`, `listDockerTags` and `findParentManifestLists`, and the reverse
  proxy configuration in `.specoracle/administration-jfrog-platform-rest-apis/`.
- **The JFrog CLI** `jf` 2.126.0 and the modules it pins: jfrog-cli-artifactory
  `4a0f3827cfa0` (`artifactory/commands/ocicontainer`, `artifactory/commands/container`) and
  jfrog-client-go `0646d7b50f9a` (`artifactory/services/dockerpromote.go`).
- **Docker's deprecation list**, `docs/deprecated.md` in `docker/cli` on 2026-10-16.

Artifactory's Docker support is not in the open-source edition, so the
`knottnhupfer/artifactory-oss` mirror used by research 22 holds none of it. Artifactory's own
behaviour below is documented or seen in its clients; where neither shows it, the claim is
**[I]** and the point is on the live-capture list ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).

## 1. The protocol

### 1.1 Endpoints

- **[D]** The specification's endpoints, from its summary table:

  | ID | Method | Path | Success | Failure |
  |---|---|---|---|---|
  | end-1 | `GET` | `/v2/` | 200 | 404, 401 |
  | end-2 | `GET`, `HEAD` | `/v2/<name>/blobs/<digest>` | 200 | 404 |
  | end-3 | `GET`, `HEAD` | `/v2/<name>/manifests/<reference>` | 200 | 404 |
  | end-4a | `POST` | `/v2/<name>/blobs/uploads/` | 202 | 404 |
  | end-4b | `POST` | `/v2/<name>/blobs/uploads/?digest=<digest>` | 201, 202 | 404, 400 |
  | end-5 | `PATCH` | `/v2/<name>/blobs/uploads/<reference>` | 202 | 404, 416 |
  | end-6 | `PUT` | `/v2/<name>/blobs/uploads/<reference>?digest=<digest>` | 201 | 404, 400 |
  | end-7 | `PUT` | `/v2/<name>/manifests/<reference>` | 201 | 404, 413 |
  | end-8a | `GET` | `/v2/<name>/tags/list` | 200 | 404 |
  | end-8b | `GET` | `/v2/<name>/tags/list?n=<integer>&last=<tagname>` | 200 | 404 |
  | end-9 | `DELETE` | `/v2/<name>/manifests/<reference>` | 202 | 404, 400, 405 |
  | end-10 | `DELETE` | `/v2/<name>/blobs/<digest>` | 202 | 404, 400, 405 |
  | end-11 | `POST` | `/v2/<name>/blobs/uploads/?mount=<digest>&from=<other_name>` | 201, 202 | 404 |
  | end-12a | `GET` | `/v2/<name>/referrers/<digest>` | 200 | 404, 400 |
  | end-12b | `GET` | `/v2/<name>/referrers/<digest>?artifactType=<artifactType>` | 200 | 404, 400 |
  | end-13 | `GET` | `/v2/<name>/blobs/uploads/<reference>` | 204 | 404 |

- **[D]** Three endpoints are on `main` only: `end-4c`
  (`POST .../blobs/uploads/?digest-algorithm=<algorithm>`, for a digest other than
  `sha256`), `end-7b` (`PUT .../manifests/<digest>?tag=a&tag=b`, which answers an `OCI-Tag`
  header for each accepted tag) and `end-14` (`DELETE` on the upload location, 204, which
  cancels a session). v1.1.1, the latest release, has none of them, and its conformance
  suite tests none of them.
- **[D]** `<name>` matches
  `[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*(\/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*`. A tag is at
  most 128 characters and matches `[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}`. A `<reference>` is a
  tag or a digest and nothing else.
- **[D]** `Docker-Content-Digest` and `Docker-Distribution-API-Version` are legacy headers
  clients should not depend on; `TAG_INVALID` and `MANIFEST_UNVERIFIED` are legacy schema-1
  codes in the same position.

### 1.2 Rules for pushes and reads

- **[D] Blob uploads.** `POST` opens a session: 202 with a `Location` holding a unique
  session id. A chunk's `Content-Range` is inclusive, the first starts at 0, and chunks must
  arrive in order or the registry answers 416. Each accepted chunk answers 202 with
  `Location` and `Range`. Closing with `PUT ?digest=` answers 201 with the blob's
  `Location`, and a `GET` on the session answers 204 with `Range` and `Location`. A registry
  that does not take single-request monolithic uploads answers 202 and the client follows
  with a `PUT`. If it has a minimum chunk size it says so with `OCI-Chunk-Min-Length`.
- **[D] Mounts.** A mount answers 201 with the blob's `Location`; a registry that cannot
  mount the blob answers 202 with a session instead.
- **[D] Manifests.** A successful push answers 201 with `Location`, and
  `Docker-Content-Digest` equal to the client's digest. Registries should accept manifests
  of at least 4 MB and answer 413 above their limit. A manifest whose blobs or child
  manifests are unknown is refused with `MANIFEST_BLOB_UNKNOWN`, except that a `subject`
  naming a manifest that does not exist must be accepted. When the manifest has a
  `mediaType`, clients set `Content-Type` to it.
- **[D] Descriptor sizes.** A descriptor's `size` is required and gives "the size, in
  bytes, of the raw content"; "if the length of the retrieved content does not match the
  specified length, the content SHOULD NOT be trusted" (image specification,
  `descriptor.md`). The distribution specification asks nothing of sizes at a push; a
  manifest that fails a registry's checks is `MANIFEST_INVALID` (code-6), and
  `SIZE_INVALID` (code-10) is for an upload whose length is wrong.
- **[S] The reference registry checks presence only.** Its OCI, schema-2 and manifest-list
  handlers `Stat` each descriptor's digest and never compare the descriptor's size with
  the stored content.
- **[D] Subject and referrers.** A registry with the referrers API answers a push carrying
  `subject` with `OCI-Subject: <subject digest>`. The referrers response is an image index
  (`application/vnd.oci.image.index.v1+json`), never 404 once supported, and empty when
  nothing matches. Each descriptor carries the manifest's `artifactType`, or for an image
  manifest without one the config's `mediaType`, and the manifest's annotations. Filtering
  on `artifactType` is a should; when applied, `OCI-Filters-Applied: artifactType` says so.
- **[D] Tags.** `tags/list` returns tags "in lexical order (i.e. case-insensitive
  alphanumeric order)", limited by `n` and continuing after `last`, with a `Link` header
  for the next page.
- **[D] Deletes.** Deleting a tag or a manifest answers 202; a registry that disables
  either answers 400 or 405. Deleting a blob answers 202, 404 when unknown, and 400 or 405
  when disabled. After a manifest delete its digest and every tag pointing at it answer 404.

### 1.3 Error codes

- **[D]** A 4xx body may be in any format; a JSON body must be
  `{"errors":[{"code","message","detail"}]}`. `code` is one of the fourteen in the table
  below, `message` is optional and `detail` is optional arbitrary JSON.
- **[S]** The reference registry sends each code with one status, which the clients have
  been written against:

  | Code | Status | Code | Status |
  |---|---|---|---|
  | `BLOB_UNKNOWN` | 404 | `NAME_INVALID` | 400 |
  | `BLOB_UPLOAD_INVALID` | 404 | `NAME_UNKNOWN` | 404 |
  | `BLOB_UPLOAD_UNKNOWN` | 404 | `SIZE_INVALID` | 400 |
  | `DIGEST_INVALID` | 400 | `UNAUTHORIZED` | 401 |
  | `MANIFEST_BLOB_UNKNOWN` | 400 | `DENIED` | 403 |
  | `MANIFEST_INVALID` | 400 | `UNSUPPORTED` | 405 |
  | `MANIFEST_UNKNOWN` | 404 | `TOOMANYREQUESTS` | 429 |

  It also defines `RANGE_INVALID` with 416, for an out-of-order chunk, outside the
  specification's list.
- **[D]** The conformance suite expects `UNSUPPORTED` when a tag delete answers 400, and a
  body with a code from the list when a malformed manifest reference
  (`sha256:totallywrong`) answers 400; 404 is also accepted there.

### 1.4 Schema 1

- **[D]** Docker deprecated pushing and pulling image manifest v2 schema 1 in 19.03,
  disabled it by default in 26.0 and removed it in 28.2, which refuses to pull such an
  image. Its replacements are schema 2 and the OCI image specification.
- **[S]** Artifactory's repository configuration has `blockPushingSchema1`, `true` by
  default in 7.161.26's descriptor (`RealRepoDescriptor`) and read model
  (`RepositoryConfigurationBase`); the v1 reads of Docker, npm and Maven local repositories
  show it `true` ([J] RTFACT-29415, RTFACT-30672, RTFACT-31100), as did a captured
  repository. JFrog's JSON page documents it as `false`. artifactweave defaults it to `true`
  ([research 03](03-repository-configuration-model.md#local-fields),
  [#1493](https://github.com/weaveplatform/artifactweave/issues/1493)).

## 2. Routing and access methods

### 2.1 What Artifactory serves

- **[D]** Artifactory's own path is `<base>/artifactory/api/docker/<repo>/v2/...`. The
  `dockerReverseProxyMethod` field of the reverse proxy configuration
  (`GET /api/system/configuration/webServer`) names the access method: `SUBDOMAIN`,
  `REPOPATHPREFIX` or `PORTPERREPO`. `serverName` holds the base host and
  `serverNameExpression` its wildcard, for example `*.jfrog.com`.
- **[D]** Clients address `<host>/<repo>/<image>:<tag>` on the repository-path method and
  `docker login` takes the host alone. The credentials endpoint is
  `<base>/artifactory/api/docker/<repo>/<v1|v2>/auth`, and a context path cannot be part of
  a registry reference (`docker-repositories`).
- **[D]** Under the subdomain method a proxy maps `<repo>.<host>` to the repository, so the
  server sees `/v2/<image>/...` and takes the repository from the host. Under the ports
  method each repository has its own listener (research 04).
- **[D]** `GET <base>/artifactory/api/docker/<repo>/v2/_catalog[?n=&last=]` answers
  `{"repositories":[...]}` with the image names of one repository, and
  `GET .../v2/<image>/tags/list[?n=&last=]` answers `{"name","tags"}`. From 7.90.1 the tags
  list leaves out tags that do not follow the OCI and Docker naming rules; the switch that
  turns this off is named `...docker.filter.digests.from.tags.list.enabled`, so what it
  drops is digest-named entries. Both lists have been paginated since 5.4.6. The catalog
  needs read permission; JFrog's page for the tags list says it needs "a privileged user".
- **[D]** The catalog shows a path-scoped reader every image: "Any user with read access to a
  repository can view its metadata, which includes the list of package, image, or artifact
  names it holds. This includes users whose access is scoped to a specific path. Access to
  package content is governed separately by your permission targets"
  ([docker-repositories](https://docs.jfrog.com/artifactory/docs/docker-repositories.md), "Repository Metadata and Permissions", updatedAt
  2026-09-21). **[J]** [RTFACT-26945](https://jfrog.atlassian.net/browse/RTFACT-26945) (affects 7.33.6, Done) had a path-scoped
  user refused with 403, and [RTFACT-30175](https://jfrog.atlassian.net/browse/RTFACT-30175) names a system property,
  `artifactory.docker.filter.catalog.by.user.permission`. The verified 7.161.26 OSS
  `ConstantValues.java:753` defaults it to false [S], resolving this [I] in DKR-03.
- **[D]** The `auth` endpoints answer the `config.json` entry keyed by the registry's URL,
  scheme and host only: `{"https://artprod.company.com": {"auth": "<base64>", "email":
  "admin@email.com"}}` ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information.md), "Set Your Docker
  Credentials Manually"). **[I]** No source says which host the key names when the base URL,
  the request's host and a repository subdomain differ, nor whether a port is kept.
- **[I]** No source shows Artifactory answering a registry-wide `GET /v2/_catalog` on the
  repository-path method: its catalog belongs to one repository, and a bare `/v2/_catalog`
  names none.
- **[KB]** JFrog's two knowledge-base walk-throughs of `docker login` disagree on one point.
  Both show an unauthenticated `GET .../v2/` answering 401, then a token `GET` answering 200
  (one with the repository `null`), then the authenticated probe answering 200. One says
  the first 401 is always seen; the other says the 401 is expected when anonymous access is
  off, and that a client which receives 200 "won't use credentials".
- **[J]** The disagreement is settled for 7.x: an anonymous `GET /v2/` answers 401 with the
  challenge while anonymous access is on.
  [RTFACT-9121](https://jfrog.atlassian.net/browse/RTFACT-9121) (4.7.0) gives an anonymous
  caller a placeholder token "so for docker repository a challenge will be sent every time",
  [RTFACT-9659](https://jfrog.atlassian.net/browse/RTFACT-9659) (4.9.0) removed the switch
  that turned this off, and [RTFACT-26596](https://jfrog.atlassian.net/browse/RTFACT-26596)
  (7.29) shows a bare anonymous request answering 401 "even with full anonymous access
  turned on".

### 2.2 Parsing a registry path

- **[I]** On the repository-path method the first segment after `/v2/` is always the
  repository key and the rest is `<name>`, so no image name can be mistaken for a key. The
  two registry-wide paths, `/v2/token` and `/v2/_catalog`, have one segment, and every
  repository operation has at least three (`<repo>/<name>/<kind>`), so a repository called
  `token` stays addressable.
- **[I]** `<name>` may contain `blobs`, `manifests`, `tags`, `referrers` and `uploads` as
  components (`team/manifests/app` is valid). Matching the operation from the end of the
  path is unambiguous: a reference never contains `/`, a digest always contains `:`, and
  `uploads` cannot be a digest.
- **[I]** `_catalog` cannot be a name component (the grammar forbids a leading `_`), so
  `/v2/<repo>/_catalog` cannot be a repository operation either.
- **[D]** Docker clients refuse upper-case letters in a reference, and a Docker, OCI or
  Helm OCI key "cannot contain uppercase letters or an underscore"
  ([repository management overview](https://docs.jfrog.com/artifactory/docs/repository-management-overview.md);
  [research 03](03-repository-configuration-model.md#key-rules)), so a key reaches the
  server as it was created. Artifactory keys are unique without regard to case (decision
  0003), so the lookup also matches a key segment a client wrote in another case.
- **[I]** A key that is still not a valid name component (a leading `-` or `.`, a trailing
  separator, a non-ASCII letter) cannot be sent by a client that checks references.
  Artifactory accepts such keys.
- **[I]** On a layout of tag folders, the tag `app` of the image `team` and the image
  `team/app` share the folder `team/app/`. Both can exist: the folder is a tag because it
  holds a manifest file, and an image because a child of it does.

### 2.3 Remote and virtual repositories

- **[D]** A virtual Docker repository searches its members in six groups, local and
  federated members, then remote caches, then remote upstreams, first for members with
  `priorityResolution` and then for the rest, each group in configured order after nesting
  is flattened ([decision 0008, R1](decisions/0008-virtual-repositories.md#r1-member-order)).
  It pushes to `defaultDeploymentRepo`. A remote to Docker Hub needs `enableTokenAuthentication`, and
  `externalDependenciesEnabled` allows foreign layers (research 04).
- **[S]** jf reads a remote's content from `<key>-cache` and looks under `library/` for
  single-segment Docker Hub names (`ocicontainer/docker_utils.go`). For a virtual
  repository it reads `/api/repositories/<key>` and keeps the layers in its
  `defaultDeploymentRepo` (`ocicontainer/buildinfo.go`).
- **[D/S]** P9 serves remote registry reads. P10 DKR-01 walks flattened members for
  manifest/blob GET and HEAD, retaining member policy and selecting the first hit.
  The tag union and `resolveDockerTagsByTimestamp` remain DKR-03/DKR-04.
- **[I]**, #216/P19: `X-Artifactory-Docker-Registry` names the serving member,
  digest hints never key by tag, and parent-manifest queries use the first member
  holding the child. The public 7.x references do not settle these combinations;
  DKR-01 follows its specified fallbacks. Source constants in 7.161.26
  `ConstantValues` 802–809 set 24 hours and 10,000 entries for both virtual
  digest caches. See decision 0031's DKR-01 section for tests and URL evidence.

## 3. Authentication and tokens

- **[D]** The challenge, `service`, `scope`, the `GET`-only token endpoint with the
  repository `null` on the bare probe, and the `{"token","expires_in":3600}` body are in
  research 17 and were confirmed there. The realm is only likely there: the captures that
  show `<base>/artifactory/api/docker/<repo>/v2/token` date from 2017 to 2019.
- **[J]** On the repository-path method, a 7.71.5 capture by JFrog support shows
  `GET /v2/test-docker-local/oras-test/tags/list` challenged with
  `Bearer realm="http://artifactory.com/v2/token",service="artifactory.com",scope="repository:oras-test:pull"`:
  the realm is the bare `/v2/token`, and the scope names the image without the repository
  key, so oras fetches a new token for every request
  ([RTFACT-30264](https://jfrog.atlassian.net/browse/RTFACT-30264), reproduced on 7.71.11
  and closed without a fix). JFrog's documented proxy rewrite sends `/v2/token` to
  `/artifactory/api/docker/null/v2/token`
  ([nginx ingress install](https://docs.jfrog.com/installation/docs/install-jfrog-platform-with-nginx-ingress-controller)).
- **[KB]** JFrog's walk-through says "The Docker client gets an access token" from the
  token endpoint, with `expires_in` 3600.
- **[D]** Artifactory does not store an access token whose expiry is under the Access
  persistence threshold, 10800 seconds by default (`docs/resources/scoped_token.md` in
  `jfrog/terraform-provider-artifactory` at `990e8dfdb64e`). **[I]** A one-hour registry
  token is therefore never stored.
- **[I]** A reported 600-second lifetime for registry tokens obtained with an access token
  is not confirmed by any source read here.
- **[D]** The Docker token scope is `repository:<name>:<actions>` with the actions `pull`,
  `push`, `delete` and `*` (Docker's registry token specification, research 04). On the repository-path method the client's `<name>` includes the repository
  key. 7.71.5 leaves the key out of the challenge's scope (RTFACT-30264, above).
- **[I]** A registry token is useful only for the registry. Nothing in the clients sends
  it anywhere else.

## 4. Permissions

- **[D]** Artifactory's actions are Read, Annotate, Deploy/Cache, Delete/Overwrite and
  Manage (decision 0006).
- **[D]** "Strict Tag Overwrite", on by default and to become permanent by the end of 2026,
  requires Delete/Overwrite to push an existing name and tag (`additional-docker-information`).
- **[D]** Promotion "Requires a privileged user", and JFrog's page for the tags list says
  the same; the catalog needs Read.
- Captured on 7.184.0: a pull needs Read on the tag's own folder, a pull by digest on a
  folder that holds the manifest or blob, and a tags list shows the tags the caller may read
  and answers 404 `NAME_UNKNOWN` when there is none (decision 0031, "Permissions").
- **[I]** The rest follows the item model: referrers need Read in the image, pushes need
  Deploy, deletes need Delete on the folders they remove, and a mount needs Read on the
  source and Deploy on the target. The properties Artifactory sets on a manifest it sets
  itself, so pushing needs no Annotate.
- **[D]** Anonymous pulls work when anonymous access is on and the anonymous user can read
  (research 04, research 17).
- **[S]** A pull by tag without Read answers 403, an anonymous caller's included: 7.161.26 sends a
  manifest read through its download with a response whose authorization-required answer
  is a 403, not a challenge (`DockerManifestResponse.sendAuthorizationRequired`). While
  `hideUnauthorizedResources` is on globally, or through a virtual whose own flag is on,
  the download answers 404 in its place (`DownloadServiceImpl.shouldHideUnauthorisedResponse`,
  `respondResourceNotFound`). The registry envelope of that 404 is closed code **[I]**;
  artifactweave answers `MANIFEST_UNKNOWN` or `BLOB_UNKNOWN` (decision 0031, #2498).

### Permissions compared with 7.184.0

Captured on 7.184.0 on 2027-01-01 with users limited by patterns. artifactweave follows it
in these points:

- A manifest or blob asked for by digest that no readable folder holds answers 404
  `MANIFEST_UNKNOWN` or `BLOB_UNKNOWN`, the same as an absent one. A tag without Read
  answers 403, whether or not it exists.
- Read on `img/multi/**` resolves a multi-architecture tag and none of its platforms. With
  `img/sha256:*/**` as well the whole image is pulled.
- A promotion needs Deploy on the target and Annotate on the target tag, and is refused
  without the latter with 403 "User doesn't have permissions to annotate/write in
  '<image>/<tag>'. Promotion aborted".
- A push to a tag that exists needs Delete, the manifest it already holds included. This is
  captured for the tag a push names, which is the only tag a list push adds (section 5.1).

It keeps its own answer in these:

| 7.184.0 | artifactweave | Reason |
|---|---|---|
| A move whose Delete is missing answers 206, writes the target and leaves the source | 403, nothing is copied | A caller who asked for a move is not left with the image in both places, and `jf rt docker-promote` fails on the 206 too |
| A promotion of a whole image leaves out a tag the caller may not read and answers 200 | 403, nothing is copied | An incomplete copy would be reported as a complete one |
| A delete by digest removes the copies the caller may delete and answers 202 | 403, nothing is removed | A 202 would say that a manifest is gone which a tag still serves |
| A delete by tag without Delete answers 404 `MANIFEST_UNKNOWN` | 403 `UNAUTHORIZED` | The caller learns that a right is missing. The answer is the same for a tag that does not exist, so it tells nothing of what exists |
| A delete by tag and a move ask Delete on the folder alone | On the folder and on its manifest | An exclude pattern such as `img/2.0/*` covers the files of a folder and not the folder |
| A delete by tag answers 404 for a list's tag, as it looks for `manifest.json` alone | 202, the list is removed | A tag that the tags list shows can be deleted |
| A list push by a caller without Deploy on `<image>/sha256:*/` answers 400 when a platform lies under a tag alone, since its copy to the digest folder fails, and 201 when it lies there already | 201 in both | The caller may push the same platform by digest, and the 400 names no missing right |
| Refusals have their own wording for each operation | The wording in decision 0031 | Status and code are the same, which clients read |
| A generic `PUT` that the deployment repository's patterns refuse answers 409 before the permission is asked | The permission is asked first, 403 | A caller without Deploy is not told a repository's patterns |

A generic `PUT` to a virtual repository does not ask the virtual's own patterns, on either.

## 5. Storage layout

### 5.1 Files

- **[D]** A tag is a folder: `<repo>/<image>/<tag>/manifest.json`, with the config and
  layers beside it as `sha256__<hex>` files (research 04). Upload sessions and finished
  uploads live under `<image>/_uploads/` (research 04).
- **[S]** jf's searches confirm the names. It reads `manifest.json`, `list.manifest.json`
  and `sha256__<hex>` in the tag folder, and excludes `<image>/_uploads` "which are copied to
  their final location" (`ocicontainer/remoteagent.go`, `ocicontainer/docker_utils.go`).
- **[S] A manifest pushed by digest** lives in the folder `<image>/sha256:<hex>/` of a local
  repository, with a colon, and the config and layers in it keep their `sha256__<hex>`
  names. `sha256__<hex>` folders are the remote-cache form. jfrog-cli-artifactory says
  "multi-platform images are stored in local under folders like sha256:xyz format but in
  remote it's stored in folders like library/sha256__xyz format"
  (`ocicontainer/docker_dependencies.go`, `applyRepoTypeModifications`). In
  `ocicontainer/docker_utils.go`, `sha256__` is `sha256RemoteFormat`, which
  `modifyPathForRemoteRepo` applies to remote repositories only. **[J]** JFrog's issue on
  multi-architecture deletes lists the same local layout,
  `repo/image/sha256:image1/manifest.json` beside `repo/image/sha256:image1/sha256__img1layer1`
  ([RTFACT-30432](https://jfrog.atlassian.net/browse/RTFACT-30432), Done). artifactweave
  stores them in `<image>/sha256:<hex>/` too (decision 0031,
  [#387](https://github.com/weaveplatform/artifactweave/issues/387)).
- **[S]** `jf rt build-docker-create` falls back to `<image>/sha256__<hex>/*` when its tag
  search finds nothing (`ocicontainer/remoteagent.go`, `searchImage`). That is the
  remote-cache form, so in a local repository the fallback finds no image pushed by digest
  alone, on 7.x as here.
- **[S]** For a multi-architecture tag jf reads `<image>/<tag>/list.manifest.json`, then
  searches every folder under `<image>/` for a `manifest.json` and keys each by its
  `sha256`, which it matches against the list's entries. The platform manifests therefore
  live in folders of their own under the image, which jf finds by digest
  (`ocicontainer/buildinfo.go`, `performMultiPlatformImageSearch`).
- **[S] `jf docker build` and `jf docker buildx build`** run a search of their own. They read
  the platform digests from the list and search the exact paths `<image>/sha256:<hex>` with
  `$eq` (`ocicontainer/docker_manifest.go`, `createSearchablePathForDockerManifestContents`;
  `ocicontainer/docker_utils.go`, `searchArtifactoryForFilesByPath`), adding `library/` and
  `sha256__` only for a remote repository. A platform manifest in a `sha256__<hex>` folder of
  a local repository is therefore not found, and the build-info lacks its layers.
- **[S]** jf takes the image's config digest from `manifest.json` and expects the config as
  `sha256__<config hex>` in the same folder, and takes a manifest's digest from the file's
  `sha256`. The stored `manifest.json` must therefore be the exact bytes the client pushed.
- **[D]** From 7.81 the user interface shows the platform manifests nested under the tag
  folder of a list manifest. From 7.90.5 (SaaS 7.90.1) referrers are tracked in a
  `referrers.json` in the image folder. Neither is read by jf.
- **No platform tags on 7.184.0.** Captured on JFrog 7.184.0 for
  [#2881](https://github.com/weaveplatform/artifactweave/issues/2881): a manifest list or an
  image index pushed to a tag adds that tag alone. The tags list shows it alone minutes later
  too, and after a `docker buildx` push with or without attestations. Each platform's
  manifest is stored in its `sha256:<hex>/` folder, and platforms that were pushed by tag
  keep their own tags. artifactweave does the same (decision 0031, "Platform tags").
- **Digest folders outlive their list on 7.184.0**, as captured for the same ticket. Deleting
  the list, on the item route or by its digest, deleting the platform's own tag afterwards,
  and pushing an image or another list over the list's tag each leave every
  `sha256:<hex>/` folder, also when nothing names it any more. A caller with rights on
  `<image>/<tag>*/**` alone may do each, and is asked nothing about those folders.
  artifactweave does the same.
- **[D] Descriptive platform tags, as documented.** "Starting from Artifactory version
  7.21.2, when you push a platform-specific Docker image, the server automatically adds a
  second descriptive tag that includes the operating system" ([docker-repositories](https://docs.jfrog.com/artifactory/docs/docker-repositories.md),
  "Multi-Architecture Tagging", updatedAt 2026-09-21). jf reads none of them.
  - **[J]** The tag is the list's tag with the platform's os and architecture: after a list
    tagged `1.33` and `latest` naming `linux/amd64` and `linux/s390x`, the tags list held
    `1.33-linux-amd64`, `latest-linux-amd64` and `latest-linux-s390x`
    ([RTFACT-26257](https://jfrog.atlassian.net/browse/RTFACT-26257)). So it is made when the list is pushed, from the index's
    platform fields.
  - **[J]** Each is a tag folder holding the platform's `manifest.json` and its
    `sha256__<hex>` blobs; a list pushed over a single-platform tag moved that tag's manifest
    into it ([RTFACT-26810](https://jfrog.atlassian.net/browse/RTFACT-26810)).
  - **[J]** buildx lists attestation manifests under `unknown/unknown`, and a promotion
    named one `latest-attest-unknown-unknown` ([RTFACT-29773](https://jfrog.atlassian.net/browse/RTFACT-29773)). 7.111.4 then
    "Fixed an issue whereby the Promote Docker Image API renamed sub-manifest tags according
    to their architectures" (RTDEV-55450, [7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed)),
    so a promotion writes none.
  - **[J]** [RTFACT-27249](https://jfrog.atlassian.net/browse/RTFACT-27249) (affects 7.39.0, deferred) and
    [RTFACT-26859](https://jfrog.atlassian.net/browse/RTFACT-26859) (affects 7.31.0, open) report that 7.x no longer adds them
    to buildx pushes.
  - **[I]** No source shows a name for an entry with a variant (`arm/v7`), which entry holds a
    name two entries give, whether Max Unique Tags counts the tags, or a switch to turn them
    off. The capture above settles that 7.184.0 writes none.

### 5.2 Properties

- **[KB]** A knowledge-base article lists the properties a `manifest.json` must carry, and
  says a missing or wrong one makes the Docker client fail with "missing signature key":
  - `docker.manifest`: the tag, the folder's name;
  - `docker.manifest.digest`: `sha256:<hex of manifest.json>`;
  - `docker.manifest.type`: the media type, usually `application/vnd.docker.distribution.manifest.v2+json`;
  - `docker.repoName`: the image name;
  - `sha256`: the hex digest of `manifest.json`.
- **[S]** jf finds a manifest by digest with the AQL
  `items.find({"repo","name":"manifest.json","@sha256":"<hex>","@docker.manifest.digest":"sha256:<hex>"})`,
  so both are properties, not only checksum fields, and it warns when
  `docker.manifest.digest` differs from the local image's digest.
- **[D]** Artifactory extracts an image's labels into properties on `manifest.json`
  (`additional-docker-information`). **[I]** The property name is `docker.label.<label>`; no
  source read here shows the prefix.
- **[D]** From [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed),
  `docker.os` and `docker.architecture`, the image's operating system and architecture, are
  set on `manifest.json` "after pushing or caching a new image". **[I]** Whether a platform
  `variant` is part of `docker.architecture`, and whether `list.manifest.json` gets either
  property: the release note names only `manifest.json`, and no other source describes them.
- **Types, captured on JFrog 7.184.0** for
  [#2881](https://github.com/weaveplatform/artifactweave/issues/2881). Every pushed manifest
  and list has `artifactory.content-type`, its own media type. `manifest.json` also has
  `docker.config.media.type`, the media type of the config. `oci.artifact.type` is the
  manifest's `artifactType` or else the config's media type, on a referrer too, and a referrer
  has `subject`, `sha256:<hex>` of its subject. A list has no `docker.config.media.type`, and
  `oci.artifact.type` and `subject` only when the index sets them. artifactweave writes the
  same (decision 0031, "Types to search by").
- **[D]** Schema-1 images carried `docker.imageId`, `docker.size`, `docker.tag.name`,
  `docker.tag.content` and `docker.repoName` under a V1 layout (`.images`, `repositories`).

### 5.2.1 `artifactory.content-type` on registry reads

Read for [#1396](https://github.com/weaveplatform/artifactweave/issues/1396) on 2026-11-14.
The item route types a file by this property (#1380); the question is whether the registry
does.

- **[S]** 7.161.26's OSS sources hold the Docker add-on's manifest response,
  `DockerManifestResponse`: "When going through the DownloadService the download traffic is
  counted", and its `setContentType` is empty, "we set the content type later on in the flow
  (after the schema conversion if needed)". The type the download would send, which
  `DbStoringRepoMixin.getInfo` takes from the property, never reaches a manifest's answer;
  the add-on, which is not in those sources, sets its own.
- **[S]** The same sources' `AbstractMetadataProviderTest` gives a `docker-local` and an
  `oci-local` `manifest.json` the property, equal to `docker.manifest.type`, beside the five
  properties of section 5.2. A comment on
  [RTFACT-26059](https://jfrog.atlassian.net/browse/RTFACT-26059) (7.19.4) reports changing
  that property on a local `manifest.json` to a list of manifest types ending in `*`, which
  made a pull through Nexus work, so a pushed manifest carries it on 7.x and the registry
  reads it somewhere. artifactweave sets it on a pushed image manifest's `manifest.json`,
  and so serves that file on the item route with its media type (decision 0031, amended
  2026-11-14). 7.184.0 sets it on an index's `list.manifest.json` too, as captured, and so does
  artifactweave: the property is the file's own media type, and the item route answers with
  it. **[I]** No source shows it on a remote
  repository's cached manifest, so that gets none; Helm OCI, whose metadata provider
  extends the Docker one as OCI's does, gets it as OCI does.
- **[S]** A blob `GET` on 7.55.8 sends the headers `RequestResponseHelper` writes for a
  download (`ETag`, the `X-Checksum-*` headers, `Accept-Ranges`, `X-Artifactory-Filename`)
  and `Content-Disposition: attachment; filename="sha256__<hex>"`, the form
  `JerseyArtifactoryResponse` writes and `HttpArtifactoryResponse`, which adds `filename*`,
  does not ([RTFACT-29977](https://jfrog.atlassian.net/browse/RTFACT-29977)). Through that
  response the download's type, the property's included, is the answer's, unless the add-on
  sets another after it. Its `Content-Type` was `application/octet-stream`, the path's type,
  on a blob without the property.
- **[I]** No source shows a blob or a manifest that carries the property read through the
  registry. artifactweave keeps the blob's `application/octet-stream` and the manifest's
  pushed media type (`TestAccRegistryBlobIgnoresContentTypeProperty`,
  `TestAccRegistryManifestIgnoresContentTypeProperty`), section 10.

### 5.3 Deleting and retention

- **[D]** "the Docker client does not support DELETE commands"; images are deleted through
  the REST API with `DELETE <base>/artifactory/<repo>/<image>[/<tag>]`, which also removes
  layers no other tag uses. Empty folders are pruned every five minutes.
- **[D]** From 7.91.0 `DELETE <base>/artifactory/api/docker/<repo>/v2/delete` with
  `{"dockerRepository","tag"}` deletes a multi-architecture tag and its platform
  manifests. Before 7.118.0 that also deleted manifests and layers other tags shared; from
  7.118.0 "shared manifests and layers are protected from deletion". Research 02 lists it
  with 200. Captured on JFrog 7.184.0: 200 `text/plain` with the text `Deletion`. The list's
  tag goes with the `sha256:<hex>/` folders that no other list names, and a platform's own tag
  stays. A caller with rights on `<image>/<tag>*/**` alone gets 206 `text/plain`, "Promotion
  executed successfully; however, there were not enough permissions to delete all artifacts
  under '<repo>/<image>/<tag>'.": the tag is gone and the folders stay. With Delete on
  `<image>/sha256*/**` too it is 200 and they go. artifactweave answers the same.
- **[D] Max Unique Tags** (`maxUniqueTags`) defaults to 0, no limit. When a push takes an
  image over the limit, the oldest tag is removed, first in first out; `latest` is not
  exempt; only the pushed image is checked. Captured on JFrog 7.184.0 with a limit of 1: the
  older of two lists goes with the digest folders that only it names and with its platform's
  tag, while the kept list keeps its platforms and its platform's tag. With an image as the
  newest tag every digest folder went, those that nothing had named included; artifactweave
  removes only those a removed list named.
- **What Max Unique Tags counts**, captured on JFrog 7.184.0. A list pushed to `T` names one
  platform, which the tag `foo` holds as well:

  | Limit | Pushed, in order | Kept |
  |---|---|---|
  | 1 | `foo`, `T` | `T`, `foo` |
  | 1 | `old`, `foo`, `T` | `T`, `foo` |
  | 1 | `foo`, `T`, `i1` | `i1` |
  | 2 | `old`, `foo`, `T` | all |
  | 2 | `foo`, `T`, `i1` | all |
  | 2 | `foo`, `T`, `i1`, `i2` | `i1`, `i2` |
  | 1 | `T-linux-amd64`, `T`, another list to `T` | `T` |
  | 2 | `T-linux-amd64`, `T`, another list to `T`, `i1` | `T`, `i1` |

  What a kept list names is kept and not counted, whatever its tag's name, and every other tag
  counts by its age. artifactweave does the same (decision 0031, "Package index"). 7.184.0
  also counts digest folders that no list names, so a push by digest can remove a tag. That is
  a likely fault, and artifactweave does not count them. **[I]** Nor does it count the platform
  tags it added itself before 2027-01-02, while anything stands at their list's tag `T`. After
  `T` is deleted they count, so the next push to an image with a limit can remove older tags.
- **[D] Tag Retention** (`dockerTagRetention`) defaults to 1, keeping no overwritten
  versions. From 2 it keeps that many minus one previous versions of a tag, "renamed by
  their SHA2 hash", first in first out. Removing a tag through Max Unique Tags removes its
  retained versions. Retention removes a list manifest with its platform manifests as one
  unit, for tags pushed through the current upload service. Removed tags go to the trash
  can when it is on. At the default of 1 the overwritten manifest goes there too, at
  `<image>/<tag>/manifest.json`, and the replaced image's layers do not (captured on
  JFrog 7.184.0), which artifactweave follows.
- **[D]** Overwriting a list manifest with a list overwrites only the list, "(default
  behavior)" (on JFrog 7.184.0 every platform folder stayed), unless `artifactory.docker.complete.manifest.override.enabled` is set
  ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information.md), "Tag Retention Logic"). From
  [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed) (SaaS 7.125.3) the Package Settings
  option "Complete list manifest image overwrite" does the same. The setting is global, the
  descriptor's `<repositoriesGeneralConfig><docker><completeListManifestOverwrite>`, false by
  default: "Once saved, this setting will apply to all Docker, OCI, and Helm OCI
  local/federated repositories"
  ([configuration XSD](https://docs.jfrog.com/installation/docs/artifactory-configuration-xsd.md));
  a sibling `explicitConfig` lets the system property decide until the option is saved.
  Neither the Terraform provider nor jfrog-client-go sets it. artifactweave offers neither
  (DV-084).
- **[D]** Overwriting a list with a single manifest removes "all of the sub-manifests related
  to the original revision", and under Tag Retention "the complete structure of the previous
  revision is saved" ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information.md), "Overwriting List
  Manifests with a Manifest and Vice-Versa"; [RTFACT-29681](https://jfrog.atlassian.net/browse/RTFACT-29681)). On 7.184.0 the
  sub-manifests stayed in their digest folders, as captured, and they do here (decision 0031).
- **[D]** From 7.117.1 a promotion that overwrites a tag leaves layers other tags share.
- **[I]** No source shows what a `DELETE /v2/<name>/blobs/<digest>` or
  `DELETE /v2/<name>/manifests/<reference>` answers on Artifactory.

## 6. What the JFrog CLI reads

- **[S] `jf docker push` and `jf docker pull`** run the `docker` client, then build the
  build-info from the stored image: `GET /api/repositories/<key>`, AQL over `items` with
  `$match` and `$nmatch` on `path` (excluding `<image>/_uploads`) and the property search
  in section 5.2, a download of `manifest.json` or `list.manifest.json` and the config
  blob, and `PUT /api/storage` properties (`build.name`, `build.number`, `build.timestamp`)
  on every layer. Paths tried: `<image>/<tag>/*`, then without the first segment, then
  under `library/`, then the digest folder.
- **[S] The repository key comes from a header.** After the docker client finishes, `jf docker push` and
  `jf docker pull` send `HEAD <registry>/v2/<image>/manifests/<tag>` with the server's credentials and read
  the repository key from the `X-Artifactory-Docker-Registry` response header; without it they fail with
  "couldn't find 'X-Artifactory-Docker-Registry' header" (jfrog-cli-artifactory `4a0f3827cfa0`,
  `artifactory/commands/ocicontainer/image.go`, `GetRemoteRepo`). The P6 exit checks (#229) found this.
- **[S] `jf rt build-docker-create`** records an image pushed by another tool (kaniko,
  buildx) from a file of `<image>:<tag>@sha256:<digest>` lines, by the same search.
- **[S] `jf rt docker-promote`** sends `POST api/docker/<source>/v2/promote` with
  `{targetRepo, dockerRepository, targetDockerRepository, tag, targetTag, copy}` and
  expects 200 (`dockerpromote.go`).
- **[S]** `jf docker scan` calls Xray, which answers from a stub (research 10). `jf docker
  build` runs `docker buildx` and then its own exact-path search of `<image>/sha256:<hex>`
  (section 5.1), not the push search.

## 7. JFrog REST operations for Docker

- **[D] Promote** (`promoteDockerImage`, since 3.7): `targetRepo` and `dockerRepository`
  required; `targetDockerRepository` and `targetTag` default to the source's; `tag` omitted
  promotes every tag of the image (since 4.10); `copy` false moves. Answers 200 with plain
  text, 400 for a malformed body, 404 for an unknown repository or image. Local and
  federated sources; Helm OCI images too.
- **[D] A move without Delete.** From [7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed)
  (SaaS 7.110.1, RTDEV-54091), a promotion with `copy:false` by a caller without Delete on
  the source copies the image, leaves the source in place and answers 206, "indicating
  partial success". **[S]** `jf rt docker-promote` accepts 200 only
  (`CheckResponseStatusWithBody(resp, body, http.StatusOK)` in `dockerpromote.go`), so it
  fails on that 206 as it does on a 403. artifactweave refuses such a move with 403 before
  anything is copied (maintainer decision, 2026-10-18), a deviation registered by
  [#378](https://github.com/weaveplatform/artifactweave/issues/378).
- **[D] A repeated multi-architecture promotion** succeeds: [7.84.15](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-78415-self-managed)
  and [7.90.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7905-self-managed)
  fixed a 400 for promoting a multi-architecture image "more than once in the same repository
  with the same source tag and destination tag" (RTDEV-42905). So a target image may already
  hold the list's platform manifests. artifactweave copies each platform manifest the target
  image lacks and skips each one it holds, and a move removes every source platform manifest
  that nothing left in the source image names, held by the target or not. **[I]** No source
  shows a promotion into an image that holds only some of the platforms (section 10).
- **[D] Parent manifests** (`findParentManifestLists`, [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed),
  SaaS 7.119.0): `POST
  .../v2/parentManifests` with `{dockerRepository, tag}` answers
  `{"parentManifestLists":[{"dockerRepository","digest","tags"}]}`; Read on the repository.
- **[D] Catalog and tags list:** section 2.1. **Multi-architecture delete:** section 5.3.

## 8. Tag retention and the package index

- **[I]** For decision 0018 an image is a package (`<image>` in its repository), a tag is a
  version, and the files of the tag folder are the version's files. The order Max Unique
  Tags needs is push time, which is the "manifest timestamps for Docker tags" that
  decision 0018 already names.
- **[D]** A digest-only folder is not a tag. In a local repository it is `sha256:<hex>`
  (section 5.1), which is not a valid tag name, so the 7.90.1 filter keeps it out of the
  tags list ([listdockertags](https://docs.jfrog.com/artifactory/reference/listdockertags.md)).
  A `sha256__<hex>` name is a valid tag and would pass the filter. **[J]** Before the
  filter, a 7.71.5 tags list showed such a folder as the tag `sha256:8947a6ac…`
  ([RTFACT-30264](https://jfrog.atlassian.net/browse/RTFACT-30264)). **[I]** Max Unique
  Tags counts tags, so digest folders do not count towards it.
- **[S]** In `helmoci` repositories every chart pushed by Helm 3.18 or later, Helm 4 included,
  leaves a digest folder beside its tag folder, since Helm pushes the manifest by digest and
  then by tag ([helm/helm#30911](https://github.com/helm/helm/issues/30911)). **[D]** Known
  issue RTDEV-88173 ([known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues)):
  JFrog's cleanup policies count both "manifest nodes" as versions.
  [Research 30 section 6.2](30-helm.md#62-tags-retention-and-helm-318s-two-pushes) records what
  that means for Max Unique Tags and Tag Retention, and decision
  [0039](decisions/0039-helm.md#helm-oci) what artifactweave does with the digest folder.
- **[D]** A version kept by Tag Retention is copied before the overwrite, "renamed
  according to its SHA2 hash", and "continues to be stored in the system"; only a version
  removed beyond the limit goes to the Trash Can
  ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information.md),
  "Use Tag Retention"). **[J]** The cleanup finds kept versions by `docker.manifest=<tag>`,
  ordered by modified time ([RTFACT-26259](https://jfrog.atlassian.net/browse/RTFACT-26259),
  7.24.1), and JFrog calls them "by-digest named tags"
  ([RTFACT-26238](https://jfrog.atlassian.net/browse/RTFACT-26238)).
- **[I]** Only the folder name's separator is not shown. If it follows the digest folders of
  section 5.1, the folder is `sha256:<hex>`, which is where artifactweave keeps it
  (decision 0031).

## 9. The conformance suite at v1.1.1

- **[D]** Four categories, each switched on by its variable: Pull (`OCI_TEST_PULL`), Push
  (`OCI_TEST_PUSH`), Content Discovery (`OCI_TEST_CONTENT_DISCOVERY`) and Content Management
  (`OCI_TEST_CONTENT_MANAGEMENT`). Content Management depends on Push and Content Discovery.
- **[D]** It reads `OCI_ROOT_URL`, `OCI_NAMESPACE`, `OCI_CROSSMOUNT_NAMESPACE`,
  `OCI_USERNAME`, `OCI_PASSWORD`, `OCI_AUTH_SCOPE`, `OCI_AUTOMATIC_CROSSMOUNT`,
  `OCI_SKIP_EMPTY_LAYER_PUSH_TEST`, `OCI_DELETE_MANIFEST_BEFORE_BLOBS` (default 1),
  `OCI_HIDE_SKIPPED_WORKFLOWS`, `OCI_DEBUG`, `OCI_REPORT_DIR`, and for pull-only runs
  `OCI_MANIFEST_DIGEST`, `OCI_TAG_NAME`, `OCI_BLOB_DIGEST` and `OCI_TAG_LIST`.
- **[S]** What it accepts where the specification gives a choice:
  - a blob delete may answer 202, 404 or 405; on 405 the "deleted blob answers 404" check is
    skipped, and every teardown accepts 405;
  - a tag delete may answer 202, or 400 or 405 when disabled;
  - a manifest with no layers must be accepted unless `OCI_SKIP_EMPTY_LAYER_PUSH_TEST` is
    set;
  - a mount without `from` answers 201 when `OCI_AUTOMATIC_CROSSMOUNT=1`, 202 when it is 0,
    and is not tested when unset;
  - a referrers request for an unknown digest answers 200 with an empty index; a filtered
    request answers two descriptors with `OCI-Filters-Applied`, or all five with a warning.
- **[D]** It is a Ginkgo module in `conformance/`, built with Go and run against the
  registry's URL; it writes an HTML and JUnit report.

## 10. Inferred and undocumented

These go to the live-capture list ([#216](https://github.com/weaveplatform/artifactweave/issues/216)):

1. Settled: `GET /v2/` answers an anonymous caller 401 with the challenge when anonymous
   access is on (section 2.1, RTFACT-9121, RTFACT-9659, RTFACT-26596).
2. What `DELETE /v2/<name>/blobs/<digest>` and `DELETE /v2/<name>/manifests/<tag|digest>`
   answer (section 5.3).
3. Whether a schema-1 push is accepted when `blockPushingSchema1` is false, and what is
   answered when it is true (section 1.4).
4. Whether a registry-wide `GET /v2/_catalog` answers on the repository-path method (section 2.1).
5. The label property prefix (section 5.2) and the properties on `list.manifest.json`.
6. The separator in the folder name of a version kept by Tag Retention (section 8); the
   rest is settled by the docs and RTFACT-26259.
7. The format of `referrers.json` (section 5.1).
8. The lifetime of a registry token obtained with an access token (section 3).
9. Where an uploaded blob stays under `_uploads/` after a manifest references it, and when
   it is removed.
10. The error envelope and status for a push to a remote, and for a registry request to a
    repository of another package type.
11. Which secret the `auth` endpoints put in the `config.json` entry for a caller who
    authenticated with a token.
12. Whether a manifest whose descriptor `size` differs from the stored blob or manifest is
    refused, and with which code (section 1.2).
13. Whether `docker.architecture` includes a platform `variant`, and whether
    `list.manifest.json` carries `docker.os` or `docker.architecture` (section 5.2).
14. Answered on 7.184.0: a list push, buildx's included, adds no descriptive platform tags,
    and the digest folders stay when the list and the platforms' tags are deleted
    (section 5.1). `DELETE /artifactory/api/docker/<repo>/v2/delete` removes them, and Max
    Unique Tags does not count a tag whose manifest a kept list names (section 5.3).
15. The default of `artifactory.docker.filter.catalog.by.user.permission` (section 2.1).
16. Which host the `auth` endpoints key their entry by when the base URL, the request's host
    and a repository subdomain differ, and whether a port is kept (section 2.1).
17. On the repository-path method, whether `MANIFEST_UNKNOWN`'s `detail.manifest` and
    `NAME_UNKNOWN`'s `detail.name` begin with the repository key, and what `detail.name` an
    unknown repository gets (section 12).
18. Whether a multi-architecture promotion into an image that holds some of the list's
    platforms copies the rest, and whether a move then removes the source's copy of a
    platform the target already held (section 7).
19. Whether a blob's `GET` and `HEAD` through the registry send the type its
    `artifactory.content-type` property names, and whether a manifest's property changes
    the `Content-Type` or the `Accept` match of its read (section 5.2.1).
20. Whether 7.x sets `artifactory.content-type` on a remote repository's cached
    `manifest.json` and on a Helm OCI chart's `manifest.json` (section 5.2.1). Answered on
    7.184.0 for an index: its own media type.

## 11. Versions at the research baseline

| Component | Version |
|---|---|
| OCI distribution-spec | v1.1.1 (`spec.md`, `conformance/`); `main` at `9727462` |
| distribution/distribution | v3.0.0 (`678b095af9c9`) |
| jf | 2.126.0 |
| jfrog-cli-artifactory | `4a0f3827cfa0` |
| jfrog-client-go | `0646d7b50f9a` |
| Docker Engine deprecations | `docker/cli` `docs/deprecated.md`, 2026-10-16 |

## 12. Artifactory 7.x check

Checked against Artifactory 7.161.32 on 2026-10-17 ([#341](https://github.com/weaveplatform/artifactweave/issues/341)); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

**Sources.** The audit of 2026-10-18 added JFrog's KB articles, its public Jira and the JFrog clients' sources, under the rules of the [research README](README.md#target-version-and-sources). The check of 2026-10-17 used JFrog's current documentation, read on that day (the pages named below), and the Artifactory release notes: self-managed 7.84.3 to 7.161.32 ([self-managed releases](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases)), SaaS 7.80.0 to 7.174.0 ([SaaS releases](https://docs.jfrog.com/releases/docs/artifactory-saas-releases)), the [known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues) and the [deprecations](https://docs.jfrog.com/releases/docs/artifactory-deprecations). JFrog no longer publishes the notes for 7.0 to 7.83 (the [end-of-life page](https://docs.jfrog.com/releases/docs/artifactory-end-of-life) keeps only their dates), so a change in that range shows only through the current documentation. This report was already written from the 7.x pages ([docker-repositories](https://docs.jfrog.com/artifactory/docs/docker-repositories.md),
[additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information.md), [oci-repositories](https://docs.jfrog.com/artifactory/docs/oci-repositories.md), [listdockertags](https://docs.jfrog.com/artifactory/reference/listdockertags.md),
[listdockerrepositories](https://docs.jfrog.com/artifactory/reference/listdockerrepositories.md), [findparentmanifestlists](https://docs.jfrog.com/artifactory/reference/findparentmanifestlists.md)), read again on 2026-10-17.

**Confirmed for 7.x:**
- Enforce Strict Tag Overwrite: a configuration setting from [7.146.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed), on by default and
  to become permanent at the end of 2026 (DV-035).
- Complete list-manifest overwrite: the behaviour from [7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed) (SaaS 7.107.1), and the
  Package Settings option that turns it on from [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed) (SaaS 7.125.3).
- The referrers API from [7.90.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7905-self-managed) (SaaS 7.90.1), and filtered tag lists.
- `parentManifests` from [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed) (SaaS 7.119.0, which the API page gives as "since
  7.119.0"), needing Read on the repository.
- Shared layers kept when a promotion overwrites a tag ([7.117.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71175-self-managed)).
- A publisher without Delete may not overwrite layer information (CVE-2026-68754, fixed in
  [7.161.16](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716116-self-managed)): decision 0031 asks Deploy and Delete to replace a tag.
- Digest folders: a manifest pushed by digest, every platform manifest of a
  multi-architecture push among them, lives in `<image>/sha256:<hex>/` in a local
  repository, with its blobs as `sha256__<hex>`, and artifactweave stores it there, so a
  `sha256__` name is an ordinary tag (section 5.1; jfrog-cli-artifactory
  `docker_dependencies.go`; [RTFACT-30432](https://jfrog.atlassian.net/browse/RTFACT-30432);
  [#387](https://github.com/weaveplatform/artifactweave/issues/387)).

**Changed or added in 7.x:**
- **`docker.os` and `docker.architecture`.** From [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed) these properties are set on a
  pushed or cached `manifest.json`. artifactweave sets them on every pushed image manifest
  ([#352](https://github.com/weaveplatform/artifactweave/issues/352), decision 0031 "Platform properties").
- **Referrers need Read.** From [7.161.16](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716116-self-managed) (SaaS 7.164.0) the referrers API answers 403
  to a caller without Read on the subject image. Decision 0031 already requires Read on
  `<name>/`, and answers 403 with the code `UNAUTHORIZED` and 7.x's refusal message
  (decision 0031, "A request the caller's permissions refuse").
- **Digest mismatches.** [7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed) added a flag, off by default, that blocks a blob
  upload whose digest does not match its SHA-256. Without it Artifactory accepts the
  mismatch. artifactweave always refuses one with `DIGEST_INVALID`, as the distribution
  specification requires (DV-061).
- **Tag download statistics.** Optional download statistics shared across tags of one digest
  ([7.161.15](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed)).
- **`library/` in tag lists.** Tag lists with or without `library/` for official images
  ([7.104.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71045-self-managed)); that concerns remote caches of Docker Hub (P9).
- **Range uploads.** A fix to the start offset of range uploads ([7.133.3](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71333-self-managed)).
- **Platform tags.** JFrog's page describes a descriptive `<tag>-<os>-<arch>` tag for each
  platform of a list push from 7.21.2. 7.184.0 adds none, as captured, and neither does
  artifactweave (section 5.1; decision 0031, "Platform tags").
- **A list overwritten by an image** is documented to remove the old list's platform
  manifests. 7.184.0 leaves them, as captured, and so does artifactweave; under Tag Retention
  the previous revision is kept whole (section 5.3).
- **Complete list-manifest overwrite.** The global Package Settings option from 7.125.4, off
  by default, is not currently offered (section 5.3, DV-084); P28 owns its lifecycle
  behavior and its configuration surface.
- **`auth` endpoints** answer the `config.json` entry keyed by the registry URL,
  `{"https://<host>": {"auth", "email"}}`, as artifactweave does with its base URL's scheme
  and host (section 2.1).
- **Catalog visibility.** A user with Read on any path of a repository sees every image name
  in its `_catalog`, as in artifactweave (section 2.1).
- **Error texts.** `MANIFEST_UNKNOWN` carries "The named manifest is not known to the
  registry." with `{"manifest":"<image>"}` as `detail`, the image without the tag, or
  `{"manifest":"sha256:<hex>"}` for a manifest asked for by digest (captured on 7.184.0),
  and `MANIFEST_INVALID` carries "manifest invalid" with `{"description":…}`, as in
  artifactweave ([KB, 7.146.10](https://jfrog.com/help/r/artifactory-404-manifest-unknown-when-retrieving-docker-manifests-from-an-artifactory-remote-repository-using-curl);
  [RTFACT-25069](https://jfrog.atlassian.net/browse/RTFACT-25069), [RTFACT-30468](https://jfrog.atlassian.net/browse/RTFACT-30468),
  [RTFACT-29656](https://jfrog.atlassian.net/browse/RTFACT-29656)).
  `BLOB_UNKNOWN` carries "blob unknown to registry" with `{"blobSum":"sha256:<hex>"}`, the
  digest the client asked for, captured on 7.33.8
  ([RTFACT-27328](https://jfrog.atlassian.net/browse/RTFACT-27328)), and `NAME_UNKNOWN`
  carries "Repository name not known to registry." with `{"name":"<image>"}`, the image of
  an unknown tags list, captured on 7.46.11
  ([RTFACT-29193](https://jfrog.atlassian.net/browse/RTFACT-29193)), as in artifactweave. On
  the repository-path method `detail.name` is the name as the client wrote it, with the
  repository key, as for `MANIFEST_UNKNOWN`, and a catalog of an unknown repository names
  the key **[I]** (section 10).
- **Manifest redirects.** A manifest at or above the minimum direct download size redirects
  like a layer ([RTFACT-29705](https://jfrog.atlassian.net/browse/RTFACT-29705)), as in artifactweave (decision 0031, "Redirects";
  [research 19](19-cdn-and-download-redirect.md)).

**Differs in 7.x** (the audit of 2026-10-18, [#378](https://github.com/weaveplatform/artifactweave/issues/378)):
- **A move without Delete.** 7.x differs: a promotion with `copy:false` by a caller without
  Delete on the source copies the image and answers 206, where artifactweave answers 403
  (section 7; [7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed), RTDEV-54091); a deviation registered by [#378](https://github.com/weaveplatform/artifactweave/issues/378).
- **Token body.** 7.x differs: the token endpoint answers `{"token","expires_in"}`, without
  the `access_token` and `issued_at` artifactweave adds
  ([RTFACT-25069](https://jfrog.atlassian.net/browse/RTFACT-25069),
  [RTFACT-26227](https://jfrog.atlassian.net/browse/RTFACT-26227), the docker.art.local
  walk-through in the knowledge base); a deviation registered by [#378](https://github.com/weaveplatform/artifactweave/issues/378).
- **Manifest `Accept`.** 7.x differs: a stored OCI manifest answers 404 `MANIFEST_UNKNOWN`
  unless `Accept` names the OCI type or the user agent is in
  `artifactory.oci.accepted.user.agents.list`, and a stored schema-2 manifest is converted
  to schema 1 for a client that sends no `Accept` or asks for schema 1; artifactweave
  serves the stored type and never converts
  ([RTFACT-25069](https://jfrog.atlassian.net/browse/RTFACT-25069), fixed in 7.18.0;
  [RTFACT-20795](https://jfrog.atlassian.net/browse/RTFACT-20795), JFrog comment;
  [7.133.3](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71333-self-managed) RTDEV-63511); a deviation registered by [#378](https://github.com/weaveplatform/artifactweave/issues/378).
- **Docker V1.** 7.x differs: self-managed 7.x still documents Docker V1 repositories ("not
  supported on Cloud instances"), and neither the deprecations nor the end-of-life page
  removes them, where artifactweave serves only `.../v1/auth`
  ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information#use-docker-v1),
  "Use Docker V1"); recorded as a cut in [research 10](10-scope-and-tiers.md#product-families).
- **Challenge on the repository-path method.** 7.x differs: 7.71.5 challenges with
  `realm="<host>/v2/token"` and a scope that names the image without the repository key,
  where artifactweave names the repository's realm and keeps the key in the scope
  (section 3; [RTFACT-30264](https://jfrog.atlassian.net/browse/RTFACT-30264)); a deviation registered by [#378](https://github.com/weaveplatform/artifactweave/issues/378).

**Unconfirmed for 7.x:** the **[I]** items of section 10 stay on [#216](https://github.com/weaveplatform/artifactweave/issues/216). The **[S]** claims
here come from the JFrog CLI and the Docker and OCI sources, not from 6.20.

## P10 virtual pushes (DKR-02, 2026-11-17)

- **[D]** [Deploy Artifacts](https://docs.jfrog.com/artifactory/docs/deploy-artifacts#configure-virtual-repositories-for-deployment)
  and [Additional Docker Information](https://docs.jfrog.com/artifactory/docs/additional-docker-information)
  describe pushing through a virtual into its configured local deployment repository.
- **[S]** The verified 7.161.26 OSS archive's `UploadServiceUtils.getTargetRepository`
  (248–261) resolves an existing local/federated DDR; `UploadServiceImpl.sendInvalidTargetRepositoryError`
  (337–352) supplies the no-DDR 405, `Allow: GET`, and exact message. ENG-09's
  existing mapping is reused without adding a runtime membership requirement.
- **[I]** Registry responses retain the virtual's URL in every upload/manifest
  `Location`, the original virtual token scope, and the DDR's image Write check.
  Write alone grants push; an otherwise unauthorized HEAD by an authorized pusher
  answers not found without disclosing member content. GET still requires Read.
- **[I]** No-DDR uses the source-backed 405/message in the registry `UNSUPPORTED`
  envelope. Manifest and blob DELETE through a virtual answer 400 with no body;
  `DeleteDockerTag` answers the Artifactory 400 envelope with
  `Unable to delete a manifest from a virtual repository`. The ticket's
  [RTFACT-21482](https://jfrog.atlassian.net/browse/RTFACT-21482) trace records
  manifest DELETE 400/zero bytes; current public Jira pages/API were unreadable
  and Docker handlers are absent from OSS, so the exact current bodies remain
  inferred. Neither current Docker deletion documentation nor the OSS addon
  interfaces settle virtual blob/REST deletion.
- **[I]** Referenced content absent from the DDR is resolved through readable
  members and the remote's own source policy. A remote-only blob may be fetched
  into the DDR; a failed fetch becomes `MANIFEST_BLOB_UNKNOWN`. Index children
  already visible through a virtual HEAD are imported by digest with their
  references, then checked by the existing child/blob presence and size checks.
  The ticket cites closed-code `delegateToLocalIfPossible`/`uploadManifest`
  synchronization traces (RTFACT-22486/22448/17630); they are not OSS evidence.
- **[J]** 7.x copies a layer held elsewhere into the target on a manifest push:
  [RTFACT-22486](https://jfrog.atlassian.net/browse/RTFACT-22486) (fixed 7.5.9/7.7.0)
  finds a layer the client did not upload by a global search for the blob, and
  [RTFACT-27094](https://jfrog.atlassian.net/browse/RTFACT-27094) (7.38.7) copies the blobs
  of an image cached in a remote as the pushing user. artifactweave also imports a
  remote-only blob that is not yet cached, through the remote's source policy **[I]**.
  An OCI subject remains optional, as on a direct push.

These unresolved details are tracked for P19 [#216](https://github.com/weaveplatform/artifactweave/issues/216).
No live or trial Artifactory instance was used.

## P10 virtual listings (DKR-03, 2026-11-18)

[D] [Docker metadata permissions](https://docs.jfrog.com/artifactory/docs/docker-repositories)
state repository-level name visibility, including path-scoped readers, and member
visibility behind a virtual. [List Docker Repositories](https://docs.jfrog.com/artifactory/reference/listdockerrepositories)
and [List Docker Tags](https://docs.jfrog.com/artifactory/reference/listdockertags)
document string cursors, pagination and 7.90.1+ digest-tag filtering.

[S] The verified official 7.161.26 OSS archive's `ConstantValues.java` defaults
catalog-by-user-path filtering to false (line 753), integer cursors to false (line 812), digest
filtering to true (line 815), remote cache-URL exclusions to empty (line 792), and local cache-list
fallback to false (line 1256). Closed Docker merge implementations are absent.

[D] [KB000005264](https://jfrog.com/help/r/artifactory-how-to-stop-unable-to-fetch-catalog-errors-in-the-artifactory-logs)
confirms upstream `_catalog` attempts on a remote or a containing virtual; the
`docker.cache.remote.repo.tags.and.catalog` property names upstream URLs excluded
from those attempts. It is not a merged-list cache switch. The implementation uses
the default upstream behavior, retaining the existing bounded metadata source cache.

[I] Pending #216/P19: skip failed remote contributions; beyond-end tags return exact
`name` plus an empty tags array with 200; registry-wide enumeration adds virtuals but
continues excluding direct remotes; merged pages are per request. Names under a
remote's configured project prefix are stripped to preserve the transport's pull
name mapping. Virtual tag-pattern filtering follows P10 R5 on canonical manifest
paths while direct concrete listing semantics remain unchanged.

Local qualification includes nested/duplicate members, pagination and long-page
reopening, one pending name per member, logarithmic project interval seeking,
member-level catalog Read, per-tag authorization, safe source-page links and final
source revocation/storage faults. Native proof is implementation evidence, not a
vendor capture. Cold/refresh cache-fill authority follows the intended behavior
recorded in #1587; fresh cached metadata needs only the caller's Read permission.
The separate trusted-policy-path publication defect remains tracked in #1670.

## P10 timestamp tags, virtual referrers and local foreign layers (DKR-04, 2026-11-18)

[D] [Resolve Latest Docker Image](https://docs.jfrog.com/artifactory/docs/additional-docker-information)
selects the last modified local tag before trying remotes in resolution order;
`resolveDockerTagsByTimestamp` defaults to false. Digest resolution retains its
existing member walk and digest-location hints (RTFACT-23394); timestamp remote
failures pass to the next member (RTFACT-23514). These are registry rules for
Docker, OCI and Helm OCI, rather than a different ordering in the shared engine.

[D] [CVE-2026-66380](https://docs.jfrog.com/releases/docs/jfrog-security-advisories#cve-2026-66380---authenticated-users-may-access-private-oci-referrer-metadata)
requires subject Read before disclosing OCI referrer metadata, fixed in 7.146.35
and 7.161.16. The virtual checks its image scope before any member search, then
includes only readable local/federated members. [S] Verified official 7.161.26
`base/config/src/main/java/org/artifactory/common/ConstantValues.java` defaults
`ociFetchReferrersFromRemoteCacheEnabled` to false (line 1257). Remote cached and
upstream referrers contribute nothing under that default; direct remote reads
retain their existing behavior.

[D] The [configuration XSD](https://docs.jfrog.com/installation/docs/artifactory-configuration-xsd)
and verified `VirtualRepoDescriptor.java` (line 104) default
`cachingLocalForeignLayersEnabled` to false and describe using a remote repository
to cache Docker foreign layers. [Remote repository settings](https://docs.jfrog.com/artifactory/docs/remote-repositories)
make external-layer enablement and URL patterns the remote's own policy. Searches
of the official docs/release/KB sources for RTFACT-22938 and RTFACT-29508 did not
settle the closed implementation's exact selection algorithm; the OSS addon
interface omits that implementation.

[I] Pending #216/P19: remote caches stay with remotes in timestamp order; equal
local modification times retain effective order; referrers retain effective
member order, each member's own digest order, and first digest wins. The inferred
foreign fallback runs only after every ordinary blob member misses and the
virtual flag is enabled. A currently readable local/federated manifest must name
the requested non-distributable layer; its actual manifest path must pass the
root, nested virtual and member policies. Hidden aliases do not consume digest
deduplication. The first eligible witness in member/storage order supplies its
first URL; the first remote step whose external-layer settings allow it fetches
and caches verified bytes in that remote. Both switches gate fetching; already
cached ordinary blobs remain readable without another foreign fetch.

The external request reuses the registry's existing foreign transport: all
registry/custom/cookie headers are stripped even on the same origin, its cookie
jar is disabled, and every redirect retains URL/DNS policy. Digest and exact
length are mandatory, including a zero-length descriptor with a chunked body.
Cache-only/offline/no-origin, non-storing remotes, publication permission and
current-source fences remain owned by the source service. Cold fill requires
Read plus Deploy/Cache as intended in #1587; #1670's separate trusted-policy-path
publication defect remains out of scope. Native crane/ORAS evidence proves this
implementation, not a vendor capture. No live or trial Artifactory was used.
