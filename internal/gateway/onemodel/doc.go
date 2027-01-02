// Package onemodel is the OneModel GraphQL gateway: one operation over
// HTTP, which answers the evidence and the release bundle queries.
//
// # Role
//
// gateway layer: a driving adapter that owns no data and holds no rule. Its
// resolvers call module api packages only (decision 0044, dependency
// rules), so it mounts through app on the generated router without
// importing the generated package.
//
// # Inputs
//
//   - POST /onemodel/api/v1/graphql requests, with the caller's principal
//     and permission decider in the context.
//   - evidence/api's Reader, which filters what each caller is shown, and
//     ByAlias of access/api's TrustedKeys.
//   - releases/api's VersionReader, which answers a version, its files and
//     its builds to a caller with Read on it.
//   - schema.graphql, embedded: research 46's evidence types and research
//     47's release bundle types.
//
// # Outputs
//
//   - New and Gateway, whose QuerySupergraph is the generated
//     ServerInterface's one method. PublicKeys, the part of the trusted
//     keys it reads.
//   - A GraphQL response with 200 for every query, refused ones included;
//     400, 401, 413 and 501 in the /onemodel envelope for a request that is
//     not executed.
//
// # Invariants
//
//   - No filter is written here: a record the Reader does not return is
//     missing, so an unreadable and an absent one are the same answer.
//   - The anonymous user is refused with 401 even while anonymous access is
//     on [I].
//   - A resolver's error is either a refusal, whose text and code the
//     client reads, or a fault: the client reads "internal error" and the
//     access log its cause. A panic is a fault.
//   - An unknown field's message is exactly 7.x's, without the library's
//     suggestion: jf looks for "Cannot query field".
//   - A predicate, a public key and a total are read only when the query
//     selects them, predicates and keys once for a page.
//   - The body, the length of the query, its depth and its selections are
//     bounded by constants, and the standard introspection query fits.
//   - So are the reads one request makes (budget.go), which its selections
//     alone do not bound. The evidence of a page of a version's files is read
//     together, and costs one read for every 100 records it has and for
//     every 100 a request is answered of it.
//   - A release bundle version the caller may not read is the same answer
//     whether or not it exists.
//   - The schema is shared by every request, so no resolver keeps state of
//     one outside the objects it returns.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "GraphQL" and
//     "Artifactweave choices"; research 47:
//     docs/research/47-release-lifecycle.md, the same sections.
//   - Spec: api/src/onemodel/paths-graphql.yaml.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Adding a new business domain: Evidence (P23)".
//   - Plan: docs/implementation/plan.md#p23-evidence-and-provenance; the
//     other subgraphs are #p24-lifecycle-and-release-bundles-v2,
//     #p25-apptrust-and-policy-governance and
//     #p26-security-scanning-and-intelligence (research 42, section 5).
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2778
//   - https://github.com/weaveplatform/artifactweave/issues/2859
//
// # Status
//
// Implemented P23 (GQL-01, #2778) for the evidence queries and P24 (GQL-01,
// #2859) for release bundle versions. P25 adds applications, and P26 the
// other services, the schema and system routes and federation.
//
// # Testing
//
// The unit tests run the gateway over a fake Reader and VersionReader: the
// schema against research 46 and 47, the errors, the scopes, the limits and
// the reads a query costs. test/server/evidence and test/server/releases
// send jf's own queries through the assembled router on every store.
package onemodel
