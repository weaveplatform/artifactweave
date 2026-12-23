// Package topology derives the JPDs, this instance and its paired peers,
// with their health, keeps the Grid topologies over them and pfed's
// platform federations, and monitors the access stream's delivery to
// each topology's sites.
//
// # Role
//
// federation module, core layer.
//
// # Inputs
//
// The peer records, whose last signed exchange and protocol version give
// each peer its status (decision 0025, "JPD means peer"), this instance's
// identity, pairing base URL and distribution settings (Site), the
// pairing service's stale window, the administrator check, the stored
// topologies, the repositories that link a topology (Linked, read by the
// module through artifacts/api), and Follow, which gives those
// repositories the sites of an updated topology as members. Monitoring also reads the registered Access Federation targets,
// their access stream cursors and the entities the access stream tracks
// (accessfed.Stream.Tracked).
//
// # Outputs
//
// Service implements federation/api's Topology contract: the JPDs ordered
// by name, the local one with local set, each status derived when read
// (ONLINE, OFFLINE, PARTIAL, UNAUTHORIZED) with a message explaining any
// but ONLINE, and the location and display name from the peer record, or
// for the local JPD from Site, this instance's distribution settings.
// List serves GET /grid/api/v1/jpds: administrators only, checked before
// its name, URL, tag and status filters. Status derives one peer's status.
// Followers and Follower read the pfed follower JPDs, the JPDs holding a
// follower id, through the same view, administrators only: GET
// /pfed/api/v1/jpd and its {id}, and the check that an id names a
// follower. A follower without a display name is named by its follower
// id.
//
// GridTopologies and GridTopology read the topologies with each site's
// status derived from its JPD's (api.SiteStatusOf). ListTopologies, GetTopology, CreateTopology,
// UpdateTopology and DeleteTopology serve the /grid/api/v1/topology
// operations to an administrator with the 7.x name, key and site rules
// (Key derives a key), one topology at most, a 400 for the removal of a
// disconnected site, linked federated repositories following each update's sites in its
// transaction (Follow), and no delete while a repository links the
// topology. A refusal is an
// *Error whose Kind is kernel.ErrInvalid (with a Detail per failing site),
// kernel.ErrNotFound or kernel.ErrConflict.
//
// Monitor serves Grid monitoring to an administrator: Entities (the
// list, filtered and paged by an opaque offset), Summary (per type, the
// entities by their worst status across targets, so each count is the
// list's total for that status) and Entity (one entity's targets). For
// each entity Tracked reports and each topology site registered as an
// Access Federation target that admits it, the status comes from the
// site's access stream cursor (decision 0025): success at or below
// AckedSeq, failure past it while the cursor holds an error, in_progress
// at or below SentSeq, pending otherwise; an entity with no held entry is
// success once the target has a cursor. This instance is the only source.
//
// Federations serves pfed's platform federations, administrators only:
// Create, List (by name), Get and Delete under /pfed/api/v1/federations.
// A federation is one source-jpd connection group of distinct follower
// ids, checked against the peer records in the transaction that stores
// it, and the four Curation entity types; its name is unique. It is
// configuration only: P27 moves the Curation data, so it is a partial
// foundation (decision 0025). The pairing service takes a removed
// follower out of every federation.
//
// Linking is the Linked and Follow collaborators of Service over the
// repositories artifacts/api lists: Linked names the repositories whose
// gridTopologyId is a topology's key, and Follow admits and reconciles each
// federated one through the membership service the module root passes in,
// turning a member refusal into the update's 400 (Error, kernel.ErrInvalid).
// StaleAfterInterval is the stale window for the probe interval the root
// holds, an unset interval reading as pairing's default.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan: docs/implementation/plan.md#p14-platform-federation-and-topology.
//   - Context map: the federation row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0025:
//     docs/research/decisions/0025-platform-federation-and-topology.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// The JPD view is implemented by P14 TOPO-01 (#2005), the follower reads
// by TOPO-02 (#2008), pfed federations by TOPO-03 (#2009), as
// configuration only until P27, Grid topologies by TOPO-04 (#2010) and the
// members of topology-linked repositories by TOPO-06 (#2012), and Grid
// monitoring by TOPO-05 (#2011).
//
// Linking and StaleAfterInterval moved here from the module root
// (DRIFT-03b).
package topology
