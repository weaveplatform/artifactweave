// Package identitysync is the access module's half of Access Federation
// (issue #2003, decision 0025): it publishes every change to a federable
// identity entity to the bound accessapi.IdentityFeed inside the write's
// transaction, and applies changes another instance published, with that
// instance as the authority (accessapi.IdentityApplier).
//
// # Role
//
// access module, core layer. Publisher is a transaction middleware the
// composite metadata stores (app/adapters/sql and app/adapters/inmem) put
// around every root transaction; Applier is the IdentityApplier binding
// (access.IdentityApplierOf). The package imports the standard library, the
// kernel, access/api, core/model, core/port, core/project and artifacts/api.
//
// # Inputs
//
//   - The access adapters' reports of what a transaction changed
//     (port.IdentityChanged), gathered per root transaction in a
//     port.IdentityChanges installed by Publisher.Middleware. Producers sit
//     in the store adapters, not the services, so every write path is
//     covered: the services, the seed and bind paths, directory sync.
//   - The feed the composite store has bound (SetIdentityFeed), read when the
//     transaction begins.
//   - For Applier: changes, snapshots and reconcile requests from a peer.
//
// # Outputs
//
//   - One accessapi.IdentityChange per changed entity, carrying the entity's
//     final state in the transaction (State), or a delete when it is gone;
//     deletes first, then upserts in accessapi.IdentityEntities order.
//   - Entities written with their origin peer marked (port.OriginStore),
//     ErrIdentityConflict (with kernel.ErrConflict) for a local entity a
//     change would replace without Override, and ErrIdentityPending (with
//     kernel.ErrNotFound) for a change that names an entity not yet here.
//
// # Invariants
//
//   - A rolled-back transaction publishes nothing; a feed error rolls the
//     write back. With no feed bound nothing is gathered and writes behave
//     as before.
//   - Applier writes under port.QuietIdentityChanges, so what it applies is
//     never published again: no echo between instances.
//   - Payloads hold a user's PHC password hash and nothing else that
//     authenticates: no plaintext, JWT, signing key or sealed secret. Tokens
//     with a purpose (the encrypted password) are not federable.
//   - Login bookkeeping (last login, failed logins, last use of a token),
//     project storage quota and repository assignments stay each instance's
//     own and are kept on apply.
//   - A user's first-sign-in mark (FederatedUser.SignInPending; research
//     45, "First sign-in of a provisioned user") is stored as sent for a
//     user Apply creates. For a user already held it stays set only while
//     both the held copy and the incoming one carry it, so a mark cleared
//     on either side stays cleared and nothing a peer sends sets it again.
//   - Applier writes with port.WithAppliedFrom set to the sender, in Apply
//     and in Reconcile, so the lifecycle event this instance stages for an
//     applied deactivation, reactivation or deletion names the source
//     (research 45, SR-47). The quiet flag above does not silence that
//     report.
//   - Applying a user's transition to disabled, or a user's deletion,
//     deletes every token whose subject names the user in the applying
//     transaction, this instance's own included (research 45, SR-49). A
//     change that keeps a user disabled deletes none.
//   - A change Apply refuses or holds writes nothing; the refusal is found
//     before Apply opens its transaction, so it does not fail a caller's
//     transaction it would have joined.
//
// # References
//
//   - Decision 0025: docs/research/decisions/0025-platform-federation-and-topology.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md.
//   - Research 45: docs/research/45-scim-provisioning.md, "First sign-in of
//     a provisioned user" (SR-34).
//   - Plan: docs/implementation/plan.md, P14, epic AFED
//     (https://github.com/weaveplatform/artifactweave/issues/2000).
//   - https://github.com/weaveplatform/artifactweave/issues/2003
//
// # Status
//
// Implemented P14 (AFED-01): the feed, the payloads, the producers and the
// applier. AFED-03 (https://github.com/weaveplatform/artifactweave/issues/2006):
// an applied token record takes the applying source as its origin, the
// only origin whose imported keys verify it, and Keys lists what came from
// one source for the access stream's authoritative full sync, which
// federation/core/accessfed carries.
// The built-in admin and anonymous users (api.BuiltinUser) are each
// instance's own: never published, listed in a snapshot or applied.
//
// P22 LIFE-01a (#2689): a user's payload carries the first-sign-in mark.
// P22 LIFE-03a (#2692): Applier names its source to the lifecycle
// collector (port.WithAppliedFrom) and deletes the tokens held for a user
// it applies as disabled or deleted (port.DeleteUserTokens).
//
// A global environment rename travels as a delete and a create, so a
// target's repository assignments that name the old name are not renamed.
//
// # Testing
//
//   - publisher_test.go: TestUnitStoreWritesPublishEachChangedEntityOnce,
//     TestUnitTokenWritesPublishRecordsAlone,
//     TestUnitServiceWritePublishesOnce, TestUnitRolledBackWritePublishesNothing,
//     TestUnitNoFeedPublishesNothing and TestUnitPayloadsCarryNoSecrets.
//   - applier_test.go: snapshot copies, updates that keep the target's
//     bookkeeping, conflicts and override, held changes, malformed changes,
//     project and token sync, and reconcile;
//     TestUnitApplyKeepsClearedSignInPending and
//     TestUnitApplyUserExternalID.
//   - faults_test.go: TestUnitApplierSurfacesEveryStoreFailure.
//
// The tests run on the composite in-memory store; the composite store suite
// (app/storetest) covers transactional publish on SQLite and PostgreSQL, and
// TestAccSyncedProjectDeleteUnassignsRepositories (internal/app) the
// repositories a deleted project leaves, through the built application.
package identitysync
