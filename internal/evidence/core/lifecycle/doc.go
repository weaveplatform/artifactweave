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
// A document a federated member sent has no verdict, because each member
// decides its own (P23 decision 72). Reconciler gives it the verdict of a
// record this member holds of the same document about the same content,
// and otherwise queues a judgement; Judger is that job (LIFE-02).
//
// # Inputs
//
// The event bus (Subscriber), which delivers each event inside the
// transaction that acknowledges it; the evidence store; Files, the
// artifacts module's read of one evidence file with its properties, of
// its content, and its write of the properties; Enqueuer, the work queue,
// without which nothing is judged; verify.Judge and a clock, for Judger.
//
// # Outputs
//
// Subscribe, called before the bus registers its work; Reconcile, the same
// correction for a caller that names a file itself; Judger.Run, the
// handler of JudgeKind. None does network I/O. The consumer reads no
// content: it runs inside the bus's transaction, so the job does.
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
//   - A file without a verdict has no record until this member has given
//     it one: a held record's, when the index has one of the same document
//     SHA-256 and subject SHA-256 and the new place is where that record's
//     type, entity type and id belong, or the job's. A file with neither a
//     verdict nor a record property is not this server's evidence and is
//     left alone, as an attachment and a cached remote file are.
//   - The job judges only a document that is the evidence it claims to be:
//     the bytes are the item's, they parse, and the statement names the
//     content of the folder the file lies in (register.Names), an entity's
//     only at its placeholder. Otherwise there is no record and one log
//     line that names the path.
//   - The verdict and the record are written in one transaction, from the
//     file as that transaction finds it: one removed, replaced or judged
//     since is not written over. DecidedAt is this member's time; the
//     creator and the creation time are the file's (ruling R13).
//   - A record stays revoked while its file is, and after the revocation
//     was cleared until the job has judged the document again
//     (EvidenceStore.Reactivate).
//   - A verdict written here is not sent to the other members
//     (artifacts/api.EvidenceVerdictProperty), so judging answers no
//     change with another.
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
//   - https://github.com/weaveplatform/artifactweave/issues/2784
//
// # Status
//
// P23 LIFE-01 (#2780): evidence about a file of a local or federated
// repository, written by this server. LIFE-02 (#2784): evidence a
// federated member sent, judged here. P24 PRO-03 (#2847): evidence a server
// wrote itself is never judged again, and another member's claim to it is
// not indexed.
//
// # Testing
//
// lifecycle_test.go: TestUnitEvidenceReconcile, each state of file and
// record, the entity rule, a moved document, repeated and reordered
// events, the files that are skipped and every store fault;
// TestUnitEvidenceSubscription, the handler behind the bus with a readable
// and an unreadable payload. judge_test.go: TestUnitEvidenceUnjudged, the
// reuse of a held verdict, the test against the held record, the request
// and every fault; TestUnitJudgeJobOutcomes, a judged envelope, bundle and
// entity and each way the job ends without a verdict; TestUnitJudgeSettles,
// a file changed while it was judged; TestUnitJudgeReactivation.
// generated_test.go: TestUnitGeneratedEvidence and
// TestUnitGeneratedFollowsVerdict. Three
// members together: test/peers, TestAccFederatedEvidence*. The stores, the bus and the artifacts module
// together: test/server/evidence, TestAccEvidenceFileEvents and
// TestAccEvidenceLifecycle*.
package lifecycle
