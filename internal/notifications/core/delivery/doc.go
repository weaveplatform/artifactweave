// Package delivery sends committed module events to webhook subscriptions.
//
// # Role
//
// Notifications core service, after the workers.after-actions pattern: a
// durable event-bus consumer that runs inside each event's transaction and
// only records what is owed, and a work handler that sends outside any
// transaction. Facts decodes a producer event into the documented data
// object of its webhook domain; Matches applies a subscription's criteria;
// Origin.Build renders the request, predefined or custom; Transport sends
// it through platform/outbound; Service ties them to the store and queue.
//
// # Inputs
//
// The artifacts, access and releases modules' event payloads, by topic;
// subscriptions and their secrets from core/port; the webhooks.* settings
// (retry count, retry wait, timeout, private targets) the module passes in.
//
// # Outputs
//
// One HTTP request per try, with X-JFrog-Event-Auth carrying the raw
// secret or the hex HMAC-SHA256 of the body; one troubleshooting record per
// event handling that failed, or every handling of a debug subscription,
// in the documented record format; test deliveries with no record.
//
// # Invariants
//
// Each subscription's events are sent one at a time, oldest first; a
// failing receiver delays only its own subscription. An event is owed once
// per subscription, keyed by the bus's delivery key. A try is counted
// before it is sent and every write is fenced by the work lease, so a
// receiver sees an event at least once and at most its tries' worth.
// Redirects are never followed (DV-219). Errors and records never carry a
// secret: the auth header, secret values and rendered secrets are masked.
// Every topic delivers a pair the model accepts, and every pair the model
// accepts has one row in the capability inventory's webhook-events.json:
// its topic and delivery test, or its topic and a gap for the missing test,
// or a gap for the missing producer (TestUnitEveryWebhookEventHasAProducerOrAGap).
//
// # References
//
//   - docs/research/decisions/0011-webhooks.md.
//   - docs/research/07-webhooks-and-events.md.
//   - https://docs.jfrog.com/integrations/docs/webhook-event-types.md.
//   - https://docs.jfrog.com/integrations/docs/custom-webhooks.md.
//   - https://docs.jfrog.com/integrations/docs/webhooks-troubleshooting.md.
//   - https://github.com/weaveplatform/artifactweave/issues/1767.
//
// # Status
//
// P21 OBS-02 (#1767) delivers every domain that has a producer; the
// release_bundle_v2, artifact_lifecycle, xray, AppTrust and Curation
// domains have none yet and deliver nothing. P20 INV-09 (#2539) maps each
// accepted pair to its producer or to the gap of its owning phase in
// docs/implementation/capability-inventory/webhook-events.json.
package delivery
