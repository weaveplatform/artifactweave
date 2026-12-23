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
//     variable or wait for one, checked against a reviewed list that names,
//     for every such file, the steps that need an image and which one.
//   - Each partition job's docker build tags, the $CLIENTS guard around them
//     and the image variables of its acceptance step.
//
// # Outputs
//
//   - Test failures that name a job whose filter changed, a partition the
//     coverage or gate job does not wait for, a coverage upload allowed to be
//     empty, a scenario without its partition's tag, a partition that selects
//     no scenario, or a core scenario that runs the .NET client.
//   - Failures that name a scenario no full-run filter selects or two select,
//     a scenario that needs a client image its partition's job does not
//     build (issue 2673: untagged VCS scenarios waited ten minutes each in
//     acceptance-no-client-images, which builds none), a feature tagged
//     @client_images with no such scenario, or a harness file that reads or
//     waits for a client image without a reviewed step.
//   - With -v, the number of compiled scenarios in each partition.
//
// # References
//
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md.
//   - docs/testing/ci.md.
//   - https://github.com/weaveplatform/artifactweave/issues/705
//   - https://github.com/weaveplatform/artifactweave/issues/2667
//   - https://github.com/weaveplatform/artifactweave/issues/2673
//
// # Status
//
// Implemented P9b (issue 705); the core split by client images, issue 2667;
// the per-image check against each job's builds, issue 2673.
//
// # Testing
//
//   - TestUnitWorkflowAcceptancePartitions.
//   - TestUnitMatchFilterFollowsGodog.
package acceptancepartition
