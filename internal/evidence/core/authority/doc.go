// Package authority decides who may create, read or revoke evidence, from
// the caller's permissions on the evidence's subject.
//
// # Role
//
// evidence module, core layer. Evidence has no permission section of its
// own: it reuses the artifact permissions of its subject, and the build
// permissions for a build's document (decision 0006). The reader asks Allow
// for each record; the write operations of later tickets ask AllowCurrent
// inside their transaction. The package imports access only through
// access/api.
//
// # Inputs
//
//   - The caller in the context: the decider the request was admitted with
//     (Allow), or the principal, rechecked (AllowCurrent).
//   - The subject: its permission section, its repository with its class,
//     and its path, never the signed document's.
//   - The Operation: Create, Read or Revoke.
//   - Authority's contracts, the access module's Authenticator, Authorizer
//     and Projects.
//
// # Outputs
//
//   - Allow and AllowCurrent: nil, or kernel.ErrForbidden for a missing
//     permission. AllowCurrent also answers kernel.ErrBadCredentials when
//     the user or token is gone and kernel.ErrUnauthenticated without a
//     caller.
//   - Resource: the permission section of a subject type.
//
// # Invariants
//
//   - Create needs Read and Annotate, Read needs Read, Revoke needs Read and
//     Delete. An operation that is none of the three asks for no action,
//     which every decider refuses.
//   - AllowCurrent takes the project authority guard, then rechecks the
//     credential, then evaluates the permissions, the order of
//     itemkit.Kit.CurrentAccess, and never reads the request's decider: a
//     permission or token removed after admission refuses the write.
//   - A stored verdict or key alias is never an input: authority is the
//     caller's permissions alone.
//
// # References
//
//   - Decision 0006: docs/research/decisions/0006-permissions.md.
//   - Research 46: docs/research/46-evidence.md, "Permissions".
//   - internal/artifacts/adapters/http/itemkit/publication.go (CurrentAccess,
//     whose order AllowCurrent follows) and internal/artifacts/adapters/http/
//     builds.go (buildAccess, the build section).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Adding a new
//     business domain: Evidence (P23)".
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//
// # Status
//
// Implemented P23: Operation, Authority and Resource (FND-02, #2762). P24
// PRO-03 (#2847): evidence about a release bundle needs rights on the bundle.
//
// # Testing
//
//   - authority_test.go: TestUnitEvidenceAuthority (each operation with and
//     without each of its permissions, on the subject path and in the
//     subject's section, through Allow and AllowCurrent) and
//     TestUnitEvidenceAuthorityCurrentOrder (the guard, the credential and
//     the evaluation, in order, and each failure).
//   - test/server/evidence: TestAccEvidenceAuthorityIsCurrent, with the real
//     access module on both databases.
package authority
