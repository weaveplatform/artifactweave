// Package bundlev2 creates release bundle v2 versions: it resolves a
// request's sources into files, builds and signs the version's statement,
// records the version and copies its files into the storing repository. It
// also verifies a signed statement, and deletes, keeps, restores and purges
// versions.
//
// # Role
//
// releases module, core layer.
//
// # Inputs
//
//   - NewStatement takes a version (core/model.Version), its files in
//     subject order, its sources and its filters. ParseStatement takes the
//     payload of an envelope.
//   - Signer reads key pairs through access/api.Keys and creates the
//     default pair, default-lifecycle-key, through access/api.KeypairEnsurer.
//     Its InTx is the store's own probe for a transaction, which the ports
//     cannot give.
//   - Verify takes the bytes of an envelope and access/api.TrustedKeys.
//   - Service takes a CreateRequest: the version's key and project, the
//     key pair's name, a tag, the source items and the request's fail_fast,
//     conflict resolution, dry_run and wait. It reads sources through
//     artifacts/api.BundleSources as the caller, finds or creates the
//     storing repository through artifacts/api.ReleaseBundleRepositories,
//     writes through artifacts/api.BundleItems and the store, and queues the
//     copy on the work queue. A source is named artifacts, an AQL query,
//     runs of builds, package versions or other release bundle versions;
//     a registry manifest among the files of any of them brings the files
//     it links, unless a named, AQL or build source says to take it alone.
//   - Snapshotter takes a version's key, from the work queue (Handle) or
//     from a create that waits (Run).
//   - Deleter takes a version's key and who deletes it, from a request that
//     waits or a cleanup policy (Delete) or from the work queue (Run).
//     Purger reads the retention through artifacts/api.StoragePolicies.
//
// # Outputs
//
//   - Statement: the in-toto Statement v1 with the release bundle
//     predicate, as research 47 captured it. Encode writes it compactly with
//     its members in the captured order, so two instances write equal bytes
//     for equal input; ParseStatement reads it back field for field.
//     Documents lists the build-info documents its BUILDS sources name, at
//     builds/<build repository>/<name>/<number>-<started millis>.json: the
//     statement is the only durable list of them.
//   - Signer.Resolve: the name of the pair that would sign, after checking
//     that it can; it creates nothing. Signer.Prepare: the same, creating
//     the default pair (GPG, an RSA 2048 key) on first use; it refuses a context that
//     carries a transaction. Signer.Seal: the DSSE envelope stored as
//     release-bundle.json.evd, one signature over the pre-authentication
//     encoding of the statement, RSASSA-PKCS1-v1_5 with SHA-256 for an RSA
//     pair and an ASCII-armoured detached OpenPGP signature for a GPG one;
//     keyid is the pair's name. It reads the pair and creates none.
//   - Refusals, as httpkit/apierror errors: 404 "Key-pair <name> not found";
//     400 for a pair that is neither RSA nor GPG, for an expired GPG key and
//     for a pair whose stored key does not sign. Each names the pair alone.
//   - Verify: the key name and the statement of an envelope whose one
//     signature the trusted key stored under its keyid made; anything else
//     matches kernel.ErrInvalid.
//   - Service.Resolve (resolve.go): the files of the sources and the
//     statement's sources. A file that is missing or unreadable is 404
//     "Release Bundle source artifact not found: <repo>:<path>", a wrong
//     SHA-256 400 "Invalid source artifact: <repo>/<path>; mismatched
//     checksums", and no file at all 404 "Source artifacts not found". Two
//     files with one package type and path collide: the one created later
//     is kept, or with manual resolution the request is refused with 400.
//     With fail_fast false each refusal is an entry of the answer; a named
//     file or a build that is not there is answered alone.
//   - Service.Create (create.go): the version, STARTED with its files, its
//     signed statement stored at release-bundle.json.evd and the copy
//     queued, all in one transaction; COMPLETED when the request waited. A
//     name and version that exist are 409 whatever their status. A refusal
//     of the sources leaves a FAILED version with the refusal as its
//     message, except on a dry run, which writes nothing. Service.Version
//     reads one version for the status read. Service.Preview is the dry
//     run: the files the version would hold, after the filters.
//   - Filters (filter.go) narrow the files of a request's sources before
//     collisions are settled: a file is kept when it matches one of the
//     included conditions, if there is any, and none of the excluded. The
//     statement holds them as sent.
//   - A draft (draft.go) is recorded DRAFT with its files and, where a
//     version holds its signed statement, the unsigned document
//     release-bundle.json.draft: the statement a finalize would sign and a
//     list of the files. Service.Update adds the files of more sources
//     under the draft's lock and rewrites the document; other content at a
//     path the draft holds is refused. Service.FinalizeDraft signs the
//     statement with draft false and the draft's creation time, stores it
//     at release-bundle.json.evd, removes the document and leaves the
//     version STARTED for the copy to complete. Both take
//     the draft twice, to check it and to change it, and wait at most
//     UpdateWait each time for one another request holds, then answer 409.
//   - Snapshotter (snapshot.go): each file copied by its SHA-256 to
//     <name>/<version>/artifacts/<package type>/<path> with its properties,
//     in batches under the version's lock, then the version COMPLETED; a
//     draft's files are copied as they are added and the draft stays a
//     draft. A
//     file whose content is no longer stored fails the version and removes
//     its folder. A run that is interrupted resumes; a copy already made is
//     made again to the same bytes.
//   - Deleter (delete.go): a version's folder, record, files and
//     promotions removed in one transaction. A version that was COMPLETED
//     is kept as a core/model.DeletedVersion first, with a hold
//     (artifacts/api.BundleItems.Hold) on the content of each file, of its
//     signed statement and of each build-info document, so that garbage
//     collection keeps it with no file left; a FAILED version and a draft
//     are removed outright. A delete that is not waited for marks the
//     version DELETING and queues DeleteKind. A version that is STARTED or
//     DELETING is refused with the captured 400. When the queue gives the
//     item up, the version gets back the status it had, so that the delete
//     can be asked for again (Deleter.Run).
//   - Service.Restore (delete.go): the deleted version recorded again with
//     the signed statement it had, byte for byte and with that file's
//     properties, its files and its documents, each put by the SHA-256 its
//     hold kept; unassigned and without its tag. Snapshotter completes it
//     and, in that transaction, releases the holds and removes the deleted
//     entry. A live version of the key is 409 and no deleted one 404 "No
//     deleted Release Bundle to restore: <repository>/<name>/<version>".
//     Service.Deleted lists the deleted versions the caller may read.
//   - Purger (purge.go): each deleted version older than the retention
//     forgotten and its holds released, a transaction for each.
//     ForgetRepository does the same at once for every deleted version of a
//     storing repository that is deleted, and drops its versions.
//     FollowProject gives the versions of a storing repository the project
//     the repository has now.
//   - Service.Visible, FilesByPath and BuiltFrom (read.go): a version the
//     caller may read, its files by path and the build runs its own
//     statement names, which the module publishes as releases/api's
//     VersionReader for the OneModel gateway.
//
// # Invariants
//
//   - No private key, passphrase or error text of a signing library leaves
//     Signer, in a value, an error or a log line.
//   - Verify lets the trusted key decide the algorithm; keyid only finds
//     the key. A trusted key of no known type verifies nothing.
//   - The storing repository and the default key pair are made before the
//     record's transaction opens: neither creation may join a caller's
//     transaction. A request that is then refused leaves them behind, as
//     the first use of either does on JFrog.
//   - A draft is never signed and holds no release-bundle.json.evd; a
//     version that is no draft holds no release-bundle.json.draft.
//   - A version is COMPLETED only after every file was copied, and a file
//     is listed in the statement exactly as it is recorded: both are
//     written from the one resolved list.
//   - A deleted version's holds and its entry are written, replaced and
//     removed together, in one transaction: a hold without an entry would
//     never be released, and an entry without its holds could not be
//     restored. A key has at most one deleted version, the newest.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan: docs/implementation/plan.md#p24-lifecycle-and-release-bundles-v2.
//   - Research 47: docs/research/47-release-lifecycle.md, "What a version
//     is" and "Signing"; its "Artifactweave choices" hold what was not
//     captured.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - Decision 0046: docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//
// # Status
//
// P24 RB-01 (#2839): the statement, Signer and Verify; DST-02a (#2850) is
// the first caller of Verify. RB-02 (#2840): Service, with the sources
// ARTIFACTS and AQL, and Snapshotter. RB-03 (#2841): the sources BUILDS,
// PACKAGES and RELEASE_BUNDLES, several sources in one request, the files
// a registry manifest links, and the copy of each build's document, which
// Snapshotter reads out of the stored statement
// (TestUnitBundleV2ResolveBuilds, TestUnitBundleV2ResolveBundles,
// TestUnitBundleV2ResolvePackages, TestUnitBundleV2ResolveManifests and
// TestUnitBundleV2SnapshotDocuments). RB-04 (#2842): read.go, the reads
// behind the record, the lists, the search by a file and the tag, each
// narrowed to what the caller may read (TestUnitBundleV2Reads,
// TestUnitBundleV2Project, TestUnitBundleV2SetTag and
// TestUnitBundleV2ReadFaults), and annotations.go, whether a caller may set
// properties on a signed statement. RB-05 (#2843): drafts, their update and
// finalize, filters, and Preview. RB-06 (#2844): Deleter, Service.Restore,
// Service.Deleted, Purger and ForgetRepository. PromotionRemover is the
// hook PRO-02 (#2846) binds to remove what a version's promotions placed;
// until then Deleter.Promotions is nil. PRO-03 (#2847): EvidenceWriter,
// which signs and records evidence about a version, and its removal with
// the version (evidence_test.go: TestUnitReleaseBundleEvidence,
// TestUnitReleaseBundleEvidenceWithoutRecorder and
// TestUnitBundleV2DeleteTakesEvidence). PRO-04 (#2848): the
// release_bundle_v2 events, staged with each change of status they report
// (events_test.go: TestUnitReleaseBundleV2Events and
// TestUnitReleaseBundleV2WorkFailureEvent). GQL-01 (#2859): Visible,
// FilesByPath and BuiltFrom (visible_test.go: TestUnitBundleV2Visible,
// TestUnitBundleV2FilesByPath and TestUnitBundleV2BuiltFrom).
//
// # Testing
//
// statement_test.go: TestUnitBundleV2StatementMatchesCapture holds the
// encoded bytes to testdata/statement-artifacts.json, which is the example
// of research 47 with three substitutions, and to
// testdata/statement-builds.json; TestUnitBundleV2StatementRoundTrip and
// TestUnitBundleV2StatementDocuments. signer_test.go, over the access
// module's own key pairs in memory: TestUnitBundleV2SealRSAVerifies,
// TestUnitBundleV2SealGPGVerifies, TestUnitBundleV2SealWithDefaultPair and
// TestUnitBundleV2SealRefusals, which scans every refusal and the log for
// key material. verify_test.go: TestUnitBundleV2VerifyEnvelope.
// internal/app's TestAccDefaultLifecycleKeyCreatedOnce runs two concurrent
// first uses on SQLite and PostgreSQL. create_test.go, over the module's
// in-memory store with fakes of the artifacts ports:
// TestUnitBundleV2CreateRecords, TestUnitBundleV2CreateOrder,
// TestUnitBundleV2CreateFaults, which fails each store call in turn,
// TestUnitBundleV2CreateDryRun, TestUnitBundleV2CreateNamedRepository,
// TestUnitBundleV2Resolve and TestUnitBundleV2ResolveCollisions.
// snapshot_test.go: TestUnitBundleV2SnapshotResumes,
// TestUnitBundleV2SnapshotContentGone and
// TestUnitBundleV2SnapshotFinalAttempt. draft_test.go, over the same world:
// TestUnitBundleV2Filters, the matcher and the captured Ant patterns,
// TestUnitBundleV2DraftCreate, TestUnitBundleV2ResolveDraftSource,
// TestUnitBundleV2Update, TestUnitBundleV2UpdateFaults,
// TestUnitBundleV2UpdateWait, TestUnitBundleV2Finalize,
// TestUnitBundleV2FinalizeFaults and TestUnitBundleV2SnapshotDraft; the
// draft suites of test/server/releases run the three operations through
// the router. delete_test.go, over the same world with holds counted by
// the fake: TestUnitBundleV2DeleterDelete, TestUnitBundleV2DeleteResumes,
// which fails each step of a delete in turn and runs it again,
// TestUnitBundleV2DeleteGivenUp, which fails its last attempt,
// TestUnitBundleV2Restore, TestUnitBundleV2Deleted, TestUnitBundleV2Purge,
// TestUnitBundleV2ForgetRepository, TestUnitBundleV2FollowProject and
// TestUnitBundleV2RecordsCurrentProject; the delete suites of
// test/server/releases run them through the router against real content
// and garbage collection. The TestAccBundleV2Create suites of
// test/server/releases run the create through the router over the
// in-memory store, SQLite and PostgreSQL.
package bundlev2
