// Package lifecycle is the generated Go client for the Release Lifecycle
// Management REST API: release bundle v2 versions, their promotion,
// distribution, export and the received reads, served under /lifecycle.
//
// # Role
//
// Generated client, outside the modules: a public package for programs that
// call artifactweave. make generate writes client.gen.go from
// api/lifecycle.openapi.yaml with api/oapi-client-lifecycle.yaml; this doc.go
// is hand-written and make generate leaves it alone.
//
// # Inputs
//
//   - api/lifecycle.openapi.yaml, which make bundle builds from
//     api/src/lifecycle.
//   - The server URL and the ClientOption values given to NewClient or
//     NewClientWithResponses, such as WithHTTPClient.
//
// # Outputs
//
//   - Client, with one method per operation; ClientWithResponses, which also
//     decodes the responses; and the request and response models. Operations
//     tagged handwritten, the promotions by a repository path and the
//     multipart import, are left out (decision 0002).
//
// # References
//
//   - Decision 0002:
//     docs/research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md.
//   - Research 47: docs/research/47-release-lifecycle.md.
//   - docs/implementation/api-description-conventions.md.
//   - Plan: docs/implementation/plan.md#p24-lifecycle-and-release-bundles-v2.
//
// # Status
//
// Implemented P24. make generate rewrites client.gen.go whenever the document
// changes, and make verify-generate fails while it is stale. The server
// answers 501 to each operation until its P24 ticket serves it.
package lifecycle
