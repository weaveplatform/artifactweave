// Package workershttp serves the Workers endpoints, v1 and v2: now the
// probes, the action catalogue, the scaffold tsconfig, the options document,
// the worker definitions, and the run operations: execute, rerun, the
// three test forms and the execution history.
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
// readiness check, the workers.* limits, the definitions service and the
// runs service (core/runs).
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
//   - The seven worker operations answer what the pinned clients read: v1
//     create 201 and update 200, v2 create 201 and update 204, all without
//     a body; delete 204; a missing worker 404 in the Access envelope, with
//     no key field; a refused definition, and a duplicate key, 400. A read
//     returns secret keys without values, filterCriteria as saved ({} when
//     none was), and no version. Without definitions they answer 501.
//   - The run operations answer what the pinned jf reads: execute and
//     rerun 200 with {data, executionStatus}, data being the script's value
//     unchanged and absent when it returned nothing; a test 200 with the
//     result keyed by the action in lower camel case, a script error inside
//     it as STATUS_FAIL with errorCode and errorMessage, and the redacted
//     logs with debug=true; the history a bare array, [] while it is off. A
//     refused or failed run is 400, a missing worker or entry 404, both in
//     the Access envelope. Without the runs service they answer 501.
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
//     "Catalogue and tooling endpoints" and "Execution record".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Composition and HTTP".
//
// # Status
//
// P17: the six operations of API-02 (#2247) and the seven worker operations
// of API-03 (#2249); execute, rerun, the tests and the history are EXE-02's
// (#2254).
//
// SEC-14 exercises the creator’s saved-key test admission through both API versions.
// RUN-03 (#2364) answers readiness 503 before asking the module during
// shutdown and leaves liveness available.
//
// # Testing
//
// workers_test.go: the zero value's 501s, the probes, and each operation's
// answer to a platform administrator, a project administrator, the
// administrator of another project, a user and anonymous.
// definitions_test.go: the seven operations' wire shapes and statuses, the
// v1 and v2 action forms, the projectKey query, and the error mapping.
// runs_test.go: the run operations' wire shapes, the 47 result keys, and
// the error mapping, over a runs service with a fake engine.
package workershttp
