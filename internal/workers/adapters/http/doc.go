// Package workershttp serves the Workers endpoints, v1 and v2: now the
// probes, the action catalogue, the scaffold tsconfig and the options
// document; later worker definitions, test, execute and rerun.
//
// # Role
//
// workers module, adapter layer (HTTP). The package is named workershttp so
// that it does not shadow net/http.
//
// # Inputs
//
// Requests through the generated strict server in platform/gen/worker, with
// the caller's principal and Decider in the context, and from the module the
// readiness check and the workers.* limits.
//
// # Outputs
//
// WorkersAPI, the module's part of that API, composed into the app router as
// a partial strict server (decision 0044, composition and HTTP); its zero
// value answers 501. ProbeRequest, the two probes, which the router's
// authentication skips.
//
// # Invariants
//
//   - The probes read no credentials, so a load balancer needs none and a
//     store that is down cannot fail authentication first. Readiness
//     answers 503 without detail while the module cannot serve.
//   - GET /worker/api/v1/actions is a platform administrator's. v2/actions,
//     scaffold/tsconfig and options also admit the administrator of the
//     project projectKey names, and v2/actions then lists only the actions
//     with supportProjects. Anonymous gets 401 and everyone else 403.
//   - The tsconfig's target, module and lib are model.ScriptTarget, the
//     transpiler's target; options' edition.maxCodeChars is
//     workers.source_limit.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Workers
//     (P17), a roadmap domain end to end", lines 687 and 696, and "Generated
//     code and API specifications", line 815.
//   - Spec: api/src/worker/paths-workers.yaml.
//   - Plan: docs/implementation/plan.md#p17-workers.
//   - Context map: the workers row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md,
//     "Catalogue and tooling endpoints".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Composition and HTTP".
//
// # Status
//
// P17: the six operations of API-02 (#2247). The worker definitions are
// API-03's; test, execute and rerun are EXE-01's.
//
// # Testing
//
// workers_test.go: the zero value's 501s, the probes, and each operation's
// answer to a platform administrator, a project administrator, the
// administrator of another project, a user and anonymous.
package workershttp
