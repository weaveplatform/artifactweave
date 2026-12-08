// Package catalogue is the Workers action catalogue: the 43 actions a worker
// can be bound to, what each takes and returns, and the four reference-only
// names accepted as aliases.
//
// # Role
//
// workers module, core layer. GET /worker/api/v1/actions and /v2/actions
// serve it (adapters/http); later P17 tickets validate a saved worker's
// action against it (API-03), normalise a result's status with it (EXE-01)
// and read an action's async flag and filter type from it (the HOOK tickets).
//
// # Inputs
//
// None at run time: the table in actions.go, built once on first use.
//
// # Outputs
//
//   - Action, with its Application, FilterType and Result, and Statuses,
//     the three status names in numeric order.
//   - All, the canonical actions sorted by name; Names; Lookup, an action by
//     its name or alias; Canonical, the canonical name of a name or alias.
//
// # Invariants
//
//   - 43 canonical actions: the oracle's 44 names less the four
//     reference-only ones, plus BEFORE_REMOTE_INFO,
//     AFTER_WORKLOAD_STATE_CHANGE and SCHEDULED_EVENT (baseline rule 7).
//     The aliases AFTER_SAVE, BEFORE_UPLOAD_REQUEST,
//     BEFORE_REMOTE_INFO_REQUEST and AFTER_WORKLOAD_STATE_CHANGE_REQUEST map
//     to AFTER_CREATE, BEFORE_UPLOAD, BEFORE_REMOTE_INFO and
//     AFTER_WORKLOAD_STATE_CHANGE [I] and are never listed.
//   - FILTER_REPO is mandatory for research 17's set plus
//     AFTER_PROPERTY_CREATE and AFTER_PROPERTY_DELETE (the platform
//     provider's map) and BEFORE_REPO_CREATE (JFrog's 7.x workers code
//     samples); SCHEDULE is mandatory for SCHEDULED_EVENT; every other
//     artifactory action but AFTER_BUILD_INFO_SAVE takes an optional
//     FILTER_REPO [I]; AFTER_BUILD_INFO_SAVE and the access, runtime and
//     worker actions other than SCHEDULED_EVENT take none.
//   - supportProjects is true exactly for the artifactory and worker actions
//     ([J] for the 16 the client captured, [I] for the rest).
//   - The AFTER_ actions and SCHEDULED_EVENT are async; the BEFORE_ and ALT_
//     actions return a status numbered PROCEED = 1, STOP = 2, WARN = 3,
//     named with their family's prefix (baseline rule 8).
//   - Every sample payload, sample code and type definition is
//     artifactweave's own text; wikiUrl is empty [I].
//   - The workload-state action's description names P27 as its producer, and
//     BEFORE_STATISTICS_REPLICATION's names P37.
//
// # References
//
//   - Research 17, Worker action table and ActionMetadata:
//     docs/research/17-undocumented-shapes.md.
//   - Decision 0026, "Catalogue and tooling endpoints":
//     docs/research/decisions/0026-workers-runtime.md.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Workers
//     (P17), a roadmap domain end to end", lines 677-685 (catalogue.go).
//   - https://github.com/weaveplatform/artifactweave/issues/2247 (API-02).
//
// # Status
//
// Implemented P17 (API-02): the catalogue, its aliases and the rendering of
// its samples and type definitions. EXE-01 (#2253) added Action.Extras, the
// result fields an action keeps beside its status. HOOK-08 (#2263) made
// BEFORE_TOKEN_EXPIRY an asynchronous, message-only action over a batch of
// tokens. HOOK-06 (#2261) gave the six repository actions the payloads of
// JFrog's 7.x samples (context, metadata, userContext, and config,
// changeAttributes or statusCode and partial), replacing API-02's inferred
// RepositoryInfo, and added RepositoryScoped. HOOK-07 (#2262) gave the two
// build-info actions JFrog's 7.x payload, {build} as a DetailedBuildRun with
// no userContext, replacing the inferred BuildInfo, and added BuildScoped:
// a BEFORE_BUILD_INFO_SAVE filter is accepted and ignored. HOOK-12 (#2267)
// gave the five replication actions JFrog's one 7.x payload, metadata
// (ReplicationMetadata), userContext and targetInfo (TargetInfo),
// replacing API-02's inferred repoPath, properties and downloadCount.
// #2301 made BEFORE_REPO_CREATE's repository filter mandatory, as 7.x does.
//
// # Testing
//
// catalogue_test.go: the size and order, the aliases, the filter facts and
// project support per action, the statuses, the facts of the 16 documents
// the client captured (testdata/jfrog-actions, whose SOURCE.txt names the
// commit they come from), and TestUnitSamplesAreOurOwn, which finds no
// captured sample, code or type comment in the catalogue.
package catalogue
