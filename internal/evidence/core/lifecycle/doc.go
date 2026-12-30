// Package lifecycle keeps the evidence index equal to the evidence files
// after the artifacts module has moved, trashed, restored or removed them
// with their subjects.
//
// # Role
//
// evidence module, core layer. The artifacts module carries a file's
// evidence through a copy, a move, a delete, a restore and a purge inside
// the file's own transaction, and publishes artifacts/api's
// EvidenceFileChanged for each evidence file it wrote or removed (P23
// ruling R14). Reconciler consumes that topic and corrects the record of
// the file named: the file leads and the record follows. It imports
// artifacts only through its api package.
//
// # Inputs
//
// The event bus (Subscriber), which delivers each event inside the
// transaction that acknowledges it; the evidence store; Files, the
// artifacts module's read of one evidence file with its properties and
// without content.
//
// # Outputs
//
// Subscribe, called before the bus registers its work; Reconcile, the same
// correction for a caller that names a file itself. Neither does network
// I/O.
//
// # Invariants
//
//   - An event says that a file changed and not how, so the record is made
//     from the file's present state: a repeated event, a late one and
//     events out of order all leave the same index.
//   - A document that is gone has no record. A document has the record its
//     properties describe (facts.RecordOf, the one parser), under the id
//     its repository and path give, so copied or moved evidence has a new
//     id and a restore to the original path the original one.
//   - The creator, the creation time, the verdict and a revocation come
//     from the file as they were written: a copy or a move decides nothing
//     again (P23 decision 64, ruling R17).
//   - A record exists only where its subject is what the signed statement
//     names (register.Placed), and an entity's scope is kept only in that
//     scope's repository (register.Scoped).
//   - A file without a verdict is not indexed: only a federated member's
//     file lacks one, and that member's own judgement indexes it (LIFE-02,
//     #2784).
//   - No file fails the consumer for good. An unreadable payload and
//     properties that do not parse are logged and acknowledged, because an
//     error would hold every later event back; a store fault is returned
//     and retried.
//   - The record is read before it is created: a create that conflicts
//     would abort a PostgreSQL transaction and the acknowledgement with it.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Artifactweave choices".
//   - docs/research/architecture-options/5-modular-monolith.md, "Adding a
//     new business domain: Evidence (P23)".
//   - https://github.com/weaveplatform/artifactweave/issues/2780
//
// # Status
//
// P23 LIFE-01 (#2780): evidence about a file of a local or federated
// repository, written by this server.
//
// # Testing
//
// lifecycle_test.go: TestUnitEvidenceReconcile, each state of file and
// record, the entity rule, a moved document, repeated and reordered
// events, the files that are skipped and every store fault;
// TestUnitEvidenceSubscription, the handler behind the bus with a readable
// and an unreadable payload. The stores, the bus and the artifacts module
// together: test/server/evidence, TestAccEvidenceFileEvents and
// TestAccEvidenceLifecycle*.
package lifecycle
