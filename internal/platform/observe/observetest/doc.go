// Package observetest parses the telemetry seam's Prometheus exposition for assertions.
//
// # Role
//
// Test support for platform and module metrics.
//
// # Inputs
//
// The complete text of a scrape and a testing.TB.
//
// # Outputs
//
// Parsed families, types, labels and sample values.
//
// # References
//
// Decision 0016, docs/research/decisions/0016-observability-and-health.md.
//
// # Status
//
// Implemented in P18. OBS-06 adds isolated collections and exact sample assertions.
package observetest
