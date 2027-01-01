# 0023: Release bundles v1 and Distribution

Checked against: Artifactory 7.161.32, the [7.161.26 source](../40-federated-repositories-7x.md)
and jfrog-client-go at the commit `jf` 2.131.0 pins (`45c51cfca4f7`)

Status: Accepted (2026-12-01)

Implementation status (2026-12-04): **Implemented in P15**. The
[P15 qualification record](../../implementation/plan.md#p15-qualification-record)
links the [backlog](https://github.com/weaveplatform/artifactweave/issues/2074),
merge commits, and executable evidence. A delete with `archive=true` keeps the
version and marks it archived, as Distribution 1.x documented it (P19a
[#2146](https://github.com/weaveplatform/artifactweave/issues/2146), which retired
RET-02's DV-213 refusal). The 7.x effect stays **[I]** for the P19 comparison on
[#216](https://github.com/weaveplatform/artifactweave/issues/216).
P24 owns Lifecycle/RBv2 distribution; P26 the scan trigger; P37 vendor Edge
interoperability; P40 external estate/bridge integration. [0042](0042-capability-scope-and-supersession.md)
replaces permanent scope cuts; [research 10](../10-scope-and-tiers.md) records current
availability.

Evidence labels are those of [research 40](../40-federated-repositories-7x.md): **[S]** is
seen in source, at the cited file and line of the 7.161.26 archive or of a JFrog client;
**[I]** is a claim no 7.x source confirms. No live Distribution was captured, so every
**[I]** below goes on [#216](https://github.com/weaveplatform/artifactweave/issues/216)
for P19's comparison.

## Context

JFrog Distribution creates signed, immutable release bundles v1 from AQL queries and pushes
them to Edge nodes chosen by distribution rules; Artifactory keeps a view of stored and
received bundles and a retention service for bundle versions
([research 16](../16-enterprise-products.md#1-distribution-and-release-bundles-v1)). The
owner brought Distribution and release bundles v1 into scope on 2026-10-13, with edges
being artifactweave instances ([0021](0021-peer-trust-and-sync-protocol.md)). Release
bundles v2 and Lifecycle were initially deferred; P24 now owns them. The Distribution API also
exposes v2 distribution endpoints.

Artifactory 7.x keeps release bundles v1 beside v2, though v1 is not forward-compatible
with v2 (7.63.5, [legacy notes](https://releases.jfrog.io/artifactory/legacydocs/Artifactory-Self-Managed-Release-Notes-End-of-Life.pdf)). The v1 Replicator was deprecated in 7.84.10
without changing what Distribution does
([deprecations](https://docs.jfrog.com/releases/docs/artifactory-deprecations)). From
7.146.7 the Artifactory bundle view (`/api/release/bundles?type=target` and below) also
answers for v2 bundles. The same release notes list a `status` and an `artifacts`
operation under a bundle version, and a target-side
`DELETE /api/release/bundles/{name}/{version}`. The release bundles v1 API reference
documents none of the three, so all three stay out of P15 **[I]** and P19 captures them
([#216](https://github.com/weaveplatform/artifactweave/issues/216),
[7.146.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed)).

The specification holds 78 operations for this decision: 61 under `/distribution`, 14
under `/artifactory` (six under `/api/release`, eight under `/api/v1/bundle/retention`)
and the three trusted-key operations under `/artifactory/api/security/keys/trusted`. P15
implements 63 operations. The other 15 return 501 in the Distribution envelope,
and the [retained operations](#retained-operations) list their receiving phases.

## Decision

**Bundles.** A release bundle version is a record identified by `(name, version)` holding
the creation spec (queries with AQL, path mappings, added properties and excluded property
patterns), the resolved artifact list (source path, target path, sha256, properties), the
description, release notes, storing repository, state and audit fields. Creation resolves
the queries through the AQL engine ([0012](0012-search-and-aql.md)) once, as the caller,
so a bundle holds only what its author can read; the artifact list is then frozen. Only
`items.find` resolves a bundle; a query selecting more than the AQL cap fails rather than
being trimmed **[I]**.
`dry_run` resolves and returns the list without storing. Updates are allowed only before
signing.

Create and update accept the owning project in `spec.project_key` **[D]**. A create
with both `?project` and `spec.project_key` requires them to agree. An update checks
the supplied project against the version's stored project before resolving AQL.
The write response includes the spec, the sum of the frozen artifact sizes,
`sourceRepoPath`, `targetRepoPath`, and the local Artifactory service ID that
resolved the query. A signed write also commits the store job and reports
`IN_PROGRESS` in `state_details`. Both writes report `NOT_TRIGGERED` for Xray.
The read projections and signed manifest retain their existing path fields.
[Create Release Bundle v1](https://docs.jfrog.com/artifactory/reference/createreleasebundlev1version)
and [Update Release Bundle v1](https://docs.jfrog.com/artifactory/reference/updatereleasebundlev1version).

Every version operation is an administrator's, and a refusal comes before any query
runs. A dry run of a version that exists answers 409, as the create would **[I]**. A query
that selects nothing answers 400 **[I]**. An artifact two queries select is kept once, as
the first selected it, and two sources mapping to one target path answer 400 **[I]**.
Mapping inputs are anchored regular expressions with RE2 semantics, and outputs expand
`$n` as Java's `Matcher` does **[I]**; `added_props` values merge with the artifact's own
**[I]**, after the spec's and the query's `exclude_props_patterns` (globs where `*`
matches any run) remove keys. An `OPEN` version's signed forms and HEAD digest answer
404 **[I]**. The two
lists are newest first by creation and page by `start_pos` in windows of 100, with a
`Link` to the next page ([0043](0043-api-reliability.md)) **[I]**; the by-name list and
DeleteAll answer 404 for a name with no version.

**States.** There are three: `OPEN` (created, editable), `SIGNED` (manifest signed,
immutable) and `STORED` (artifacts copied into the storing repository, so the bundle
survives deletion of its sources). The current write schema also lists `READY_FOR_DISTRIBUTION`; the local lifecycle
implements the three states above ([research 17 §5](../17-undocumented-shapes.md#5-distribution-and-release-bundles-v1)).
`OPEN` and `SIGNED` are the values the archived reference shows; `STORED` on the wire is
**[I]**. A version is sent with both `state`, the name the archived examples use, and
`status`, the name the current reference block uses
([Get Release Bundle V1 Version Details](https://docs.jfrog.com/artifactory/reference/getreleasebundlev1versiondetails.md)),
holding the same value. Versions carry `created_by`, `distributed_by` and `archived`.

**Status codes.** The pinned client decides these, since it fails on any other answer
([S] jfrog-client-go `distribution/services`, commit `45c51cfca4f7`):

| Operation | Answer | Source |
|---|---|---|
| Create | 201; 200 on a dry run; 409 when the version exists | [S] `create.go:67` accepts 201, and 200 only when `dry_run` is set; research 17. The current reference page documents 201 for creation and 200 for a dry run ([Create Release Bundle V1 Version](https://docs.jfrog.com/artifactory/reference/createreleasebundlev1version.md)) |
| Update | 200 | [S] `update.go:62` |
| Sign | 200 with the manifest's SHA-256 in `X-Checksum-Sha256`; create with `sign_immediately` returns the same header | [S] `sign.go:48`, `create.go:72` |
| Sign a signed version | 400 | research 17 |
| Delete a version | 204 | [S] `deletelocal.go:44` |
| Distribute, remote delete | 200 on a dry run, 202 otherwise | [S] `utils/distribution/distribute.go:77`, `deleteremote.go:94` |

**Signing.** The canonical manifest (sorted JSON of name, version, artifacts and
checksums) is signed with a detached OpenPGP signature using a signing key managed through
`/distribution/api/v1/keys/pgp`. The passphrase may be supplied per request in
`X-GPG-PASSPHRASE`, which takes precedence over the stored one. KEY-03 (#2087) fixes the
byte form **[I]**: compact UTF-8 JSON `{"artifacts":[{"checksum","props":[{"key","values"}],
"source_repo_path","target_repo_path"}],"name","version"}` with object keys sorted,
artifacts sorted by target path (then source path), properties by key and each
property's values sorted, `checksum` the SHA-256, and no HTML escaping; its lower-case hex
SHA-256 is the `X-Checksum-Sha256` value. JFrog's internal manifest is not visible, and
P37 owns interoperability with it. The signature uses SHA-256. A passphrase that does not
unlock the key answers 400 "the passphrase does not unlock the signing key" and nothing is
signed **[I]**. The bundle's JWS form is signed at the same time and stored, because an
edge never holds the private key: RS256 with the OpenPGP key's RSA material, or EdDSA for
an Ed25519 key, `kid` the key's alias, over research 17's claims (`id`, `name`,
`version`, `created`, `description`, `release_notes`, `type`, `signature`,
`artifacts[{repo_path, checksum}]`) **[I]**; a key of another algorithm cannot sign one.
Verification goes through `access/api.TrustedKeys` alone, so an edge's distribution and an
import share one path.

**Sign and store.** RB-05 (#2088) serves `POST .../{name}/{version}/sign` and
`sign_immediately` on a create or update. An immediate sign uses the bundle key selected by `signing_key_alias`, or the default
key when the alias is absent. Without a default or a supplied alias,
the request answers 400 "no signing key is configured". The signature and JWS are made
outside the transaction; one transaction then re-reads the version under a row lock,
refuses with 409 if its description, notes or artifact list changed since the read
**[I]**, records it `SIGNED` with its digest, signature and JWS, and enqueues a
`releases.store-bundle` work item keyed `<name>/<version>`. A sign that fails writes
neither. A create or update with `sign_immediately` signs in that same transaction, so a
refused sign stores no version or change. The body's `storing_repository`, else the
version's, else `release-bundles`, must be a local or federated `releasebundles`
repository; another answers 400 **[I]**. The work item's payload names only the version;
the passphrase never leaves the request. The worker copies each artifact by SHA-256 to
`<storing repository>/<name>/<version>/<target path>` in transactions of 100, then in a
last transaction writes the canonical manifest as `release-bundle.json` and the compact
JWS as `release-bundle.json.jws` beside them and marks the version `STORED` (layout
**[I]**). An artifact whose content was collected after the version froze its list leaves
the version `SIGNED`, logs the artifact and parks the work item. Each batch re-reads the
version under its lock, so a version deleted meanwhile stops the copy. The `jws` form is the
flattened JSON serialisation (RFC 7515 §7.2.2: `protected`, `payload`, `signature`) of
the same JWS the `jose` form returns compact **[I]**.

**Deleting a stored version.** Every delete of a signed source version removes its folder
`<storing repository>/<name>/<version>/` under the version's lock, in the transaction
that removes its record: Distribution's Delete Release Bundle V1 Version
(`jf ds rbdel --delete-from-dist`), Delete All Release Bundle V1 Versions, the bundle
view's delete and retention's. JFrog's Distribution delete removes the stored copy in
the source Artifactory's `release-bundles` repository. The [KB] article
["How to delete the release bundle along with artifacts from the release bundle repo"](https://jfrog.com/help/r/distribution-how-to-delete-the-release-bundle-along-with-artifacts-from-the-release-bundle-repo-via-ui-or-jfrog-cli)
(modified 2025-07-22) removes a bundle from the release bundle repository with the
"Delete also from JFrog Distribution" option or `jf ds rbdel --delete-from-dist=true`;
"Otherwise, unwanted bundles will be present in the release bundle repo". [J]
[RTFACT-18630](https://jfrog.atlassian.net/browse/RTFACT-18630) reports that "deleting a
release bundle version from distribution ... removes the actual artifacts both from the
source artifactory and from all destinations" and leaves only empty folders in
`release-bundles`. [J] [RTFACT-17545](https://jfrog.atlassian.net/browse/RTFACT-17545)
states that the deletion "should delete the entire release bundle (including folders)".
Since 7.39.1 `releasebundle.cleanup.deleteEmptyFolder`, on by default, removes those
folders too
([Release Bundle (v1) Tasks](https://docs.jfrog.com/artifactory/docs/release-bundle-v1-tasks.md)).
The empty-folder leftover is a known issue, not the intended behaviour, so the whole
folder goes. No source names the delete of all versions, so its removing each signed
version's folder as the one-version delete does is **[I]**. The pinned artifacts and the
edges' copies stay.

**Signing keys.** Bundle signing keys live in the access module, in their own table,
`bundle_signing_keys`, with the private key and passphrase sealed
([0017](0017-sealed-columns-and-master-key.md)). They are apart from the token signing
keys: the two are different kinds of key (OpenPGP and RS256) with different rotation
rules, and the shared `signing_keys` table cleared the default flag on every other row
when one was made the default, so a bundle key made default would have unseated the token
key. KEY-02 (#2085) moved the flag to `bundle_signing_keys` and dropped it from
`signing_keys`, whose token keys never used it.
The releases module reaches them only through an `access/api` contract. Upload and alias
rename each accept two forms: the wrapped form
(`{key{...}, propagate_to_edge_nodes, fail_on_propagation_failure, set_as_default}`, and
`new_alias`) and the flat form the current reference shows (`{public_key, private_key,
alias}`, [Set GPG Signing Key](https://docs.jfrog.com/artifactory/reference/setgpgsigningkey.md));
upload answers with the propagation report (research 17). Both forms take an optional
`passphrase`, stored sealed with the private key: JFrog's reference shows no such field,
yet a stored passphrase must arrive somehow **[I]**. An upload needs an alias, the public
and the private key, which must form a pair that the passphrase unlocks; `vault_data`, a
taken alias and anything missing answer 400. The first key, or one sent with
`set_as_default`, becomes the default. Without `propagate_to_edge_nodes` the report is
`PROPAGATION_NOT_REQUESTED`; with it the key is propagated as `keys/pgp/propagate` does
(below) and the answer is that report, and with `fail_on_propagation_failure` a report
other than `SUCCESS` removes the key again and the upload answers 400 with the report's
message **[I]**.
Rename takes `alias`, or `new_alias` when `alias` is absent, keeps the material and the
default flag, and answers 400 when neither is sent or the new alias is taken. The alias
list answers `{alias, default, passphrase}`, `passphrase` saying only whether one is
stored; no answer carries a private key or a passphrase. Every `keys/pgp` operation is an
administrator's (401 anonymous, 403 otherwise) in the Distribution envelope. jfrog-client-go's
`SetSigningKey` sends the flat form with `PUT` to `keys/pgp` ([S] `setsigningkey.go:44`),
a method the reference does not document and no `jf` command calls; P15 leaves that
method out **[I]**.

**Trusted keys.** `keys/pgp/propagate` pushes the public key to edges, where it lands in
the trusted key store (`/artifactory/api/security/keys/trusted`), which the access module
owns behind an `access/api` contract; the v2 `key/propagate` waits for P24. KEY-04 (#2096)
serves it: `alias` selects one key and `all=true` every key (`all` wins); an unknown alias
or no key answers 200 with `NO_GPG_KEY_TO_PROPAGATE`. Every edge receives the selected
keys' aliases and public halves, nothing else, in one signed `PUT /trusted-keys` on the
peer API ([0021](0021-peer-trust-and-sync-protocol.md)), at most eight edges at once,
each bounded by the peer client's timeout and outside any transaction. The edge adds them
all or none; a key already trusted under its alias with the same fingerprint is kept, so a
repeat succeeds without a second row, and another key under an alias fails that edge and
leaves its keys as they were. The report has one detail per edge and key, `jpd_id` the
peer's instance id and `name` its site name; the status is `SUCCESS` when every edge took
the keys, `PARTIAL_SUCCESS` when some did and `FAILURE` when none did or there is no edge,
and the message names each failed edge with its reason (unreachable, refused, conflict)
and no key material. A push that one alias's conflict refuses whole, rather than per key,
is artifactweave's own **[I]**, as are the message text and the reason classes **[I]**.
`keys/pgp/propagate` is an administrator's (401 anonymous, 403 otherwise). Creating a trusted key
answers 201: `artifactory_distribution_public_key` refuses any other status
([S] terraform-provider-artifactory 12.11.14, `resource_artifactory_distribution_public_key.go:189`),
and accepts 204 or 200 on delete.

The store is shared with evidence (P23, [research 46](../46-evidence.md), "Keys and
algorithms"). Besides an OpenPGP key it holds one PEM public key that is RSA, ECDSA on P-256,
P-384 or P-521, or Ed25519, the keys evidence is signed with, and each listed key carries its
`type`: `GPG`, `RSA`, `ECDSA` or `Ed25519` **[I]**. The release bundle rule is unchanged: a
manifest's signature is verified against the OpenPGP trusted keys alone, and a PEM key of any
type never verifies one **[I]**. Propagation still sends only release bundle signing keys;
an edge accepts whatever type it is sent.

**Edges and targets.** An edge is a peer paired for the `distribution` use case. Each
distribution target records the peer, its site name, city and country code; distribution
rules (`site_name` with `*`, `city_name`, `country_codes`) select targets. Any instance
can act as a source.

**Edge role.** `distribution.edge_role` in the edge's own configuration is the authority
on whether an instance is an edge. `distribution` pairing needs peer protocol 1.2, on
which each side reports its edge role, site name, city and country code
(`distribution.site_name`, by default the instance id, `distribution.city_name` and
`distribution.country_code`). The source stores what the edge reported and refreshes it
at each status read; no administrator on the source can make a peer an edge. Reporting
the location from the edge is artifactweave's own design: in JFrog these are attributes
of the JPD's registration **[I]**.

An edge follows the restrictions of JFrog's Artifactory Edge, as its documentation
([Artifactory Edge](https://docs.jfrog.com/installation/docs/installing-artifactory-edge.md)),
its knowledge base ([KB] [replication on Edge](https://jfrog.com/help/r/artifactory-replications-in-artifactory-edge))
and the 7.161.26 source state them. File names below are in that archive.

| Rule | What an edge does | Source |
|---|---|---|
| Uploads repository | Creates the generic local repository `artifactory-edge-uploads` when it is absent, at start and before a configuration patch saves repositories (its delete is refused, so the repositories API needs no step of its own). If the key is taken by a repository that is not a generic local one, it logs a warning and creates nothing. Deleting it answers 403 `Cannot delete the edge uploads repository` | [S] `RepositoryServiceImpl.java:3947-3990`, `EdgeUploadReposConfigInterceptor.java:76-89`, `SystemRepos.java:37`; docs: "automatically created and cannot be removed" |
| Direct uploads | Accepts a client's direct upload only in `artifactory-edge-uploads` | Docs: "Direct upload is limited to generic artifacts via the UI or REST API, and only to the `artifactory-edge-uploads` repository" |
| Other local repositories | They can be defined and read, and are read-only to clients: deploy, deploy by checksum, copy and move into them, property writes and deletes are refused | Docs: "All other repositories you define on an Artifactory Edge are read-only". The docs do not list the operations, so reading "read-only" as every client write is **[I]**, and so are the refusal's status and envelope: 403 in the Artifactory envelope |
| Distribution content | Writes whose origin is a distribution pass, into any repository the bundle names | Docs: "Upload from a source Artifactory instance during a Distribution transaction" |
| Remote repositories | Only Smart Remote repositories. Creating a remote that is not smart, or updating one into that, answers 400 with the kind's message, `Only smart remote repositories are supported with Artifactory Edge license` for an ordinary upstream. A Smart Remote's cache writes pass | [S] `CreateRepoConfigHelper.java:301-306`, `UpdateRepoConfigHelper.java:194-199`, `UpstreamRepoKind.java:7-13`; docs: "Normal remote repositories that are not Smart Remote repositories are not supported". Those helpers are the UI's; that `PUT /api/repositories/{key}` answers the same is **[I]** |
| Replication | Creating or updating a replication is refused, and no replication runs, push or pull. A push from another instance into an edge is a client write and is refused as one | [S] `EdgeSmartRepoAddon.java:19-23` ("On Edge instances ... replication is not allowed"), called by `CreateReplicationService.java:83` and `UpdateReplicationService.java:84`; `ReplicationAddon.java:48` is `@EdgeBlockedAddon`; [KB]: "Pull replication is not supported at all", "Normal push replication directly from a local repository is not supported". The implementation that refuses is closed, so the 400 is **[I]** |
| Federated repositories | None: creating one is refused, and `POST /api/federation/reconnect` answers 400 `Federation is not allowed in this Artifactory instance`; so do converting a local repository (`POST /api/federation/migrate/{repoKey}`) and a member's configuration sent to the edge | Docs: "Edge nodes do not support Replication, Federated Repositories, Builds, JFrog Xray integration, Projects"; [S] `FederatedRepoResource.java:698-701` for `reconnect`. The create path's check is not in the archive, so its 400 with the same message is **[I]**, as are the refusals of migrate and of a member's configuration |

Turning `distribution.edge_role` on for an instance that already holds what an edge
may not have never stops it from starting. The sources show JFrog leaving such
configuration in place and blocking its use, and artifactweave does the same:

- **A remote that is not smart** stays defined. Each request through it is refused with
  403 and the kind's message; while the upstream is not responding the request goes on
  as before ([S] `HttpRepo.java:806-820`).
- **A replication** stays stored and does not run ([S] `ReplicationAddon.java:48`).
- **A federated repository** stays defined and readable, is read-only like any other
  local repository, and neither sends nor applies changes; the instance logs each one at
  start. No source covers this case, so it is **[I]**. It is the conservative choice of
  the two: it loses no data and follows what the sources show for remotes and
  replications, where refusing to start would turn a setting into an outage.
- **Content already in local repositories** stays readable.

JFrog also requires a Smart Remote's upstream to hold an Edge or Enterprise+ licence
([S] `ResearchServiceImpl.java:561-568`); artifactweave has no licence tiers (DV-007), so
any Smart Remote upstream qualifies. An Artifactory Edge is an edition that also lacks
builds, Xray, projects, cleanup, retention and archive policies, filestore sharding and
user plugins ([S] `EdgeBlockedAddon.java:35` and the addons it marks; docs, as above).
artifactweave's edge role restricts only what the table lists and leaves those features
as they are ([DV-212](../../implementation/deviations.md#hosting)).

**Distribution.** `distribute` creates a tracker (int64 id) and one job per selected
target, and answers `{"id": <tracker>}`, the one field the client reads ([S]
`utils/distribution/distribute.go:119`), with `sites[]` naming the selected edges: 200 on
a dry run, which sends nothing, and 202 otherwise. `abort` cancels queued and running
jobs: 202 with the edges it signalled, 204 when nothing was active
([Abort](https://docs.jfrog.com/artifactory/reference/abortreleasebundlev1distribution.md)).
`delete` removes the bundle's artifacts from the selected edges, and with
`on_success: delete` removes the version from the source once every edge has. With
`--sync` on a delete, the client polls
`GET /distribution/api/v1/release_bundle/{name}/{version}/distribution` until it answers
404 ([S] `deleteremote.go:108-124`), so that read answers 404 once the version is gone
and 200 while it exists. `dynamic/distribute` creates and distributes in one call.
Priorities order job dispatch.

**Tracker status.** The v1 read by tracker id
(`.../{name}/{version}/distribution/{tracker}`) answers one object that is the union of
two shapes, because jfrog-client-go parses the older one there ([S] `getstatus.go:63`,
`utils/distribution/distribute.go:132`) and the current reference documents
`DistributionProgress`
([reference](https://docs.jfrog.com/artifactory/reference/getdistributionstatusdetailsbyreleasebundlev1trackerid.md)):

| From | Fields |
|---|---|
| Both | `distribution_id`, `type` (`distribute` or `delete_release_bundle_version`), `status` |
| The older object | `distribution_friendly_id`, `release_bundle_name`, `release_bundle_version`, `created_by`, `start_time`, `finish_time`, `duration`, `distribution_rules`, `sites[]`, each with `status`, `general_error`, `target_artifactory {service_id, name, type}`, the file and byte counters, `file_errors` and `files_in_progress` |
| `DistributionProgress` | `distributed_by`, `started`, `priority`, `edge_nodes[]`, each with `service_id`, `name`, `status` and `priority` |

The status words, at the top level, per site and per edge node, are `Not distributed`,
`In queue`, `In progress`, `Completed` and `Failed`, and no others. `jf ds rbd --sync`
reads the top-level `status` and stops only on `Completed` or `Failed` ([S]
`distribute.go:102-109`), polling for an hour otherwise. The model's `Aborted` therefore
never reaches the wire: an aborted job is sent as `Failed` with `general_error`
`Distribution aborted`, and a tracker with an aborted job reads `Failed` **[I]**. The
three list reads keep the older object per entry.

**Transfer.** Federation owns a thin `distribution` stream kind,
`internal/federation/core/distfed`, which delegates to contracts in `releases/api`, as
`accessfed` does with `access/api`: federation knows streams, cursors and delivery, and
the releases module knows bundles. There is one stream per tracker and edge
(`distribution:<tracker>:<edge>`), holding in order:

1. a manifest entry: the canonical manifest and its detached signature;
2. one entry per artifact, naming its target path and properties, with the blob travelling
   by SHA-256 through the peer engine of 0021, so a blob the edge already holds is not sent;
3. a `complete` entry.

The edge stages what arrives and changes nothing visible until `complete`. It then
verifies the signature against its trusted keys, places the artifacts at their target
paths (creating missing repositories when `auto_create_missing_repositories` is set),
records the bundle as received, and returns a status entry on the same stream. A failed
verification is thus a recorded `Failed` with its reason, not a delivery the source
retries for ever. A work item per job ([0033](0033-persistent-work-queue.md)) gives
`In queue` before the stream opens and dispatches in priority order. `abort` stops the
job and the edge discards what it staged. A remote delete is a stream of the same kind
whose entries name the version to remove.

**Receipt as built (DIST-03).** The edge's applier stages by origin and stream, and each
staged artifact takes a blob index reference (`BundleItems.Hold`) once its blob is in, so
garbage collection keeps it and placement finds it by checksum; clearing a job drops the
references. Completion does not run inside the engine's apply: the stores have no
savepoints and a failed PostgreSQL statement aborts its transaction, so a refused placement
there would stop the stream instead of reporting `Failed`. Once the manifest, the
`complete` entry and every blob are in, the applier enqueues a `releases.receive-bundle`
work item, whose run verifies (signature, the manifest's SHA-256, each artifact's
checksums and properties against the manifest, the count), places and records the version
(origin received, signed, created at receipt) in one transaction. A refusal rolls that back
and a second transaction records `Failed` with its general error and file errors; a store
fault retries, and the last attempt records `Failed` **[I]**. The receipt is stored by
origin and stream, and its status entry is appended to the stream through
`releases/api.DistributionTransport` once the transport is bound (DIST-04). A version the
edge already holds with the same manifest digest completes again without change; any
other existing version is refused **[I]**. Missing repositories are created local, of the
first artifact's package type **[I]**.

**Transfer as built (DIST-04).** `internal/federation/core/distfed` registers each
distribution stream in a federation table (`distribution_streams`: the one peer, the role,
the job's priority, `open` or `closed`), because the engine walks a kind's listed streams to
deliver, prune and serve blobs and the outbox cannot tell when a stream has ended. The
source registers at `Open`; the edge at the stream's first entry, from whichever
distribution peer sends it first, so a second source using the same tracker id is refused
until the first job is gone: tracker ids must not repeat across a source's history, and
`Open` refuses a stream name still in use. A forgotten stream leaves no record behind, so
`Open` cannot see its name; tracker ids are drawn at random, which keeps one from
returning. Only that peer exchanges the stream, and the
source sends only while the edge still reports the edge role. The edge's applier appends
its status entry through the transport when the job finishes (DIST-03), so the kind does
not append one after `Apply`; the source hands each status entry to
`releases/api.StatusSink` inside the engine's apply, which makes it exactly once. A job's
priority (`releases/api.PriorityLow`, `Medium`, `High`) is its stream's engine priority,
composed per kind with the repository kind's, and queues its dispatcher an hour further
ahead per level; the dispatch work item is queued by the first entry, so `Progress`
reads 0 and 0 while the job is in queue. A periodic `federation.distribution-retire` run
closes the edge's stream once its status entry is acknowledged and forgets a closed
stream on either side once every entry is acknowledged and pruned (peer cursor, full-sync
flags, the stream's outbox numbering and applied positions, failed fetches, registration,
and on the edge the job's receipt), so no row of a finished job outlives it
([#2137](https://github.com/weaveplatform/artifactweave/issues/2137)). An abort withdraws
the entries the edge has not acknowledged before its `abort` entry: each stays in its place
as a withheld entry that carries nothing, so the edge's position moves past it and the
content it named is no longer served. An edge that had not started the job receives the
abort alone and places nothing; one that had started discards its staging
([#2144](https://github.com/weaveplatform/artifactweave/issues/2144)). An entry already
applied whose acknowledgement had not come back was received regardless, and the abort
discards it. A source's open
stream whose edge was flagged for a full sync (entries pruned at the retention window
before it acknowledged them), or that is no longer a distribution peer, fails its job with
`general_error` `Distribution stream lost` **[I]** and is forgotten rather than retried.
Edges must receive pushes ([#2136](https://github.com/weaveplatform/artifactweave/issues/2136)).
An edge registers a job's stream at its first entry and pulls only the streams it has
registered, and the source pushes nothing to a peer recorded as pulling from it. So a job for
an edge paired with pull delivery is never delivered: it reads `In queue` until
maintenance's stuck list shows it, and `UNLOCK_STUCK` or `abort` ends it. JFrog's
Distribution likewise pushes bundles to its Edge nodes
([research 16](../16-enterprise-products.md#1-distribution-and-release-bundles-v1)).
Discovery for pulling edges would need a peer operation that lists a source's jobs for an
edge, which nothing calls for.

**Distribution as built (DIST-05).** `internal/releases/core/distribution`'s
`Distributor` serves distribute, abort, `edge_nodes` and the four status reads. A version
distributes once it is `SIGNED` or `STORED` and was created here; otherwise the answer is
400 (`Release bundle {name}/{version} is not signed` or `... was received from another
instance`), and an unknown version 404 (`Release bundle {name}/{version} does not exist`)
**[I]**. Rules select from the peers paired for distribution that report the edge role, so
a peer that stopped reporting it is not selected **[I]**; `*` or an omitted field matches
any site, city or country code. No selected edge answers 400 `The distribution rules select
no edge`, and an unknown priority 400 `Priority "{value}" is not low, medium or high`
**[I]**. A dry run answers 200 with the sites and writes nothing. Otherwise one transaction
writes the tracker with one `In queue` job per edge, at the priority of the last matching
rule that sets one, else the request's (`medium` by default; see "Rule priority" below),
opens the edges' streams high priority first and
appends the manifest, each artifact and `complete`; the answer is 202 with `{"id"}` and the
sites. Tracker ids are drawn at random as positive 63-bit numbers, redrawn while taken,
because the stream name `distribution:<tracker>:<edge>` must not repeat across the sources
an edge serves (see DIST-04 above): two sources counting from 1 would collide on their
first job. `distribution_friendly_id` numbers a version's trackers from 1 **[I]**.

A queued job reads `In progress` once the edge acknowledges its manifest, with
`distributed_files` the artifacts acknowledged after it and `files_in_progress` those sent
but not acknowledged; the edge's status entry then records `Completed` or `Failed` with its
counters and errors, once per job, and a word the edge sends that is not a status records
`Failed` naming it **[I]**. The tracker's status follows the order of "Tracker status"
above, and its `finish_time` is set when every job is final; while it runs, `duration` is
measured to the read **[I]**. Abort cancels every queued or running job of the version
(`DistributionTransport.Cancel`) and records it aborted, read as `Failed` with
`Distribution aborted`; 202 names the edges signalled, 204 means nothing was active, and an
edge's later report does not change an aborted job. Cancel appends the abort after what the
stream already holds, so an edge that had received nothing still receives and places the
whole job before the abort reaches it; the source's tracker keeps the abort.

Distribute and abort are an administrator's, or need a destination permission that covers
every selected edge; a caller whose permissions cover no edge is refused 403 before the
version is read. The status reads and `edge_nodes` need a signed-in caller. An
administrator reads every tracker; anyone else reads only the trackers they started, and a
by-version list or tracker read of anything else answers 404, so `jf ds rbd --sync` works
for the distributor without disclosing other trackers **[I]**. `created_by` is the
version's creator and `distributed_by` the distributor. `edge_nodes` lists this instance
first, as `artifactory`, when `include_source_artifactory` is set **[I]**. Unknown trackers
answer 404 `Distribution tracker {id} of release bundle {name}/{version} does not exist`
**[I]**.

**Remote delete as built (DIST-06).** `Distributor.Delete` serves
`POST .../distribution/{name}/{version}/delete`. The version must be one distribute
accepts: unknown answers 404 and an `OPEN` or received version 400, with distribute's
texts. `on_success` is `keep` (the default) or `delete`; any other value answers 400
`on_success "{value}" is not keep or delete` **[I]**. Rules select edges as distribute's
do; without rules, the request selects every edge that still reports the edge role and
holds a completed distribute job of the version **[I]**, and no such edge answers 400
`Release bundle {name}/{version} was distributed to no edge` **[I]**. A selected edge
with a distribution of the version still queued or running answers 400
`Release bundle {name}/{version} is still being distributed to {site}` **[I]**, on a dry run
too: the two jobs travel on separate streams, which nothing orders, so the edge could
complete the delete as a no-op and then place the version. Abort the distribution first. `jf ds rbdel` with no
flags sends one empty rule ([S] jfrog-cli-artifactory `distribution/cli/distribute.go:10-18`,
jfrog-client-go `utils/distribution/distribute.go:111-116`), which matches every edge. A dry run answers 200 with the sites
and writes nothing. Otherwise one transaction locks the version and writes a tracker of
kind `delete` (sent as `delete_release_bundle_version`) with one `In queue` job per edge at
the last matching rule's priority, or `medium`. It opens each job's
`distribution:<tracker>:<edge>` stream and appends a `distribution.delete` entry naming
the tracker, name and version, then `complete`. The answer is 202 with `{"id"}` and the
sites. The caller must be an administrator or hold a destination permission granting
`delete` on every selected edge; one whose permissions grant `delete` on no edge is
refused 403 before the version is read.

On the edge a delete entry stages the job like a distribution, with nothing to hold, and
`complete` queues the same `releases.receive-bundle` work item. Its run locks the version
and removes each of the version's files through `BundleItems.Delete` (the distribution
marker, so the edge's read-only repositories admit it). It keeps a file whose target path
another received version also lists **[I]**. It then removes each folder those
removals left empty, walking up from the removed files' folders and stopping at the
first that still holds an item and at the repository root (`BundleItems.PruneFolder`)
**[I]**. Last it removes the version's record and reports `Completed`, counting the
version's files. A version the edge does not hold
completes without change. A version the edge created itself fails with
`Release bundle {name}/{version} was not received from a source` **[I]**. A file
`BundleItems` refuses rolls every removal back and fails the job with `Failed to remove
the release bundle's artifacts` and the file's error **[I]**. A store failure retries,
and its last attempt records that failure. A folder `BundleItems` refuses to remove
fails the job the same way.

The source's job states, status words, abort and `Failed` mapping are distribute's. A
queued delete job reads `In progress` once the edge acknowledges its delete entry, and its
counters are the version's until the edge reports. With `on_success: delete`, the status
that makes every job `Completed` queues a `releases.remove-distributed-version` work item.
Its run deletes the version through the version delete path (see "Deleting a stored
version"), so a version kept from retention stays, and is logged. A tracker with a
`Failed` or aborted job never queues the item. The tracker outlives the version, as
JFrog's do. The version's distribution read
(`GET .../release_bundle/{name}/{version}/distribution`) answers 404 once the version is
gone, for every caller, and 200 while it exists. That 404 is what `jf ds rbdel --sync`
polls for ([S] `deleteremote.go:108-124`), so `--sync` returns only with
`--delete-from-dist`. The tracker read keeps answering.

**Dynamic distribution and maintenance as built (DIST-07).**
`POST /distribution/api/v1/dynamic/distribute`
([reference](https://docs.jfrog.com/artifactory/reference/distributedynamicreleasebundlev1.md))
creates, signs and distributes a version in one call. Only administrators are served, as
for creating a version **[I]**. The request carries `distribution_rules` and a `spec` in
the create body's shape, and the passphrase in `X-GPG-PASSPHRASE`. It has no dry run and
no `auto_create_missing_repositories`, so the edge must hold the target repositories.
The rules select edges first: no rule answers 400
`A dynamic distribution needs at least one distribution rule` **[I]**, and rules that
select no edge answer distribute's 400 before anything is written. The tracker id is
then drawn and names the version `dynamic-<tracker>`, version `1` **[I]**: JFrog
documents the answer's `name` and `version` but not how they are formed. The version is
created and signed through the create path, whose refusals keep their own answers, and
distributed as `distribute` does under that tracker id. Should the distribution fail to
start, the version is removed again. The answer is 202 with `id`, `sites`, `name` and
`version`. A runtime that cannot sign answers 501, as signing does.

The four maintenance operations require an administrator, as JFrog documents; a user is
refused 403 and anonymous 401.

- `GET .../maintenance/generate_token/{actionType}` answers 200 `{"token"}`: 32 random
  bytes, base64url **[I]**. Only its SHA-256 is stored (`distribution_maintenance_tokens`,
  releases migration 0008), for that action alone, for three minutes **[I]**. Expired
  tokens are pruned as one is issued.
- `POST .../maintenance/execute/{actionType}?dryRun=` takes the token as a plain-text
  body, redeems it once and runs the action in the same transaction. `dryRun` defaults to
  `true`, as JFrog documents, and a dry run changes nothing but the token. A missing,
  unknown or used token, an expired one, and one issued for the other action answer 400
  `A maintenance token is required`, `The maintenance token is unknown or was already
  used`, `The maintenance token expired` and `The maintenance token is for {issued}, not
  {action}` **[I]**. A token refused for the wrong action still runs its own. Both
  actions answer 202 with JFrog's report shapes.
- A tracker is stuck when one of its jobs that is not final started an hour or more
  ago **[I]** and reads no further than `In queue`: its edge has acknowledged none of its
  entries, or its stream is gone **[I]**. A distribution still moving is never stuck,
  however long it takes. A tracker is also stuck at once, whatever its age and progress,
  when the stream of one of its jobs that is not final diverged from its edge after a
  restore from backup **[I]** (decision 0021, "Ordered outbox"; DIST-RESET-01,
  [#2414](https://github.com/weaveplatform/artifactweave/issues/2414)).
  `GET .../maintenance/stuck_distributions` lists them oldest first as `RBV1` entries,
  `IN_PROGRESS` when the tracker reads `In progress` and `QUEUED` otherwise.
  `UNLOCK_STUCK` fails each job stuck by age with `general_error`
  `Unlocked by maintenance` **[I]**, cancelling its stream, and settles the tracker. A
  diverged job fails instead with `Distribution stream diverged` **[I]**, and its stream
  is forgotten at once with every record of it and no `abort` entry, which the stream
  could not deliver. A tracker listed only for a diverged job keeps its other jobs
  running and settles when the last of them is final. Its report is the stuck list, with
  `unlocked` set on a run.
- `STOP_ALL` aborts every job that is not final, as `abort` does (sent as `Failed` with
  `Distribution aborted`), and every unfinished tracker ends `Failed`. JFrog's flush of
  the task queue is served by cancelling each job's stream, which withdraws the entries
  its edge has not acknowledged **[I]**; `tasksQueueFlushed` is `true` on a run. A job
  whose stream diverged is aborted the same way, but its stream is forgotten at once, as
  `UNLOCK_STUCK` forgets it, with no `abort` entry the stream could not deliver
  (#2414); before, the entry stayed queued until the stream was lost.
  `affectedTrackers` counts the unfinished trackers, `affectedEdgeTrackers` their jobs
  that are not final, and `affectedEdgeTrackerArtifacts` those jobs' files not yet
  distributed **[I]**.
- `POST .../maintenance/distributeByLastDays` redistributes to one edge, named by its
  reported site name (an unknown name answers 400 `Edge "{name}" is unknown` **[I]**),
  each version with a `distribute` tracker created in the `lastNumberOfDays` days ending
  with `date`, UTC **[I]**, one of whose jobs completed **[I]**. `lastNumberOfDays` is 1
  to 7, JFrog's default maximum, which artifactweave does not make configurable **[I]**.
  A `date` that is not `YYYY-MM-DD` answers 400. Each version is distributed once,
  oldest first, as `distribute` does, at the request's `priority` and
  `auto_create_missing_repositories`; one deleted since is skipped. The answer is 200
  `{"totalTriggered", "triggered"}`, each entry `<storing repository>/<name>/<version>`,
  JFrog's documented format.

A late status from an edge never changes a job maintenance ended, as for `abort`. The
stuck list and `STOP_ALL` read the unfinished trackers through the partial index
`distribution_trackers_unfinished`, and the window reads trackers by `created_at`.

**Rule priority ([#2157](https://github.com/weaveplatform/artifactweave/issues/2157)).**
When several rules match an edge and set a priority, the last of them wins. DIST-05 took the
first; #2157 checked the 7.x sources, read-only:

- The release bundle v1 distribute, remote delete and dynamic distribute pages share
  the `DistributionRule` schema with v2. Its `priority` reads "Optional per-target priority
  for Release Bundle v2 distributions, remote deletes, and priority updates. When omitted,
  the target inherits the distribution base priority. Later matching rules override earlier
  ones"
  ([Distribute Release Bundle V1 Version](https://docs.jfrog.com/artifactory/reference/distributereleasebundlev1version.md)).
  The v1 request has no base `priority`; only the v2 distribute adds one
  ([Distribute Release Bundle V2 Version](https://docs.jfrog.com/artifactory/reference/distributereleasebundlev2version.md)).
- [Set the Priority Queue](https://docs.jfrog.com/governance/docs/set-the-priority-queue.md)
  documents priorities for release bundle v2 alone: "If multiple `distribution_rules` apply
  to the same target, the last one is applied." The Distribution release notes introduce
  the priority queue for v2 tasks
  ([Distribution 2.294.4](https://docs.jfrog.com/releases/docs/distribution-release-notes.md)).
  No v1 page, KB article or public Jira issue mentions a v1 rule's priority.
- jfrog-client-go at `45c51cfca4f7` sends each rule's `priority` on a v1 distribute
  without merging rules, and its v1 service sends no base priority
  ([S] `utils/distribution/distribute.go`, `distribution/services/distribute.go`).
  `jf ds rbd` has no `--priority` flag; a `--dist-rules` file can carry a rule's
  `priority`, which reaches the v1 request
  ([S] jfrog-cli-artifactory `cliutils/flagkit/flags.go`, jfrog-cli-core
  `common/spec/distributionrules.go`).

So v1 requests can carry a rule's priority, and the one resolution JFrog states, on the
schema v1 shares, is that the last matching rule wins. Applying it to v1 is **[I]**: no
source says what a v1 rule's priority does. A request's base `priority`, which the v1
schema lacks, is kept as artifactweave's own and applies when no matching rule sets one.

**Edge cleanup as built ([#2136](https://github.com/weaveplatform/artifactweave/issues/2136)).**
An edge's staging, the blob holds its staged artifacts took and its stream's records go
when the job can no longer finish, not only on `complete` and `abort`. The periodic
`federation.distribution-retire` run does it:

- **The source stops being a distribution peer.** The edge forgets the stream: the job's
  staging, its holds and its receipt go with the stream's records (DIST-04).
- **The stream is idle.** Each stream records when the edge last applied one of its
  entries, received content one of its artifacts waited for, or appended its status
  (`distribution_streams.touched_at`, federation migration 0024). An open stream that has
  carried nothing for the outbox retention window (`federation.outbox_retention`, seven
  days by default) is one its source has lost: whatever the source still held for the
  edge expired at that window, which fails the job there with `Distribution stream lost`
  (DIST-04). The edge fails an unfinished job with the same `general_error` **[I]**,
  which releases its holds and clears its staging, and appends its status entry, so a
  source that still waits on the job, one whose content the edge could no longer fetch,
  ends it too. A stream whose status entry is then unanswered for another window is
  forgotten. A job still receiving entries or content is never idle.
- **A sweep finds staging without its stream.** Each run also discards every job the
  edge has staged or holds a receipt of whose stream is not registered for that source.

Two source-side gaps of the same kind close with it ([#2164](https://github.com/weaveplatform/artifactweave/issues/2164)):

- **A failed fetch is retried after its entry is pruned.** The edge acknowledges an
  artifact entry whose content it could not fetch and retries the fetch with back-off.
  The source prunes acknowledged entries promptly, so its blob endpoint, which served
  only content its held entries named, refused the retry for good. While the job is open
  the source now also serves any content of the version it distributes. A cancelled or
  finished job serves nothing.
- **A job whose status never arrives ends.** A job the edge acknowledged whole, whose
  status entry has not arrived for twice the idle bound since the last push, fails with
  `Distribution stream lost` **[I]**. The edge reports within one bound of its last
  progress, its own expiry included, and keeps that status for one more before it
  forgets the stream. Before, such a job read `In progress` for ever, and the
  maintenance stuck list covers only `In queue` jobs and, since #2414, diverged ones.

**A diverged stream after a restore ([#2414](https://github.com/weaveplatform/artifactweave/issues/2414)).**
A source restored from a backup taken while a job was open can find its edge holding an
entry the backup lacks, the `abort` sent since, and REC-04 marks the stream diverged on
both sides; a restored edge diverges on its own status entry. The stream carries nothing
more and is never resynchronised, while other jobs, edges and new distributions run on
streams of their own. Left alone, the source's job reads as it did at the backup and fails
with `Distribution stream lost` at the retention window, or after twice the idle bound
when the edge acknowledged every entry; a restored edge's source job is final already.
`UNLOCK_STUCK` ends a diverged job sooner, as above, and so does `STOP_ALL`, which
aborts it and forgets its stream along with ending every other distribution. The operator then redistributes the
version to that edge with `distribute` or `distributeByLastDays`, JFrog's documented
answer to a failed distribution **[D]**
([Distribute a Release Bundle (v1)](https://docs.jfrog.com/artifactory/docs/distribute-a-release-bundle-v1.md),
[Distribution Task Maintenance](https://docs.jfrog.com/artifactory/docs/distribution-task-maintenance.md)).
The redistribution opens a new stream for the same signed manifest: an edge holding the
version with that manifest completes again without change, and one holding another
manifest under the same name and version refuses it **[J]**
([RTFACT-16221](https://jfrog.atlassian.net/browse/RTFACT-16221)). The edge's own job of
the forgotten stream ends at its idle bound and its late status is refused, after which
it forgets the stream. Nothing in the product ends a diverged job by itself sooner than
its loss, and the unlock never sends content. The steps are in
[Backup and restore](../../operations/backup-restore.md#distribution-jobs-after-a-restore).

The source records an abort immediately. Acknowledgement and pruning of the abort
entry leave the closed stream registered until the source applies the edge's status
or the same two idle bounds elapse after the last push. Neither the reply nor expiry
changes the aborted job ([#2477](https://github.com/weaveplatform/artifactweave/issues/2477)).

When a source has already forgotten a job, its verified refusal of the edge's
status push ends that edge's stream. The edge drops the stream records and receipt
without changing the peer's liveness or its other jobs. An unverified reply
continues through peer signature handling ([#2163](https://github.com/weaveplatform/artifactweave/issues/2163)).

With the holds released, garbage collection takes the content once its grace period
ends. JFrog documents no edge-side expiry for a lost transaction; the bound is
artifactweave's own and follows the outbox window that already ends the job at the
source.

**v2 distribution endpoints** (distribute, abort, remote delete, trackers, tracker
priority and the v2 signing-key endpoints under `/distribution/api/v2/distribution`) are
specified for parity and answer 501 in the Distribution envelope. P24
implements them with Lifecycle and release bundles v2, as
[decision 0046](0046-release-bundles-v2-and-lifecycle.md) records, sharing evidence and
release foundations with P23/P25. The P15 v1 implementation must not reinterpret v2
requests as v1.

**Artifactory side.** `/artifactory/api/release/bundles` lists bundles stored as source and
received as target (`type` selects which, `target` by default; another value answers
400). A source version is part of this view once signed: an `OPEN` version is absent from
the lists, its reads and the source delete, since only signing records a bundle in a
storing repository **[I]**. The listing status is `COMPLETE` for a `STORED` source version
or a received one, `IN_PROGRESS` for a `SIGNED` version whose store job has not finished,
and `FAILED` once that job is parked after failing; `COMPLETE` is the only documented
value, the other two are artifactweave's **[I]**. A version reads as its decoded manifest,
each artifact by its target path, or with `format=jws` as the compact JWS signing stored,
404 while it holds none. `DELETE .../source/{name}/{version}` removes the version's folder
`<storing repository>/<name>/<version>/` and then its record in one transaction, leaves the
pinned artifacts and the edges' copies, and answers 200 with an empty JSON object, as
7.161.26's `ReleaseBundleResource.deleteSourceBundle` does
([#2504](https://github.com/weaveplatform/artifactweave/issues/2504)). Every view operation is an
administrator's: the `release_bundle` permission section grants nothing, so the spec's
"delete action on release bundles" has no grant behind it **[I]**. Bundle export writes an archive of the manifest,
signature and blobs; import reads such an archive by file name from the release bundle
import directory, configured as `distribution.import_dir` (default `<data_dir>/import`,
the same place Artifactory's release bundle import reads from), and behaves like a
received distribution. Import never reads outside that directory. Retention v1 keeps the newest N versions per bundle and versions younger
than the maximum age, honours keep marks, runs on its cron, records audit entries
(`DELETE`, `KEEP`, `UNKEEP`) and answers 405 when the service is disabled, as JFrog does.

**Retention v1 as served.** The configuration is one stored row, shipped disabled (JFrog's
default), not automatic, with both rules, the deletion cap and the cron unset, since JFrog
documents no other default. Its wire name for the version count is
`num_of_versions_to_keep_per_release_bundle`; the enable operations read and write
`enable`, and a write without it answers 400. A configuration write changes only the
fields sent; a negative value or a cron the Quartz parser refuses answers 400. The
schedule (`releases.bundle-retention`, through `platform/schedule`) fires only while
retention is enabled and automatic, in UTC. A version's time is its creation, which for a
received version is its receipt, and `creation_time` and `distribution_time` both report
it **[I]**; versions stored as source and received as target are both covered **[I]**.
`MAX_VERSIONS_PER_RELEASE_BUNDLE` with N > 0 selects every version after the newest N of
its name, ranked newest first by time and then by version, every version including a kept
one taking its place **[I]**; `MAX_DAYS_TO_KEEP` with D > 0 selects every version older
than D days; zero turns a rule off. The scheduled run deletes the union of both rules'
candidates **[I]**, oldest first, at most `max_deletions_per_background_run` (zero deletes
nothing **[I]**), each version in a transaction of its own as `_system_`, and the next run
continues. The report's `pattern` matches the bundle name or the version, whole, ignoring
ASCII case **[I]**. Keep and unkeep record an audit entry for each mark they change **[I]**;
keep and delete answer 404 for an unknown version and change nothing **[I]**; delete skips
kept versions, deletes through the version delete path with a `DELETE` entry, and its
`dryRun` checks the request only. Keep and delete answer an empty object **[I]**. Every
retention operation is an administrator's (baseline rule 10). While retention is enabled a
direct delete of a kept version is refused; while it is disabled keep marks are not
enforced. On Artifactory's source delete the refusal is 400 `Release Bundle
<name>/<version> cannot be deleted because it was marked as 'Keep'. To delete the Release
Bundle, clear the 'Keep' selection.`, as 7.161.26's
`ReleaseBundleServiceImpl.deleteReleaseBundle` throws it (`ReleaseBundleDeletionException`,
a bad request) ([#2504](https://github.com/weaveplatform/artifactweave/issues/2504)). On
the Distribution routes it is 403 in the Distribution envelope **[I]**: Distribution's
answer is closed.

**Storing repository and search.** P15 delivers the `releasebundles` package type's
storing behaviour: the `release-bundles` system repository, a format handler, and write
restrictions under which only signing and distribution place content there. A client's
deploy into a `releasebundles` repository, a checksum deploy, a sidecar and a folder create
included, answers 404 `Could not find a local repository named <key> to deploy to.`: 7.161.26's
`UploadServiceUtils.getTargetRepository` looks only among local and federated repositories,
and release bundle repositories are kept apart (`RepositoriesCache.releaseBundlesRepoMap`).
A copy or move from or to one, a copy out included, answers 400 in the copy and move
envelope with `Moving or Copying from and to a Release Bundles repositories are not
allowed.`, as `BaseRepoPathMover` refuses every caller but the system user
([#2504](https://github.com/weaveplatform/artifactweave/issues/2504)). A property change and
a delete answer 403 `Release bundle repositories accept content only from release bundle
signing and distribution` **[I]**: 7.x's answer to them is not traced. It also
delivers the AQL `releases` and `release_artifacts` domains, which
[0012](0012-search-and-aql.md) answered with 400 until then and serves over the versions
the Artifactory bundle view holds
([#2090](https://github.com/weaveplatform/artifactweave/issues/2090)).

**Archive flag.** `DELETE .../release_bundle/{name}/{version}` takes an `archive` query
that JFrog describes only as "whether to archive instead of permanently delete"
([reference](https://docs.jfrog.com/artifactory/reference/deletereleasebundlev1version.md)),
and versions carry `archived`. The Distribution 1.x REST API documented the effect: the
deletes "delete or archive" the versions, and the stored copy in the source Artifactory
goes only when the flag is false [D, 1.x]
([research 16](../16-enterprise-products.md#the-bundle-delete-archive-flag)). So both
deletes with `archive=true` keep each version, its artifact list and its stored folder,
set `archived: true` and answer 204, or 404 when nothing matches, after the usual 401
and 403. Archiving an archived version changes nothing, a keep mark does not block it,
no delete event is emitted, and a later delete without the flag removes the version for
good. That 7.x keeps the 1.x effect, that an archived version stays readable, listable
and distributable, and that it has no restore are **[I]** on
[#216](https://github.com/weaveplatform/artifactweave/issues/216) (#2146, 2026-12-17;
RET-02 had refused the flag with 400 under the former DV-213).

**Permissions and tokens.** Distribution permissions (resource type `DESTINATION`) are
projections of the internal Access v2 permission's `destination` resource
([0006](0006-authorization-native-permission-model.md)). The Distribution token
endpoints issue and revoke ordinary access tokens ([0005](0005-authentication-and-tokens.md))
scoped to the distribution actions.

**Events.** P15 publishes typed producer events for the `release_bundle`, `distribution`,
`artifactory_release_bundle` and `destination` webhook domains, committed with the writes
they describe. P19a delivers them to receivers and qualifies that delivery
([record](../../implementation/p19a-qualification.md)).

**Events as built (DIST-08).** `internal/releases/api/events.go` names each topic
`<domain>.<event_type>`, the domain and event type a webhook subscription names, and
`internal/releases/core/events` stages it on the module event stream through
`outbox.Stage`, in the transaction of the write it describes, keyed
`release_bundle:<name>:<version>`, `distribution:<tracker>` or
`distribution:<tracker>:<peer>`. Research 07 lists the event types without saying which
side emits them, so the split follows the domain names **[I]**: `release_bundle`,
`distribution` and `destination` are the source's, and `artifactory_release_bundle` is
the edge's own record.

| Topic | Staged by |
|---|---|
| `release_bundle.created` | a create that stores the version (not a dry run) |
| `release_bundle.signed` | a sign, and a create or update that signs |
| `release_bundle.deleted` | every delete through the version delete path: Distribution's delete and delete-all, the Artifactory bundle view's, retention's and `on_success: delete` |
| `distribution.distribute_started`, `delete_started` | the transaction that creates a tracker (not a dry run) |
| `distribution.distribute_completed`, `distribute_failed`, `distribute_aborted`, `delete_completed`, `delete_failed` | the write that makes a tracker's last job final, once: completed when every job completed, aborted when an abort or `STOP_ALL` ended a distribution, failed otherwise (a delete has no aborted type, so an aborted delete failed) |
| `destination.received` | an edge's status completing a distribution job |
| `destination.delete_started` | a delete tracker's creation, once per job **[I]** |
| `destination.delete_completed`, `delete_failed` | an edge's status, an abort, `UNLOCK_STUCK` or `STOP_ALL` ending a delete job |
| `artifactory_release_bundle.received` | the edge's completion that places and records a distributed version |
| `artifactory_release_bundle.delete_started` | the edge staging a delete entry, once |
| `artifactory_release_bundle.delete_completed`, `delete_failed` | the edge's completion, refusal or abort of a remote delete |

A distribution that fails on an edge has no `destination` or `artifactory_release_bundle`
event; its tracker's `distribute_failed` or `distribute_aborted` reports it. An import
(`RB-07`) stages none: it is not a distribution. Each emission is tied to the state
change, so a dry run, a refusal, a write that rolls back and a redelivered entry or
status stage nothing. Payloads (`BundleEvent`, `DistributionEvent`, `DestinationEvent`,
`ArtifactoryBundleEvent`) hold the version, time, public actor, bundle name, version and
project key, the tracker, its kind, status and sites, the edge or source and a failure's
general error; never a signature, key, passphrase or manifest bytes. Nothing consumes
them before P19a's delivery (#1767).

### Retained operations

Distribution metrics are served since P18, with the families listed in [research 41](../41-open-metrics-7x.md).

Fifteen operations keep their 501 in the Distribution envelope after P15. An unavailable
dependency stays explicit until its phase supplies the behavior.

| Operations | Count | Receiving phase |
|---|---|---|
| `/distribution/api/v2/distribution`: `distribute`, `abort`, `remote_delete`, the two `trackers` reads, tracker `priority`, `key/{key_name}` and `key/propagate/{key_name}` | 8 | P24, with Lifecycle and release bundles v2 ([decision 0046](0046-release-bundles-v2-and-lifecycle.md)) |
| `/distribution/api/v1/system/support/bundle` and `bundles` (create, list, read, update, delete, archive) | 6 | P38 |
| `.../release_bundle/{name}/{version}/trigger_xray_scan` | 1 | P26 |

Operations outside the specification, not served. JFrog's client source and the 7.146.7
release notes show eight operations that neither the specification nor the reference
holds. They answer 404 or 405, not 501, and are not among the fifteen above.

| Operations | Source | Receiving phase |
|---|---|---|
| `PUT /distribution/api/v1/keys/pgp` | jfrog-client-go `SetSigningKeyService` **[S]** | Not planned (decision 82) |
| `POST /distribution/api/v1/keys/gpg`, and `GET`, `PUT` and `DELETE .../keys/gpg/{alias}` | `distribution_signing_key` and `distribution_vault_signing_key`, protocol `gpg` **[S]** | Not planned (decision 82) |
| `GET /artifactory/api/release/bundles/{name}/{version}/status` and `.../artifacts`, and the target-side `DELETE /artifactory/api/release/bundles/{name}/{version}` | 7.146.7 release notes **[I]** | P24, as the documented `received` operations |

The five key operations are not planned
([decision 0046](0046-release-bundles-v2-and-lifecycle.md), owner decision 82): they are
outside the published specification, release bundles v2 never read v1 signing keys, and no
client scenario in CI exercises them, although jfrog-client-go and two Terraform resources
can call them. They keep answering 404 or 405.

The three bundle view operations are what JFrog now documents under Lifecycle as
`getReceivedBundleVersionStatus`, `getReceivedBundleVersionArtifacts` and
`deleteReceivedBundleVersion`
(`/lifecycle/api/v2/release_bundle/received/{name}/{version}/status`, `.../artifacts` and
its `DELETE`). P24 serves those: DST-02a
([#2850](https://github.com/weaveplatform/artifactweave/issues/2850)) the two reads and
DST-03 ([#2852](https://github.com/weaveplatform/artifactweave/issues/2852)) the delete.

## Rationale

Freezing the resolved artifact list at creation and signing the canonical manifest is what
makes a bundle a trustworthy unit to promote: what is verified on the edge is exactly what
was approved at the source. Reusing the peer protocol for transfer gives distribution
ordering, retries and checksum deduplication without a second transport. Stubbing the v2
distribution endpoints rather than serving v1 bundles through them keeps the two bundle
generations from being confused on the wire.

The edge returns its verdict on the stream that carried the bundle because the source's
tracker must end. If the edge only refused the entries, the source could not tell a bad
signature from an unreachable edge and would retry both. Keeping the stream kind in
federation and the bundle rules in releases follows the split P14 made for identity: one
module owns delivery, the other owns meaning, and neither imports the other's core
([0044](0044-modular-monolith-migration.md)). The edge role is read from the edge's own
configuration because a role a remote administrator could set would let a source turn a
peer read-only. The edge's restrictions are JFrog Edge's, so that a pipeline written for
one meets the same refusals on the other and `artifactory-edge-uploads` is where it
expects. The role stays a setting, where JFrog's Edge is a licence edition, because
artifactweave has no editions (DV-007); the features an Edge edition lacks beyond those
restrictions are left alone ([DV-212](../../implementation/deviations.md#hosting)).

`archive=true` keeps the version rather than deleting it because the caller asks to keep
it, and Distribution 1.x documented exactly that. Archiving adds only the `archived` mark
the reads already carry, so no archive store or restore route is invented.

The trusted key store also judges evidence: an envelope, or a Sigstore bundle signed with a
key, is verified by the trusted key of its alias. A bundle signed with a certificate has no
stored key to be judged by, and a valid certificate alone names a signer without making it
trusted, so such a bundle is verified only against the administrator's trust root file and
signer rules, `evidence.trusted_root_file` and `evidence.trusted_signers`
([DV-225](../../implementation/deviations.md#security)).

Alternatives considered:

- *One long-lived stream per edge.* A failed or aborted job would block every later
  bundle behind it; a stream per tracker and edge ends with its job.
- *Bundle signing keys in the shared `signing_keys` table.* The default flag is single
  across the table, so the two kinds of key would unseat each other.
- *The source declares which peers are edges.* Simpler to administer, but the instance
  that enforces the read-only rule would not be the one that holds the setting.
- *Distribute by push replication.* Replication has no manifest, no signature and no
  per-target status.
- *Signing with the instance's peer key instead of OpenPGP.* Edges and users verify
  bundles with OpenPGP keys today, and `artifactory_distribution_public_key` manages them.

## Constraints

- No live Distribution is captured in P15. The create body, the tracker union and the
  status codes above rest on the pinned client's source and research 17; what remains
  inferred is marked **[I]**, logged on #216, and compared by P19.
- P15 supports artifactweave edges. P37 owns the transfer/signature/trust
  contracts and acceptance needed for real JFrog Edge interoperability.
- The edge role follows JFrog Edge's documented and source-visible restrictions. The
  responses the sources do not show (the read-only refusal, a refused replication and a
  refused federated repository) and the treatment of federated repositories that exist
  when the role is turned on are **[I]**. Builds, projects and the other features an
  Edge edition lacks stay available (DV-212).
- `distribution` pairing needs peer protocol 1.2 on both sides; a 1.1 peer is refused as
  0021 refuses a 1.0 peer for the P14 use cases.
- Release bundles v2 and their distribution operations remain unimplemented until P24.
  The full operation set includes the key, tracker and priority APIs and the operations
  outside the specification above.
- `archive=true` marks versions archived and keeps them, following Distribution 1.x
  (#2146). Whether 7.x does the same, and whether an archived version stays readable
  and distributable, is **[I]** on #216.

## Verification

- `acceptance-peers`, a source and an edge on SQLite and on PostgreSQL, driven by `jf ds`:
  `rbc`, `rbu` and `rbs` create, update and sign; `rbd --sync` distributes by rules and the
  edge verifies the signature and serves the artifacts at their target paths; a manifest
  altered in transit fails on the edge and the tracker reads `Failed`; `rbdel` removes
  the bundle from the edge and the source; a stream lost mid-job leaves the edge no
  staging, hold or stream record, and garbage collection takes the content it had
  fetched (#2136); an edge refuses a deploy to an ordinary local
  repository, a federated repository, a remote that is not smart and a replication, and
  accepts a direct upload only in `artifactory-edge-uploads`.
- Retention v1 tests over synthetic bundle histories, including keep marks.
- Terraform: `artifactory_distribution_public_key` and
  `artifactory_federated_releasebundles_repository` apply, plan clean and destroy. The
  release bundle and distribution webhook domains apply and commit their typed producer
  events; P19a delivers them and qualifies that at a receiver.
- The 15 retained operations answer 501 in the Distribution envelope.
- Live comparison of the **[I]** items belongs to P19, not to this phase.

## References

- [Research 16](../16-enterprise-products.md), section 1
- [Research 17](../17-undocumented-shapes.md), section 5
- [0005](0005-authentication-and-tokens.md), [0006](0006-authorization-native-permission-model.md),
  [0012](0012-search-and-aql.md), [0017](0017-sealed-columns-and-master-key.md),
  [0021](0021-peer-trust-and-sync-protocol.md), [0033](0033-persistent-work-queue.md),
  [0044](0044-modular-monolith-migration.md)
- Deleting a stored version: [KB] <https://jfrog.com/help/r/distribution-how-to-delete-the-release-bundle-along-with-artifacts-from-the-release-bundle-repo-via-ui-or-jfrog-cli>,
  [J] RTFACT-18630, RTFACT-17545 and RTFACT-26968,
  <https://docs.jfrog.com/artifactory/docs/release-bundle-v1-tasks.md>
- Archive flag: <https://docs.jfrog.com/artifactory/reference/deletereleasebundlev1version.md>,
  <https://docs.jfrog.com/artifactory/reference/deleteallreleasebundlev1versions.md>,
  [J] RTFACT-30465, and the sources in
  [research 16](../16-enterprise-products.md#the-bundle-delete-archive-flag)
- jfrog-client-go at `45c51cfca4f7`, which `jf` 2.131.0 pins: <https://github.com/jfrog/jfrog-client-go/tree/45c51cfca4f7/distribution/services>
- Artifactory Edge: <https://docs.jfrog.com/installation/docs/installing-artifactory-edge.md>
- RFC 4880, OpenPGP: <https://www.rfc-editor.org/rfc/rfc4880>
- <https://docs.jfrog.com/artifactory/reference/jfrog-distribution-api/llms.txt>
