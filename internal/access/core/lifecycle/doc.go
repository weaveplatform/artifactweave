// Package lifecycle stages the durable events of a user's deactivation,
// reactivation and deletion.
//
// # Role
//
// Access module, core layer. Stager is the one place the events are staged:
// a root-transaction middleware over what the user stores report, so every
// writer of a user is covered without staging anything itself.
//
// # Inputs
//
//   - The reports the user stores make inside a write's transaction
//     (port.UserStatusChanged, port.UserDeleted), each with the origin of a
//     change being applied from another instance (port.WithAppliedFrom).
//   - The caller of the root transaction, for the event's actor
//     (outbox.ActorFrom).
//
// # Outputs
//
// One module event per user a root transaction changed, staged in that
// transaction and keyed by the user name (api.UserLifecycleEvent):
// user.deactivated for a user that became disabled, user.reactivated for
// one that left disabled for enabled, user.deleted for one deleted.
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
//   - A payload holds the user name and the actor: no email, group list,
//     token id or secret.
//   - Imports: the standard library, kernel, platform/tx, platform/outbox,
//     platform/instance, access/api, core/model and core/port.
//
// # References
//
//   - docs/research/45-scim-provisioning.md, "Events and federation"
//     (SR-45 to SR-48; P22 owner decision 51, P22 rulings R12 and R26).
//   - docs/research/decisions/0011-webhooks.md: these topics are not webhook
//     event types.
//
// # Status
//
// P22 LIFE-03a (#2692): the three user events. Internal producer; nothing
// consumes the topics yet and the notifications module delivers none of
// them.
//
// # Testing
//
// The unit tests run the stager as the composite in-memory store installs
// it. access/adapters/storetest's LifecycleReports proves what the stores
// report, and internal/app/storetest's UserLifecycleStaged that the
// composite stores install the stager.
package lifecycle
