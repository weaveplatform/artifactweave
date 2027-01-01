// Package repos holds the repository operations that more than one entry
// point performs: the repositories API and the configuration descriptor
// (PATCH /api/system/configuration, config apply and the bootstrap
// descriptor). Its errors are apierror values, so every entry point answers
// a bad configuration with the same status and message.
//
// # Role
//
// artifacts module, core layer: repository operations behind
// artifacts/api.Repositories, which NewRepositories binds over the store and
// access/api's Keys and Projects, the only way it reaches the access module
// (decision 0044, dependency rule 6). As artifacts core, it never imports
// the module's adapters or an ecosystem http package (dependency rule 8).
//
// # Inputs
//
//   - Driving: the repositories API handlers and the configuration
//     descriptor, through the package's functions or the Repositories that
//     NewRepositories returns.
//   - Driven: the metadata store (repository configurations, items and
//     their properties, blob references, the package index, trash entries
//     and the work queue, through Store, which embeds the trash can's
//     store), the trash service
//     (artifacts/core/trash), which keeps a deleted repository's content,
//     and accessapi.Keys and accessapi.Projects, for the key pair and
//     environment checks; the P2 format (artifacts/ecosystem/p2), whose
//     p2Urls rules PlanP2Virtual applies; and the Terraform backend format
//     (artifacts/ecosystem/terraformbackend), whose Owes names the update
//     that queues the decryption or encryption of its stored states.
//
// # Outputs
//
//   - NewRepositories: the artifacts module's Repositories.
//   - NewReleaseBundleRepositories: the storing repositories of release
//     bundles v2, found and, on first use, created over the Repositories
//     (storing.go).
//   - NewRepositoryLifetimes: secret-free persistent incarnation reads. Callers
//     hold the shared project guard and authorize before reading a lifetime.
//   - A configuration prepared and checked for a write (PrepareCreate,
//     CheckMembers, CheckKeypairs, CheckEnvironments), a patch merged into
//     a stored configuration (Merge), whether an update owes a reindex
//     (OwesReindex) and whether a key may be deleted (Protected).
//   - PlanP2Virtual: the members a P2 virtual repository's p2Urls need and
//     the P2 remote repositories to create for them, for the repositories
//     API alone; a YAML apply or configuration patch stores p2Urls as
//     given and creates nothing.
//   - Remove: the whole-repository delete.
//   - Errors: apierror values that answer 400 with the message every entry
//     point shares, the store's sentinels, and artifactsapi.ErrChanged.
//
// # Invariants
//
//   - A delete is one transaction, however large the repository, so a
//     failure part of the way leaves it whole, its content where it was and
//     the trash can as it was.
//   - While the trash can is on, a delete keeps the blob references of the
//     repository's own content for a restore, until a restore takes them
//     over or a purge releases them.
//   - Validation messages and artifactsapi.MsgKeyExists reach clients and
//     stay byte-identical.
//   - A virtual repository's membership is checked only for what a save
//     adds or changes (CheckMembers), as 7.x's configuration interceptors
//     check it, so an update that leaves the members and the deployment
//     repository alone is accepted however they stand.
//   - A remote's URL is never stored with a user name and password in it:
//     PrepareCreate and Merge move them into its username and password, as
//     7.x's RemoteRepoConfig.processUrlCredentials does on every save, so
//     no read has to take them out.
//
// # References
//
//   - Decision 0003: docs/research/decisions/0003-repository-model.md
//     (validation, defaults and protected keys).
//   - Decision 0010: docs/research/decisions/0010-retention-trash-and-gc.md
//     (a repository delete and the trash can).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules" and "Names the migration introduces".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (core/repos), "Package mapping" (the mapping row:
//     published as api.Repositories) and rule 2 in "Summary".
//   - RTDEV-84660, which Remove cites: 7.x fixed a restore of a deleted
//     repository's root copying the root's properties onto what it
//     restored, so those properties go with the repository.
//   - Plan: docs/implementation/plan.md#p3-repositories-generic-artifacts-cli-aql-shape
//     (the descriptor PATCH and config apply) and
//     #p9d-modular-monolith-migration, epic ART
//     (https://github.com/weaveplatform/artifactweave/issues/941).
//   - RTFACT-30256, which PlanP2Virtual follows: 7.x creates the P2
//     remote repositories a P2 virtual repository's p2Urls need when the
//     repositories API creates it, as its UI does, keyed by host and port:
//     https://jfrog.atlassian.net/browse/RTFACT-30256.
//   - https://github.com/weaveplatform/artifactweave/issues/1013,
//     https://github.com/weaveplatform/artifactweave/issues/1088,
//     https://github.com/weaveplatform/artifactweave/issues/1257 and
//     https://github.com/weaveplatform/artifactweave/issues/1510
//
// # Status
//
// Implemented P3 to P9c. Moved here in P9d. P15 RB-04 protects the release
// bundles system repository (#2083). DIST-02 (#2094) adds the edge's
// refusals of remotes that are not smart and of federated repositories,
// and its start's artifactory-edge-uploads (edge.go). P17 HOOK-06 (#2261)
// adds the repository gates: GateWrites and GateChanges, which ask the
// BEFORE_REPO_* workers outside the change's transaction, ChangePayload
// and ChangeAttributes (gate.go, changes.go); and Create, Update and
// Remove stage repository.created, .updated and .deleted in their
// transaction for every caller. P24 FND-03 (#2835) adds the storing
// repositories of release bundles v2.
//
// # Testing
//
//   - repos_test.go: merges, protected keys, members, key pairs,
//     environments and deletes, with their failures, and the user name and
//     password a remote's URL gives up on create and update.
//   - remove_test.go: deletes with the trash can on and off, restores,
//     remote caches, a large repository and content changing during the
//     delete.
//   - project_source_test.go: the configuration rules of project-scoped
//     remotes, and the work one owes its cache once it has a URL.
//   - api_test.go: one TestUnitRepositories* test per Repositories method,
//     each checking the binding answers as the direct call does.
//   - edge_test.go: the edge's refusals, OnEdge, and the start's uploads
//     repository and report.
//   - p2_test.go: the members and remote repositories PlanP2Virtual plans,
//     its keys, and the p2Urls entries it refuses.
//   - gate_test.go: GateChanges under GateWrites with a fake gate, single
//     and batched, STOP, WARN, PROCEED and undecided, the payloads without
//     credentials, ChangeAttributes, and no gate asked when no worker wants
//     a change or outside GateWrites.
//   - events_test.go: the repository events Create, Update and Remove
//     stage, and none for a rolled-back change, on every store.
//   - ../../release_bundle_repositories_test.go: the storing repositories, over
//     the assembled module on every store.
package repos
