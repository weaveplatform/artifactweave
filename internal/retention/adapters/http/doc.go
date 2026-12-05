// Package retentionhttp serves Artifactory cleanup and cold-storage APIs.
//
// # Role
//
// retention module, HTTP adapter. The router composes the partial strict
// servers with the generated Artifactory server and remaining stubs.
//
// # Inputs
//
// Generated requests and retention services. The adapters translate wire
// policy fields, search criteria and execution filters to the retention model.
//
// # Outputs
//
// Policy configuration, execution status and reports, archive previews and
// lifecycle acknowledgments. Private revisions and audit fields stay out of
// the wire representation. The service checks current authorization.
//
// # References
//
//   - api/src/artifactory/paths-cleanup.yaml.
//   - api/src/artifactory/paths-archive.yaml.
//   - docs/implementation/plan.md#p11-projects-webhooks-retention-replication.
//   - docs/implementation/plan.md#p16-cold-storage-archive-and-retention.
//   - docs/research/decisions/0010-retention-trash-and-gc.md.
//   - docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// Serves package cleanup administration, execution and reports, archive policy
// administration, legacy archive preview and execution, smart archive
// execution controls and reports, and legacy restore.
package retentionhttp
