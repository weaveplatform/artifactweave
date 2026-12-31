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
// moved every document from OpenAPI 3.0.3 to
// 3.1.0 (#2543), which TestUnitSpecsDeclareOpenAPI31 holds. P23 added
// evidence.openapi.yaml (#2761), the Evidence service's nine documented
// operations and the two reads JFrog's reference omits, and
// onemodel.openapi.yaml (#2778), the GraphQL operation. P24 added
// lifecycle.openapi.yaml (#2833), the Lifecycle service's 42 documented
// operations and the two the capture shows beside them, and the eight stage
// and lifecycle operations in access.openapi.yaml.
//
// # Testing
//
//   - TestAccSpecParity: the documents keep parity with JFrog's published
//     operations beyond what parity-baseline.json accepts. It skips without
//     the oracle cache; the parity job in CI fetches it. It also calls
//     specoracle.CheckListed, and fails while docs.jfrog.com lists an API
//     family oracle-sources.json has no row for, or while the site index
//     could not be read. Sources.CheckWithdrawn fails it while JFrog documents
//     an operation that file calls withdrawn.
package api
