// Package facts writes an evidence record onto its document as item
// properties, and reads it back from them.
//
// # Role
//
// evidence module, core layer. A trash record, an archive record, a copy and
// a federated change carry an item's properties and no module's row, so the
// document carries every fact its row holds that the file itself cannot
// give. Clients cannot write properties below the evidence folder
// (artifacts/api.EvidenceFiles), so what is read here is what the server
// wrote.
//
// # Inputs
//
// An evidenceapi.Evidence to write. To read: the repository, path, SHA-256
// and size of a document and its properties.
//
// # Outputs
//
// The property names; Of, the properties of a document; OfAttachment, the
// property of an attachment; OfRevocation and OfReactivation, the
// properties a revocation and a reactivation set; RecordOf, the evidence a
// document's properties describe.
//
// # Invariants
//
//   - RecordOf(Of(e)) over e's own file gives e again, revoked or not: the
//     two are tested against each other.
//   - A revocation is a property of its own, so revoking and reactivating
//     rewrite neither the record nor, for a revocation, the verdict. A
//     document without it is not revoked.
//   - evidence.subject holds the subject's path and nothing else, so the
//     artifacts module can rewrite it when the subject is copied or moved
//     without parsing JSON.
//   - An attachment is recorded by its file name, never its path, which
//     changes with a copy: the path is rebuilt from the document's folder.
//   - Nothing the file gives is written: the repository, the document's
//     path, name, digest and size, the id derived from them, and the
//     subject's digest, which is a folder of the path.
//   - Whether the evidence is verified is never written: it is derived from
//     the verdict.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Storage and generated
//     evidence".
//   - https://github.com/weaveplatform/artifactweave/issues/2767
//
// # Status
//
// P23 LIFE-02 (#2784): ClaimOf, what a document says of itself without its
// verdict, for one a federated member sent, and OfVerdict, the property that
// records the verdict this member then gives it. TestUnitFactsClaim.
//
// P23 EVD-01 (#2767): the subject, the record and the verdict. EVD-05
// (#2773): the revocation. P24 PRO-03 (#2847): the property of evidence
// the server wrote itself.
//
// # Testing
//
// facts_test.go: TestUnitFactsRoundTrip, a record with every field and one
// with few; TestUnitFactsRefusals, each property missing or malformed and a
// path that is no document's; TestUnitFactsRevocation, a revoked record
// read back, the properties of a revocation and a reactivation applied to
// a document's, and a revocation that does not parse or names no time.
package facts
