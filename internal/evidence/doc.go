// Package evidence is the evidence module: signed documents about
// artifacts, packages, builds and entities, the server's decision about each
// signature, and who may create, read or revoke them.
//
// # Role
//
// evidence module, module root. Only app imports a module root; other modules
// reach evidence through evidence/api (decision 0044, dependency rules). The
// root constructs the module and binds its layers; the rules are in core.
//
// # Inputs
//
//   - Deps, which app passes to New: the module's Store (the evidence
//     records and the module event stream over the shared unit of work),
//     the access module's API, for the authority's current checks, the
//     artifacts module's Repositories, which give a subject's repository
//     its class, TrustRoots, the Sigstore trust roots app read from
//     evidence.trusted_root_file at start, nil when the key is unset, and
//     TrustedSigners, the rules of evidence.trusted_signers. The judge of
//     an uploaded bundle is given both.
//   - Deps.Files, the artifacts module's evidence files, with EdgeRole and
//     Now: the subjects evidence is about, what each holds now, and the
//     documents stored beside them. Without Files the module serves no
//     operation that stores or reads evidence, and its Reader shows none.
//   - Deps.Packages, the artifacts module's package index, which names the
//     version a subject's file belongs to when a record is read by id.
//   - Deps.Leads and Deps.Builds, the artifacts module's lead files and
//     build subjects: the file that stands for a package version and for a
//     build run, when a statement about one is prepared and when one is
//     named as an entity. Without one, that kind of subject answers 501,
//     and a query for it selects nothing.
//   - Deps.Log, where the index's consumer reports a file it cannot read
//     as a record; nil is the default logger.
//   - The event bus app passes to Module.Subscribe, on which the artifacts
//     module publishes artifacts/api.EvidenceFileChanged.
//   - Deps.Work, the work queue the index's consumer asks to judge a
//     document a federated member sent, and the queue app passes to
//     Module.RegisterWork. Without Deps.Work such a document is not judged
//     and has no record.
//
// # Outputs
//
//   - New: the Module, or an error naming the dependency that is missing.
//     Construction does no I/O.
//   - Module.API: evidence/api's API, whose Reader shows a caller only the
//     evidence it may read, about content its subject still holds.
//   - Module.Authority: the permission checks the module's writes ask
//     inside their transaction.
//   - Module.HTTP: the module's part of the Evidence API, which app mounts
//     over the generated stubs: the service version, the configuration
//     and, over Files, the create, the read and the revocation by subject
//     and by entity, the search, the read by id and the statement
//     preparation (core/service).
//   - Module.Subscribe: the consumer evidence.lifecycle on the event bus
//     (core/lifecycle), which makes the index say what each evidence file
//     the artifacts module moved, restored or removed says now. Without
//     Files it subscribes nothing.
//   - Module.RegisterWork: the handler of evidence.judge (core/lifecycle),
//     which decides the verdict of a document a federated member sent with
//     this instance's trusted keys, trust roots and signer rules. Without
//     Files it registers nothing.
//
// # Invariants
//
//   - The module imports no other module's core or adapters: access and
//     artifacts are reached through their api packages
//     (TestUnitImportTiers).
//   - The module owns one migration stream and no foreign key leaves it.
//   - The file leads and the record follows. The artifacts module copies,
//     moves, trashes, restores and removes evidence files with the file
//     they are about, in that file's transaction; this module changes no
//     file in answer, and corrects its index from the event alone. Until
//     the event is handled a read hides what the index still shows of a
//     file that is gone, by the digest its subject holds now.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md.
//   - Context map, evidence row, as
//     https://github.com/weaveplatform/artifactweave/issues/958 records it:
//     owns attestations, verification and trusted signers; phases P23.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Adding a new business domain: Evidence (P23)".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Composition and HTTP".
//   - Plan: docs/implementation/plan.md#p23-evidence-and-provenance.
//   - Operator guide: docs/operations/evidence.md.
//
// # Status
//
// Implemented P23, every operation of the module: the contract and the two
// reads (FND-01, #2761); the module, its store and its permission checks
// (FND-02, #2762). SIG-03 (#2766) adds Deps.TrustRoots, and SIG-04 (#2768)
// Deps.TrustedSigners: the create verifies an uploaded bundle against
// both. EVD-01 (#2767): the create for a file and the read by subject,
// over Deps.Files. EVD-04 (#2772): the
// search and the read by id, and Deps.Packages. EVD-05 (#2773): the
// revocation and the reactivation. EVD-03 (#2771): the statement
// preparation for artifacts, packages and builds, over Deps.Leads and
// Deps.Builds. LIFE-01 (#2780): Module.Subscribe and the index's consumer.
// LIFE-02 (#2784): Deps.Work and Module.RegisterWork, a federated member's
// evidence judged here.
// EVD-06 (#2774): entities, and the Reader's reserved entity types.
// P24 PRO-03 (#2847): release bundle versions as subjects, over the
// versions RegisterBundleVersions is given, and API.Recorder, by which the
// releases module records a promotion as evidence.
//
// # Testing
//
// module_test.go: TestUnitNewRefusesMissingDepsAndDoesNoIO,
// TestUnitModuleBindsItsStoreAndAccess,
// TestUnitModuleServesWritesOnlyOverFiles,
// TestUnitModuleSubscribesOnlyOverFiles,
// TestUnitModuleBundlesAndRecorder and
// TestUnitModuleRegistersTheJudgement. test/server/evidence runs the
// module over both databases with the real access and artifacts modules.
package evidence
