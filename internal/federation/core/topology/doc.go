// Package topology derives the JPDs, this instance and its paired peers,
// with their health; platform federations and Grid topologies follow.
//
// # Role
//
// federation module, core layer.
//
// # Inputs
//
// The peer records, whose last signed exchange and protocol version give
// each peer its status (decision 0025, "JPD means peer"), this instance's
// identity and pairing base URL, the pairing service's stale window and
// the administrator check.
//
// # Outputs
//
// Service implements federation/api's Topology contract: the JPDs ordered
// by name, the local one with local set, each status derived when read
// (ONLINE, OFFLINE, PARTIAL, UNAUTHORIZED) with a message explaining any
// but ONLINE, and the location and display name from the peer record.
// List serves GET /grid/api/v1/jpds: administrators only, checked before
// its name, URL, tag and status filters. Status derives one peer's status.
// Followers and Follower read the pfed follower JPDs, the JPDs holding a
// follower id, through the same view, administrators only: GET
// /pfed/api/v1/jpd and its {id}, and the check that an id names a
// follower. A follower without a display name is named by its follower
// id.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 340.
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
// The JPD view is implemented by P14 TOPO-01 (#2005) and the follower
// reads by TOPO-02 (#2008). pfed federations, Grid topologies and
// monitoring remain with TOPO-03 to TOPO-05.
package topology
