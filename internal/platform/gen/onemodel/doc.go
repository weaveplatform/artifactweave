// Package onemodel is the generated chi server for the OneModel API: the
// GraphQL query, served under /onemodel.
//
// # Role
//
// platform layer, in platform/gen, where make generate writes the server of
// every specification. oapi-codegen v2.9.0 writes server.gen.go, the server
// with its models and embedded document, from api/onemodel.openapi.yaml with
// api/oapi-server-onemodel.yaml; tools/stubgen writes unimplemented.gen.go
// from its strict interface. This doc.go is the one hand-written file, and
// make generate leaves it alone. Of this repository's packages it imports
// only platform/httpkit/apierror.
//
// # Inputs
//
//   - api/onemodel.openapi.yaml, which make bundle builds from the fragments
//     in api/src/onemodel.
//   - At run time: an implementation of ServerInterface and the
//     ChiServerOptions (BaseURL, BaseRouter, ErrorHandlerFunc), for
//     HandlerWithOptions.
//
// # Outputs
//
//   - ServerInterface, whose one method gateway/onemodel implements:
//     app mounts it here without the strict server, because a gateway may
//     import no generated package (decision 0044) and writes the GraphQL
//     response itself.
//   - StrictServerInterface and UnimplementedStrict, which tools/stubgen
//     needs of every service and nothing serves.
//   - The models of the request and response bodies.
//
// # Invariants
//
//   - The *.gen.go files are never edited by hand: make generate rewrites
//     both, and make verify-generate fails while either differs from what
//     the document gives (decision 0002). A change goes into
//     api/src/onemodel or api/oapi-server-onemodel.yaml.
//
// # References
//
//   - Decision 0002:
//     docs/research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md
//     ("Composition and HTTP").
//   - Research 46: docs/research/46-evidence.md, "GraphQL".
//   - Plan: docs/implementation/plan.md#p23-evidence-and-provenance, task 2.
//   - https://github.com/weaveplatform/artifactweave/issues/2778
//
// # Status
//
// Implemented P23 (GQL-01) with the GraphQL operation alone. P26 adds the
// schema, metrics and system operations.
//
// # Testing
//
// The package has no tests of its own, and .testcoverage.yml leaves it out
// of the coverage gate as generated code. The server's tests cover it:
//
//   - TestAccHandwrittenRoutesNotGenerated: the generated mux holds every
//     operation of the document.
//   - TestAccGeneratedClientsDriveEveryFlatOperation: the generated client
//     calls it on the assembled server.
package onemodel
