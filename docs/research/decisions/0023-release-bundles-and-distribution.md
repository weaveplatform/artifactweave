# 0023: Release bundles v1 and Distribution

Checked against: Artifactory 7.161.32, the [7.161.26 source](../40-federated-repositories-7x.md)
and jfrog-client-go at the commit `jf` 2.131.0 pins (`45c51cfca4f7`)

Status: Accepted (2026-12-01)

Implementation status (2026-12-01): **planned P15; backlog to be published**, tasks
KEY-01–04, RB-01–09, DIST-01–08, RET-01–02 and QUA-01–02 in the
[plan](../../implementation/plan.md#p15-release-bundles-v1-and-distribution).
The decision below describes intended behavior; generated API stubs and storage models
do not implement it.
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
and the three trusted-key operations under `/artifactory/api/security/keys/trusted`. All
78 are generated 501s today. P15 serves 62 of them and 16 keep their 501 with a receiving
phase ([retained operations](#retained-operations)).

## Decision

**Bundles.** A release bundle version is a record identified by `(name, version)` holding
the creation spec (queries with AQL, path mappings, added properties and excluded property
patterns), the resolved artifact list (source path, target path, sha256, properties), the
description, release notes, storing repository, state and audit fields. Creation resolves
the queries through the AQL engine ([0012](0012-search-and-aql.md)) once, as the caller,
so a bundle holds only what its author can read; the artifact list is then frozen.
`dry_run` resolves and returns the list without storing. Updates are allowed only before
signing.

**States.** There are three: `OPEN` (created, editable), `SIGNED` (manifest signed,
immutable) and `STORED` (artifacts copied into the storing repository, so the bundle
survives deletion of its sources). There is no `READY_FOR_DISTRIBUTION`: no source shows
it ([research 17 §5](../17-undocumented-shapes.md#5-distribution-and-release-bundles-v1)).
`OPEN` and `SIGNED` are the values the archived reference shows; `STORED` on the wire is
**[I]**. A version is sent with both `state`, the name the archived examples use, and
`status`, the name the current reference block uses
([Get Release Bundle V1 Version Details](https://docs.jfrog.com/artifactory/reference/getreleasebundlev1versiondetails.md)),
holding the same value. Versions carry `created_by`, `distributed_by` and `archived`.

**Status codes.** The pinned client decides these, since it fails on any other answer
([S] jfrog-client-go `distribution/services`, commit `45c51cfca4f7`):

| Operation | Answer | Source |
|---|---|---|
| Create | 201; 200 on a dry run; 409 when the version exists | [S] `create.go:67` accepts 201, and 200 only when `dry_run` is set; research 17. The current reference page documents 200 alone ([Create Release Bundle V1 Version](https://docs.jfrog.com/artifactory/reference/createreleasebundlev1version.md)), which `jf ds rbc` refuses |
| Update | 200 | [S] `update.go:62` |
| Sign | 200 with the manifest's SHA-256 in `X-Checksum-Sha256`; create with `sign_immediately` returns the same header | [S] `sign.go:48`, `create.go:72` |
| Sign a signed version | 400 | research 17 |
| Delete a version | 204 | [S] `deletelocal.go:44` |
| Distribute, remote delete | 200 on a dry run, 202 otherwise | [S] `utils/distribution/distribute.go:77`, `deleteremote.go:94` |

**Signing.** The canonical manifest (sorted JSON of name, version, artifacts and
checksums) is signed with a detached OpenPGP signature using a signing key managed through
`/distribution/api/v1/keys/pgp`. The passphrase may be supplied per request in
`X-GPG-PASSPHRASE`, which takes precedence over the stored one.

**Signing keys.** Bundle signing keys live in the access module, in their own table,
`bundle_signing_keys`, with the private key and passphrase sealed
([0017](0017-sealed-columns-and-master-key.md)). They are apart from the token signing
keys: the two are different kinds of key (OpenPGP and RS256) with different rotation
rules, and today's shared `signing_keys` table clears the default flag on every other row
when one is made the default, so a bundle key made default would unseat the token key.
The releases module reaches them only through an `access/api` contract. Upload and alias
rename each accept two forms: the wrapped form
(`{key{...}, propagate_to_edge_nodes, fail_on_propagation_failure, set_as_default}`, and
`new_alias`) and the flat form the current reference shows (`{public_key, private_key,
alias}`, [Set GPG Signing Key](https://docs.jfrog.com/artifactory/reference/setgpgsigningkey.md));
upload answers with the propagation report (research 17). jfrog-client-go's
`SetSigningKey` sends the flat form with `PUT` to `keys/pgp` ([S] `setsigningkey.go:44`),
a method the reference does not document and no `jf` command calls; P15 leaves that
method out **[I]**.

**Trusted keys.** `keys/pgp/propagate` pushes the public key to edges, where it lands in
the trusted key store (`/artifactory/api/security/keys/trusted`), which the access module
owns behind an `access/api` contract; the v2 `key/propagate` waits for P24. Creating a trusted key
answers 201: `artifactory_distribution_public_key` refuses any other status
([S] terraform-provider-artifactory 12.11.14, `resource_artifactory_distribution_public_key.go:189`),
and accepts 204 or 200 on delete.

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

An edge refuses, in local and federated repositories:

- a client deploy, in every form a package protocol or the generic `PUT` offers,
- a deploy by checksum,
- copy and move into the repository,
- property writes.

It lets through:

- writes whose origin is a distribution, which is how bundle content arrives,
- federation applies, so a federated repository on an edge still converges,
- remote cache writes, so a remote repository on an edge still fills its cache.

The check sits in the item service, which every write passes with its origin, not in
each handler. A refusal answers 403 in the Artifactory envelope **[I]**: the code that
refuses a deploy on an Artifactory Edge is not in the 7.161.26 OSS archive, and JFrog
documents the rule without its response.

JFrog documents an Edge as an edition on which "all other repositories you define on an
Artifactory Edge are read-only", direct upload is "limited to generic artifacts via the
UI or REST API, and only to the `artifactory-edge-uploads` repository", remote
repositories must be Smart Remote repositories, and replication, federated repositories,
builds, Xray and projects are absent
([Artifactory Edge](https://docs.jfrog.com/installation/docs/installing-artifactory-edge.md);
[KB] [replication on Edge](https://jfrog.com/help/r/artifactory-replications-in-artifactory-edge)).
The source agrees: an Edge licence creates the generic local `artifactory-edge-uploads`
([S] `RepositoryServiceImpl.java:3956`, `SystemRepos.java:37`), treats every remote as
smart ([S] `EdgeSmartRepoAddon.java:11`), blocks replication, cleanup, retention and
archive policies and Xray ([S] `EdgeBlockedAddon.java:35` and the addons it marks), and
answers federation's `reconnect` with 400 ([S] `FederatedRepoResource.java:698`).
artifactweave's edge role is a setting on a full instance, not an edition: it gates
ordinary writes only, keeps federation and ordinary remotes working, and has no
`artifactory-edge-uploads` exception
([DV-212](../../implementation/deviations.md#hosting)).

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

**v2 distribution endpoints** (distribute, abort, remote delete, trackers, tracker
priority and the v2 signing-key endpoints under `/distribution/api/v2/distribution`) are
specified for parity and answer 501 in the Distribution envelope. P24
implements them with Lifecycle/RBv2, sharing evidence and release foundations with
P23/P25. The P15 v1 implementation must not reinterpret v2 requests as v1.

**Artifactory side.** `/artifactory/api/release/bundles` lists bundles stored as source and
received as target (`type` selects which). Bundle export writes an archive of the manifest,
signature and blobs; import reads such an archive by file name from the release bundle
import directory, configured as `distribution.import_dir` (default `<data_dir>/import`,
the same place Artifactory's release bundle import reads from), and behaves like a
received distribution. Import never reads outside that directory. Retention v1 keeps the newest N versions per bundle and versions younger
than the maximum age, honours keep marks, runs on its cron, records audit entries
(`DELETE`, `KEEP`, `UNKEEP`) and answers 405 when the service is disabled, as JFrog does.

**Storing repository and search.** P15 delivers the `releasebundles` package type's
storing behaviour: the `release-bundles` system repository, a format handler, and write
restrictions under which only signing and distribution place content there. It also
delivers the AQL `releases` and `release_artifacts` domains, which
[0012](0012-search-and-aql.md) answers with 400 until then.

**Archive flag.** `DELETE .../release_bundle/{name}/{version}` takes an `archive` query
that JFrog describes only as "whether to archive instead of permanently delete"
([reference](https://docs.jfrog.com/artifactory/reference/deletereleasebundlev1version.md)),
and versions carry `archived`. P15 researches the flag's 7.x meaning from JFrog's
documentation, release notes, knowledge base, public Jira and client source (RET-02),
then implements the intended effect, or records a deviation that names its P16
dependency. Accepting the flag without its effect does not close it.

**Permissions and tokens.** Distribution permissions (resource type `DESTINATION`) are
projections of the internal Access v2 permission's `destination` resource
([0006](0006-authorization-native-permission-model.md)). The Distribution token
endpoints issue and revoke ordinary access tokens ([0005](0005-authentication-and-tokens.md))
scoped to the distribution actions.

**Events.** P15 publishes typed producer events for the `release_bundle`, `distribution`,
`artifactory_release_bundle` and `destination` webhook domains, committed with the writes
they describe. Receiver-observed delivery is qualified by P19a after P19 captures the
transport contract.

### Retained operations

Sixteen operations keep their 501 in the Distribution envelope after P15. An unavailable
dependency stays explicit until its phase supplies the behavior.

| Operations | Count | Receiving phase |
|---|---|---|
| `/distribution/api/v2/distribution`: `distribute`, `abort`, `remote_delete`, the two `trackers` reads, tracker `priority`, `key/{key_name}` and `key/propagate/{key_name}` | 8 | P24, with Lifecycle/RBv2 |
| `/distribution/api/v1/system/support/bundle` and `bundles` (create, list, read, update, delete, archive) and `/distribution/api/v1/metrics` | 7 | P18 shared basic diagnostics; P38 advanced support administration |
| `.../release_bundle/{name}/{version}/trigger_xray_scan` | 1 | P26 |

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
peer read-only. It is a setting on a full instance, where JFrog's Edge is a licence
edition with features removed, because artifactweave has no editions (DV-007); what
that changes for a client is [DV-212](../../implementation/deviations.md#hosting).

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
- The edge role departs from JFrog's Edge edition where DV-212 says so; a script that
  uploads to `artifactory-edge-uploads` on an edge is refused like any other deploy.
- `distribution` pairing needs peer protocol 1.2 on both sides; a 1.1 peer is refused as
  0021 refuses a 1.0 peer for the P14 use cases.
- Release bundles v2 and their distribution operations remain unimplemented until P24;
  P20 inventories the full operation set, including key, tracker and priority APIs.
- The `archive` flag stays an open P15 item until RET-02 closes it with an effect or a
  deviation.

## Verification

- `acceptance-peers`, a source and an edge on SQLite and on PostgreSQL, driven by `jf ds`:
  `rbc`, `rbu` and `rbs` create, update and sign; `rbd --sync` distributes by rules and the
  edge verifies the signature and serves the artifacts at their target paths; a manifest
  altered in transit fails on the edge and the tracker reads `Failed`; `rbdel` removes
  the bundle from the edge and the source; an edge refuses an ordinary deploy.
- Retention v1 tests over synthetic bundle histories, including keep marks.
- Terraform: `artifactory_distribution_public_key` and
  `artifactory_federated_releasebundles_repository` apply, plan clean and destroy. The
  release bundle and distribution webhook domains apply and commit their typed producer
  events; P19a qualifies their receiver-observed delivery.
- The 16 retained operations answer 501 in the Distribution envelope.
- Live comparison of the **[I]** items belongs to P19, not to this phase.

## References

- [Research 16](../16-enterprise-products.md), section 1
- [Research 17](../17-undocumented-shapes.md), section 5
- [0005](0005-authentication-and-tokens.md), [0006](0006-authorization-native-permission-model.md),
  [0012](0012-search-and-aql.md), [0017](0017-sealed-columns-and-master-key.md),
  [0021](0021-peer-trust-and-sync-protocol.md), [0033](0033-persistent-work-queue.md),
  [0044](0044-modular-monolith-migration.md)
- jfrog-client-go at `45c51cfca4f7`, which `jf` 2.131.0 pins: <https://github.com/jfrog/jfrog-client-go/tree/45c51cfca4f7/distribution/services>
- Artifactory Edge: <https://docs.jfrog.com/installation/docs/installing-artifactory-edge.md>
- RFC 4880, OpenPGP: <https://www.rfc-editor.org/rfc/rfc4880>
- <https://docs.jfrog.com/artifactory/reference/jfrog-distribution-api/llms.txt>
