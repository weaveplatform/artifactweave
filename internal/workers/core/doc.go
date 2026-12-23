// Package core will hold the workers module's logic: the action catalogue,
// bindings, gates, event subscriptions, executions, history and limits.
//
// # Role
//
// workers module, core layer. It offers the artifacts and access hooks by
// implementing the Gate interfaces of their api packages, so neither module
// imports workers (target layout, "Workers (P17), a roadmap domain end to
// end").
//
// # Inputs
//
// Gate calls from artifacts before downloads: core/gate (HOOK-01, #2256).
// Token gate calls from access before token creation and revocation, and the
// token expiry sweep's batches: core/gate (HOOK-08, #2263). Artifacts events
// for the AFTER_* actions: artifact.deployed and artifact.cached so far
// (core/afteraction, HOOK-02, #2257). Download outcomes from artifacts for
// AFTER_DOWNLOAD and AFTER_DOWNLOAD_ERROR: core/afteraction's Downloads,
// artifacts/api.AfterHook (HOOK-09, #2264). Remote retrieval calls from
// artifacts around upstream requests: core/gate's Remote,
// artifacts/api.RemoteHooks (HOOK-10, #2265). Planned: gate calls before
// uploads, and the other events (target layout, "Workers (P17), a roadmap
// domain end to end").
//
// # Outputs
//
// None yet. Planned (target layout, "Workers (P17), a roadmap domain end to
// end"):
//
//   - The action catalogue, such as BEFORE_DOWNLOAD, AFTER_CREATE and
//     BEFORE_CREATE_TOKEN: implemented as core/catalogue (API-02, #2247).
//   - Saving, reading, listing and deleting worker definitions:
//     implemented as core/definitions (API-03, #2249).
//   - The server side of a worker's context object (platformToken,
//     platformHttp, axios, secrets): implemented as core/runctx (RT-04,
//     #2251).
//   - binding.go: which workers run for which repositories and filters.
//   - BEFORE_DOWNLOAD and BEFORE_DOWNLOAD_REQUEST run synchronously:
//     implemented as core/gate, artifacts/api.Gate (HOOK-01, #2256). Planned:
//     the other BEFORE_* gates. BEFORE_CREATE_TOKEN, BEFORE_REVOKE_TOKEN
//     and BEFORE_TOKEN_EXPIRY: core/gate, access/api.TokenGate (HOOK-08,
//     #2263).
//   - AFTER_* workers from committed events and from Dispatch:
//     implemented as core/afteraction (HOOK-02, #2257); AFTER_DOWNLOAD and
//     AFTER_DOWNLOAD_ERROR through Downloads, after_download.go (HOOK-09,
//     #2264).
//   - One execution with its payload, limits and result mapping, the
//     execution record and its retention: implemented as core/execute and
//     core/history (EXE-01, #2253). Execute, rerun, the test runs and the
//     history list, with who may run what, are core/runs (EXE-02, #2254). The default limits of decision 0026 are workers/api.Limits.
//   - SCHEDULED_EVENT workers on their cron, through the platform
//     scheduler: implemented as core/schedule (EXE-03, #2255).
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Workers
//     (P17), a roadmap domain end to end", and "A BEFORE_DOWNLOAD worker
//     blocks a download (P17)".
//   - Plan: docs/implementation/plan.md#p17-workers.
//   - Context map: the workers row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Placeholder: implemented by P17. Its subpackages hold what is done.
package core
