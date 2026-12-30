// Package core holds the evidence module's logic: who may act on evidence,
// reading, creating, revoking and preparing it, parsing and verifying a
// signed document against the administrator's trust, and keeping the index
// equal to the evidence files.
//
// # Role
//
// evidence module, core layer. The package itself holds no code: the logic
// is in its subpackages.
//
// # Inputs
//
// None of its own. Its subpackages take the caller's context and
// permissions, the module's store, the artifacts module's repositories,
// evidence files, lead files and build subjects, the signed documents a
// client uploads or a federated member sends, the administrator's trusted
// keys, trust roots and signer rules, and the artifacts module's
// EvidenceFileChanged event.
//
// # Outputs
//
// None of its own. Implemented in subpackages:
//
//   - core/port: the store ports (FND-02, #2762).
//   - core/authority: who may create, read or revoke evidence, from the
//     subject's permissions (FND-02, #2762).
//   - core/reader: the published Reader, which shows a caller only what it
//     may read (FND-02, #2762).
//   - core/attest: parsing DSSE envelopes and in-toto statements, and
//     checking a signature against a public key (SIG-01, #2764); parsing
//     Sigstore bundles and verifying them against trust roots (SIG-03,
//     #2766).
//   - core/verify: the verdict of an envelope or a bundle, from trusted
//     keys, trust roots and signer rules (EVD-01, #2767; SIG-04, #2768).
//   - core/service: the create, the reads, the search, the revocation and
//     the statement preparation, by subject and by entity (#2767, #2771 to
//     #2774).
//   - core/register: what the server names an evidence by, its slug,
//     category, id and paths, and the entity rule (#2767, #2780, #2774).
//   - core/resolve: the file a package version, a build run or a reserved
//     entity type stands for (#2774).
//   - core/facts: the properties of an evidence file from which its record
//     is rebuilt (#2767, #2784).
//   - core/lifecycle: the index kept equal to the evidence files, and the
//     judgement of a document a federated member sent (#2780, #2784).
//
// The retention, deletion, copy and move of evidence files are the
// artifacts module's, which carries them with their subject; this module
// follows from the event.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Adding a new business domain: Evidence (P23)".
//   - Plan: docs/implementation/plan.md#p23-evidence-and-provenance.
//   - Context map: the evidence row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Placeholder: implemented by P23. Every subpackage is implemented, and its
// doc.go holds its own status; this directory holds no code of its own, so
// the layout rule keeps the first sentence (internal/layout/docs_test.go).
package core
