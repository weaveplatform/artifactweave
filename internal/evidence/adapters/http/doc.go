// Package evidencehttp serves the evidence endpoints: the service version,
// the configuration, the create for a file, the read by subject, the
// search and the read by id.
//
// # Role
//
// evidence module, adapter layer (HTTP). The package is named evidencehttp so
// that it does not shadow net/http.
//
// # Inputs
//
// Requests through the generated strict server in platform/gen/evidence,
// and, for the operations whose path parameter spans segments, requests
// routed by RegisterRoutes, with the caller's principal and permission
// decider in the context. The module's core/service, which decides them.
//
// # Outputs
//
// EvidenceAPI, the module's part of that API, composed into the app router
// as a partial strict server (decision 0044, composition and HTTP).
// VersionRequest, the one request the router's authentication skips, and
// SlashCollections, the trailing-slash spelling the router maps to the
// configuration. ServiceVersion and FileSizeLimitMB, the two constants the
// reads answer. RegisterRoutes, which mounts the create and the read by
// subject at the {param} and the wildcard form of their path.
// KeepsSearchQuery, the request whose raw query the router keeps for the
// search's next link.
//
// # Invariants
//
//   - The version is the Evidence service version captured from 7.x, never
//     artifactweave's own: jf compares it with the least version each
//     feature needs and would refuse the entity routes and revocation below
//     them (research 46, "Client flow").
//   - The version read takes no credentials and is not failed by bad ones.
//     The configuration needs an authenticated user, and refuses the
//     anonymous user with 401 even while anonymous access is on [I]
//     (research 46, "Artifactweave choices").
//   - evidence_file_size_limit_mb is FileSizeLimitMB, the constant the
//     create operations enforce, so the limit a client is told is the limit
//     it meets.
//   - external_evidence_collection_supported is true exactly where creates
//     are served, a module with evidence files: setup-jfrog-cli uploads
//     GitHub attestations when it is true.
//   - Without the service, a module built with no evidence files, the
//     create and the three reads of evidence answer 501 and read nothing.
//   - A search names its next page in a Link header (decision 0043), which
//     repeats the query as sent with offset alone changed, and sends it
//     only while a record the caller is shown follows. No answer carries a
//     total.
//   - include adds the predicate and the signatures to the records of the
//     search, the read by id and the read by subject, and without it
//     neither member is written. A predicate's numbers are written as the
//     client signed them. A value that is neither is refused with 400 [I].
//   - A list leaves the subject's name and version empty; the read by id
//     fills them (research 46, "Storage and generated evidence").
//   - A create's body is bounded by FileSizeLimitMB, not by the management
//     limit, and refused with 413 before it is read when its declared
//     length is larger.
//   - The escaped and the plain spelling of a subject path name the same
//     file: both are read from the decoded path.
//   - Of the server's verdict a record's view carries verified and the
//     signing key's alias, and nothing else.
//
// # References
//
//   - Spec: api/src/evidence/paths-evidence.yaml.
//   - Research 46: docs/research/46-evidence.md.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Adding a new business domain: Evidence (P23)".
//   - Plan: docs/implementation/plan.md#p23-evidence-and-provenance.
//   - Context map: the evidence row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Composition and HTTP".
//   - https://github.com/weaveplatform/artifactweave/issues/2761
//   - https://github.com/weaveplatform/artifactweave/issues/2772
//
// # Status
//
// P23 FND-01 (#2761): the version and the configuration. EVD-01 (#2767):
// the create for a file and the read by subject. EVD-04 (#2772): the
// search, the read by id and include. The other documented
// operations answer 501 from the generated stubs and the router's
// hand-written stubs until their own P23 tickets.
//
// # Testing
//
// evidence_test.go: TestUnitEvidenceVersion, the answer, its form and the
// request the router skips authentication for; TestUnitEvidenceConfig, the
// refusals, the three members and the trailing-slash mapping.
// subject_test.go: TestUnitSubjectRoutes, both spellings of the path and
// the view; TestUnitSubjectRouteRefusals, the path, the query and the body
// limit; TestUnitEvidenceView. search_test.go: TestUnitSearchRoute, the
// parameters, the Link header and include; TestUnitByIDRoute;
// TestUnitSearchWithoutAService; TestUnitKeepsSearchQuery.
// test/server/evidence drives all of them
// through the assembled router on every store.
package evidencehttp
