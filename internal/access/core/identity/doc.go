// Package identity manages internal users and groups and the account
// policies (decision 0005): creation and replacement with hashed passwords,
// group membership and auto-join, the user lock and password expiration
// policies, locks and forced password changes. The legacy security API and
// Access v2 serve it in their own shapes.
//
// # Role
//
// access module, core layer: the identity service. The legacy security API
// handlers (/artifactory/api/security/users, groups, locks and policies) and
// the Access v2 user and group handlers in access/adapters/http build a
// Service over the configured store and call it; other modules reach users and
// groups only through access/api. The package imports the standard library,
// the kernel, platform/settings, and the module's core/authn (the password
// hash and the lock and expiration policy reads), core/model, core/port and
// core/project (project-assignment cleanup on deletion).
//
// # Inputs
//
//   - Service: a Store (the access ports with their unit of work, and the
//     settings store), which the metadata store satisfies; the password
//     hash cost; a clock.
//   - Users and groups in model form with clear-text passwords, partial
//     updates (UserPatch, GroupPatch), membership add and remove lists, and
//     the lock, expiration, password and Access lock policies.
//
// # Outputs
//
//   - Users and groups in the access stores, with argon2id password hashes
//     and the auto-join groups a new user joins; the policies in the
//     settings store; locks cleared, passwords expired and the encrypted
//     passwords that follow a changed password revoked.
//   - CheckSecurityPolicy and SetSecurityPolicy (security_policy.go): the
//     descriptor's baseline security policy, checked by the account
//     policies' rules and written as their four settings in one guarded
//     transaction that also unlocks every user when locking is turned off.
//     A refusal is an *accessapi.SecurityPolicyInvalid naming the
//     descriptor's section; store errors come back unwrapped.
//   - SetUserActive and DeleteUser: on the transition to disabled, and on
//     delete, the user's tokens deleted in the same transaction, and
//     Service.EndSessions queued for the commit of the outermost transaction
//     (research 45, "Deactivation, deletion and membership change").
//   - ErrInvalid (with ErrProtected for a change to a built-in principal)
//     and ErrExists for a refused request; store errors, kernel.ErrNotFound
//     among them, come back for the handlers to map. The service words an
//     unknown group in a user write, and an unknown member in a legacy group
//     write, itself ("Group 'x' does not exist"), so the answer is the same
//     on every store (#1433).
//
// # Invariants
//
// P11 EVT-02 delegates failed-password counting to core/login, which commits
// a new account lock and its typed event atomically. Best-effort authentication
// refusals are preserved after that transaction returns. Store also supplies
// public instance identity and the event stream for this producer.
//
//   - A change that takes several store calls runs in one transaction of
//     the Store, so a write that fails part way leaves nothing behind.
//   - Deletion removes the principal's direct project assignments in that
//     same transaction. Cleanup takes the project guard before identity
//     rows, so a concurrent assignment cannot outlive deletion or pass to
//     a recreated identity. Same-name users and groups remain independent.
//   - Every user name a method is given is folded (model.FoldUsername)
//     before it reaches a store, so the stores hold lower-case names only and
//     BOB names bob everywhere (#1432). A user row stored in mixed case
//     before that rule is not rewritten: the preview has no data upgrades,
//     so it is no longer reached by name, and is recreated under the
//     lower-case name instead.
//   - The last administrator cannot be deleted or demoted, and the seeded
//     admin and anonymous users cannot be deleted.
//   - A changed or expired password revokes the user's encrypted password,
//     so a value issued for the old password stops working.
//   - Tokens are deleted only on the transition to disabled and on delete,
//     never by a write that leaves the status as it was or enables the
//     user, and enabling restores none. EndSessions runs once, after the
//     outermost transaction commits, and never for a write that rolls
//     back: the sessions it ends are memory and cannot roll back.
//
// # References
//
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md.
//   - Decision 0019: docs/research/decisions/0019-human-authentication-tiers.md
//     (internal users and passwords are the first tier).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     (modules reach each other through api packages; module stores).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (core/identity) and "Package mapping" (the package
//     mapping row).
//   - Plan: docs/implementation/plan.md#p4-identity-and-authorization and
//     #p9d-modular-monolith-migration, epic ACC
//     (https://github.com/weaveplatform/artifactweave/issues/940).
//   - https://github.com/weaveplatform/artifactweave/issues/1065
//
// # Status
//
// Implemented P4: the legacy security API's users, groups and policies
// (pull request 97), Access v2 users and groups and the password policy
// (pull request 105), the encrypted password tied to the password (pull
// request 108), the Access user lock policy (pull request 242), the legacy
// password endpoints (pull request 466) and login suspension, filters and
// limits (pull request 470). Moved here in P9d, where Service takes Store.
// Access v2's create or replace of a group (ReplaceGroup) came with issue
// 1200, its LDAP import (ImportGroup) with LDAP-03 (#1834), and the user name rule and the service's wording of an unknown group
// or member with issues 1432 and 1433. The descriptor's security policy
// check and write (security_policy.go) moved here from the module root
// (DRIFT-03f). P22 LIFE-02 (#2691) added the token deletion on
// deactivation and the EndSessions field. P19 (#2880) added ProvisionUser,
// SCIM's create of a user who may have no email, and the user's ExternalID,
// which only a SCIM write sets and a legacy replacement keeps.
//
// # Testing
//
//   - active_test.go: TestUnitSetUserActive and
//     TestUnitDeactivateRevokesOnTransitionOnly (which writes delete
//     tokens, and when EndSessions runs).
//   - identity_test.go: TestUnitPutUser, TestUnitPatchUser,
//     TestUnitUserWritesKeepExternalID,
//     TestUnitLastAdminAndDeletion, TestUnitGroups, TestUnitLocksAndExpiry,
//     TestUnitPolicies, TestUnitAccessLockPolicy,
//     TestUnitEncryptedPasswordFollowsThePassword, TestUnitChangePassword
//     and TestUnitChangePasswordRaces.
//   - access_test.go: TestUnitCreateOnly, TestUnitMemberships,
//     TestUnitPasswordPolicyRules, TestUnitBulkPasswordExpiry,
//     TestUnitBulkExpiryRevokesEncryptedPasswords and
//     TestUnitAccessStoreFailures.
//   - fault_test.go: TestUnitStoreFailures and
//     TestUnitAccessLockPolicyStoreFailures.
//   - replace_group_test.go: TestUnitReplaceGroupCreates,
//     TestUnitReplaceGroupResetsEachField, TestUnitReplaceGroupSetsEachField,
//     TestUnitReplaceGroupRefusals and TestUnitReplaceGroupOneTransaction.
//   - import_group_test.go: TestUnitImportGroup and
//     TestUnitImportGroupStoreFailures (Create a Group's LDAP import).
//   - username_test.go: TestUnitUsernamesFold, TestUnitUsernameTokensRevoked,
//     TestUnitUnknownGroupOrMember and TestUnitUnknownGroupStoreFailures
//     (user names in any case, and the service's wording of an unknown group
//     or member, #1432 and #1433).
//   - project_membership_test.go: user/group deletion and recreation clear
//     assignments across projects, preserve the other principal type and
//     rotate only affected project policies.
//   - security_policy_test.go: TestUnitCheckSecurityPolicy (the default
//     attempts and each section's refusal) and TestUnitSetSecurityPolicy
//     (the settings as checked, the unlock in the same transaction, and
//     every store failure unwrapped with nothing kept).
//
// The tests run on the metadata store's in-memory store, seeded with the
// built-in principals through a stand-in for the artifacts module's
// repositories (repositories_test.go).
package identity
