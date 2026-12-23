// Package api is the workers module's published interface: the workers.*
// limits and the worker chain a request carries now, and later worker
// administration and execution, and the module's events.
//
// # Role
//
// workers module, api layer. It may import only kernel, platform/outbox and
// its own api subpackages (decision 0044, dependency rules).
//
// # Inputs
//
// None. app's config builds Limits from the workers.* settings; planned
// callers of the contracts are gateway/console and the operations module
// (target layout, "Workers (P17), a roadmap domain end to end").
//
// # Outputs
//
//   - API with Workers, whose Dispatch queues the matching after-action
//     workers for producers that are not events (HOOK-02, #2257).
//   - Limits, DefaultLimits and the Default* constants: the workers.*
//     settings and JFrog's documented defaults (decision 0026), max call
//     depth 5 among them.
//   - Chain, WithChain and ChainFrom: the keys of the workers whose
//     executions led to a request, which a worker's platformHttp request
//     carries in its context (RT-04), so the engine (EXE-01) and the gates
//     (HOOK-01) can skip a worker already on it.
//
// Planned (target layout, "Workers (P17), a roadmap domain end to end"):
// workers.go with Workers (List, Get, Put, Delete, Execute, Test), and
// events.go with ExecutionFailed and WorkerChanged.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Workers
//     (P17), a roadmap domain end to end".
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
// P17: Limits and its defaults (API-02, #2247); Chain, WithChain and
// ChainFrom (RT-04, #2251); Workers.Dispatch (HOOK-02, #2257). The other
// contracts arrive with the P17 tickets that need them.
package api
