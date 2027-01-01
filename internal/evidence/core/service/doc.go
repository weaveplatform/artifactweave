// Package service carries out the evidence operations: storing a signed
// document about a file or an entity, reading its evidence, searching a
// repository's evidence, reading one record by its id, and revoking
// evidence and making it active again.
//
// # Role
//
// evidence module, core layer. It is where a request's repository and path
// become a subject the caller may act on, and where a create's checks and
// writes are ordered inside one transaction.
//
// # Inputs
//
// The request's repository key, path, query values and body, with the
// caller's principal and permission decider in the context. The module's
// store (core/port); the artifacts module's EvidenceFiles and repositories;
// the authority (core/authority); the judge (core/verify); the module's
// Reader. For a prepare, the request's subject, predicate and attachment,
// and the artifacts module's LeadFiles and BuildSubjects. For an entity, its
// type, id and scope (Entity).
//
// # Outputs
//
// Service, with Create, BySubject, Search, ByID, Documents, Revoke and
// Prepare, which returns the statement to sign and the create route to
// post it to; and CreateForEntity, ByEntity and RevokeForEntity. A refusal
// a client caused is an *apierror.Error with the status and the text to
// answer; any other error is a fault of the server.
// ErrNotPropagated, the 503 of a revocation that was not written.
//
// # Invariants
//
//   - A create writes the evidence file, its attachment and the record in
//     one transaction, or none of them.
//   - Inside that transaction the caller's authority is asked again as it
//     is now, before any other lock; then the subject is locked and its
//     digest compared with the one the statement was checked against. A
//     subject overwritten during the request refuses the create, and two
//     creates for one subject run one after the other.
//   - Nothing in the transaction relies on a statement that fails:
//     PostgreSQL aborts a transaction at the first failure, and a nested
//     transaction's error fails the outer one even when dropped. A
//     duplicate document and an attachment already stored are found by
//     reading under the subject's lock.
//   - A byte-identical, unrevoked document on the same subject is refused
//     with 409 (P23 ruling R6). No unique index decides it: two federation
//     members may each accept the same document before they synchronise.
//   - A revoked copy of the document posted again is made active under
//     its id with the verdict of this upload, inside the create's
//     transaction and under the subject's lock; nothing is stored twice.
//     While the subject holds a copy, active or revoked, the request's
//     attachment is not read: its source may be gone.
//   - A revocation marks the record and writes the revocation onto the
//     evidence file in one transaction, after asking the caller's
//     authority again inside it. It removes nothing and leaves the verdict
//     alone. Every failure inside the transaction that is not a refusal
//     is ErrNotPropagated, and nothing is changed.
//   - A revocation selects by the subject's path and the file's name,
//     never by the subject's content, and its refusal is given before
//     anything is looked up. Evidence already revoked keeps its first
//     revocation; no evidence at all is no error.
//   - A permission refusal in a local or federated repository is given
//     before the file is looked up, so it does not say whether the file
//     exists. A virtual repository is never asked for a permission; its
//     member that holds the file is, and there a file the caller may not
//     read answers as a missing one.
//   - A file in a build-info repository is judged, and recorded, as a
//     build. A file below the entities folder is recorded as the entity it
//     is the placeholder of, whichever route named it. Any other is an
//     artifact, or a package when it is the lead file of exactly one
//     version.
//   - An entity of a reserved type is a stored file: its evidence is that
//     file's, on every route. A package version or a build whose file the
//     caller may not read is answered as one that does not exist.
//   - A free entity's placeholder is stored by its first create, in the
//     create's transaction, and by nothing else. A repository is never
//     created. A create that lost the race to store it is run once more in
//     a new transaction, since the conflict ended the first.
//   - A placeholder that does not hold the entity's id refuses a create and
//     a prepare with 409: a record is about the id's digest.
//   - The record's creator and time are the caller and the server's clock.
//     The statement's createdBy and createdAt are claims that stay in the
//     document.
//   - A verdict never refuses a create (P23 ruling 61); a failure to read
//     the trusted keys does.
//   - A Sigstore bundle is judged as a bundle, by its certificate or by
//     the key its hint names, and a plain envelope by its keyid: the
//     judge is given the document as it was detected, never both ways.
//   - An edge node refuses every write first.
//   - A read by subject asks for the file's current digest, so evidence of
//     overwritten content is not returned (P23 ruling 62).
//   - A search's offset counts the records the caller is shown, never the
//     records stored: each record before it is read through the Reader,
//     which decides permission and current content record by record. The
//     answer says whether a shown record follows and gives no total.
//   - A search asks nothing of the repository: one that does not exist,
//     and one that holds no evidence of its own, select nothing.
//   - A read by id answers one 404, with the id and nothing else, for
//     every reason the caller is not shown a record.
//   - A prepare writes nothing. Its subject is one stored file: the
//     artifact, the package version's lead file or the build run's
//     document; or a free entity, whose placeholder need not be there. The
//     caller needs Read on it, and a file the caller may not read is answered exactly as one that does not exist, whatever
//     else the request carries.
//   - A prepared statement passes the create's own reading of a statement
//     (attest.ParseStatement), or the prepare is refused: what is returned
//     can be signed and posted.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "REST reads", "Body
//     detection", "Permissions" and "Artifactweave choices".
//   - Decision 0006: docs/research/decisions/0006-authorization-native-permission-model.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2767
//   - https://github.com/weaveplatform/artifactweave/issues/2772
//   - https://github.com/weaveplatform/artifactweave/issues/2773
//   - https://github.com/weaveplatform/artifactweave/issues/2771
//   - https://github.com/weaveplatform/artifactweave/issues/2768
//   - https://github.com/weaveplatform/artifactweave/issues/2774
//
// # Status
//
// P23 EVD-01 (#2767): create and read by subject, for files of local,
// federated and virtual repositories. EVD-04 (#2772): search, read by id
// and the documents of found records. EVD-05 (#2773): revoke, and
// reactivation by a create. EVD-03 (#2771): prepare, for artifacts,
// packages and builds; release bundles and application versions are refused
// by name. EVD-06 (#2774): entities, and the package a file leads. SIG-04
// (#2768): a bundle's verdict comes from the
// judge, by trust root and signer rule or by trusted key. P24 PRO-03
// (#2847): release bundle versions, by path, by entity and in a prepare
// (bundle.go), and Recorder, the evidence the server writes itself.
//
// # Testing
//
// create_test.go: TestUnitCreateStoresEvidence, the record, the file and
// its properties; TestUnitCreateVerdicts, envelopes and bundles of both
// kinds; TestUnitCreateSubjects, every
// class of repository and each refusal; TestUnitCreateRefusesBadDocuments;
// TestUnitCreateAttachments; TestUnitCreateTransaction, the checks and
// failures inside the transaction. read_test.go: TestUnitBySubject.
// search_test.go: TestUnitSearch, the filters, the page and the caller's
// share; TestUnitSearchPassesOverTheOffset; TestUnitByID;
// TestUnitDocuments. revoke_test.go: TestUnitRevoke, the record, the
// file's property and what stays; TestUnitRevokeRefusals;
// TestUnitRevokeNotPropagated, each failure inside the transaction;
// TestUnitRevokePages; TestUnitReactivate; TestUnitReactivateFailures.
// prepare_test.go: TestUnitPrepareStatement, the payload byte for byte and
// its create; TestUnitPrepareSubjects, each kind and its post URL;
// TestUnitPrepareValidation, every validator line and the subjects
// refused by name; TestUnitPrepareMissingAndUnreadable, with the faults
// and a service without the two ports; TestUnitPrepareAttachments.
// entity_test.go: TestUnitEntityScopes, TestUnitEntityAddress,
// TestUnitEntityStatement, TestUnitEntityPlaceholder, the race for it and
// what is there instead; TestUnitEntityReservedTypes,
// TestUnitEntityReservedMissing, TestUnitEntityRights and
// TestUnitCreatePackageType. bundle_test.go: TestUnitBundleEvidence and
// TestUnitBundleEvidenceRefusals. recorder_test.go: TestUnitRecorder and
// TestUnitRecorderFaults.
// The evidence files there are a fake that does not roll back;
// test/server/evidence proves the transaction over SQLite and PostgreSQL.
package service
