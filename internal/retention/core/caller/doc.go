// Package caller refreshes who is acting on retention and answers what that
// caller may administer.
//
// # Role
//
// Retention core. One Policy value answers the cleanup policies, the archive
// policies and runs, and the restore rules, so it lives beside those three
// packages and imports none of them; each keeps accepting its own interface.
//
// # Inputs
//
// The request's principal or a credential reference a run saved, the access
// module's project guard, authenticator and authorizer, and the store's unit
// of work.
//
// # Outputs
//
// Policy: the refreshed principal's name, credential reference, token
// expiry, project administration and repository read and delete permission.
// Service evaluates it under the project guard, for the signed-in caller
// (Archive, Cleanup, ArchiveRun) or for a saved credential (ArchiveRun,
// RestoreCleanup, Current). A credential that no longer authenticates
// answers kernel.ErrBadCredentials, and one without a decider
// kernel.ErrForbidden.
//
// # References
//
//   - Layout: docs/implementation/repo-layout.md, "Where new code goes".
//   - Decision 0010: docs/research/decisions/0010-retention-trash-and-gc.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// Implemented in P11 and P16; moved here from the module root (DRIFT-03c).
package caller
