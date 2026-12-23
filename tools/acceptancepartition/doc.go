// Package acceptancepartition checks that the godog tag filters of the native
// acceptance and pinned-provider jobs in .github/workflows/quality-gate.yml
// split the compiled Gherkin scenarios between them.
//
// # Role
//
// Repository tooling under tools/, outside the modules, like the commands
// beside it, but a package of tests only that guards the CI workflow. Native
// acceptance runs in separately prepared jobs, including the required Terraform
// provider partition; a filter that dropped a scenario would otherwise pass
// without a sign.
//
// # Inputs
//
//   - The quality-gate workflow: each acceptance job's
//     ARTIFACTWEAVE_ACCEPT_TAGS filter, the jobs the coverage and gate jobs
//     wait for, and each job's coverage upload.
//   - The feature files under test/acceptance/features, compiled with every
//     Scenario Outline example expanded.
//   - The harness files under test/acceptance that read a client image
//     variable, checked against a reviewed list of the steps that run one.
//
// # Outputs
//
//   - Test failures that name a job whose filter changed, a partition the
//     coverage or gate job does not wait for, a coverage upload allowed to be
//     empty, a scenario without its partition's tag, a partition that selects
//     no scenario, or a core scenario that runs the .NET client.
//   - Failures that name a scenario no full-run filter selects or two select,
//     a scenario that runs a built client image without @client_images (it
//     would run in acceptance-no-client-images, which builds none), a feature
//     tagged @client_images with no such scenario, or an unreviewed harness
//     file that reads a client image variable.
//   - With -v, the number of compiled scenarios in each partition.
//
// # References
//
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md.
//   - docs/testing/ci.md.
//   - https://github.com/weaveplatform/artifactweave/issues/705
//   - https://github.com/weaveplatform/artifactweave/issues/2667
//
// # Status
//
// Implemented P9b (issue 705); the core split by client images, issue 2667.
//
// # Testing
//
//   - TestUnitWorkflowAcceptancePartitions.
//   - TestUnitMatchFilterFollowsGodog.
package acceptancepartition
