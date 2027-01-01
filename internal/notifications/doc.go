// Package notifications is the module root for the webhook catalogue,
// subscription administration and delivery.
//
// # Role
//
// notifications module, module root. Only app imports a module root; other
// modules reach notifications through notifications/api (decision 0044,
// dependency rules). core/webhook supplies presence-aware secret updates and
// safe views over the module's ports and store adapters; core/delivery sends
// committed module events to subscriptions. New builds guarded subscription
// administration and delivery; app composes its Subscriptions into the Event
// HTTP partial (decision 0044, composition and HTTP), subscribes it to the
// event bus and starts and stops its delivery queue.
//
// # Inputs
//
// Deps supplies the shared store, access and repository APIs, the configured
// platform URL, the instance id, the work queue table, the webhooks.*
// settings, the TLS revocation set and the proxy resolver. core/webhook accepts replacement configuration with omitted,
// empty and replacement secret values kept distinct.
//
// # Outputs
//
// core/webhook returns detached, nonsecret views. adapters/http converts handler
// inputs and generated read variants. The module supplies Subscriptions to its
// adapter at app composition. Module ownership (target layout, "Full package
// tree" and "Webhooks and events (P11, P13)"):
//
//   - module.go: New(Deps), Subscribe, Start and Close, called by app, and
//     the two bindings New hands the cores: currentPolicy over core/webhook's
//     Authority and origin over core/delivery's Identity.
//   - core/webhook: who may manage which subscription (Authority), besides
//     the guarded administration itself.
//   - core/delivery: the catalogue of module topics by webhook domain, the
//     documented payloads, criteria matching, rendering and signing, the
//     outbound transport, the ordered delivery queue with its retries, and
//     the troubleshooting record. Its deliverytest holds the fixtures.
//
// # References
//
//   - Context map, notifications row, as
//     https://github.com/weaveplatform/artifactweave/issues/958 records it:
//     owns the webhook catalogue, criteria, signing and delivery; phases P11.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Webhooks and events (P11, P13)".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders" and "Composition and HTTP".
//   - Decision 0011: docs/research/decisions/0011-webhooks.md.
//   - Plan:
//     docs/implementation/plan.md#p11-projects-webhooks-retention-replication.
//
// # Status
//
// P11 WEB-01/WEB-02 supply safe secret handling and protected subscription CRUD.
// P19a OBS-01 to OBS-04 (#1766-#1769) add delivery, signing, test execution
// and troubleshooting, built from documentation, Jira and source; a JFrog
// trial (P19) compares them with live payloads.
//
// DRIFT-03g (#2706): the root's rules moved to core: the webhook access
// policy to core/webhook and the payload identity to core/delivery. One
// conversion stays in currentPolicy, under an exemption of the layout guard:
// core/webhook's ErrAuthorityUnavailable becomes apierror.ErrNotImplemented,
// the answer for a capability whose access contracts are not wired.
//
// # Testing
//
// module_test.go checks construction without I/O and, through the bindings,
// guard-before-credential-policy ordering, missing services (answered as
// apierror.ErrNotImplemented) and failure responses; core/webhook tests the
// same sequence on Authority itself. module_delivery_test.go checks the
// queue's lifecycle, the bound payload identity and the fixed retry wait.
// The assembled HTTP and real SQLite/PostgreSQL suites are in
// test/server/notifications.
package notifications
