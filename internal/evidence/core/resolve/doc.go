// Package resolve finds the stored file that a package version, a build
// run or the id of a reserved entity type stands for.
//
// # Role
//
// evidence module, core layer. Evidence is always about one stored file.
// The service, which writes, and the Reader, which answers queries, must
// take one name to one file, so both ask here.
//
// # Inputs
//
// The artifacts module's EvidenceFiles, LeadFiles and BuildSubjects, and a
// context that carries the caller's permission decider.
//
// # Outputs
//
// Subjects, with Package, Build, Reserved and BuildRepository; ErrUnserved.
//
// # Invariants
//
//   - A name that has no file, and one whose file the lead file or build
//     lookup may not show the caller, are both kernel.ErrNotFound.
//   - Nothing here checks the caller's right on the file returned: the
//     service asks its authority, and the Reader checks each record.
//   - Nothing is fetched from an upstream.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Artifactweave choices".
//   - https://github.com/weaveplatform/artifactweave/issues/2774
//
// # Status
//
// P23 EVD-06 (#2774).
//
// # Testing
//
// resolve_test.go: TestUnitSubjects. test/server/evidence:
// TestAccEntityReservedTypesShareEvidence and TestAccEntityQuery, over the
// real artifacts module on both databases.
package resolve
