// Package authority decides what a caller may do with a release bundle v2
// version, from the caller's permissions on the version's storing
// repository.
//
// # Role
//
// releases module, core layer. A release bundle v2 is judged in the release
// bundle permission section, on its storing repository and the path of its
// manifest (decision 0046). The Lifecycle reads ask Allow, the lists
// AllowName, and the writes of later tickets AllowCurrent inside their
// transaction; Of fills the permissions a version's representation shows.
// The package imports access only through access/api.
//
// # Inputs
//
//   - The caller in the context: the decider the request was admitted with
//     (Allow, AllowName, Of), or the principal, rechecked (AllowCurrent).
//   - The version's key, or a storing repository and a bundle name.
//   - The Operation: Read, Annotate, Create, Promote, Distribute or Delete.
//   - Authority's contracts, the access module's Authenticator, Authorizer
//     and Projects.
//
// # Outputs
//
//   - Allow, AllowName and AllowCurrent: nil, or kernel.ErrForbidden for a
//     missing permission. AllowCurrent also answers kernel.ErrBadCredentials
//     when the user or token is gone and kernel.ErrUnauthenticated without a
//     caller.
//   - Current: the decider AllowCurrent would judge by, for a write with
//     more than one question, and AllowBy, which asks it one.
//   - Of: model.Permissions, what the caller may do beyond reading.
//
// # Invariants
//
//   - Every operation needs Read. Annotate also needs Annotate, Create
//     Write, Promote and Distribute Execute (the action the permission
//     model's "distribute" names) and Delete Delete. JFrog names a
//     "Promote" permission that no permission target or role has: captured
//     on JFrog 7.184.0, the action that promotes is the one that
//     distributes, and the permission to create a bundle does not promote
//     it (decision 79, as the owner replaced it). Rolling a promotion back
//     needs Promote and Delete, and deleting one needs Delete; the
//     lifecycle service asks for each. An operation that is none of the six
//     asks for no action, which every decider refuses.
//   - The question is always asked in the release bundle section, of the
//     storing repository as a local repository, on the manifest's path
//     <name>/<version>/release-bundle.json.evd. A federated storing
//     repository is judged as a local one, an artifactweave choice in
//     research 47's register. Permissions on v1's release-bundles
//     repository, or in the artifact section, grant nothing here.
//   - AllowName asks about the name's folder, which the evaluator also
//     admits for a caller permitted on a path below it: such a caller may
//     learn that the name exists, and each version is still judged by Allow.
//   - Authority judges the bundle only. Its caller checks the artifact
//     permissions of the sources (create), the targets (promote) and the
//     destination (distribute).
//   - AllowCurrent takes the project authority guard, then rechecks the
//     credential, then evaluates the permissions, and never reads the
//     request's decider: a permission or token removed after admission
//     refuses the write.
//
// # References
//
//   - Decision 0046: docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//   - Decision 0006:
//     docs/research/decisions/0006-authorization-native-permission-model.md.
//   - Research 47: docs/research/47-release-lifecycle.md, "Permissions" and
//     "Artifactweave choices".
//   - internal/evidence/core/authority, whose AllowCurrent this one follows.
//   - https://github.com/weaveplatform/artifactweave/issues/2834
//
// # Status
//
// Implemented P24: Operation and Authority (FND-02, #2834). No Lifecycle
// operation asks it yet; RB-02 onwards do.
//
// # Testing
//
//   - authority_test.go: TestUnitAuthorityOperations (each operation with
//     exactly its actions, without each, and with every action somewhere
//     else, through Allow and AllowCurrent), TestUnitAuthorityOf,
//     TestUnitAuthorityName, TestUnitAllowCurrentRereadsPermissions (a
//     permission removed, or granted, after the request was admitted, and a
//     user who has gone) and TestUnitAllowCurrentFailures (the guard, the
//     credential and the evaluation, in order, and each failure).
//   - internal/releases: TestUnitModuleAuthority, the module's authority
//     over the access module's services.
//   - The access module's evaluator tests:
//     TestUnitProjectRolesGrantReleaseBundleActions, a project role's bundle
//     actions through the real evaluator.
package authority
