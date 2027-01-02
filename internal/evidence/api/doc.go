// Package api is the evidence module's published interface: the evidence
// types every other package shares, and the contract for reading evidence.
//
// # Role
//
// evidence module, api layer. It may import only kernel, platform/outbox and
// its own api subpackages (decision 0044, dependency rules). Other modules
// and the OneModel gateway reach evidence through this package alone; the
// module's own core and adapters store and return its types, so there is one
// definition of a record.
//
// # Inputs
//
//   - For Reader: the caller's context, which must carry a permission
//     decider, an id, a list of ids or a Query, and a kernel.Page.
//
// # Outputs
//
//   - Subject, SubjectType, Attachment and Evidence: a stored record.
//   - Verdict, SignatureResult and Reason, and Verdict.Verified: the
//     server's decision about a document's signature.
//   - Query, Order and Reader: the read contract, which core/reader
//     implements. Match is a found record with the cursor that continues
//     after it; SubjectRef is a file BySubjects is asked about;
//     ErrSubjectNotFound refuses a release bundle version the caller may
//     not read; Document and Signature are what only the signed file
//     holds, the predicate and the signatures.
//   - API: what the module publishes, a Reader.
//
// # Invariants
//
//   - Verified is true only for a valid signature with no reason and
//     exactly one of a trusted key's fingerprint and a trusted signer rule.
//     The zero Verdict is not verified, and KeyAlias is never proof: it is
//     the name the document gave (P23 rulings 59 and 61).
//   - The reasons written are a closed list: no_key_id, unknown_key,
//     unsupported_key, signature_mismatch, no_trust_root,
//     certificate_untrusted and signer_not_trusted. A stored verdict with
//     any other reason, as a Sigstore bundle uploaded before SIG-04 (#2768)
//     has, is not verified.
//   - A Reader answers only for the caller in the context, and refuses a
//     context without a decider.
//   - A Reader shows a record only while the file at its subject's path
//     holds the content the record is about (P23 ruling 62).
//   - Every Order ends with the id, so it is total; the zero Order is by
//     creation time, newest first. A cursor continues only the order it
//     was made in.
//   - Documents takes at most MaxDocuments ids, and BySubjects at most as
//     many subjects.
//   - This package owns the types: a ticket that needs another field adds
//     it here and nowhere else.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Adding a new business domain: Evidence (P23)".
//   - Plan: docs/implementation/plan.md#p23-evidence-and-provenance.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md
//     (dependency rules).
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//
// # Status
//
// Implemented P23: the types, Verdict.Verified, Query, Reader and API
// (FND-02, #2762); the filters by folder, file name, entity, document,
// predicate, creator, provider, stage, verdict and time, Order, Match,
// Document and Reader.Documents (EVD-04, #2772); the reason of an unjudged
// bundle removed (SIG-04, #2768). P24 PRO-03 (#2847): the subject type
// release_bundle, bundles.go with BundleVersions, which the releases module
// answers, and Recorder, and Evidence.Generated. GQL-01 (#2859):
// Reader.BySubjects, and the reserved type release-bundle-version. The subject type
// application_version arrives with P25. Planned: the module's events
// (LIFE-01, #2780).
//
// # Testing
//
// evidence_test.go: TestUnitVerdictVerified and TestUnitOrderValid.
// core/reader's tests and test/server/evidence hold the Reader contract.
package api
