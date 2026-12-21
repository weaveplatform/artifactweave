// Package api holds the authored OpenAPI 3.1.0 documents (decision record 0002) and
// the parity test that checks them against the gitignored cache of JFrog's
// published definitions.
//
// # Role
//
// Public API specification, outside the modules: the documents are the
// source of the generated strict servers in internal/platform/gen and of the
// public clients in pkg/client, and the package keeps its path through the
// modular-monolith migration.
//
// # Inputs
//
//   - The fragments under src/<service>/, which make bundle merges into
//     <service>.openapi.yaml. They are inputs and are not embedded.
//   - The oapi-codegen configurations oapi-server-<service>.yaml and
//     oapi-client-<service>.yaml, which make generate reads.
//   - For the parity test: JFrog's published definitions in the gitignored
//     .specoracle cache (make oracle-fetch), and parity-baseline.json, the
//     gaps the gate accepts.
//
// # Outputs
//
//   - Specs and SpecFiles: the bundled documents, embedded so the server can
//     register a 501 route for every hand-written operation that has no
//     handler yet. The generated strict servers get that from stubgen;
//     hand-written routes need the spec itself.
//   - The documents that make generate turns into internal/platform/gen and
//     pkg/client; make verify-generate fails while those are out of date.
//   - oracle-sources.json: the oracle's source catalogue, the families it
//     fetches or leaves out and the path prefixes their operations use.
//     tools/specoracle's TestUnitSourceCatalogue checks it.
//   - nonrest-contracts.json: the contracts JFrog documents that are not
//     OpenAPI operations, by name: OneModel GraphQL services, fields and
//     types, JFrog MCP Server toolsets and tools, and user-plugin execution
//     points and bound variables, each with its source, evidence mark and
//     owning phase (research 42).
//
// # References
//
//   - Decision 0002: docs/research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md.
//   - Decision 0001: docs/research/decisions/0001-mirror-the-jfrog-api-surface.md.
//   - docs/implementation/api-description-conventions.md.
//   - Research 01: docs/research/01-jfrog-api-landscape.md (the oracle).
//   - Plan: docs/implementation/plan.md#p0-foundations,
//     #p1-data-model-and-api-schemas and
//     #p1b-enterprise-products-specs-and-model.
//
// # Status
//
// Implemented P0 (the bundle pipeline and the embedding), P1 and P1b (the
// in-scope surface of the seven JFrog-facing services); every later phase to
// P9c added its operations. P13 added the eighth, peer.openapi.yaml, the
// peer API of decision 0021, which has no JFrog counterpart and which
// TestAccSpecParity does not compare. P20 added oracle-sources.json, the
// parity test's check that it covers every family the docs site lists, and
// nonrest-contracts.json, and moved every document from OpenAPI 3.0.3 to
// 3.1.0 (#2543), which TestUnitSpecsDeclareOpenAPI31 holds.
//
// # Testing
//
//   - TestAccSpecParity: the documents keep parity with JFrog's published
//     operations beyond what parity-baseline.json accepts. It skips without
//     the oracle cache; the parity job in CI fetches it. It also calls
//     specoracle.CheckListed, and fails while docs.jfrog.com lists an API
//     family oracle-sources.json has no row for, or while the site index
//     could not be read.
//   - TestUnitNonRESTContracts: nonrest-contracts.json is well formed: ids
//     follow from kind, group and name, every tool has its toolset and
//     every field its service, each kind and each plugin closure has an
//     entry, and no value is long enough to be pasted prose.
package api
