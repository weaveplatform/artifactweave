// Package stages manages lifecycle stages: the Access API's /api/v2/stages
// (research 47, "Stages and lifecycle"). A stage and an environment are one
// record (P24 ruling R8), so the package adds a category and two times to the
// environments that packages roles and project keep, and no list of its own.
//
// # Role
//
// access module, core layer. The stage handlers in access/adapters/http call
// a Service, and the module root binds its Find as access/api.Stages, through
// which the other modules read stages. The package reaches repositories
// through artifacts/api.
//
// # Inputs
//
//   - Service: the access stores with their unit of work and the settings
//     that hold the seed marker, the artifacts module's Repositories over the
//     same unit of work, and the global environment limit.
//   - A project key, "" for the global stages, and stage names and
//     categories. The caller has decided who may ask, that the project
//     exists, and that a name and a category may be given to a stage: their
//     refusals are the handlers' texts.
//
// # Outputs
//
//   - Stage: an environment with its category, times and the repositories
//     assigned to it; DEV and PROD, which are not stored, first in a list.
//   - ErrNotFound and ErrBuiltin of its own. The rules of a name, the limits
//     and the refusal of a stage in use are those of roles.Service and
//     project.Service, whose errors pass through unchanged.
//
// # Invariants
//
//   - A change through a project reaches the project's own stages alone. A
//     global stage named with a project's key is not found, so a project
//     administrator cannot change it.
//   - DEV and PROD never change: DEV is promote and PROD is the one release
//     stage.
//   - Every change runs in one transaction of the store, the repositories
//     and roles a rename updates included.
//   - A time that was never stored reads as the time the installation was
//     seeded, never as the epoch.
//   - Identity federation (accessapi.FederatedEnvironment) carries an
//     environment's name only. A receiving member stores a promote stage with
//     unknown times, whatever the sender's stage is.
//
// # References
//
//   - Research 47: docs/research/47-release-lifecycle.md, "Stages and
//     lifecycle" (the captures) and "Artifactweave choices".
//   - Decision 0013: docs/research/decisions/0013-projects-and-environments.md.
//   - Decision 0046:
//     docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md, ruling
//     R8.
//   - https://github.com/weaveplatform/artifactweave/issues/2836
//
// # Status
//
// P24 STG-01 (#2836): stages. A project's lifecycle follows in STG-02 (#2837).
//
// # Testing
//
// stages_test.go, over the application's in-memory store: TestUnitStagesLifecycle,
// TestUnitStagesRefuse, TestUnitStagesStoreFailures and TestUnitStagesUnknownTimes.
// TestAccStages in test/server/access drives the operations on SQLite and
// PostgreSQL.
package stages
