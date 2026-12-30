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
//     build run when a statement about one is prepared. Without one, a
//     prepare for that kind of subject answers 501.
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
//     over the generated and the hand-written stubs: the service version,
//     the configuration and, over Files, the create, the read by
//     subject, the search, the read by id, the revocation and the
//     statement preparation (core/service).
//
// # Invariants
//
//   - The module imports no other module's core or adapters: access and
//     artifacts are reached through their api packages
//     (TestUnitImportTiers).
//   - The module owns one migration stream and no foreign key leaves it.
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
//
// # Status
//
// Implemented P23: the contract and the two reads (FND-01, #2761); the
// module, its store and its permission checks (FND-02, #2762). The write,
// read and search operations follow in the P23 tickets that depend on
// these. SIG-03 (#2766) adds Deps.TrustRoots, and SIG-04 (#2768)
// Deps.TrustedSigners: the create verifies an uploaded bundle against both. EVD-01 (#2767): the create for a
// file and the read by subject, over Deps.Files. EVD-04 (#2772): the
// search and the read by id, and Deps.Packages. EVD-05 (#2773): the
// revocation and the reactivation. EVD-03 (#2771): the statement
// preparation for artifacts, packages and builds, over Deps.Leads and
// Deps.Builds.
//
// # Testing
//
// module_test.go: TestUnitNewRefusesMissingDepsAndDoesNoIO,
// TestUnitModuleBindsItsStoreAndAccess and
// TestUnitModuleServesWritesOnlyOverFiles. test/server/evidence runs the
// module over both databases with the real access and artifacts modules.
package evidence
