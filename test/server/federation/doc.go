// Package federation qualifies single-repository replication configuration and
// bounded push through assembled application processes and current authority,
// and stream delivery between two instances through the peer API. Pairing
// between instances through the service_trust endpoints runs in test/peers,
// where each instance is reached at its base URL (#1946).
//
// # Role
//
// Server-assembly acceptance owned by shared CI in test_ownership.json.
//
// # Inputs
//
// Local, remote and virtual repositories, platform/project principals and
// actual JWT/reference credentials over memory, SQLite and PostgreSQL stores.
// Single-push tests start a separate target OS process using OpenRuntime and
// the production router, plus the real source runtime and bounded driver.
//
// # Outputs
//
// CRUD/default/validation and enablement-control assertions; safe password
// projection; atomic repository-lifetime invalidation and injected-failure
// rollback; current project flags, membership and token-ceiling enforcement.
// Source bytes, computed digests, exact properties and scoped deletion through
// native target admission/metadata APIs, including an empty selected source.
// Streams (test stream kind): entries applied once and in order through
// dropped answers, duplicated, gapped and resumed batches and a stopped
// receiver; a rolled-back change never delivered; pull mode reaching push
// mode's state; blobs fetched and verified, missing, corrupt and wrongly
// sized ones recorded as failed binaries while later entries apply, a retry
// publishing and a deleted item never appearing; refusals without the use
// case and when unpaired; pruning inside and past the window, with 410 and
// full-sync flags.
//
// # References
//
//   - api/src/artifactory/paths-replication.yaml.
//   - docs/research/decisions/0013-projects-and-environments.md.
//   - https://github.com/weaveplatform/artifactweave/issues/1760.
//   - https://github.com/weaveplatform/artifactweave/issues/1761.
//   - https://github.com/weaveplatform/artifactweave/issues/1928 (streams).
//
// # Status
//
// REC-04: The signed stream fixtures use protocol 1.3 stream and entry ids for push, pull and snapshots.
//
// Implemented in P18 (SEC-06). Signed peer fixtures explicitly select their outbound CRL policy.
//
// SEC-08 verifies peer HTTPS using fixture-scoped trust in local scenarios.
// Stream scenarios also verify administrative requests against the fixture's TLS certificate.
//
// P11 REP-01 configuration and REP-02 bounded push. Execution/status and
// scheduling retain REP-04 ownership; advanced replication remains deferred.
// P13 PEER-04 stream delivery. The stream scenarios stay here rather than in
// test/peers: they register the test stream kind on each runtime's engine
// and read its state in-process, which test/peers' instance processes do not
// offer; the federated-repository kinds' scenarios go to test/peers.
// P17 HOOK-12 (#2267): TestAccSinglePushWorkers* run the replication
// before-actions through the workers gate over the source's store with a
// fake engine: a refused file and delete skipped as worker_refused, a
// failed property worker letting the properties through, and the payload's
// target and author.
//
// # Testing
//
// TestAccSingleReplicationSQLConfigurationAndRepositoryLifetime uses sealed
// keyrings and sqltest.RunModule with isolated PostgreSQL scratch schemas.
// SinglePushProcesses uses independent source/target SQLite files or PostgreSQL
// scratch schemas. Target configuration and subprocess logs are private files;
// helper stdout is captured and only its owned loopback readiness address is
// consumed. Every target process is drained and joined by its owner.
// Recovery tests lose upload/property/delete acknowledgements after native
// commit, reopen the source runtime/database, and reject duplicate mutations.
// Current-fence tests block transfer while content, original credentials or
// target configuration change. Failure tests use native 401/403 responses and
// controlled checksum, 503 and socket-timeout faults. Maven tests check native
// metadata and checksum companions; native-client consumption belongs to REP-05.
// NTLM tests push through the fakeupstream NTLMv2 verifier configured by the
// public descriptor, then refuse a wrong proxy password and its stale run (#1848).
// Stream tests open two runtimes on loopback listeners bound first, so each
// may call the other, over SQLite and PostgreSQL scratch schemas, and put a
// hook in front of each router that drops, refuses or corrupts an answer;
// they register the test stream kind on each runtime's engine and seed peer
// records through PeerStore.
//
// TestAccPushSkipsEvidence (P23 FND-03, #2763) pushes a whole repository
// whose source and target each hold an evidence file. The target process
// serves one fixture route beside the production router, which stores an
// evidence file through the artifacts module's port: no client request
// writes that folder, and the target is another process.
//
// TestAccPullSkipsEvidence (P23 LIFE-02, #2784) pulls a whole repository
// from a peer that holds evidence files, beside a file and alone: the
// listing gives the evidence no place in a page, and the run fetches none
// and ends complete.
//
// Every top-level test runs in parallel (#1882). Each builds its own runtimes,
// target processes, httptest servers, temporary directories and PostgreSQL
// scratch schemas, and none sets process environment or package state, so
// running them together shares nothing a test asserts on. The package is bound
// by database round trips, not CPU: run serially it was the slowest Go
// acceptance package and needed about 230s on hosted runners and up to 830s on
// a loaded workstation, against make accept-go's package timeout, then 15 minutes. A
// new test that needs process-wide state must not call t.Parallel.
package federation
