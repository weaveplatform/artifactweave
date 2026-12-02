// Package distribution distributes release bundles to edges: distribution
// rules, jobs and their tracking. Today it holds the Distribution service's
// system operations.
//
// # Role
//
// releases module, core layer.
//
// # Inputs
//
// System reads and writes the call_home_enabled setting through the module
// store's settings, and takes the instance's identity from the module's Deps.
// Planned: distribution rules and jobs, and the edges they target: peers
// paired for the distribution use case (decision 0023; plan P15, task 2).
//
// # Outputs
//
//   - System: the Distribution version and service id (jfds@ over the
//     instance's UUID), a bounded probe of the metadata store whose failure
//     names the dependency alone, and the stored call_home_enabled.
//   - Authoriser: the destination check distribution and its deletion run
//     on the edges they selected, an administrator always and anyone else
//     through access/api's DestinationPermissions.Covers; ActionDistribute
//     and ActionDelete; TokenDescription, the mark of the tokens the
//     Distribution token operation issues.
//
// Planned: bundles distributed to edge peers, with a tracker status that the
// JFrog CLI can read (plan P15, task 2).
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 351.
//   - Plan:
//     docs/implementation/plan.md#p15-release-bundles-v1-and-distribution.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0021:
//     docs/research/decisions/0021-peer-trust-and-sync-protocol.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// P15: the system operations (RB-01) and the destination Authoriser
// (RB-09, #2091), which distribution (DIST-05) and its deletion (DIST-06)
// call once they land. Distribution rules, jobs and tracking are
// implemented by later P15 tickets.
package distribution
