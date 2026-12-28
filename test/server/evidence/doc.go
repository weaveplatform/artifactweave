// Package evidence qualifies the Evidence service's routes through the
// assembled application router.
//
// # Role
//
// Server-assembly tests owned by shared CI in test_ownership.json.
//
// # Inputs
//
// The production router from test/server/support/harness over isolated
// in-memory, SQLite memory/file and PostgreSQL metadata stores, with the
// seeded administrator, one user without permissions, and anonymous access
// switched on and off.
//
// # Outputs
//
// Assertions for the two served reads (the service version and the
// configuration at both of its spellings), the error document every
// refusal below /evidence/ carries, and the request bodies the 501 stubs
// leave unread.
//
// # References
//
//   - api/src/evidence/paths-evidence.yaml.
//   - docs/research/46-evidence.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2761.
//
// # Status
//
// P23 FND-01: the version and configuration reads are served; the nine
// documented operations answer 501 until their own tickets.
//
// # Testing
//
// TestAccEvidenceConfig, TestAccEvidenceErrorShape and
// TestAccEvidenceStubsIgnoreRequestBody each run over the in-memory store
// and, through sqltest.RunModule with owned scratch schemas, SQLite and
// PostgreSQL.
package evidence
