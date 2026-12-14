// Package gate is the workers module's before-action gate: the
// artifacts/api Gate that runs BEFORE_* workers synchronously before an
// operation and combines their answers into one decision (decision 0026,
// Hook points).
//
// # Role
//
// workers module, core layer. The artifacts module defines the Gate
// contract in its api package and internal/app registers this
// implementation with it, so artifacts never imports workers (decision
// 0044, dependency rules 10-11). Every before-action producer (HOOK-01 to
// HOOK-12) runs through it.
//
// # Inputs
//
//   - artapi.GateRequest: the action, the repository key and path of the
//     item, the caller and the payload; a payload that is an
//     artapi.GateTarget tells the repository's class.
//   - Deps: the workers Store, whose enabled workers it indexes, the
//     engine (execute.Engine) as its Runner, a logger, a clock and the
//     refresh interval.
//   - The definitions' commit hook (Observe) and a 10 s refresh loop
//     (Start, Stop) keep the index current.
//
// # Outputs
//
//   - Before-action duration by action and final decision. One observation
//     covers all candidate workers, including queueing.
//   - Wants: whether any enabled, unblocked worker of the action could
//     match, answered from memory.
//   - Before: artapi.GateDecision, proceed, refuse with the first STOP's
//     message and worker, or warn with the WARN messages joined by "; ",
//     and the first modifiedRepoPath.
//   - ModifiedRepoPath: a worker's modifiedRepoPath as "repo/path".
//
// # Invariants
//
//   - Wants reads no store and starts no helper; the index is rebuilt
//     after each definition commit here and every RefreshInterval for
//     other instances' [I].
//   - Workers run in key order; the first STOP ends the run, so no later
//     worker runs [I].
//   - A failed, blocked or chain-skipped worker never refuses: the
//     operation proceeds, and a failure or block is logged at WARN with the
//     worker and the trace id [I]. The engine records the failure.
//   - The filter is checked before a worker runs, against the class of
//     the repository that holds the item; no runtime is touched for a
//     worker that does not match.
//   - An enabled worker stored without the repository filter its action
//     requires is not indexed, and is logged once at WARN [I]; a save
//     refuses such a worker, so only one stored before the requirement
//     can be.
//
// # References
//
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Research 17, Worker action table: docs/research/17-undocumented-shapes.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2256 (HOOK-01).
//
// # Status
//
// P18 OBS-06 measures the time an artifact operation waits in Before.
//
// Implemented in HOOK-01: Wants, Before and the index's refresh. The item
// routes, the native download routes, the Docker registry, VCS and P2 gate
// BEFORE_DOWNLOAD and BEFORE_DOWNLOAD_REQUEST through it; the other
// before-actions arrive with HOOK-03 to HOOK-12. HOOK-12 (#2267) runs the
// replication actions for single push replication
// (federation/core/replication), selected by the source repository, and
// Before lists the workers that warned (GateDecision.Warned) for a caller
// with no client to send a warning header to. HOOK-08 (#2263) added
// token.go: Tokens, the access/api.TokenGate over the same index, which
// runs BEFORE_CREATE_TOKEN and BEFORE_REVOKE_TOKEN and stages
// BEFORE_TOKEN_EXPIRY runs as workers.run-after items. HOOK-06 (#2261)
// selects a BEFORE_REPO_* worker by the changed repository alone, without
// its path patterns. HOOK-07 (#2262) runs every enabled
// BEFORE_BUILD_INFO_SAVE worker for every publish, its filter ignored.
// HOOK-09 (#2264) added Has, which the after-download hook
// (core/afteraction) asks before a download's repository is known.
// HOOK-10 (#2265) added remote.go: Remote, the artifacts/api.RemoteHooks
// over the same index, which runs BEFORE_REMOTE_INFO and
// BEFORE_REMOTE_DOWNLOAD through Before and stages AFTER_REMOTE_DOWNLOAD
// through the after-download hook; Before combines the workers' request
// headers, the first in key order winning (RequestHeaders). HOOK-11
// (#2266) added its four ALT_ actions, with 7.x's payloads; Before names
// the worker whose modifiedRepoPath wins (GateDecision.ModifiedBy), so the
// remote policy can log it when it ignores the path. #2301 leaves out of
// the index an enabled worker without its action's mandatory repository
// filter, such as a BEFORE_REPO_CREATE worker saved before 7.x's
// requirement was enforced.
//
// # Testing
//
//   - gate_test.go: the key-order combination, the filter before any run,
//     the index refresh on a commit and on the interval, modifiedRepoPath
//     parsing, and a worker already on the call chain skipped through the
//     real engine; BenchmarkUnitWantsWithoutWorkers keeps Wants cheap.
//   - replication_test.go: each replication action's point (P37 for
//     statistics), its bare statuses, its filter by the source repository,
//     its refusal and the warners' keys.
//   - test/server/federation TestAccSinglePushWorkers* runs the gate with
//     a fake engine under push replication on SQLite and PostgreSQL.
//   - token_test.go: Wants, the status families' combination, warnings
//     and failures, project selection, and the expiry items' shape and
//     size; BenchmarkUnitTokenWantsWithoutWorkers.
//   - repository_test.go: a repository action's filter by key and class,
//     its path patterns ignored, and an unfiltered BEFORE_REPO_CREATE
//     worker left out of the index with one log line.
//   - build_test.go: a build-info worker's filter ignored.
//   - remote_test.go: the remote hooks' actions, payload, headers and
//     refusal, and the request headers' forms; remote_alt_test.go: the
//     ALT_ actions' payloads, modifiedRepoPath and its worker, and the
//     deprecated ALT_RESPONSE.
//   - internal/app TestAccWorkersRemoteDownloadOverStores runs the three
//     remote actions through the server on SQLite and PostgreSQL.
//   - internal/app TestAccWorkersBuildInfoOverStores runs the two
//     build-info actions through the server on SQLite and PostgreSQL.
//   - internal/app TestAccWorkersRepositoryOverStores runs the six
//     repository actions through the server on SQLite and PostgreSQL.
//   - internal/app TestAccWorkersTokenGateOverStores runs the three token
//     actions through the server on SQLite and PostgreSQL.
//   - internal/app TestAccWorkersBeforeDownloadOverStores runs a
//     TypeScript worker through the server on SQLite and PostgreSQL.
package gate
