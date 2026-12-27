// Package lifecycle stages the durable events of a user's deactivation,
// reactivation and deletion, and of a group's change.
//
// # Role
//
// Access module, core layer. Stager is the one place the events are staged:
// a root-transaction middleware over what the user and group stores report,
// so every writer of a user, a group or a membership is covered without
// staging anything itself.
//
// # Inputs
//
//   - The reports the stores make inside a write's transaction
//     (port.UserStatusChanged, port.UserDeleted, port.GroupWritten,
//     port.MembersChanged), each with the origin of a change being applied
//     from another instance (port.WithAppliedFrom). A write under
//     port.QuietLifecycleChanges, which is the seed's alone, reports none.
//   - The caller of the root transaction, for the event's actor
//     (outbox.ActorFrom).
//
// # Outputs
//
// One module event per user a root transaction changed, staged in that
// transaction and keyed by the user name (api.UserLifecycleEvent):
// user.deactivated for a user that became disabled, user.reactivated for
// one that left disabled for enabled, user.deleted for one deleted. And one
// group.changed per group it changed, keyed by the group name
// (api.GroupChangedEvent): the change and the user names added and removed.
//
// # Invariants
//
//   - The events commit with the write or not at all: a rolled-back
//     transaction stages nothing, and a staging failure fails the
//     transaction.
//   - One transaction stages a user's net change: disabled and enabled
//     again is nothing, disabled and then deleted is the deletion.
//   - A write that leaves the status as it was stages nothing, and so do a
//     create, a lock and an unlock; a lock has user.locked, staged by
//     access/core/login.
//   - AppliedFrom names the instance whose change an applied write carried
//     and is empty for a write that started here. It comes from the
//     collector entry, never from the middleware's own context, which is
//     the root's and does not see what the applier set.
//   - One transaction stages a group's net change, by the rules of
//     port.LifecycleChanges.Groups; a write that stores what is stored
//     stages nothing.
//   - A group.changed payload encodes under three quarters of
//     outbox.MaxEventPayload: boundMembers drops names from the end of
//     Removed, then of Added, and sets Truncated; the counts stay true. An
//     event over the outbox bound would fail its write, so a large group
//     would otherwise be unwritable.
//   - A user payload holds the user name and the actor: no email, group
//     list, token id or secret. A group payload holds the group name, the
//     change, user names and the actor, and nothing else of either.
//   - Imports: the standard library, kernel, platform/tx, platform/outbox,
//     platform/instance, access/api, core/model and core/port.
//
// # References
//
//   - docs/research/45-scim-provisioning.md, "Events and federation"
//     (SR-45 to SR-48 and SR-50 to SR-54; P22 owner decision 51, P22
//     rulings R12, R24, R25 and R26).
//   - docs/research/decisions/0011-webhooks.md: these topics are not webhook
//     event types.
//
// # Status
//
// P22 LIFE-03a (#2692): the three user events. Internal producer; nothing
// consumes the topics yet and the notifications module delivers none of
// them. P22 LIFE-03b (#2693): group.changed, with its payload bound.
//
// # Testing
//
// The unit tests run the stager as the composite in-memory store installs
// it; group_test.go holds the group event's (netting, the payload bound, no
// secrets). access/adapters/storetest's LifecycleReports proves what the stores
// report, and internal/app/storetest's UserLifecycleStaged that the
// composite stores install the stager.
package lifecycle
