// Package evidencehttp serves the evidence endpoints: now the service
// version and the configuration.
//
// # Role
//
// evidence module, adapter layer (HTTP). The package is named evidencehttp so
// that it does not shadow net/http.
//
// # Inputs
//
// Requests through the generated strict server in platform/gen/evidence,
// with the caller's principal in the context.
//
// # Outputs
//
// EvidenceAPI, the module's part of that API, composed into the app router
// as a partial strict server (decision 0044, composition and HTTP).
// VersionRequest, the one request the router's authentication skips, and
// SlashCollections, the trailing-slash spelling the router maps to the
// configuration. ServiceVersion and FileSizeLimitMB, the two constants the
// reads answer.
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
//   - external_evidence_collection_supported stays false until creates are
//     served: setup-jfrog-cli uploads GitHub attestations when it is true.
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
//
// # Status
//
// P23 FND-01 (#2761): the version and the configuration. The nine
// documented operations answer 501 from the generated stubs and the
// router's hand-written stubs until their own P23 tickets.
//
// # Testing
//
// evidence_test.go: TestUnitEvidenceVersion, the answer, its form and the
// request the router skips authentication for; TestUnitEvidenceConfig, the
// refusals, the three members and the trailing-slash mapping.
// test/server/evidence drives both through the assembled router on every
// store.
package evidencehttp
