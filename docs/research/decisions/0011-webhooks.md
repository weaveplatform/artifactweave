# 0011: Webhooks

Status: Proposed

Implementation status (2026-12-17): **implemented in P11 (Done 2026-11-23)** ([build status](../../implementation/plan.md#build-status)). Subscription administration is available. Delivery, testing and troubleshooting are implemented from documentation, Jira and source ([#1766](https://github.com/weaveplatform/artifactweave/issues/1766)–[#1769](https://github.com/weaveplatform/artifactweave/issues/1769)); the [I] items below wait for a live comparison on [#216](https://github.com/weaveplatform/artifactweave/issues/216).

Checked against: Artifactory 7.161.32

## Context

Artifactory's Event API exposes subscriptions over domains (artifact, artifact property,
docker, build, user and the lifecycle domains) with event types, criteria, and two handler
types: a plain webhook with an optional signing secret and custom headers, and a custom
webhook with a templated payload and named secrets. The `jfrog/artifactory` Terraform
provider has one resource per domain and handler type (24 in total) and validates event
type names client-side. From SaaS 7.172.1 ([release notes](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71721-saas)) the two GET subscription endpoints no longer
return a webhook's signing secret: `secret` is empty and a boolean `secret_configured` says
whether one is set. Self-managed 7.161.32 does not have this yet; artifactweave follows it
when webhooks are built, since it only removes a secret from a read.

## Decision

The `/event/api/v1/subscriptions` API uses the documented domains,
event types, criteria and both handler types from
[07-webhooks-retention-projects](../07-webhooks-retention-projects.md). Event type names
are stored and echoed verbatim. The custom handler renders its URL, payload and
header values with Go `text/template` and the documented functions (`{{.data.x}}`,
`{{json .data}}`, `{{yaml .data}}`, `{{.secrets.name}}`, `{{.userContext.id}}`). The
template roots are `domain`, `event_type`, `data`, `subscription_key`, `jpd_origin`,
`source`, `userContext` and `secrets`, and a missing key renders `<no value>`
([RTFACT-29750](https://jfrog.atlassian.net/browse/RTFACT-29750),
[RTFACT-29754](https://jfrog.atlassian.net/browse/RTFACT-29754)) [J].
`PUT /event/api/v1/subscriptions/{key}/secrets/{name}` replaces one named secret of a
custom handler and answers 204 [I]. Secrets are sealed
([0017](0017-sealed-columns-and-master-key.md)) and redacted on read, with the documented
update semantics (omit keeps, a value rotates, an empty string wipes).

**Phase allocation (2026-11-19):** P11 owns subscription CRUD, both handler
configurations, criteria/template validation, sealed secrets and redacted reads. P19a
owns the execution contract after P19 observations: serialization, authentication/signing,
actor context, actual handler delivery, test and troubleshooting. P11 completes against
its administrative and event-foundation exits without awaiting that phase.

**Delivery (2026-12-17, [#1767](https://github.com/weaveplatform/artifactweave/issues/1767)).**
A subscription's handler is sent every committed event of its domain and event types that
its criteria select, after the change commits and asynchronously
(`internal/notifications/core/delivery`). Each subscription keeps its own queue and sends
its events in commit order; a failing receiver delays only its own subscription. An event
is tried up to `webhooks.retry_count` times (5), `webhooks.retry_wait` apart (10s), each
try bounded by `webhooks.timeout` (30s), the defaults of JFrog's event service
([system YAML](https://docs.jfrog.com/installation/docs/artifactory-system-yaml.md)) [D].
A 2xx answer is success; a 5xx answer or a request that could not be sent is retried [D];
other answers end the event. Redirects are never followed ([DV-219](../../implementation/deviations.md#api-behaviour)).
Loopback, private and link-local targets are refused unless
`webhooks.allow_private_targets` is set, as JFrog's `event.security.blacklist` does [D]. The predefined body is the documented
envelope (`domain`, `event_type`, `data`, `subscription_key`, `jpd_origin`, `source`,
`userContext`) with `Content-Type: application/json` [D];
[`deliverytest`](../../../internal/notifications/core/delivery/deliverytest) holds one
fixture per documented domain, each citing its page and listing its [I] items.

Signing: `X-JFrog-Event-Auth` carries the raw secret when `use_secret_for_signing` is off
([Predefined Webhooks](https://docs.jfrog.com/integrations/docs/predefined-webhooks.md),
step 12) [D], and the lowercase hex HMAC-SHA256 of the exact body bytes when it is on, the
value the documented `openssl sha256 -hmac` check prints [D]. That the signature travels in
the same header is **[I]**: no JFrog page names the header for the signed mode, and one
third-party receiver checks it there.

With troubleshooting enabled, each failed event handling, and every handling of a
subscription with `debug`, leaves one record, readable through
`/event/api/v1/troubleshooting` as newline-separated JSON in the documented record shape
([webhooks troubleshooting](https://docs.jfrog.com/integrations/docs/webhooks-troubleshooting.md)) [D];
secrets in the recorded request are masked. Troubleshooting is off by default, as a self-managed
platform ships `event.webhooks.troubleshooting.enabled: false`
([system YAML](https://docs.jfrog.com/installation/docs/artifactory-system-yaml.md)) [D], and
`webhooks.troubleshooting_enabled` turns it on (owner decision, 2026-12-17). Off, no record is kept and
every troubleshooting read, after the caller is authorized, answers 200 with no record and ends [I].
The `webhooks.*` keys keep this configuration file's snake_case names rather than JFrog's
`retryCount`/`retryWaitMillis`/`timeoutMillis` (owner decision, 2026-12-17). A handler with no
named proxy connects directly, not through the platform default proxy [I]. AppTrust's
`projectKey`, `applicationKeys` and `stages` criteria are stored and echoed but not matched:
nothing produces AppTrust events until P25, which owns matching them. `POST /event/api/v1/subscriptions/test` sends one
sample event once, without retry or record, and answers 200 when the receiver answered 2xx
and 400 otherwise [I]. The test and troubleshooting work belongs to
[#1768](https://github.com/weaveplatform/artifactweave/issues/1768) and the qualification to
[#1769](https://github.com/weaveplatform/artifactweave/issues/1769).

Events are emitted by the item, docker, build, user and repository services at the point
of the state change, never by HTTP handlers, so replication and future event consumers
share the same source. The repositories service stages `repository.created`,
`repository.updated` and `repository.deleted` (HOOK-06,
[#2261](https://github.com/weaveplatform/artifactweave/issues/2261)) in the change's
transaction for every caller except the first-start seed. They map to no webhook domain, since JFrog has none for
repositories; the workers' `AFTER_REPO_*` actions consume them
([0026](0026-workers-runtime.md)). An event carries no configuration body, with one
exception: `repository.updated` lists the changed fields with their old and new values, a
credential's masked as `***`, because `AFTER_REPO_UPDATE`'s `changeAttributes` cannot be
rebuilt once the previous configuration is gone.

## Rationale

Webhooks are the integration point CI systems depend on and the resource set the
Terraform provider is largest in; implementing the documented surface fully is cheaper
than explaining a subset. Emitting from services keeps the event stream complete whatever
the entry point.

**Alternatives considered:**
- *Workers (JFrog's serverless hooks)* in place of webhooks: Workers run user code on
  platform actions and are decided separately ([0026](0026-workers-runtime.md)); webhooks
  stay the integration point for external systems.

## Constraints

- P11 owns subscription administration and shared event foundations; #1766–#1769 add
  delivery; P19 compares the [I] items with a live instance. Domains whose products are not yet implemented produce no events until their owning phases land: P24/P25 supply Lifecycle
  and AppTrust producers, while P15 supplies release-bundle and Distribution events
  ([0023](0023-release-bundles-and-distribution.md), "Events as built", DIST-08). Those phases prove their committed
  producer events; #1769 qualifies the delivered producers through the transport, and later phases prove delivery
  through that existing transport; accepting a subscription alone does not complete
  an event domain ([capability roadmap](../../implementation/capability-roadmap.md)).
- Delivery order is per subscription, not global.

## Verification

- P11: subscription CRUD and event-type echo tests for every domain.
- #1767–#1769: delivery tests against a chi receiver with signing on and off, retries,
  order, the private-target block and the troubleshooting log
  (`TestAccWebhookDeliveryOverStores` on SQLite and PostgreSQL, real producer mutations
  checked against the `deliverytest` fixtures).
- P11: all 24 `artifactory_*_webhook` and `artifactory_*_custom_webhook` resources in the
  Terraform acceptance fixture.

## References

- [07-webhooks-retention-projects](../07-webhooks-retention-projects.md), webhooks section
- <https://docs.jfrog.com/integrations/docs/webhook-event-types>
- <https://docs.jfrog.com/integrations/reference/jfrog-platform-webhooks-api/llms.txt>
