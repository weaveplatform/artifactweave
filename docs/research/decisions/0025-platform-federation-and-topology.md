# 0025: Platform federation and topology

Checked against: Artifactory 7.161.32 and the [7.161.26 source](../40-federated-repositories-7x.md)

Status: Accepted (2026-11-30)

Implementation status (2026-12-01): **features delivered; P14 qualified on merged main**
`689f7bd1` ([P14 qualification record](../../implementation/plan.md#p14-qualification-record)),
tasks AFED-01–04, TOPO-01–06 and QUA-01–02 in the
[plan](../../implementation/plan.md#p14-platform-federation-and-topology).
AFED-01 ([#2003](https://github.com/weaveplatform/artifactweave/issues/2003)): the access
module publishes identity changes inside each write's transaction and applies them with
the source as authority. AFED-02 ([#2004](https://github.com/weaveplatform/artifactweave/issues/2004)):
`access-federation` and `platform-federation` pairing, with the source's public token keys
shared at pairing and re-shared on rotation. AFED-03
([#2006](https://github.com/weaveplatform/artifactweave/issues/2006)): the `access` stream
below. AFED-04 ([#2007](https://github.com/weaveplatform/artifactweave/issues/2007)): the
seven `/access/api/v1/system/federation` operations over its target service. TOPO-01
([#2005](https://github.com/weaveplatform/artifactweave/issues/2005)): the JPD view in
`federation/core/topology`, its `federation/api` `Topology` read contract and
`GET /grid/api/v1/jpds`. TOPO-02
([#2008](https://github.com/weaveplatform/artifactweave/issues/2008)): pfed's follower JPDs
under `/pfed/api/v1/jpd`. TOPO-03
([#2009](https://github.com/weaveplatform/artifactweave/issues/2009)), a partial foundation:
pfed's federations under `/pfed/api/v1/federations` are stored and returned as
configuration, and P27 moves the Curation data they name. TOPO-04
([#2010](https://github.com/weaveplatform/artifactweave/issues/2010)): the five
`/grid/api/v1/topology` operations, the topologies and their site statuses in the same
`Topology` contract (`GridTopologies`, `GridTopology`, `SiteStatusOf`), and the delete
guard over repositories' `gridTopologyId`. TOPO-05
([#2011](https://github.com/weaveplatform/artifactweave/issues/2011)): Grid monitoring from
the `access` stream cursors. TOPO-06
([#2012](https://github.com/weaveplatform/artifactweave/issues/2012)): an unknown
`gridTopologyId` is refused on save, and a linked federated repository takes its members
from the topology's sites and follows their changes. QUA-01
([#2013](https://github.com/weaveplatform/artifactweave/issues/2013)) proves the
Verification below across three instances. P27 owns Curation data synchronization; P26
OneModel queries; P37/P40 vendor interoperability and external estate integration.
[0042](0042-capability-scope-and-supersession.md) replaces permanent scope cuts;
[research 10](../10-scope-and-tiers.md) records current availability.

## Context

JFrog synchronises identity across deployments with Access Federation, groups deployments
into platform federations (`/pfed`) and reports topology and synchronisation health
through Grid (`/grid`)
([research 16](../16-enterprise-products.md#3-platform-federation-and-topology)). All three
were brought into scope on 2026-10-13. In the initial P14 design every JPD is an
artifactweave instance known through the peer protocol
([0021](0021-peer-trust-and-sync-protocol.md)).

## Decision

**JPD means peer.** Every JPD the APIs list or accept is a peer record (plus this instance,
reported with `local: true`). JPD status is derived from the peer's last successful
signed exchange and protocol compatibility: `ONLINE`, `OFFLINE` (no exchange within the
stale window), `PARTIAL` (some use cases failing), `UNAUTHORIZED` (signature or pairing
rejected). Location (`city_name`, `country_code`) and a display name are each instance's own
`distribution.city_name`, `distribution.country_code` and `distribution.site_name` settings
([0023](0023-release-bundles-and-distribution.md), "Edge role"): a peer's are what it last
reported over `distribution` pairing, and the local instance's are its own configuration, so
an instance lists itself as its peers list it ([#2111](https://github.com/weaveplatform/artifactweave/issues/2111)).
A JPD's status is derived again when it is read, so a peer unseen past the stale window
reads `OFFLINE` before the next status read records it; a JPD without a display name is
named by its instance id, a JPD without a location shows empty `city_name` and
`country_code`, and the local instance, which has no record of its own, is always `ONLINE`.
A follower JPD without a display name is named by its follower id. In JFrog, a JPD's name
and location are required when it is registered (`POST /mc/api/v1/jpds`,
[Add JPD](https://docs.jfrog.com/administration/reference/addjpd-1.md)), so 7.x documents
no JPD without them; the empty location is artifactweave's **[I]**.

**Access Federation.** A target registered through `/access/api/v1/system/federation`
must be a peer paired for `access-federation`. The source streams changes to users,
groups, permissions, tokens, projects and environments (the `entities` selected per
target) on the `access` stream, filtered by `permission_filters` and `group_filters`
patterns. The wire uses the spec's lowercase entity names (`users`, `groups`,
`permissions`, `tokens`); the model maps them to its own constants. Sync is one way,
source to target; a target applies with the source as authority for the entities it
receives, and `force_override` makes every full broadcast to that target, the first at
registration included, replace conflicting local entities; events never override. That
meaning is ours **[I]**: 7.x's Register Access Federation reference describes
`force_override` only as "Force override existing federation target" (default false),
which reads as overriding an existing target registration rather than entities on the
target, and no 7.x source settles which.
`full_broadcast` answers 202 when it queues a snapshot behind delivery already in flight,
204 when it sends the snapshot, and 304 when the target's cursor already acknowledges the
source's head and it has taken a snapshot of its current selection (a change of entities,
filters or override needs a new one) or, 7.x's "not eligible", when the target is inactive or selects no entity
type; `validate_server` checks reachability and pairing (204). A target is registered,
validated and reported by its peer's Access URL, `<base>/access`; the bare base URL is
accepted for the same peer. `force_override` is set at registration and never answered;
`PATCH` refuses a `name` or `url` other than the stored one with 400, as 7.x's
"cannot be altered" reads. A target silent beyond the stale
window stops receiving events until a full broadcast revives it. Secrets travel as they are
stored: password hashes, never plaintext, and token records without their JWTs, so a
federated token validates on the target by its id and signature key distribution.

**Projects and environments** (user decision, 2026-11-30). Targets also opt in to
`projects` and `environments`, an artifactweave extension of the 7.x `entities` enum
([DV-211](../../implementation/deviations.md#api-behaviour)). A project travels with its roles,
environments and members; global roles and environments travel as `environments`.
Repository assignments and storage accounting stay local, since repositories are
instance-local unless federated. The same one-way, source-wins rule applies. JFrog's
SaaS Grid carries these entities by a mechanism that is not documented (**[I]**, #216);
artifactweave carries them on Access Federation so one stream and one filter model
cover all identity data.

**The access module's half (AFED-01, #2003).** The access module publishes each change
to a federable entity inside the write's own transaction through `accessapi.IdentityFeed`,
bound on the composite metadata store, and applies received changes through
`accessapi.IdentityApplier`; the federation module reaches both through `access/api`
alone. The federable entities are users (with the PHC hash, status, realm and groups),
groups (members travel with their users), permissions (v2 form), tokens (the record
without JWT or sealed secret; a token with a purpose, the encrypted password, stays
local), projects (roles, environments and members) and global environments and roles,
one entity each. Each instance keeps its own login bookkeeping, a token's last use, a
project's storage quota and its repository assignments. A project that a change or a full
broadcast deletes leaves its repositories here unassigned, so a later project of the same
key does not own them. It is not refused, as a local delete of a project that holds
repositories is ([0013](0013-projects-and-environments.md)), since the source has deleted it
already (**[I]**). Each start does the same for a repository whose project does not exist,
and logs one line for each. An applied entity records its
origin peer; a change from a peer never replaces an entity of another origin unless told
to override, a change naming a missing entity is held (pending) rather than dropped, and
applied changes are not published again. A global environment rename travels as a delete
and a create.

**The access stream (AFED-03, #2006).** `internal/federation/core/accessfed` is the
`access` stream kind: one stream per source, appended to inside the identity write's
transaction whenever a registered target selects the entity type. The sync engine gains
two optional hooks for it: `Recipients` (the registered targets, active or not, so an
inactive target's undelivered entries are kept within retention and sent on reactivation)
and `Selector` (each target's view of an entry or snapshot item). An entry a target does
not select, by type or by a filtered group or permission name, is sent as a
`stream.withheld` entry that keeps the sequence and carries nothing; a reference to a group
the target does not receive is dropped from a user's memberships and a project's group
members, matching the spec's "users replicated with only the memberships of groups that
pass". A permission is sent whole (below). A target applies events without override; a change
naming a missing entity is held (pending) and retried when a later change lands; a
conflict with the target's own entity is held as a conflict, logged and kept out. Every
full sync of the stream is authoritative on the target: it applies the snapshot (with
override only when the target was registered with `force_override`, so a broadcast, the
first included, replaces conflicting entities), and removes entities from that source
that the snapshot no longer holds, unless the snapshot's recorded selection no longer
covers them. A broadcast that reaches a target still running an earlier one replaces
that run with one from a new snapshot, so a registration, selection or `force_override`
made since is the one the target takes (#2120).

**Built-in users stay local** (maintainer decision, 2026-11-30; **[I]**, #216). The
built-in `admin` and `anonymous` users (`accessapi.BuiltinUser`, the same predicate that
protects them from deletion) belong to each instance: the access stream never sends them,
never applies or overrides them, with or without `force_override`, never removes them in
an authoritative full sync and never holds them as conflicts. A token whose subject is
`admin` still travels and applies against the target's own `admin`. JFrog 7.x's Access
Federation docs are silent on built-in users and document only an optional
`exclude-users` list, empty by default
([configure synchronization](https://docs.jfrog.com/administration/docs/configure-synchronization-in-access-federation.md));
P19 compares a live pair.

**Seeded permissions federate as other permissions do** (#2048; **[I]**, #216). Every
instance seeds `Anything` and `Any Remote` with the same grants and its own creation time,
so a target compares a permission it holds without `created` and `updated`: one equal
but for them is no conflict and stays the target's own, as any equal entity of another
origin does, while one an administrator changed on either side is still held as a
conflict, and `force_override` still replaces it with the source's, times included.
Unlike the built-in users they stay federable: 7.x publishes no exclusion for default
permission targets (its only permission control is the per-target `permission-filter`,
which selects every permission by default), and a same-named permission target on the
target is overwritten by the source's
([configure synchronization](https://docs.jfrog.com/administration/docs/configure-synchronization-in-access-federation.md),
[RTFACT-29727](https://jfrog.atlassian.net/browse/RTFACT-29727)), so an administrator's
edit to a seed still travels. P19 compares a live pair.

**Permissions travel whole past a group filter** (#2052). A target's `group_filters`
limits which groups it receives, but a permission it receives keeps every grant, including
grants to groups the filter keeps out. The target applies it when it holds a group of each
name it grants, its own included, and otherwise holds it pending until it does, with or
without `force_override`. 7.x documents that "the permission will fail to federate to the
target node due to the missing user or group" when "a user or group associated with a
permission on the source node is not defined on the target node", and that a synchronized
permission brings its users and groups with it
([configure synchronization](https://docs.jfrog.com/administration/docs/configure-synchronization-in-access-federation.md));
it documents no narrowed permission. Sent without those grants, a permission differed from
the target's own of the same name, so every target filtering out `readers` held the
source's `Anything` as a conflict that never cleared, and `force_override` replaced the
target's `Anything` with one that dropped its own `readers` grant. Two parts are
**[I]** (#216): 7.x's REST API has `group_filters` but its docs give it no semantics, so
the filter here keeps the group itself out rather than bringing it along as the implicit
synchronization of a permission's groups would; and a permission held for a missing group
applies once the group arrives from the source, or at the next change or broadcast from it
after the target creates the group itself, where 7.x's retry is not documented. A user's
memberships and a project's group members are still narrowed: the spec documents the first,
and projects are artifactweave's extension (DV-211). P19 compares a live pair.
A target unseen for two peer probe intervals (no status answer, acknowledged push or
broadcast) is paused, and stays paused until a full broadcast's snapshot is taken.
`full_broadcast` answers queued when a broadcast is queued or delivery to an unpaused
target is in flight, current when the target acknowledged the head since its last
broadcast (ending a pause), and otherwise asks the target to resync now (sent) or queues
the request when it cannot be reached (`federation.access-broadcast` work).

**Platform federations.** A federation is a named set of connection groups, each listing
target JPD ids, and the entity types it federates. Adding a follower JPD
(`POST /pfed/api/v1/jpd`) performs the pairing of 0021 with the `platform-federation` use
case using the supplied pairing token, calling the follower at the URL the administrator
gives. The follower's `id` is recorded on that peer record only on the adding (redeeming)
side, unique among peers; the follower records the controller as a `platform-federation`
peer without one, so a pairing's two sides list followers in one direction only. A taken
id is refused (409) before the token is spent, and so is an instance that already follows
(409) once the follower answers, without taking its trust away. `PUT /pfed/api/v1/jpd/{id}`
is 7.x's update: a new URL and a fresh pairing token from the same instance, which re-pair
and replace the recorded URL and key; a token from another instance is refused (400) before
it is spent, since connection groups name the follower by id. `DELETE` ends only the
`platform-federation` use case: a peer paired for other use cases stays paired for them,
and one paired for nothing else is removed with its key. The follower is told first, but a
follower that cannot be told is removed all the same. Location and display name stay unset
by pfed, whose 7.x request bodies carry neither. The entity types the federation API documents are
Curation entity types. P14 establishes the topology/configuration foundation; P27 must
synchronize the actual Catalog labels, Curation conditions, package types and policies.
Configuration that round-trips without data movement is only partial implementation.
pfed's federations (TOPO-03) are that configuration: a federation has a generated
`fed-` id, a name unique on the controller (409), an optional description, exactly one
connection group, `source-jpd`, whose `target_jpd_ids` must be distinct follower ids (400
otherwise, a `platform-federation` peer without a follower id included), and the four
Curation entity types 7.x requires, each once and in any order (400 otherwise). The list
is ordered by name; deleting a federation leaves its followers added and paired.

*A removed follower leaves its federations* rather than being refused. 7.x's
`deleteFollowerJpd` says the follower "will no longer participate in any federations"
and declares 204, 401, 403, 404 and 500 only, so a 409 would be an undeclared answer;
its note to "ensure the JPD is removed from all federation connection groups before
deleting it" cannot be followed through pfed, which has no operation that edits a
federation's groups. So whenever a follower stops being one (pfed's delete,
`service_trust` unpair on either side), it is removed from every connection group in the
transaction that clears its follower id; a federation left with no followers stays until
it is deleted. What 7.x does when the note is ignored is **[I]** (#216). Identity replication is
configured through Access Federation (above) and repository replication through federated
repositories ([0022](0022-federated-repositories.md)), not through a federation's entity
list.

Checked against 7.x: the documented pfed API (the Curation Federation reference) still
names only Curation entity types
([pfed](https://docs.jfrog.com/administration/reference/curation-federation-pfed-service.md)).
JFrog's Platform Federation product, the Grid, now also syncs projects, members, roles,
stages, users, groups, permission targets and access tokens as global entities across a
mesh of sites. That runs on SaaS only, from 7.154.0, as Enterprise+ early access
([jfrog-grid](https://docs.jfrog.com/administration/docs/jfrog-grid.md)). The original audit did not identify an API for those entities. A 2026-10-21 follow-up
found [OneModel topology and monitoring queries](https://docs.jfrog.com/integrations/docs/platform-federation-onemodel-graphql),
owned by P26/P40. The private synchronization transport is still **[I]**; P14's native
implementation keeps identity on Access Federation while P37/P40 resolve vendor contracts.
Access Federation targets are registered with the `<base>/access` URL; 7.90.5 dropped
`<base>/artifactory/api/access` ([7.90.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7905-self-managed)).

**Topology and monitoring.** A Grid topology is a named set of sites, each a JPD. Site
status uses the spec's four values: `Connected` when the peer is `ONLINE`,
`Partially Connected` when `PARTIAL`, `Disconnected` when `OFFLINE` or `UNAUTHORIZED`,
and `Pending Removal`, 7.x's state while a site removal is being applied, which ours never
reports (below). A site's status is derived
when it is read, as a JPD's is; a site whose peer was unpaired since reads `Disconnected`.
The 7.x create and update rules apply (createGridTopology, updateGridTopology): a name of
at most 256 ASCII characters with a letter; a key derived from it (lowercased, spaces and
underscores as hyphens, other characters outside `a-z`, `0-9` and `-` dropped, from the
first letter, at most 32 characters, trailing hyphens dropped **[I]**, at least 2); at
least two sites, each a JPD named once (by name, or by ID when a name is shared), `ONLINE`
with a base URL, this instance among them; and one topology per Grid, which here is this
instance, so a second create answers 409. A topology configures no Access Federation of
its own: identity federation stays an explicit Access Federation registration (above),
so a site's state is its JPD's and nothing per site can fail to be configured or torn
down. A removal is therefore applied when the removed site is reachable: removing a
`Disconnected` site always answers 400, and the update can be sent again once the site is
reachable or no longer paired. Update and delete take no `force` parameter, as 7.x's
updateGridTopology and deleteGridTopology have none (maintainer decision, 2026-12-16). Delete
has no per-site cleanup, so its 409 is only the `gridTopologyId` guard below. `eligible_jpd_count` counts every JPD, since instances
carry no licence tiers. Monitoring entities are derived
from the outbox cursors: for each synchronised entity and target, `success` when the
entry's sequence is at or below the acknowledged sequence, `in_progress` when at or below
the highest sequence sent (a `SentSeq` the cursor gains in TOPO-05), `pending` when
queued, and `failure` when the cursor holds a delivery error; the summary counts these per
entity type, including projects and environments.

TOPO-05 applies these rules as follows (#2011):
- **Cursor.** `PeerCursor.SentSeq` (platform migration 0004) is raised before each push
  and when a pulling peer is served a page, outside any transaction, so a batch in
  flight reads `in_progress` and a failed push leaves `failure`, not `pending`. A
  failure outranks having been sent; an acknowledged entry stays `success` whatever later
  fails. FED-05's member status reads the same cursor through the shared
  `sync.ReadBacklog`, and its answers are unchanged.
- **Entities.** The entities this instance holds of each federable type, plus the
  deletions its `access` stream still holds, each judged by its latest held entry. An
  entity whose entries were acknowledged and pruned, or which reached a target in its
  snapshot, is `success` at a target with a cursor and `pending` at one without **[I]**.
  Targets are the topology's sites registered as Access Federation targets whose
  selection admits the entity; an entity no target receives is not listed. The access
  module's `environments` report global environments as `environments` and global roles
  as `roles`; `projectGroups`, `projectUsers` and `projectResources` travel inside their
  projects and report zero **[I]**.
- **Source.** This instance is the only source: each site's deliveries are recorded on
  that site, and Grid has no central collector here. `source_jpds` must name sites of
  the topology, and one that leaves out this instance lists nothing **[I]**.
- **`sent`.** The 7.x enum has `sent`, and the summary describes `in_progress` as
  "at least one pending/sent target", but no 7.x source tells `sent` from
  `in_progress`. Following this decision's rule, a change sent and not acknowledged is
  `in_progress`, and `sent` is never reported **[I]**.
- **Counts.** The 7.x summary counts entities, not entity-target pairs, worst status
  first ([S] getmonitoringsummary `StatusCounts`: failure "at least one failed target",
  in_progress "at least one pending/sent target and no failures", success "every target
  reported success"). The list's `status` filter uses the same per-entity status, so a
  summary count is the list's `total_count` for that status **[I]**.
- **List.** Newest held change first, then by id; `page_token` is an opaque offset into
  that order, `page_size` 1 to 100 (default 50, larger capped). `modified_after` and
  `modified_before` must come together on the list and be ordered; the summary takes
  either. An entity whose change the stream no longer holds has no modification time
  and falls in no window **[I]**.

**Topology-linked repositories.** A federated repository's `gridTopologyId`
([S] `artifactory.xsd:730-736`) links it to a topology, and its members are then the
topology's sites other than this instance (7.161.26 `GridTopologyService.getFederatedMembers`;
the Pro implementation is closed, so the exact rules are **[I]**). A topology still
linked by a repository cannot be deleted (409). TOPO-04 stores `gridTopologyId` on every
repository class, as the XSD holds it, and reads it back for local and federated
repositories only (research 40 §2); the federation module reads the links through
`artifacts/api`. The rules TOPO-06 applies, each **[I]** since the Pro implementation is
closed (listed on #216):

- A `gridTopologyId` that names no topology of this instance is refused on save with 400
  `Grid topology '<id>' does not exist`, on a repository of any class, since every class
  stores the link.
- A linked federated repository's members are the topology's sites other than this
  instance, each `<site base URL>/artifactory/<repository key>` under 0022's member rules,
  plus this instance's own member. The topology replaces the members a request lists: a
  listed member at a site's base keeps its `mode` and `enabled`, and this instance's own
  entry keeps its flags, so pausing a member survives; any other listed member is dropped.
  A site whose JPD was unpaired since is no member. A site
  that cannot be a member under 0022 (a JPD not paired for `federated-repo`) refuses the
  save with 0022's message.
- A topology update gives every federated repository linking it the new members in the
  update's own transaction and queues configSync to them, as a member list changed through
  the repositories API is; a member it drops is forgotten by the stream engine. A site a
  linked repository cannot take refuses the update (400) with the repository named.
  Membership is not re-derived when a JPD's status changes, only when the topology does.
- The configuration sent to members leaves `gridTopologyId` out. Each instance is its own
  Grid, so the link names the sender's topology only; a member that stored it would hold an
  id its own Grid does not know. Members receive the derived member list, and the instance
  holding the topology keeps it in step.
- Unlinking (`"gridTopologyId": ""`) keeps the members the topology made, as an explicit
  list.

JFrog's external Grid service notifies
Artifactory of topology changes through the internal-scope
`POST /api/federation/grid/topology/events` (`FederatedRepoResource.java:1057`,
`INTERNAL_SCOPE_GRID_TOPOLOGY_CHANGE`); artifactweave's Grid runs in-process, so that
callback has no caller and keeps its 404 under DV-210.

## Rationale

Treating every JPD as a peer makes the three surfaces views and controls over one trust
and transport layer instead of three integrations. One-way identity sync mirrors JFrog's
documented direction and avoids the conflict rules a multi-master identity store would
need. Deriving monitoring from cursors gives accurate status without a separate
monitoring pipeline.

Alternatives considered:

- *Multi-master identity sync.* Rejected: a user disabled on one instance and edited on
  another would need conflict rules users cannot predict.
- *A separate topology registry.* Duplicates the peer records.

## Constraints

- P14 initially uses artifactweave peers as JPDs. P40 owns Mission Control deployment
  and licence-bucket APIs and external estate integration; it must distinguish native
  capacity/entitlement records from genuine JFrog-owned licence/account operations.
- Token federation requires targets to trust the source's token signing key; the key is
  shared at pairing for the `access-federation` use case and rotation re-shares it.
  Imported keys are stored under their own alias, verify federated tokens only, and are
  never candidates to sign.
- JFrog's documented conflict resolution for Access Federation is not public in detail;
  artifactweave's source-wins rule is its own.

## Verification

- `acceptance-peers`: a user, group, permission, token, project and environment created on
  the source appear on targets within the lag threshold; filters exclude non-matching
  groups and permissions; a federated token authenticates on the target; a stale target
  recovers by full broadcast; a topology-linked federated repository converges across the
  topology's sites.
- Topology and monitoring endpoint tests driven by synthetic peer states and cursors.

## References

- [Research 16](../16-enterprise-products.md), section 3
- [0005](0005-authentication-and-tokens.md), [0006](0006-authorization-native-permission-model.md),
  [0021](0021-peer-trust-and-sync-protocol.md), [0022](0022-federated-repositories.md)
- <https://docs.jfrog.com/administration/docs/access-federation.md>
- <https://docs.jfrog.com/administration/docs/jfrog-grid.md>
