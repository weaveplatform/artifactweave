# 0003: Repository model and Docker access method

Status: Accepted (2026-12-10)

Implementation status (2026-12-10): **implemented in P0 (Done 2026-10-12), P3 (Done 2026-10-13), P6 (Done 2026-10-16), P7 (Done 2026-10-19) and P8 (Done 2026-10-21)** ([Build status](../../implementation/plan.md#build-status)). These phases delivered repository configuration, repository and item routes, Docker/OCI, npm/Go/Maven and PyPI/NuGet/Helm/Terraform, respectively.
P9 delivered remote fetching (Done 2026-10-22, [sign-off](../../testing/phase9-signoff.md)), P9b implemented native paths with qualification evidence [#693](https://github.com/weaveplatform/artifactweave/issues/693), P9c added more native formats (Done 2026-11-04, [sign-off](../../testing/phase9c-signoff.md)), and P10 delivered virtual behaviour with [qualification in progress](../../testing/phase10-signoff.md).
P13 [qualified peer federation on merged main](../../implementation/plan.md#p13-qualification-record), P15 [implemented release bundles v1](../../implementation/plan.md#p15-qualification-record), P24 owns release bundles v2, and P28 owns Docker port-per-repository routing and the remaining initial-format gaps.

Checked against: **Artifactory 7.161.32** on 2026-10-17 ([research 03](../03-repository-configuration-model.md#artifactory-7x-check), [#341](https://github.com/weaveplatform/artifactweave/issues/341)); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

## Context

Artifactory's repository is the unit everything else hangs off: a key, a class (`rclass`:
local, remote, virtual, federated), a package type, a layout, include and exclude patterns
and a long tail of per-type settings. The JSON configuration is what the Terraform
providers, the JFrog CLI and the YAML descriptor all speak, with typing quirks (JFrog
documents some booleans as strings, while Artifactory sends booleans) and keys that exist only in the Terraform
provider source.

Docker clients need a URL layout. Artifactory offers three (repository path, subdomain and
port per repository), each needing reverse-proxy or DNS support.

## Decision

**One configuration struct.** `internal/artifacts/api/repo.Config` mirrors the Artifactory
repository JSON in [03-repository-configuration-model](../03-repository-configuration-model.md): the
common fields, the local, remote, virtual and federated fields, the per-package-type
fields, the enumerations, the defaults, the booleans JFrog documents as strings (accepted
in either spelling, written as booleans) and the provider-only keys. Validation
(`repo.Validate`) checks the key, the class, the package types allowed for the class, the
fields scoped to a class (`terraformType` on local and federated, `proxy`), a remote's `url`,
that counts and periods are not negative, and a remote's minimum `retrievalCachePeriodSecs`: 30 seconds unless it is
a smart remote, 14,400 for a NuGet remote of chocolatey.org. It does not check `repoLayoutRef`
against the known layouts, the include and exclude patterns or the enumerated values. A
create without `repoLayoutRef` gets `sbt-default` for sbt, `ivy-default` for Ivy and
`maven-2-default` for every other type. A virtual repository may have no members;
`repos.CheckMembers` checks the members and the default deployment repository against the
stored configuration and the other repositories, with 7.x's save rules and messages
([decision 0008, R11](0008-virtual-repositories.md#r11-package-types),
[#394](https://github.com/weaveplatform/artifactweave/issues/394),
[#1532](https://github.com/weaveplatform/artifactweave/issues/1532)). The struct is
importable because other weave repositories will declare repositories as code.

**Classes.** Configuration supports `local`, `remote`, `virtual` and `federated`. Local
package protocols use the format handlers. Remote fetching and virtual member resolution
follow decisions [0007](0007-remote-repositories.md) and [0008](0008-virtual-repositories.md).
A federated repository stores local content. The peer protocol keeps that content in
step with paired artifactweave peers ([0021](0021-peer-trust-and-sync-protocol.md),
[0022](0022-federated-repositories.md)). The earlier shim that
treated `federated` as local and rejected multi-member lists was withdrawn on 2026-10-13
when federation came into scope.

**Package types.** The [format matrix](../../implementation/package-format-matrix.md)
records the handlers and repository classes they serve. `generic` uses generic storage.
A class allows every type that any 7.x source offers for it (the JSON documentation,
the Terraform provider's default layout map, a release note or the type's own page), `hex`,
`nix`, `machinelearning`, `aieditorextensions` and `jetbrainsplugins` included
([research 03](../03-repository-configuration-model.md#package-types), [#396](https://github.com/weaveplatform/artifactweave/issues/396)).
`releasebundles` is accepted on local and federated repositories, as the provider's map
offers it. The server stores release bundles v1 in `release-bundles` by default.
Clients read bundle files through the item API. Bundle signing and distribution supply
the writes to these repositories ([0023](0023-release-bundles-and-distribution.md)).
A type the class does not allow is refused with the Artifactory envelope and a message
naming the type.

**Package-type handlers.** Each type registers capabilities with the repository service:
its layout, its metadata generation (what to rebuild on write and delete), its remote
adapter, its version comparator for the package index and its reindex endpoint.

**Docker access method.** Repository-path routing is native and the default:
`/v2/{repo}/{image...}` is routed to the Docker handler for `{repo}` without any reverse
proxy, which is what `docker push host/<repo>/<image>` sends and what the OCI conformance
suite needs. Port-per-repository routing remains unimplemented and belongs to P28,
with its configuration surface. The registry answers on these paths
(decision [0031](0031-docker-oci-registry.md) has what each operation does):

| Path | Serves |
|---|---|
| `/v2/` and `/artifactory/api/docker/{repo}/v2/` | the version probe |
| `/v2/token` and `/artifactory/api/docker/{repo or null}/v2/token` | the registry token ([0005](0005-authentication-and-tokens.md)) |
| `/artifactory/api/docker/{repo}/v2/auth` and `.../v1/auth` | the `config.json` entry |
| `/v2/_catalog` | the images of every Docker repository the caller can read, each as `<repo>/<image>` |
| `/v2/{repo}/_catalog` and `/artifactory/api/docker/{repo}/v2/_catalog` | the images of one repository, as `<image>` |
| `/v2/{repo}/{name}/...` and `/artifactory/api/docker/{repo}/v2/{name}/...` | the registry operations on `{name}` |

`POST /artifactory/api/docker/{repo}/v2/promote`, `POST .../v2/parentManifests` and
`DELETE .../v2/delete` are JFrog REST operations and stay with the generated server. `_catalog` and `tags/list` stay in the
OpenAPI sources for documentation, marked `x-handwritten: true`, because the registry
handler serves them.

- **Repository lookup.** The key segment is matched without regard to case, as keys are
  unique, because Docker clients send references in lower case only. A key that is no
  repository answers 404 `NAME_UNKNOWN`, and so does a repository whose package type is not
  `docker`, `oci` or `helmoci`.
- **No key collisions.** On the repository-path method the first segment is always the
  key, so no image name can be taken for another repository's key, and the registry-wide
  paths (`/v2/token`, `/v2/_catalog`) have fewer segments than any repository operation.
  The registry reserves no key for its own paths. A Docker, OCI or Helm OCI key has no
  upper case letters and no `_`, as 7.x requires of every key of those types
  ([research 03](../03-repository-configuration-model.md#key-rules)). Keys Artifactory
  accepts but a client cannot send (a leading `-` or `.`, a trailing separator, a
  non-ASCII letter) are accepted as Artifactory accepts them and are documented as
  unreachable from Docker clients.
- **Subdomain option.** `docker.subdomain_match: true` adds the subdomain method beside
  the repository path, and needs `base_url`, whose host is the parent domain; the server
  refuses to start without it. The addressed host is the first `X-Forwarded-Host` value,
  else `Host`, without its port and in lower case. When it is `<label>.<base_url host>`
  and `<label>` names a Docker, OCI or Helm OCI repository, the request is for that
  repository: `/v2/{name}/...` carries no key, `/v2/_catalog` lists that repository and the
  token realm names it. Any other host is the repository-path method. Reads of
  `dockerReverseProxyMethod` answer `SUBDOMAIN` when the option is on and `REPOPATHPREFIX`
  otherwise, with `serverName` the `base_url` host.
- **Remote and virtual Docker repositories** serve native registry operations according
  to their class and operation ([0031](0031-docker-oci-registry.md)). The remote adapter
  fetches upstream content, and the virtual handler resolves content through members.
- **Remote and virtual npm, Go, PyPI, NuGet, classic Helm and Terraform repositories**
  use format-specific upstream fetching and member resolution
  ([0032](0032-package-format-handlers.md), [virtual repository evidence](../../operations/virtual-repositories.md#family-evidence)).
  Maven uses the item routes. A remote refuses deploys and a virtual deploys to its
  default deployment repository when one is configured.

**Repositories API** (research 02). The behaviour where JFrog leaves room:
- **Keys:** unique without regard to case, as Artifactory enforces them, and held to 7.x's
  key rules: a length for each class, no white space or special characters, no reserved
  name or prefix, no `-cache` suffix, and lower case without `_` for Docker, OCI and Helm
  OCI ([research 03](../03-repository-configuration-model.md#key-rules)). The rules apply to
  every key a client chooses: on create, batch create and the configuration descriptor. A
  key may start with a digit, as 7.x has allowed since 7.53.1.
- **Updates:** an update merges into the stored configuration. A field present replaces
  the stored value, a field left out keeps it, `null` resets it to its default, and `key`,
  `rclass` and `packageType` cannot change. An `rclass` or `packageType` that differs from
  the stored value only in letter case is the stored value, which keeps its spelling [I]
  ([#492](https://github.com/weaveplatform/artifactweave/issues/492)). An update never
  changes a key: a body `key` that differs from the stored key in any way, letter case
  included, answers 400 "The repository key cannot be changed" on the repositories API, and
  the batch update finds a repository only by its key as stored. The descriptor refuses an entry whose `key` differs
  from the entry's name, and reads a name that spells a stored key in another case as a
  create, which the taken key refuses ([#472](https://github.com/weaveplatform/artifactweave/issues/472)).
  Updates keep the stored key, so the server can update its own repositories under
  reserved names. The default and project build-info repositories keep their server-owned
  `buildinfo` type on update, including after a project repository is unassigned.
  The type is reserved for server-created repositories. P19 will compare those update and
  type-selection rules with Artifactory [I]
  ([#216 build-info comparison](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-7580800565)).
- **Secrets:** reads mask the remote password and sensitive header values for everyone,
  and an update that leaves the password out or sends a masked header back keeps the
  stored secret. A masked value is `""`. 7.x masks a sensitive value to `***`
  (`Sensitive.maskValue`), and JFrog documents such values as "masked in API
  responses", but 7.161.26's shared remote configuration (`maskData`) sends header values
  as stored; that is taken to be a defect, and `""` is kept everywhere, since a `***`
  written back would need its own keep-the-stored-value rule (research 03).
- **Non-admin reads:** callers other than administrators see the repositories a
  permission lets them read, holding READ on a target that covers the repository, and
  receive the public subset of its configuration. Path patterns are evaluated in P4.
- **Batch read:** `GET /api/v2/repositories/batch` gives each named repository as the
  single read gives it to the caller, so an administrator gets every field, as JFrog's page
  says; its sample is shortened as the single read's is
  ([research 03](../03-repository-configuration-model.md#field-sets-of-the-reads),
  [#492](https://github.com/weaveplatform/artifactweave/issues/492)).
- **v2 read and configurations list:** both drop the package-specific field groups that do
  not apply to the repository's package type, as JFrog's generic local samples of both show
  ([#457](https://github.com/weaveplatform/artifactweave/issues/457)). `maxUniqueSnapshots`
  applies to NuGet as well as the Maven family, and the checksum policy and the release and
  snapshot handling to local and federated npm repositories as well
  ([research 03](../03-repository-configuration-model.md#field-sets-of-the-reads)).
- **Deletes:** a delete removes the configuration, the content (for a remote, its cache
  too), the package index and the repository's place in virtual repositories, in one
  transaction however large the repository. While the trash can is on, the repository's own
  content moves to it under the repository's key, as a delete of its root does, so an
  administrator can restore it until the retention period ends. A remote's cache, and
  everything while the trash can is off, is released for garbage collection
  ([decision 0010](0010-retention-trash-and-gc.md), [#504](https://github.com/weaveplatform/artifactweave/issues/504)).
- **Protected keys:** the trash can (`auto-trashcan`), support bundle
  (`jfrog-support-bundle`) and `artifactory-build-info` repositories cannot be deleted, in
  any letter case.

## Rationale

A single struct that is byte-compatible with the wire format removes a conversion layer
and lets the same validation serve the REST API, the YAML descriptor and future Go
consumers. Following the types Artifactory actually sends, rather than the documented ones,
is cheaper than fighting every client that round-trips them: the Terraform provider decodes
the flags documented as strings into booleans, and its refresh fails on a string (#109).

Repository-path routing is the only Docker method that works on one port with no
infrastructure, so it is the one a single static binary must own.

**Alternatives considered:**
- *A clean internal model with converters*: more code, and every provider-only key would
  need tracing through two layers.
- *Rejecting `federated`*: breaks Terraform modules that already use it, for no gain.
- *Accepting `federated` as a local-only shim*: the first version of this decision; it
  kept single-member plans working but could not honour real member lists.
- *Subdomain as default*: needs wildcard DNS and certificates before the first push works.
- *A key-collision validator*: the first version of this decision rejected keys equal to
  the first segment of another repository's images. On the repository-path method that
  segment is always the key, so nothing can collide, and the rule only refused valid keys
  ([research 23](../23-docker-oci-registry.md) section 2.2).
- *404 `NAME_UNKNOWN` for remote and virtual Docker repositories*: tells the user the
  repository does not exist when it does. An explicit `UNSUPPORTED` names the reason.
- *`/v2/_catalog` empty or refused, as Artifactory's per-repository catalog suggests*: the
  registry-wide catalog is what `crane catalog <host>` asks for, and prefixing each name
  with its key gives references that pull.

## Artifactory 7.x check

The decision stands against 7.161.32
([research 03](../03-repository-configuration-model.md#artifactory-7x-check)). 7.x adds:
- **Signing key pairs** (`primaryKeyPairRef`, `secondaryKeyPairRef`) that also sign npm
  packages.
- **Default layouts** on the 7.x layout page include Cargo and npm Test. `cargo-default`
  is bundled ([#354](https://github.com/weaveplatform/artifactweave/issues/354)); "npm Test"
  is not a bundled layout
  ([research 03](../03-repository-configuration-model.md#bundled-definitions)).
- **npm "Enforce strict layout",** whose REST field is not documented (DV-041).
- **`includesPattern`** defaults to everything when a create request omits it (7.117.5), as
  here.

The delete answers match 7.x ([#397](https://github.com/weaveplatform/artifactweave/issues/397)).
Deleting `artifactory-build-info` answers 403 with "Deletion of Build Info repository
artifactory-build-info is not allowed." A batch that names it is refused before any delete,
with that `statusMessage` and no `reports` ([D]
[deleterepositories](https://docs.jfrog.com/artifactory/reference/deleterepositories.md),
example `buildInfoBlocked`). A blank key, `auto-trashcan` and `jfrog-support-bundle`
answer 400 ([D] [deleterepository](https://docs.jfrog.com/artifactory/reference/deleterepository.md),
status list). The support bundle repository is `jfrog-support-bundle`, singular, as JFrog's
reserved names list spells it ([D] [repository-management-overview](https://docs.jfrog.com/artifactory/docs/repository-management-overview.md))
and as 7.x's own log lines quoted in its Jira do, "Deployed bundle archive ... under
'jfrog-support-bundle:..." ([J] [RTFACT-22258](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-22258);
also [RTFACT-21053](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-21053) and
[RTFACT-20834](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-20834)). Only the delete
page's example names it `JFrog-Support-Bundles`; that example is on
[#216](https://github.com/weaveplatform/artifactweave/issues/216)
([#472](https://github.com/weaveplatform/artifactweave/issues/472)). A batch of `[]` answers 400 with the `statusMessage` "No repository keys were
provided for deletion" (example `emptyRepoKeyList`), and a batch in which every repository
failed has the `statusMessage` "Repositories batch removal failed" (the 403, 409, 424 and 500
examples). Three points are inferred [I]: the single delete's 403 carries the batch's message
in a failure report, because its page lists 403 for a validation failure but shows no example;
a batch stops at its first refused key, so that key sets the status when it names both kinds;
and a key that differs from `artifactory-build-info` only in case is refused the same way.

The audit in [#378](https://github.com/weaveplatform/artifactweave/issues/378) found where
the Repositories API differs from 7.x. The issue named changes the code, and
[research 03](../03-repository-configuration-model.md#artifactory-7x-check) lists the
differences in the configuration model:
- `GET /api/repositories` gives `packageType` as the type's `RepoType` name, such as `"Generic"`, `"Maven"`, `"Npm"` and `"YUM"` for rpm, and its `packageType` filter matches either spelling without regard to case ([D] [getrepositoriesbytypeandproject](https://docs.jfrog.com/artifactory/reference/getrepositoriesbytypeandproject.md); [S] provider 12.11.14 [`datasource_artifactory_repositories_test.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/datasource/repository/datasource_artifactory_repositories_test.go) expects `"Alpine"`). `internal/artifacts/api/repo.PackageTypeName` holds the names, and [research 03](../03-repository-configuration-model.md#package-type-names-in-listings) gives the source of each.
- Every read sends an empty `description` and `notes` as `""`, and an administrator's read of a local, remote or federated repository sends empty `propertySets` as `[]` ([D] [getrepositoryconfiguration](https://docs.jfrog.com/artifactory/reference/getrepositoryconfiguration.md), [getbatchofrepositoriesbyname](https://docs.jfrog.com/artifactory/reference/getbatchofrepositoriesbyname.md) and the v2 samples). A read by anyone but an administrator shows `notes` as `""`.
- The v2 read and the configurations list keep `checksumPolicyType` for the Maven family and local and federated npm repositories, and `forceMetadataNameVersion` for Helm only, so a generic local repository has neither ([D] [getrepositoryconfigurationv2](https://docs.jfrog.com/artifactory/reference/getrepositoryconfigurationv2.md), sample `genericLocalV2`). That sample also lacks `priorityResolution` and `environments`, which the v2 read still sends for every type: the sample may predate both, and the configurations sample of a generic local repository sends them [I], on [#216](https://github.com/weaveplatform/artifactweave/issues/216).
- 7.x differs: a YAML PATCH can change a repository's package type ([D] [patchsystemconfiguration](https://docs.jfrog.com/administration/reference/patchsystemconfiguration.md): "it is easy to overwrite configurations, such as a repository's package type"). artifactweave refuses the change on every write path, a deviation registered by #378.

## Constraints

- Configuration acceptance is defined by the class/type rules. The format matrix
  records native protocol support separately.
- `terraformbackend` repositories serve Terraform's `remote` backend from P8 (decision
  [0041](0041-terraform-backend.md)); remote, virtual and federated ones are refused, as
  7.x documents.
- A Docker repository whose key a client cannot send is reachable only through the
  Artifactory REST API; this is documented in the operator guide.
- The subdomain option needs wildcard DNS and a certificate for `*.<base_url host>`; a
  key used as a subdomain must also be a valid DNS label.

## Owned follow-up

P29–P33 retain the original native format requirements for Linux packages, language
packages, native builds and plugins, data and models, and automation and source
repositories. The capability roadmap credits their native protocol, metadata and
permitted-class client proof to P9c, cross-peer convergence to P13 and remaining
operation gaps to their owning phases. P24 owns release bundles v2. Class restrictions that
Artifactory imposes remain compatibility behavior.

The [capability roadmap](../../implementation/capability-roadmap.md) records the
phase boundaries under decision [0042](0042-capability-scope-and-supersession.md).

## Verification

- `internal/artifacts/api/repo` round-trip tests for every field in the research tables, including
  string and boolean forms per class.
- Validation tests for the package-type sets per class.
- `TestUnitValidateStoredKeepsTheBuildInfoType` and
  `TestUnitProjectBuildInfoUpdatesSurviveProjectUnassignment` cover server-owned build-info
  types on update.
- Routing tests for both prefixes, the subdomain option, keys in any case, names that
  contain reserved words and each repository class.
- Terraform acceptance: every in-scope `artifactory_<class>_<type>_repository` resource
  applies, plans clean and destroys.
- OCI conformance against `/v2/<repo>/<image>`.

## References

- [03-repository-configuration-model](../03-repository-configuration-model.md)
- [04-package-protocols](../04-package-protocols.md), Docker section
- [23-docker-oci-registry](../23-docker-oci-registry.md), sections 2.1 to 2.3
- [08-terraform-providers](../08-terraform-providers.md)
- <https://docs.jfrog.com/integrations/docs/configuration-json-files>
