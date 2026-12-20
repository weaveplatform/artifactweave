// Command citestselection selects the safe CI test profile for a pull
// request. Uncertain input always receives the full profile.
//
// # Role
//
// Command, with the repository tooling under tools/: not part of the server
// binary, and it keeps its path through the modular-monolith migration. The
// impact job of the quality gate (.github/workflows/quality-gate.yml) runs it
// to plan the other jobs, and the affected-coverage job runs it again with
// -check-coverage.
//
// # Inputs
//
//   - The pull request's base and head commits (-base, -head), whether it is
//     the release-please pull request (-release-pr) and whether it carries
//     the ci:full label (-full-override).
//   - test_ownership.json, embedded in the binary: the reviewed owner of
//     every directory with server tests.
//   - The TestUnit and TestAcc tests it finds in the source under api/,
//     internal/, pkg/, test/ and tools/, and the source import
//     graph, which adds the packages that import a changed one.
//   - With -check-coverage and -packages: a merged coverage directory and the
//     changed production packages.
//
// # Outputs
//
//   - The profile (full, format, deployment or docs) and the reason for it,
//     with the selected unit packages, acceptance tags and native clients,
//     and whether the three multi-instance jobs run: on every
//     full run and for test/peers and the federation module (peers.go),
//     written to the GitHub Actions output and step summary files
//     (-github-output, -summary). test/peers is left out of the package
//     lanes, as test/acceptance and test/platform are.
//   - With -selection-json, the selected Go test names and packages as JSON.
//   - With -check-coverage, a failure when a changed production package is
//     missing from the same run's coverage or below 90% of its statements.
//
// # References
//
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md.
//   - docs/testing/ci.md.
//   - docs/testing/server-test-ownership.md: how CI selection gives the
//     package an owner.
//   - https://github.com/weaveplatform/artifactweave/issues/673
//   - https://github.com/weaveplatform/artifactweave/issues/951
//
// # Status
//
// Implemented P9b (issue 673); P9d added the module layout's packages and
// the split test packages (issue 951); P13 the multi-instance lane (issue
// 1924). P18 verifies the full-profile release image job (issue 2359) and
// records the outbound CRL wiring tests under shared app ownership (issue 2370).
// REC-04 (#2358) checks that the peer jobs partition all tests and that
// the required gates enforce their results and coverage contributions.
// CI-PEERS (#2574) splits the rest of the suite into a third job and checks
// that each top-level test runs in exactly one peer job.
package main
