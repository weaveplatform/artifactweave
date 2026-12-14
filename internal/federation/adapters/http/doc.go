// Package federationhttp serves single-target replication configuration,
// enablement/global controls, durable execution and scoped status, and the
// service_trust pairing endpoints and federated repository operations.
//
// # Role
//
// federation module, adapter layer (HTTP). The package is named
// federationhttp so that it does not shadow net/http.
//
// # Inputs
//
// Generated request/status DTOs, guarded configuration, the durable dispatch
// coordinator and the current-authority status reader; for ServiceTrustAPI,
// the pairing service, its administrator check and the 501 stub of each
// service_trust operation. Wire conversion remains
// here; core services have no generated API types.
//
// # Outputs
//
// Seven strict operations composed into the app router: single-target CRUD,
// global pause reads and block/unblock. PUT stores one target with 201, POST
// patches it or applies reserved bulk enable/disable filters, and reads mask
// passwords while keeping private worker revisions out of responses. Two
// handwritten greedy-path routes admit stored-config execution with 202 and
// return read-authorized durable status with 200. Admission makes no peer call;
// per-run options are immutable and credentials are separately sealed. Explicit
// push destinations are independent of saved configuration and never inherit credentials.
//
// ServiceTrustAPI serves /artifactory/api/v1/service_trust/ (pairing,
// pairings, revoke, exchange) and POST
// /access/api/v1/service_trust/pairing/{useCase} in 7.x's {"message"}
// bodies: 400 with the operation's message pattern for a refusal, 500 for
// anything else, 404 "Unknown use case" after the administrator check, and
// 501 before it for a use case a later phase serves (model.PairingFor).
// revoke changes nothing and exchange always answers 400 (DV-205).
//
// GridAPI lists the JPDs for an administrator in Grid's flat envelope:
// every field written, empty ones included, one artifactweave licence each,
// 400 with the offending field in details for an unknown status filter.
// It also serves the Grid topology operations: a refused create or update
// answers the spec's 400 body with a detail per failing site, and other
// refusals keep their own message as 404 or 409. The three monitoring
// operations pass their filters to topology.Monitor and write each
// target's status with its site names, the description only for a failure.
//
// PfedAPI serves pfed's follower JPDs in pfed's {"code","message"}
// envelope: reads through the topology JPD view, and add, update and
// remove through the pairing service. A pairing refusal is 400 with its
// reason, an unknown id 404 and a taken id or an instance that already
// follows 409.
//
// AccessFederationAPI serves the seven Access Federation target operations
// under /access/api/v1/system/federation, a partial of the access spec's
// server, in the access envelope over accessfed.Targets. The caller is
// checked first; a target is named on the wire by its peer's Access URL
// (<base>/access), its entity types in lowercase, and force_override is
// write-only. A URL naming no access-federation peer and a changed name or
// url are 400, an unknown target 404, a taken name or peer 409; a full
// broadcast answers 202 queued, 204 sent and 304 current or not eligible.
//
// FederatedAPI also serves the FED-06 failed-binary list, queued replay,
// deletion and task counts. The three controls and binaries/tasks are
// administrator-only; status/repoState/{repoKey}/binaries/ requires current
// repository Read. Inferred count/path fields are marked x-unverified.
// FederatedAPI serves guarded membership/configuration operations, full sync,
// and connectionStates. The connection response uses the generated named
// FederationConnection DTO; receiver mode is independent of health. All
// connection reads require a current administrator and collect at most the
// nine remote members allowed by the ten-member federation limit.
// Unknown/non-federated keys return 200 with an empty connection array; a
// federation without a configured base URL returns 400 with that same envelope.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 345, and "Generated code and API specifications", lines
//     810-814.
//   - Plan:
//     docs/implementation/plan.md#p11-projects-webhooks-retention-replication,
//     #p13-peer-trust-and-federated-repositories,
//     #p14-platform-federation-and-topology,
//     #p37-advanced-replication-and-interoperability.
//   - Context map: the federation row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0021: docs/research/decisions/0021-peer-trust-and-sync-protocol.md;
//     research 40, section 5: docs/research/40-federated-repositories-7x.md.
//   - Decision 0022: docs/research/decisions/0022-federated-repositories.md.
//   - Decision 0025:
//     docs/research/decisions/0025-platform-federation-and-topology.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// RUN-02 (#2363) applies the configured management body limit to replication execution.
// REC-04: Repository status projects a diverged member as OUT_OF_SYNC in v1 and ERROR_OUT_OF_SYNC in v2.
//
// REP-01 configuration, durable single-target status and stored-config execute
// are implemented. One-shot overrides and advanced, event-driven
// and checksum replication retain their separate generated/deferred owners.
// The service_trust endpoints are implemented P13 (PEER-02, #1926). FED-05's
// status read model serves legacy/v2 repository projections, RTFS-era lists and
// summaries, lag and configuration drift. RTFS migration/internal resources keep
// the researched fixed answers and disclose no state.
// Receiving-only member enforcement and connectionStates are FED-03 (#1933).
// GridAPI serves GET /grid/api/v1/jpds over the topology JPD view (P14
// TOPO-01, #2005), the topology operations (TOPO-04, #2010) and the
// monitoring operations (TOPO-05, #2011) over the access stream's cursors;
// without them those operations keep their generated 501.
// PfedAPI serves the five follower JPD operations (P14 TOPO-02, #2008)
// and the four federation operations over topology.Federations (TOPO-03,
// #2009), which store federations as configuration only.
// AccessFederationAPI serves the Access Federation targets (P14 AFED-04,
// #2007).
package federationhttp
