// Package accessfed federates access entities one way, from a source to
// its Access Federation targets: users, groups, permissions, tokens,
// projects and global environments, on the "access" stream kind of the sync
// engine (decision 0025, AFED-03).
//
// # Role
//
// federation module, core layer.
//
// # Inputs
//
// Access Federation targets (Targets), each a peer paired for
// access-federation, with the entity types, the permission and group
// filters and the force_override chosen for it; the access module's
// identity changes, through accessapi.IdentityFeed; and the changes and
// snapshots a source sends, applied through accessapi.IdentityApplier.
//
// # Outputs
//
// Stream, the access stream kind. As the identity feed it appends each
// federable change to the access stream in the change's transaction when a
// target selects its type. As it sends, it gives each target only what it
// selects (SelectEntries, SelectItems): an unselected type or a filtered
// group or permission name goes as a withheld entry that keeps the sequence
// and says nothing, and a reference to a group the target does not receive
// is dropped from a user or project; a permission goes whole, so a target
// that holds no group of a name it grants holds it pending (decision 0025,
// #2052). It pauses a target silent
// beyond the stale window (two peer probe intervals) until a full
// broadcast's snapshot resumes it (SnapshotTaken). Its snapshot starts
// with the target's selection, then every entity in apply order.
//
// As the applier on a target it applies a source's change with the source as
// its origin, never overriding; a change that names an entity not there
// yet is held as pending and applied once a later change brings it, and
// one that conflicts with the target's own entity is held as a conflict
// (logged and listed in access_federation_held) while the target's entity
// stays. Every full sync of the stream is authoritative: the target takes
// the snapshot, overriding only when its source registered it with
// force_override, and removes what came from that source and is gone
// from it, unless the recorded selection (access_federation_sources) no
// longer covers it.
//
// Targets, the target service AFED-04's operations call: register,
// update or patch, delete and read targets, resolve a peer by its Access
// URL (<base>/access), validate a peer, and Broadcast, which answers
// BroadcastQueued, BroadcastSent, BroadcastCurrent or BroadcastIneligible
// (202, 204, 304, 304), with the BroadcastKind work that asks a target for
// its broadcast.
//
// Tracked lists, for Grid monitoring, every entity the stream reports on
// (those held here and the deletions the stream still holds) with its
// latest held entry, and Admits whether a target's selection receives one.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 339.
//   - Plan: docs/implementation/plan.md#p14-platform-federation-and-topology.
//   - Context map: the federation row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0025:
//     docs/research/decisions/0025-platform-federation-and-topology.md.
//   - Decision 0021:
//     docs/research/decisions/0021-peer-trust-and-sync-protocol.md.
//
// # Status
//
// REC-04: Operator full broadcasts authorize forced stream resets. Automatic
// target registration and updates preserve divergence.
//
// The access stream and the target service implemented (AFED-03, issue
// #2006); the Access Federation REST operations call it (AFED-04, #2007).
// Validate's status read sends no distribution report (DIST-01, #2084).
//
// # Testing
//
// Unit tests run two instances over in-memory stores joined by a fake peer
// API; test/peers' TestAccAccessFederationSync scenarios run three server
// processes on SQLite and PostgreSQL.
package accessfed
