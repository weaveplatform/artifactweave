// Package peers runs multi-instance scenarios: several artifactweave
// instances that reach each other, and later pair, federate and converge.
//
// # Role
//
// Test support, outside the modules. Two required jobs run the peer
// scenarios on Linux with go test directly (plan P13, QUA-01); the package
// acceptance lane leaves it out.
//
// # Inputs
//
//   - Start's Options: how many instances, SQLite or PostgreSQL, how
//     often each reads its peers' status, and the outbox retention window
//     when a scenario outlasts it.
//   - The test binary itself: every instance is a process of it running
//     InstanceTest, which the binary declares by calling RunInstance. A test
//     stream selects its own child entry, registers streamtest.Kind in a
//     production-cost runtime and shares app.RunRuntime's serving lifecycle.
//   - Docker, for a PostgreSQL cluster's own container.
//   - ARTIFACTWEAVE_TEST_PROCESS_LOG_DIR, where the server logs are kept
//     when it is set.
//
// # Outputs
//
//   - A Cluster: Instances, each on its own loopback port, with its own
//     data directory and database. Start gives each member a distinct identity
//     and administrator password. StartCopy preserves a backup's identity
//     and leaves the original at the paired address.
//     Each instance advertises a verified HTTPS ingress for peers.
//     Its plain loopback ingress also serves independent native clients and
//     remote protocols. The instance's egress proxy routes both ingresses; Cut and Restore, Partition and Heal,
//     which refuse destinations at the egress; DoFrom; DoHeader, for a
//     request that needs its own headers; Stop, which stops one instance;
//     Restart, which reuses its configuration, identity and data; Close and Leftovers; on each Instance, Identity, Peer and SetPeerKey
//     over its database.
//   - Each instance's coverage, written in its own directory and collected
//     into the binary's -test.gocoverdir after the instance exits.
//   - Each instance's server log in a failing scenario's output.
//   - The scenarios: the harness's own (harness_test.go) and pairing
//     through service_trust (pairing_test.go), access-federation and
//     platform-federation pairing with token key sharing, rotation and
//     unpair (access_federation_test.go), the access stream across three
//     instances (access_federation_sync_test.go) and the Access Federation
//     target operations that drive it (access_federation_api_test.go), pfed follower JPDs added, renewed
//     and removed with only their platform-federation trust
//     (pfed_followers_test.go), pfed federations of a real follower, which
//     it leaves when removed or unpaired (pfed_federations_test.go), P14's
//     exit criteria qualified together on three instances, one named
//     subtest each (platform_federation_test.go): pfed followers and
//     federations, Grid JPDs and topology sites, Access Federation targets
//     registered through the REST operations, the six entity types
//     converging, filters, a federated token, Grid monitoring per site, a
//     topology-linked repository and a stale target's full broadcast;
//     federated members and
//     configuration sync (federated_test.go), change propagation
//     (federated_sync_test.go): convergence of every kind of change, the
//     conflict rule, catch-up after a partition, a disabled member, and
//     Maven, npm and Docker metadata recomputed on each member; peer
//     liveness (liveness_test.go); and full sync
//     (federated_fullsync_test.go): members partitioned past the retention
//     window repaired by full and forced full sync, ?mirror, recovery and
//     reconnect, propagateCreatedTime and removeMember; failed binaries
//     (failed_binaries_test.go): source outage, replay, SHA-1 deletion,
//     superseded content and full-sync repair after task cancellation; the other P13
//     qualification adds live signature/refusal and secret-material checks,
//     exact ordered stream histories through restart/pull/pruning/snapshot,
//     the six API-only types and pinned native-client convergence.
//   - Shared file assertions (file_assertions_test.go): only HTTP 404 proves
//     absence; authorization, server and transport failures fail the scenario.
//     A real SQLite instance holds generic and Maven files while controlled
//     responses exercise file, awaitFile and absent, including 200/404 controls.
//
// # References
//
//   - Plan:
//     docs/implementation/plan.md#p13-peer-trust-and-federated-repositories,
//     QUA-01.
//   - docs/testing/ci.md, "Multi-instance scenarios (acceptance-peers)":
//     the conventions on ports, data directories, base URLs and partitions.
//   - P11's two-process pattern: test/server/federation/push_process_test.go.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Repository
//     root", and "Tests and enforcement".
//   - Decision 0021:
//     docs/research/decisions/0021-peer-trust-and-sync-protocol.md.
//   - Decision 0022: docs/research/decisions/0022-federated-repositories.md.
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md.
//   - https://github.com/weaveplatform/artifactweave/issues/1924
//   - https://github.com/weaveplatform/artifactweave/issues/1946: one
//     ingress address per instance, partitions by source.
//
// # Status
//
// P18 SEC-07 exercises clock refusal, restart with the saved timestamp,
// operator reset and ordered deployment history on SQLite and PostgreSQL.
//
// SEC-08 verifies peer HTTPS using fixture-scoped trust in local scenarios.
// Native npm clients verify tarball downloads with the cluster certificate.
// Each Docker test registry advertises its own loopback token and upload URLs.
// Follower updates cover HTTP configuration errors and unreachable HTTPS peers.
//
// Implemented P13 (QUA-01, issue 1924): the harness and the acceptance-peers
// job; issue 1946 gave each instance one ingress address and moved PEER-02's
// pairing scenarios here; FED-01 (issue 1930), FED-02 (issue 1931), issue
// 1949 and FED-04 (issue 1932) added theirs. The other peer and federation
// scenarios come with their tickets. P14 QUA-01 (issue 2013) added the
// integrated platform federation scenarios. P15 DIST-01 (issue 2084) added
// Options.Distribution, SetDistribution, PairDistribution and
// DistributionPeers, and the distribution pairing scenarios. P18 REC-04
// (#2358) exercises stopped database backups, restored repository members,
// normal and forced recovery of pull-only members, refusal of a conflicting
// copy while the original continues delivering, and access target recovery
// through an operator full broadcast. The stream scenario waits for the
// pull acknowledgement before testing automatic recovery from a pruned gap.
// The acceptance-peers-restore job runs all repository and Access Federation
// restore cases. CI-PEERS (#2574) moved the peer protocol, native client,
// distribution and release bundle scenarios to acceptance-peers-distribution
// when the suite reached its 30-minute timeout in one job. The
// acceptance-peers job runs the rest of this package.
//
// P37 CLONE-01 (#2395) adds RestoreClone, Clone with its CloneTest process,
// StartRestored, StartClone, Reach, HoldLease and CloseStore, and
// TestAccFederatedClone{SQLite,Postgres}: a backup of a federated member
// restored as an independent clone beside its running original, which the
// acceptance-peers-restore job runs with the restore scenarios.
//
// P23 FND-03 (#2763) adds TestAccEvidenceFilesFederated{SQLite,Postgres},
// with its TestAccEvidenceFilesInstance process: a repository holding an
// evidence file made federated, whose full synchronisation and stream give
// the other member the server's evidence files.
//
// P23 LIFE-02 (#2784) adds TestAccFederatedEvidence{SQLite,Postgres}, with
// its TestAccFederatedEvidenceInstance process, whose control route applies
// a change as a member's stream does: evidence created on one of three
// members read on the others by the stream and by a full synchronisation,
// each member's own verdict, a forged one ignored, revocation, the
// subject's copy, move, delete and restore, a push over a Docker tag, also
// across a gap longer than the retention window, and the members' change
// counts at rest.
//
// P23 LIFE-03 (#2785) adds TestAccFederatedEvidenceJFrogCLI: the pinned jf
// creates evidence on one of two members and reads and verifies it on the
// other, on both databases. It runs with the distribution scenarios, whose
// job installs the CLI.
package peers
