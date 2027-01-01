// Package webhook manages guarded subscription configuration and safe read views.
//
// # Role
//
// Notifications core service over core/port. It separates presence-aware secret
// writes from the complete models stored by the sealed SQL adapter. HTTP
// adapters convert their generated request models explicitly and supply current
// authorization and subscription/criteria validation in their enclosing unit of
// work. Administration also tests a subscription through core/delivery,
// replaces one named secret, and reads troubleshooting records. Authority
// decides which subscriptions a caller may manage.
//
// # Inputs
//
// Input contains replacement subscription settings and handler configuration.
// A nil secret value keeps an existing value, a nonempty value replaces it and
// an explicitly empty value wipes it. A custom handler's named-secret list is
// a replacement set: omitted names are removed, including an empty list.
// Authority takes the three access contracts it asks, as the interfaces
// ProjectGuard, CurrentCredential and CurrentPermissions, and the configured
// platform URL.
//
// # Outputs
//
// Service Create, Update, Get and List return View values whose handler types
// contain no private secret value. Views are inputs to the HTTP adapter's wire
// conversions; they are not the privileged storage model. The whole-model
// WebhookStore remains available internally to later delivery execution.
// Authority.Current returns the caller's Policy for one action: it
// authenticates the caller, refuses with ErrAuthorityUnavailable while an
// access contract is missing, takes the project guard, re-reads the
// credential and evaluates the current permissions, in that order. The
// module root binds it as Administration.Authorize.
//
// # Invariants
//
// Secret merge and whole-model replacement share the caller's transaction.
// A handler-type change never inherits the old type's secrets. A listed custom
// secret keeps its value only by the same name in the same handler type.
// Errors never include secret values. The SQL adapter retains its existing
// sealing purpose and handler-index/name identity.
// This package shapes no HTTP error: ErrAuthorityUnavailable is returned
// unwrapped, and the module root's binding alone converts it for a client.
//
// # References
//
//   - docs/research/decisions/0011-webhooks.md.
//   - docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - docs/research/decisions/0044-modular-monolith-migration.md.
//   - api/src/event/paths-webhooks.yaml.
//   - https://github.com/weaveplatform/artifactweave/issues/1752.
//
// # Status
//
// P11 WEB-01 supplies secret handling for WEB-02 subscription administration.
// WEB-02 adds transactional authorization and criteria/template validation.
// P19a adds the yaml template function, the AppTrust event names, the secret
// update and the test and troubleshooting reads (#1767, #1768).
// Authority, its policy and ErrAuthorityUnavailable moved here from the
// module root (DRIFT-03g).
package webhook
