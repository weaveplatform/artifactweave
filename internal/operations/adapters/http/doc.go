// Package operationshttp serves instance metrics through the Artifactory strict server.
//
// # Role
//
// operations module, adapter layer (HTTP). The package is named
// operationshttp so that it does not shadow net/http.
//
// # Inputs
//
// The request principal and decider, runtime telemetry and the operations logger.
//
// # Outputs
//
// Metrics text for authorized scrapes, or an Artifactory error envelope.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 361.
//   - Plan: docs/implementation/plan.md#p18-hardening-and-release,
//     #p38-operations-and-external-integrations.
//   - Context map: the operations row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0016:
//     docs/research/decisions/0016-observability-and-health.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Implemented in P18: metrics. Placeholder: support bundles and queue administration, implemented by P38.
package operationshttp
