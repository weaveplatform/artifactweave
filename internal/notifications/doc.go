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
// adapter at app composition. Module ownership (target layout, lines 318-321
// and 730-734):
//
//   - module.go: New(Deps), current guarded administration, Subscribe, Start
//     and Close, called by app.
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
//     tree", lines 85-104 and 317-323, and "Webhooks and events (P11, P13)",
//     lines 717-744.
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
// P21 OBS-01 to OBS-04 (#1766-#1769) add delivery, signing, test execution
// and troubleshooting, built from documentation, Jira and source; a JFrog
// trial (P19) compares them with live payloads.
//
// # Testing
//
// module_test.go checks construction without I/O and guard-before-credential-
// policy ordering, missing services and failure responses. The assembled HTTP
// and real SQLite/PostgreSQL suites are in test/server/notifications.
package notifications
