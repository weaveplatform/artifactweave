// Package lifecycle is the generated strict chi server for the Release
// Lifecycle Management REST API: release bundle v2 versions, their
// promotion, distribution, export and import, served under /lifecycle.
//
// # Role
//
// platform layer, in platform/gen, where make generate writes the strict
// server of every specification. oapi-codegen v2.9.0 writes server.gen.go,
// the server with its models and embedded document, from
// api/lifecycle.openapi.yaml with api/oapi-server-lifecycle.yaml;
// tools/stubgen writes unimplemented.gen.go from its strict interface. This
// doc.go is the one hand-written file, and make generate leaves it alone.
// The releases module's HTTP adapter implements the interface operation by
// operation (decision 0044). Of this repository's packages it imports only
// platform/httpkit/apierror.
//
// # Inputs
//
//   - api/lifecycle.openapi.yaml, which make bundle builds from the fragments
//     in api/src/lifecycle. Two operations are tagged handwritten and left
//     out of the generated mux (decision 0002): getPromotionsByArtifact,
//     whose path parameter spans segments, and importAirGapReleaseBundle,
//     whose multipart archive must not sit under the management body limit.
//   - At run time: an implementation of StrictServerInterface and the
//     StrictHTTPServerOptions error handlers, for
//     NewStrictHandlerWithOptions; the ChiServerOptions (BaseURL,
//     BaseRouter, ErrorHandlerFunc), for HandlerWithOptions.
//
// # Outputs
//
//   - StrictServerInterface, one method per generated operation with its
//     request and response objects. NewStrictHandler and
//     NewStrictHandlerWithOptions adapt an implementation to the generated
//     chi ServerInterface, and Handler, HandlerFromMux,
//     HandlerFromMuxWithBaseURL and HandlerWithOptions mount that on a chi
//     router.
//   - The models of the request and response bodies, those of the
//     hand-written operations included, with Valid on each enum, and the
//     embedded document (GetSpec, GetSpecJSON and PathToRawSpec).
//   - UnimplementedStrict: every method returns apierror.ErrNotImplemented,
//     which the server renders as a 501 in the Artifactory envelope, the
//     one Lifecycle uses. A type that embeds it satisfies
//     StrictServerInterface, and each operation the type implements shadows
//     its stub.
//
// # Invariants
//
//   - The *.gen.go files are never edited by hand: make generate rewrites
//     both, and make verify-generate fails while either differs from what
//     the document gives (decision 0002). A change goes into
//     api/src/lifecycle or api/oapi-server-lifecycle.yaml.
//   - Servers embed UnimplementedStrict, not oapi-codegen's Unimplemented,
//     which serves the non-strict ServerInterface with a bare 501 and no
//     error envelope.
//
// # References
//
//   - Decision 0002:
//     docs/research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md
//     ("Composition and HTTP").
//   - Decision 0046:
//     docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//   - Research 47: docs/research/47-release-lifecycle.md.
//   - Plan: docs/implementation/plan.md#p24-lifecycle-and-release-bundles-v2,
//     task 1.
//   - https://github.com/weaveplatform/artifactweave/issues/2833
//
// # Status
//
// Implemented P24 (FND-01), which specified the Lifecycle API and generated
// this server. Every operation answers 501 until the P24 ticket that owns
// it serves it; issue 2833 names the owner of each.
//
// # Testing
//
// The package has no tests of its own, and .testcoverage.yml leaves it out
// of the coverage gate as generated code. The server's tests cover it:
//
//   - TestAccHandwrittenRoutesNotGenerated: the generated mux holds every
//     operation of the document that is not hand-written, and none that is.
//   - TestAccUnimplementedOperationsAnswer501: every unimplemented
//     operation answers 501 with the body the envelope table gives under
//     /lifecycle.
//   - TestAccAPIReliabilityLedger: the API reliability ledger, which names
//     this package's unimplemented.gen.go as the handler of every stubbed
//     generated operation, is current; make api-ledger rewrites it.
package lifecycle
