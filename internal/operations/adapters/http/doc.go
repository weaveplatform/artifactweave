// Package operationshttp serves instance metrics and the health probes: the metrics and readiness and liveness
// operations of the Artifactory strict server, and the ping, Access, router readiness, liveness and router health routes the
// router mounts beside it.
//
// # Role
//
// operations module, adapter layer (HTTP). The package is named
// operationshttp so that it does not shadow net/http.
//
// # Inputs
//
// The request principal and decider, runtime telemetry and the operations logger for metrics. For the probes, from the composition
// root, HealthDeps: the draining flag, the instance store and the binary store; the router, which builds the probes over
// its own, hands them to no other module.
//
// # Outputs
//
// Metrics text for authorized scrapes, or an Artifactory error envelope; and HealthAPI, built by NewHealth, with the probe
// handlers, Liveness, HealthRequest (the probes the request limits and the API restriction check let pass) and
// HealthPublicRoutes (the probe routes that answer without credentials).
//
// # Invariants
//
//   - The probe paths answer without credentials (HealthPublicRoutes) and
//     outside the request limits and API restrictions (HealthRequest), so
//     that orchestrators and clients reach them before they authenticate
//     and while the server is busy.
//   - A failed probe names the part that failed and never the store's own
//     error, which can carry a host, a user, a path or a bucket; the cause
//     goes to the access log. The liveness probes probe no store.
//   - Readiness and ping are withdrawn on a stop signal before any store is
//     read (RUN-03, #2364).
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan: docs/implementation/plan.md#p18-hardening-and-release,
//     #p38-operations-and-external-integrations.
//   - Context map: the operations row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0016:
//     docs/research/decisions/0016-observability-and-health.md, "Decision"
//     (the probes and their answers).
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Implemented in P18: metrics. Health probes served here since DRIFT-01, moved from configuration/adapters/http. Placeholder:
// support bundles and queue administration, implemented by P38.
package operationshttp
