# P9b: five newly identified package formats

Checked **2026-10-22** against the latest listed self-managed Artifactory **7.161.32**
([released 2026-10-06][release dates]); the [release index] lists SaaS **7.174.0**. This is a
documentation contract, **not** a capture from 7.161.32. The format guides are
rolling pages, and JFrog's public [SaaS release notes] document some features
after 7.161. JFrog's self-managed release-detail page is not public; availability
and response parity on 7.161.32 remain **[I]** until [#216] captures them.

Labels: **[D]** directly documented by JFrog or the named client owner;
**[S]** JFrog-owned client source; **[I]** an implementation hypothesis or an
unobserved target-version behavior. A documented native URL prefix is not by
itself proof of a repository-management `packageType` JSON enum value.

## Repository admission and package keys

| Format | `packageType` for repository JSON | Local | Remote | Virtual | Federated | Native base | Evidence |
| --- | --- | --- | --- | --- | --- | --- | --- |
| LuaRocks | `luarocks` **[I]** | Yes | Yes | Yes | Yes | `/artifactory/api/luarocks/{repo}` | [LuaRocks guide], [class matrix] |
| NVIDIA NIM | `nimmodel` **[I]** | No | Yes | No | No **[I]** | `/artifactory/api/nimmodel/{repo}` | [NIM guide], [Smart Remote prefixes] |
| Skills | `skills` **[I]** | Yes | No | No | No **[I]** | `/artifactory/api/skills/{repo}` | [Skills guide] |
| Agent Plugins | `agentplugins` **[D]** | Yes | No | No | No **[I]** | `/artifactory/api/agentplugins/{repo}` | [Plugins guide], [JFrog CLI plugins] |
| Agent Packages | `agentpackages` **[S]** | Yes | No | No | Yes | `/artifactory/api/agentpackages/{repo}` | [APM guide], [JFrog CLI template] |

The guides are authoritative for the Yes columns. A No for local/remote/virtual
is stated in each format guide or JFrog's [class matrix]. Federated is absent
from that generic matrix: the LuaRocks guide explicitly supports it, and the
APM guide explicitly supports APM protocol on local **and federated** repositories.
The NIM/Skills/Plugins federated prohibitions were **[I]** because their guides
only offer remote or local creation rather than an explicit federated rejection.
[#683] rejected those pairs pending target capture; research 40 § 4 later found
that 7.x excludes only `terraformbackend` from federation, so they are admitted
([#2577](https://github.com/weaveplatform/artifactweave/issues/2577)). Smart Remote is a
**remote configuration**, not a fifth repository class: LuaRocks supports it;
Agent Packages explicitly forbids it and ordinary replication. [P13] owns
actual federated peer convergence after P9b admits LuaRocks and Agent Packages
with local-style protocol behavior. [Repository API] uses `PUT
/artifactory/api/repositories/{repoKey}` with `rclass` and `packageType`.
Its published enums and the CLI repository template lag these new formats, so
four JSON keys above are inferred from native prefixes/display names and must
be confirmed on 7.161.32 before claiming vendor-exact configuration parity.

## LuaRocks — #684 local/federated, #685 remote, #686 virtual

**Implementation note (#684).** The local/federated handler admits only
root-level rockspecs and ZIP rocks whose embedded rockspec agrees with the
filename. It indexes the full `name-version-revision` identity, queues one
repository manifest on content changes, and publishes plain `manifest` plus
`manifest-5.1` through `manifest-5.5`. A read waits for queued work. Native
upload implements the upstream client sequence under the Artifactory prefix
and keeps `.asc` signatures beside their owner. The upload key in the URL is
redacted from access logs and error paths; Basic authentication comes from the
client's configured server URL. The exact Artifactory response fields and
`luarocks.*` property spellings remain **[I]** on [#216] until target capture.
**Implementation note (#685).** A remote LuaRocks source reads the upstream
manifest through P9's metadata cache, validates a bounded Lua-table grammar
without executing code, and projects only rocks the caller may read. It binds
each rock fetch to an entry in the authoritative upstream manifest and
validates downloaded rockspec/ZIP bytes with the local admission logic before
cache publication. Remote fault tests cover cold/offline reads, refresh, zap,
denial, malformed/truncated responses and redirect isolation; a pinned native
client scenario covers install through an upstream outage. The exact
target-version response headers and statuses remain **[I]** for #216.
The public `manifest-5.4` checked on 2026-10-23 contained dotted package names
and a small number of historical versions without a `-revision` suffix. The
remote parser accepts dotted names and omits only the revisionless entries from
its safe projection. This is evidence about the public LuaRocks registry, not
an observed Artifactory 7.161.32 response.
**Implementation note (#686).** The virtual LuaRocks URL checks its own
permission and each concrete member's permission, merges visible
package/version/revision/architecture records in configured member order, and
uses the same order for rock bytes. A duplicate exact filename resolves from
the first authorized member. 7.x searches a virtual's members in six groups,
local and federated members, then remote caches, then remote upstreams, first
for members with `priorityResolution` and then for the rest, each group in
configured order after nesting is flattened
([decision 0008, R1](decisions/0008-virtual-repositories.md#r1-member-order)).
P10 moves LuaRocks to that order; [EPIC-ADP](https://github.com/weaveplatform/artifactweave/issues/1519)
owns the code. Virtual native upload uses only its configured
local deployment member and requires that member's write grant.
The handler rechecks member class/type at request time and retains remote
metadata and artifact source authority. The native acceptance scenario uses
`--only-server` for local-only, remote-only and mixed dependency installs,
including a warm offline remote cache. JFrog's [LuaRocks guide] checked on
2026-10-23 documents the class and URL behavior; exact 7.161.32 status,
merge-order and error-envelope differences remain **[I]** on #216 until a
target-version capture. P13 owns cross-peer convergence of federated content.

**[D]** A rocks server is a flat HTTP root. The native client reads `manifest`
and `manifest-<Lua version>` and fetches root-level
`{name}-{version}-{revision}.rockspec`, `.src.rock`, and
`.{architecture}.rock`. Artifactory indexes name/version/revision from filenames
and rockspec metadata; local add, remove, copy and move asynchronously rebuild
the manifest, and Recalculate Index does a full rebuild. Remote defaults to
`https://luarocks.org/repositories/rocks/`; only fetched files appear in the
remote cache browser. Virtual combines local/remote and can direct upload to
a configured local deployment target. See the [LuaRocks guide] and the
[LuaRocks manifest specification].

**[D]** Configure `rocks_servers` or `--only-server` with the native base.
`luarocks install NAME [VERSION]` resolves via the manifest. Configure
`upload_config.lua` and `luarocks upload name-version-revision.rockspec`; the
rockspec goes first and the CLI normally packs the matching source rock. The
CLI does not use `Authorization: Bearer` or its `--user`/`--password` flags for
upload; JFrog instructs Basic credentials in the server URL. For install,
`.netrc` plus curl, or URL credentials, are documented. The upstream
[LuaRocks.org upload API] defines `GET /api/tool_version`,
`POST /api/1/{key}/upload` (multipart `rockspec_file`) and
`POST /api/1/{key}/upload_rock/{version_id}` (multipart `rock_file`), with
JSON `module`, `version`, and `rock` results. **[I]** These upstream paths and
response bodies may differ behind JFrog's `/api/luarocks/{repo}` prefix;
capture real native upload traffic before freezing them as Artifactory wire
parity. The public rocks server also exposes `.json`/`.zip` manifest variants;
JFrog guide only promises `manifest` and `manifest-<version>`, so these variants
are likewise **[I]** for 7.161.32.

## NVIDIA NIM — #687

**[D]** Create only a NIM **remote** with upstream
`https://api.ngc.nvidia.com`, blank username and an NVIDIA Personal Key as
password. Pair it with a distinct Docker remote at `https://nvcr.io/`, using
`$oauthtoken` as username and the same key as password. The only supported
client is Docker; NGC CLI/SDK are not supported. The NIM container receives
`NGC_API_ENDPOINT` and `NGC_AUTH_ENDPOINT` pointing to
`{host}/artifactory/api/nimmodel/{repo}`, `NGC_API_KEY`, and
`NGC_API_SCHEME`. Docker pulls the matching image through the Docker remote.
The [NIM guide] describes `.jfrog/models/{org}/{name}/{version}/model_urls_mapping.json`
and `models/{org}/{name}/{version}/.jfrog_nim_model_info.json` plus model files
in the NIM remote cache. It lists `Nimmodel.*` package properties and says NIM
1.3+ only, with no anonymous access, Xray, Curation or direct cloud-storage
download. **[I]** The guide does not publish the exact NGC methods, query
parameters, response schemas or status mapping for NIM model fetches; do not
invent a Docker-only success criterion. Capture a controlled NIM run and
denial/fault responses in [#216].

**Implementation note (#687).** The remote adapter accepts NVIDIA's documented
`GET /v2/nim/metadata?resourceId={org}/{team?}/{image}&tag={tag}` and equivalent
path forms, repository-level `GET /v2/repos/...` and `/v2/org/.../repos/...`,
and NGC model file or ZIP URLs under `/v2/models/.../versions/...` or
`/v2/org/.../models/.../versions/...`. Tag and repository metadata
are bounded, validated JSON; profile IDs and tested GPU devices are checked
when profiles appear, while unknown fields remain valid. Distinct tag/file
cache keys, permission checks and the P9 transport enforce cold, warm,
offline, refresh, credential and redirect behavior. A controlled fixture
matches the `resourceId` and tag to a native Docker registry pull through a
separate Docker remote, with independent grants and upstream credentials.
Validated tag metadata is published under the documented
`models/.../.jfrog_nim_model_info.json` path with `Nimmodel.name` and
`Nimmodel.versionId` properties for name/version search. Other documented
`Nimmodel.*` values depend on a target response mapping **[I]** in [#216].
NIM's upstream is `https://api.ngc.nvidia.com`, which JFrog's UI fills in;
it is not a REST default, so a REST create must send it as `url`
([research 03](03-repository-configuration-model.md)'s `url` and nimmodel
rows, [#1584]). Its blank-username personal key uses Bearer authentication,
following NVIDIA's current key guidance. The exact NIM 1.3 runtime requests,
Artifactory response headers, remaining cache layout and property projection
are **[I]** until a target capture in [#216]. See
[NVIDIA's metadata endpoints], [response fields],
[related repository endpoints] and [model file downloads].

[NVIDIA's metadata endpoints]: https://docs.nvidia.com/nim/metadata-api/reference/endpoints
[response fields]: https://docs.nvidia.com/nim/metadata-api/reference/response-fields
[related repository endpoints]: https://docs.nvidia.com/nim/metadata-api/reference/related-endpoints
[model file downloads]: https://docs.nvidia.com/ngc/latest/ngc-catalog-user-guide.html#downloading-models-via-wget-curl

## Skills — #688 storage/index, #689 discovery/install

**[D]** Skills is an open beta, **local-only** ClawHub v1-compatible registry.
`POST {base}/api/v1/skills` takes multipart `payload` JSON (at least lowercase
hyphenated `slug` and `version`) and one or more `files[]` parts, then stores
`{slug}/{version}/{slug}-{version}.zip`. `SKILL.md` YAML frontmatter populates
`skill.*` properties; a missing manifest can still store a bundle with
incomplete metadata. The parser caps `SKILL.md` at 5 MB. The guide documents:

| Operation | Path under `{base}` |
| --- | --- |
| Discovery | `GET /.well-known/clawhub.json` |
| List/detail/versions | `GET /api/v1/skills`, `/api/v1/skills/{slug}`, `/api/v1/skills/{slug}/versions`, `/api/v1/skills/{slug}/versions/{version}` |
| Search | `GET /api/v1/search?q=...&limit=...&offset=...` |
| Download/fingerprint | `GET /api/v1/download?slug=...&version=...`, `GET /api/v1/resolve?slug=...&hash=...` |
| Single file | `GET /api/v1/skills/{slug}/file?version=...&path=...` |
| Scan status | `GET /xrayStatus?path={URL-encoded in-repo path}` |

The [Skills guide] provides example list/detail/version JSON; search `limit`
is 1–100, fingerprint is 64 lowercase hex, and scan statuses include
`NOT_IN_ENTITLEMENT`, `XRAY_DISABLED_FOR_REPO`, `SCAN_IN_PROGRESS`,
`APPROVED`, `BLOCKED`. Only discovery is anonymously accessible; every other
Skills endpoint requires credentials. `jf agent skills` supports publish,
install, search, update, list and delete (JFrog CLI 2.98.0+; old namespace
`jf skills`). [P23] delivered the evidence the CLI signs and the queries that read it
([evidence guide](../operations/evidence.md)); [P26] owns semantic/Xray scanning.
P9b should expose the documented status read and avoid claiming to perform a
scan unless the later security integration is installed.

**Implementation note (#688).** The local publish route assembles a bounded,
deterministic ZIP from multipart `payload` and `files[]` parts. The Skills
format uses canonical path identity, reads bounded `SKILL.md` frontmatter
without extracting archive entries, sets `skill.*` properties and keeps
the package/version index current through item-service writes, copy,
delete, restore and reindex. The handler refuses malformed ZIPs, unsafe
names and unauthorized overwrites. Current request and archive limits are
artifactweave policy, not observed target limits. The precise target publish
response is still **[I]** for #216.

**Implementation note (#689).** Discovery is the sole anonymous Skills route.
Authenticated list, detail, version, search, SHA-256 resolve, bundle download,
single-file download and `xrayStatus` filter by the caller's read grant on
each canonical ZIP path. A missing Xray entitlement reports
`NOT_IN_ENTITLEMENT`; P26 owns actual scan verdicts. The pinned `jf` 2.126.0
source expects `items`/`nextCursor` for version pages, a `latestVersion`
object in list entries, and `name`/`description` in search hits (see the
[pinned Skills client]), while the
guide's illustrative JSON uses `versions`, a version string, and
`slug`/`summary` respectively. The server includes the compatible fields
where both shapes can coexist and uses the pinned client's version object
for list entries. This target-specific discrepancy remains **[I]** until
captured on live 7.161.32 under #216. The pinned CLI's publish, list,
search, install, update and delete flow is covered by the native acceptance
scenario. It publishes each bundle with `--signing-key` and `--key-alias`, so
the CLI attaches evidence of type
`https://jfrog.com/evidence/publish-attestation/v1`, and it checks over REST
that the evidence is there: a failed attachment is only a warning. Without a
terminal, or with `CI=true`, install and update stop when they cannot verify a
bundle's evidence with the server's trusted keys, and a second scenario proves
that an unsigned skill is refused and nothing is installed ([GQL-02]).

[GQL-02]: https://github.com/weaveplatform/artifactweave/issues/2779

[pinned Skills client]: https://github.com/jfrog/jfrog-client-go/blob/0646d7b50f9a/artifactory/services/skills.go

## Agent Plugins — #690 index, #691 native clients

**[D]** Local-only beta. `jf agent plugins publish DIR --repo REPO` uploads
`{name}/{version}/{name}-{version}.zip`; Artifactory uses path identity even
when `plugin.json` disagrees and overwrites require permission. Original
harness manifests live at `.claude-plugin/plugin.json`,
`.cursor-plugin/plugin.json` or `.codex-plugin/plugin.json`. Artifactory sets
`agentplugins.*` properties and rebuilds root `marketplace.json` plus the
matching `claude-marketplace.json`, `cursor-marketplace.json`, or
`codex-marketplace.json`. Indexes list only each plugin's latest version;
there is no all-version index. Claude consumes
`GET {base}/claude-marketplace.json` as a native marketplace (its URL-credential
flow cannot use email-style usernames); `jf agent plugins install`, `list`
and `update` serve Claude/Cursor/Codex. The evidence the CLI signs is [P23]'s,
delivered apart from core package indexing. See the [Plugins guide] and [JFrog CLI plugins].

**Implementation in #690.** Local harness ZIPs are admitted at the canonical
`<name>/<version>/<name>-<version>.zip` path after bounded archive, manifest,
CRC and path checks. The package index records path identity and manifest
fields; it rebuilds on reindex and follows item lifecycle changes. The
unified index advertises ZIP sources; Claude's harness index advertises URL
sources. #690 rendered the marketplace files for each reader, listing the
latest version that reader could read; [#1292] replaced that with stored
files, below.

**Stored marketplace files in [#1292].** The [Plugins guide] says
Artifactory "rebuilds marketplace JSON at the repository root" and
"maintains the following marketplace index files at the repository root",
and [JFrog CLI plugins] says an install without `--version` "Requires
`<HARNESS>-marketplace.json` in the repository root (or `marketplace.json`
for `vscode`)". The CLI downloads `<repo>/<file>` with no checksum or size
([JFrog CLI marketplace source]), so jfrog-client-go finds the file with an
AQL search first and checks the downloaded bytes against the SHA-1 that AQL
reports ([jfrog-client-go download]). JFrog CLI's own tests against
Artifactory install without `--version` "through the generated
marketplace", and wait for it because "Artifactory builds the per-harness
marketplace index asynchronously after a publish" ([JFrog CLI Agent
Plugins tests]). So the registry stores the five files at the repository
root, created by `_system_`, from queued work that runs after an upload,
a delete or a reindex has answered (decision 0033), and AQL, the storage
API and the folder listings show them as any other file. Each file lists
each plugin's newest version; a download needs Read on the file's own path,
as for any file, and every reader gets the same bytes. A download of a
file first runs the rebuild a completed write left owed, so it never lags
the write. The following answers are **[I]**, pending [#216] capture:
- Every caller who may read a file's root path reads the stored bytes,
  which list plugins that caller may not read; a grant that leaves the
  root path out shows no marketplace file in AQL, the storage API, the
  listings or a download.
- All five files are stored, even when one lists no plugin, so an empty
  repository's file still answers 200 with an empty list once it is
  stored; 7.x may write only the files a plugin is listed in.
- The files carry no property, keep their created date when rewritten,
  are left as they are when their content has not changed, and are not
  stored over a folder at their name: the item route answers that folder
  as any folder, and the `/api/agentplugins/` path answers 404. A client
  delete of a file queues the rebuild, which stores it again.

**Agent Plugins Standard in [#1255].** A bundle is also indexed by a root
`plugin.json` that conforms to the [Agent Plugins Standard] 1.0.0: it
validates against `schemas/1.0.0/plugin.schema.json`, so `$schema` is
`https://agent-plugins.org/schemas/1.0.0/plugin.schema.json`, `name` meets
the spec's section 5.5, the metadata fields have their types and no other
field is present. The guide's "Marketplace Files and Indexing" table sets
the files: `vscode-marketplace.json` lists the standard layout only,
`cursor-marketplace.json` lists a Cursor manifest or the standard layout,
`marketplace.json` lists every plugin, and the Claude and Codex files keep
their own harness. Every file uses a `zip` source except Claude's. A
standard bundle's multi-valued `agentplugins.type` is `generic`, `vscode`
and `cursor`. When a bundle carries both layouts, the Cursor file takes
its fields from `.cursor-plugin/plugin.json`, as the guide says. The
following answers are **[I]**, pending [#216] capture:
- "Conforming" means schema-valid. The spec lets a loading client ignore an
  unknown field or a non-object `extensions`, but it says such a manifest
  "does not conform to the schema", and the registry validates rather than
  loads. A root `plugin.json` that does not conform indexes nothing: a
  root-only bundle is still refused with 409, and a harness bundle keeps
  its harness-only listing and types. A root `plugin.json` that is not a
  JSON object with a name still fails the whole bundle, as before.
- A bundle with both layouts takes the union of the types, sorted. The
  unified file keeps the first of the Claude, Cursor and Codex manifests.
- An entry built from the root `plugin.json` drops its `$schema`: that
  schema is closed and has no `source`, so the entry would claim a schema
  it fails.

No client reads `vscode-marketplace.json` yet. JFrog CLI 2.131.0, and its
newer `main`, installs `--harness vscode` from the unified
`marketplace.json` ([JFrog CLI marketplace source]), and the guide says
Cursor, Codex and VS Code have no native marketplace connection. VS Code's
own marketplaces take Git, GitHub, npm, pip and relative-path sources,
not ZIP URLs ([VS Code plugin marketplaces]). VS Code reads the installed
plugin's root `plugin.json` and selects its Agent Plugins adapter by the
`agent-plugins.org` `$schema` ([VS Code agent plugin parser]). The native
scenario publishes a standard plugin with the pinned CLI, installs it for
VS Code and Cursor, and checks the JSON that each file serves and the root
`plugin.json` in the folder VS Code discovers plugins from. A second
scenario installs without `--version`, through the stored files.

**Native client proof in #691.** JFrog CLI 2.126.0 publishes a Cursor plugin,
installs v1 to an isolated client home and updates it to v2 from the marketplace.
It can also install an archive whose manifest name/version disagree with the
canonical path: the path remains the marketplace identity. A Claude-shaped
marketplace request and ZIP fetch succeed with an authorized credential; a
denied user and expired token cannot read either. Before it installs or
updates a plugin the CLI reads the plugin's evidence over GraphQL
([research 46](46-evidence.md)) and checks it with the server's trusted keys.
The scenarios publish with `--signing-key` and `--key-alias`, or attach
evidence with `jf evd create` to an archive uploaded without the CLI, and an
unsigned plugin is refused ([GQL-02]). The CLI must be configured with an
access token: evidence commands refuse a password.

**Version boundary.** JFrog's [SaaS release notes] first announced the
Agent Plugins Standard in **7.168.0 SaaS**. The [self-managed release
notes] ship it in **7.173.8** (released 2026-10-26): "This release
introduces support for the Agent Plugins standard (schema 1.0.0) and
official support for VSCode harness." artifactweave targets the latest
self-managed 7.x, 7.173.18 at the time of [#1255], so the standard and
`vscode-marketplace.json` are in scope. [#216] still has to capture the
exact JSON. `marketplace.json` structure is explicitly beta and may
change.

## Agent Packages — #692

**[D]** Agent Packages is a beta APM 0.23.0+ registry. Local **and federated**
repositories accept `.zip` only at
`{owner}/{package}/{package}-{version}.zip`, without extra subfolders. APM
packages carry `.apm/` primitives and `apm.yml` or `apm.lock.yaml`; Artifactory
prefers `apm.yml` for indexed metadata. The guide explicitly rejects invalid
ZIP paths on local/federated, and forbids remote, virtual, Smart Remote and
ordinary replication. `apm experimental enable registries`, then
`apm config set registry.NAME.url {base}` and `.token TOKEN`, configures a
bearer-token registry. `apm publish --package owner/name` and
`apm install owner/name#version` (exact or SemVer expression) are native exits.
`jf setup apm` and `jf agent apm` are optional wrappers; JFrog CLI's
documentation says those commands are **not** in v2.122.0, so pin a later
verified version before accepting them. See [APM guide] and [JFrog CLI APM].

| Operation | Path under `{base}` |
| --- | --- |
| Versions | `GET /v1/packages/{owner}/{name}/versions` |
| Download | `GET /v1/packages/{owner}/{name}/versions/{version}/download` |
| Publish | `PUT /v1/packages/{owner}/{name}/versions/{version}` with `application/zip` |
| Search | `GET /v1/search?q=...&type=...&tag=...&limit=...&offset=...` |

The guide calls these endpoints "on local" but its limitations explicitly
say APM v1 also works on federated. Treat that as federated protocol
admission; peer convergence is [P13]. The guide does not publish example
version/search JSON, precise conflict/denial bodies, or the behavior of a
SemVer range sent to the server, so those remain **[I]**.

**Implementation evidence in #692.** The pinned native APM 0.23.0 client
publishes 1.0.0 and 1.2.0 to an artifactweave local repository, then installs
the exact 1.0.0 and resolves `^1.0.0` to 1.2.0 in separate empty consumers.
Its `view ... versions --registry` command lists both releases.
The local and one-node federated API tests cover ZIP bytes, versions, search,
immutable publish, malformed archives, denied reads, delete, restore and
reindex. The version JSON uses the upstream [APM registry contract]'s
`package`, `versions`, `digest`, `published_at` and `size_bytes` fields; that
contract also requires problem JSON for errors. JFrog's guide does not show a
search response, so artifactweave's `results`/`total`/`limit`/`offset`
envelope and primitive-type filter are **[I]**, pending [#216] capture. Both
API and raw ZIP writes enforce the canonical path; the native API requires
`application/zip`. Peer convergence remains [P13].
JFrog CLI 2.126.0's released binary exposes `jf agent apm` and `jf setup apm`
in its help; native APM supplies this issue's end-to-end client proof.

## Authorization, errors and qualification boundary

Admin or Project Admin permission is documented for creating each type.
Skills has the documented anonymous discovery exception; NIM explicitly
forbids anonymous access. Other operations use the credentials described
above, but the guides do **not** specify exact unauthorized versus forbidden
status, response envelope, path-level permission decisions, upload conflict
status, malformed-archive status or stale-index race behavior. These are
**[I]**, not vendor facts. Each P9b adapter should apply artifactweave's
existing Read/Deploy/Delete/Manage checks and the same project, permission,
cache, integrity and mutation fences as P6–P9. [#693] qualifies native
success/denial/fault paths, deletion/restore/reindex and the full type/class
matrix; [#216] compares vendor statuses, headers and bodies later. P10's
general virtual work must preserve LuaRocks virtual behavior from [#686].

## P19 capture ledger for #216

| ID | Target-version capture, with exact status/headers/body and storage side effect |
| --- | --- |
| P9B-1 | `PUT /api/repositories/{key}` for all five `packageType` candidates across L/R/V/F; compare class rejection, default layout, descriptor export, and Smart Remote/replication prohibitions. |
| P9B-2 | Native LuaRocks `upload` with rockspec then source rock, `manifest`/`manifest-5.x` reads, missing/denied/overwrite cases, virtual local+remote selection, warm/expired/offline cache and reindex. Capture all upload method/path/body/result shapes. |
| P9B-3 | NIM 1.3+ Docker run against paired NIM/Docker remotes: capture NGC methods, model mappings, authentication challenge, file bytes, metadata properties, failure/negative-cache responses and permission revocation. |
| P9B-4 | Skills multipart publish, discovery, list/detail/versions/search, fingerprint resolve, download/file, delete/reindex and scan-status with no Xray entitlement; compare anonymous and revoked-token responses. |
| P9B-5 | Agent Plugins harness ZIP publish/index/Claude and CLI install/update, multiple versions/layout changes, malformed manifest, narrow Read and revoke. Probe the Agent Plugins Standard on 7.173.x: which root `plugin.json` conforms, `agentplugins.type` for each layout and both, the entry fields of `vscode-marketplace.json` and `cursor-marketplace.json`, and the manifest each file uses for a bundle with both layouts. Capture which marketplace files a publish stores and when, their properties, `createdBy` and dates, what AQL, the storage API and a download show a reader whose grant leaves out some plugins or the root path, and a client delete of a file (#1292). |
| P9B-6 | APM ZIP publish/versions/download/search/install through local and federated, exact/range versions, bad path/ZIP, overwrite, anonymous/denied access, restore/reindex and replication prohibition. |

[LuaRocks guide]: https://docs.jfrog.com/artifactory/docs/luarocks-repositories
[NIM guide]: https://docs.jfrog.com/artifactory/docs/nvidia-nim-repositories
[Skills guide]: https://docs.jfrog.com/artifactory/docs/skills-repositories
[Plugins guide]: https://docs.jfrog.com/artifactory/docs/agent-plugins-repositories
[APM guide]: https://docs.jfrog.com/artifactory/docs/agent-packages-repositories
[class matrix]: https://docs.jfrog.com/artifactory/docs/repository-support-for-package-clients
[Repository API]: https://docs.jfrog.com/artifactory/reference/createRepository
[Smart Remote prefixes]: https://docs.jfrog.com/artifactory/docs/smart-remote-repositories
[SaaS release notes]: https://docs.jfrog.com/releases/docs/artifactory-saas-releases
[self-managed release notes]: https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases
[Agent Plugins Standard]: https://github.com/agentplugins/agent-plugins-spec/blob/main/spec/1.0.0.md
[JFrog CLI marketplace source]: https://github.com/jfrog/jfrog-cli-artifactory/blob/30c80a7deec4/agent/plugins/common/marketplace.go
[VS Code plugin marketplaces]: https://github.com/microsoft/vscode/blob/fcdfa8f173bf/src/vs/workbench/contrib/chat/common/plugins/pluginMarketplaceService.ts
[VS Code agent plugin parser]: https://github.com/microsoft/vscode/blob/fcdfa8f173bf/src/vs/platform/agentPlugins/common/agentPluginParser.ts
[jfrog-client-go download]: https://github.com/jfrog/jfrog-client-go/blob/45c51cfca4f7/artifactory/services/download.go
[JFrog CLI Agent Plugins tests]: https://github.com/jfrog/jfrog-cli/blob/e0df8a58ef9c/agent_plugins_test.go
[release index]: https://docs.jfrog.com/releases/docs/artifactory-release-notes
[release dates]: https://docs.jfrog.com/releases/docs/artifactory-end-of-life
[JFrog CLI plugins]: https://docs.jfrog.com/artifactory/docs/jf-agent-plugins
[JFrog CLI APM]: https://docs.jfrog.com/artifactory/docs/jf-agent-apm
[APM registry contract]: https://github.com/microsoft/apm/blob/main/docs/src/content/docs/reference/registry-http-api.md
[JFrog CLI template]: https://github.com/jfrog/jfrog-cli-artifactory/blob/master/artifactory/commands/repository/template.go
[LuaRocks manifest specification]: https://luarocks.org/docs
[LuaRocks.org upload API]: https://luarocks.org/docs/api
[#216]: https://github.com/weaveplatform/artifactweave/issues/216
[#683]: https://github.com/weaveplatform/artifactweave/issues/683
[#686]: https://github.com/weaveplatform/artifactweave/issues/686
[#690]: https://github.com/weaveplatform/artifactweave/issues/690
[#691]: https://github.com/weaveplatform/artifactweave/issues/691
[#693]: https://github.com/weaveplatform/artifactweave/issues/693
[#1255]: https://github.com/weaveplatform/artifactweave/issues/1255
[#1292]: https://github.com/weaveplatform/artifactweave/issues/1292
[#1584]: https://github.com/weaveplatform/artifactweave/issues/1584
[P13]: ../implementation/plan.md#p13-peer-trust-and-federated-repositories
[P23]: ../implementation/plan.md#p23-evidence-and-provenance
[P26]: ../implementation/plan.md#p26-security-scanning-and-intelligence
