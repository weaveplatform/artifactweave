// Package core will hold the evidence module's logic: who may act on
// evidence, reading it, and, in later tickets, attestation, verification,
// trusted signers and the evidence policy.
//
// # Role
//
// evidence module, core layer. The package itself holds no code: the logic
// is in its subpackages.
//
// # Inputs
//
// None of its own. Its subpackages take the caller's context and
// permissions, the module's store and the artifacts module's repository
// lookup. Planned: signed documents to attach and verify, and the artifacts
// events, such as artifact.copied and artifact.deleted, that the evidence
// policy acts on (target layout, "Adding a new business domain: Evidence
// (P23)").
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
//
// Planned (target layout, "Adding a new business domain: Evidence (P23)"):
// trusted signers, and the retention, deletion, copy and promotion rules.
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
// Placeholder: implemented by P23. Its subpackages hold what is done.
package core
