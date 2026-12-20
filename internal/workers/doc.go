// Package workers is the workers module: the sandbox runtime, the worker
// catalogue, executions and hook bindings.
//
// # Role
//
// workers module, module root. Only app imports a module root; other modules
// reach workers through workers/api (decision 0044, dependency rules).
//
// # Inputs
//
// Deps, which app passes to New: the module's Store (the worker definitions,
// properties, state, secrets and executions), the Compiler every save runs
// (sandbox.NewTranspiler with workers.source_limit), the access module's
// Authorizer, Projects, Tokens and Identity, the workers.* limits
// (config.WorkerLimits; the defaults when zero; their HTTPAllowList is the
// axios allow-list), the Sandbox that runs programs (app passes the
// adapters/sandbox worker-host pool built from the limits), base_url and a
// logger. New refuses a nil store or compiler, a base URL or allow-list
// entry it cannot use, and does no I/O. Deps.Work and Deps.Repositories
// (artifacts/api) serve the after-actions; Subscribe takes the event bus
// before it freezes. SetPlatformHandler takes the router once app has
// built it. Planned: the artifacts/api Items (target layout, line 672).
//
// # Outputs
//
//   - API: the module's workersapi.API, whose Workers.Dispatch queues
//     after-actions for producers that are not events.
//   - Subscribe and RegisterWork: the workers.after-actions event consumer
//     and the workers.run-after work handler (core/afteraction).
//   - HTTP: the partial strict server app composes into its router
//     (workershttp.WorkersAPI): the probes, the action catalogue, the
//     scaffold tsconfig, the options document and the seven worker
//     operations, which core/definitions serves.
//   - Ready: whether the module can serve (its store answers and its
//     sandbox is neither closing nor failing to start helpers), which the
//     readiness probe answers.
//   - Limits: the limits the module runs workers with.
//   - Contexts: the core/runctx runtime that builds each execution's
//     context services; Close stops its fire-and-forget requests.
//   - ScheduleHandlers and ReconcileSchedules: the platform scheduler's
//     handler of scheduled workers, and the start-up repair of their
//     schedules (core/schedule); Deps.Now is their clock.
//
// Planned: the module's gates, which app registers on artifacts and access
// (target layout, lines 713-714 and 801-802). The module's layers are its
// subpackages: api, core/catalogue, core/definitions, core/model, core/port,
// core/runctx, core/schedule, core/afteraction,
// adapters/http, adapters/sandbox and the store adapters.
//
// # References
//
//   - Context map, workers row, as
//     https://github.com/weaveplatform/artifactweave/issues/958 records it:
//     owns the sandbox runtime, the worker catalogue, executions and hook
//     bindings; phases P17.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Workers
//     (P17), a roadmap domain end to end", lines 668-715, and "A
//     BEFORE_DOWNLOAD worker blocks a download (P17)", lines 926-937.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders" and "Composition and HTTP".
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Plan: docs/implementation/plan.md#p17-workers.
//
// # Status
//
// P20 INV-09 (#2539): TestUnitEveryActionHasAProducer also keeps the
// capability inventory's worker-actions.json equal to action_producers.json.
// Each accepted name has one row, delivered with the matrix's producer test
// or absent with a gap that its receiving phase owns. Accepting a name the
// catalogue lists is not support: the three names with no producer are
// saved and never run.
//
// Implemented in P18 (SEC-06). The execution context receives the runtime’s outbound CRL set.
//
// P18 OBS-06 samples saved workers on the telemetry interval and exports
// execution, skip and before-action metrics on the Artifactory scrape.
//
// P17: the module is assembled and serves the probes, the action catalogue,
// the scaffold tsconfig and the options document (API-02, #2247); the
// transpiler is RT-01's (#2246); saving, reading, listing and deleting
// workers, compiled on save, is API-03's (#2249); the worker-host pool that
// Deps.Sandbox carries and Ready checks is RT-03's (#2250); the context
// object's services and the late-bound platform handler are RT-04's (#2251).
// EXE-01 (#2253) added the engine (Engine), the sandbox's activation from
// the enabled workers (Activate and the definitions observer) and the
// history prune on the work queue (RegisterWork). EXE-02 (#2254) serves
// execute, rerun, the test runs and the history through core/runs. EXE-03
// (#2255) runs SCHEDULED_EVENT workers on their cron (ScheduleHandlers,
// ReconcileSchedules). HOOK-02 (#2257) runs AFTER_CREATE workers from
// committed events (Subscribe, RegisterWork) and binds Workers.Dispatch.
// HOOK-09 (#2264) adds AfterHook, which internal/app registers with the
// artifacts module, and Close waits for its queue writes. HOOK-10 (#2265)
// adds RemoteHooks, which internal/app registers with the artifacts module.
// The other hooks arrive with the later P17 tickets.
package workers
