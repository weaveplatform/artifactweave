// Package scim serves the SCIM endpoints: discovery and the user
// operations, with the group operations to follow.
//
// # Role
//
// access module, adapter layer (HTTP), below access/adapters/http.
//
// # Inputs
//
// SCIM requests from provisioning clients (plan P22, task 1), decoded by the
// generated strict server, and the SCIM contract of access/api.
//
// # Outputs
//
// SCIM responses in application/scim+json. Every handler admits the caller
// before it reads anything, so a refused caller does not learn whether a
// user exists; a request body's unknown members, a password among them, stop
// here. Errors leave in the SCIM error body (research 45 SR-04). The group
// operations still answer 501.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan: docs/implementation/plan.md#p22-scim-and-identity-lifecycle.
//   - Context map: the access row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Discovery (SCIM-02) and the user operations (SCIM-04) are implemented. The
// group operations follow in P22.
package scim
