// Package leadfile resolves a package version to its lead file: the one file
// that stands for the version when evidence is attached to a package.
//
// # Role
//
// artifacts module, core layer: the use case behind artifacts/api.LeadFiles.
// As artifacts core it never imports the module's adapters or an ecosystem
// package (decision 0044, dependency rule 8): the module root gives it the
// format registry and the classification of package types.
//
// # Inputs
//
//   - Driving: the artifacts HTTP adapter's packagesSearch/leadFile route,
//     and the evidence module through artifacts/api.LeadFiles. A repository
//     key, a package name in any spelling its type takes for the same name
//     (Names), and a version as the package index names it, with the
//     caller's permissions in the context (accessapi.DeciderFrom).
//   - Driven: Store, the repositories, items and package index;
//     artifacts/api.PackageIndex, whose Files classifies a version's linked
//     files with the format's cleanup lead rule; format.LeadFinder, the rule
//     of a type without a package index, which may read stored archives
//     through Blobs; and core/virtual for a virtual repository's members.
//
// # Outputs
//
//   - Resolver, whose LeadFile returns the repository, package type and path
//     of the lead file, kernel.ErrNotFound, api.ErrNoLeadFile, or a fault.
//
// # Invariants
//
//   - Permission is asked before anything is told: a file the caller may not
//     read is passed over exactly as one that is absent. A context without a
//     decider is a fault, never an answer.
//   - A virtual repository is not asked for permission itself. Each member
//     is (decision 0008, R3).
//   - The answer depends on paths, ranks and tie breaks alone, never on row
//     or upload order, so it survives a reindex.
//   - It reads cleanup's classification and writes nothing, so what cleanup
//     selects cannot follow from it.
//   - No upstream is asked: a remote repository answers from its cache.
//
// # References
//
//   - docs/research/46-evidence.md, "Package lead files" (the captured
//     answers) and "Artifactweave choices" (the points marked [I]).
//   - Decision 0008: docs/research/decisions/0008-virtual-repositories.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - Plan: docs/implementation/plan.md, P23.
//   - https://github.com/weaveplatform/artifactweave/issues/2770
//
// # Status
//
// Implemented P23 (EVD-02, issue #2770).
//
// # Testing
//
//   - leadfile_test.go: one lead of several, the repositories looked in and
//     the permissions that narrow them, over the in-memory store with a fake
//     index and format, and every fault.
//   - test/server/artifacts/lead_file_test.go runs it through the router
//     with the real formats on the in-memory store, SQLite and PostgreSQL.
package leadfile
