// Package observe owns the OpenTelemetry metric provider and its text exposition.
//
// # Role
//
// Platform layer shared by the work queue and instrumented modules.
//
// # Inputs
//
// Runtime enablement, sampler interval and the instruments registered on Meters.
//
// # Outputs
//
// WriteText emits a cumulative Prometheus 0.0.4 snapshot for the selected families.
// Disabled telemetry uses a no-op provider.
// RegisterDatabase and RegisterRuntime define the database pool and the Go runtime and process collectors on a caller's meter.
//
// # References
//
// Decision 0016, docs/research/decisions/0016-observability-and-health.md.
// The wire contract is in docs/research/41-open-metrics-7x.md, rows M1 to M3.
//
// # Status
//
// P18 bounds remote and blob labels by repository keys and fixed sets.
//
// Implemented in P18 (SEC-06). The outbound TLS refusal and CRL expiry series use bounded family, reason and index labels.
//
// Implemented in P18. The label allow-list includes repository dimensions
// and garbage collection pass outcomes from OBS-04.
// OBS-06 bounds scheduler and worker labels.
// The Prometheus exporter labels SDK overflow aggregates (OBS-09).
// The database and runtime collectors moved here from internal/app (DRIFT-02).
package observe
