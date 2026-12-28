// Package evidence is the generated Go client for the Evidence REST API: the
// service version and configuration, prepare, read by id and search, served
// under /evidence.
//
// # Role
//
// Generated client, outside the modules: a public package for programs that
// call artifactweave. make generate writes client.gen.go from
// api/evidence.openapi.yaml with api/oapi-client-evidence.yaml; this doc.go
// is hand-written and make generate leaves it alone.
//
// # Inputs
//
//   - api/evidence.openapi.yaml, which make bundle builds from
//     api/src/evidence.
//   - The server URL and the ClientOption values given to NewClient or
//     NewClientWithResponses, such as WithHTTPClient.
//
// # Outputs
//
//   - Client, with one method per operation; ClientWithResponses, which also
//     decodes the responses; and the request and response models. Operations
//     tagged handwritten, those whose path parameter spans segments, are
//     left out (decision 0002).
//
// # References
//
//   - Decision 0002:
//     docs/research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md.
//   - Research 46: docs/research/46-evidence.md.
//   - docs/implementation/api-description-conventions.md.
//   - Plan: docs/implementation/plan.md#p23-evidence-and-provenance.
//
// # Status
//
// Implemented P23. make generate rewrites client.gen.go whenever the document
// changes, and make verify-generate fails while it is stale.
package evidence
