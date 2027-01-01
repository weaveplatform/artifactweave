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
// Identity decides which Origin a delivery reports.
//
// # Inputs
//
// The artifacts, access and releases modules' event payloads, by topic;
// subscriptions and their secrets from core/port; the webhooks.* settings
// (retry count, retry wait, timeout, private targets) the module passes in;
// the configured platform URL and the instance id or the instance store it
// is read from, which Identity holds.
//
// # Outputs
//
// One HTTP request per try, with X-JFrog-Event-Auth carrying the raw
// secret or the hex HMAC-SHA256 of the body; one troubleshooting record per
// event handling that failed, or every handling of a debug subscription,
// in the documented record format; test deliveries with no record.
// Identity.Origin answers the configured platform URL as jpd_origin and the
// instance id, ensured in the instance store when none was configured; no
// store to read it from is kernel.ErrStore.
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
// Every topic delivers a pair the model accepts
// (TestUnitEveryTopicDeliversAnAcceptedPair), and the access module's
// user.deactivated, user.reactivated, user.deleted and group.changed deliver nothing
// (TestUnitIdentityLifecycleTopicsAreInternal).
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
// P19a OBS-02 (#1767) delivers every domain that has a producer; the
// artifact_lifecycle, xray, AppTrust and Curation domains have none yet
// and deliver nothing. PRO-04 (#2848) added release_bundle_v2 and
// release_bundle_v2_promotion (TestUnitMatchesReleaseBundleV2 and
// TestUnitMatchesReleaseBundleV2Promotion; internal/app's
// TestAccWebhookReleaseBundleV2 suites deliver them from the real
// producers). Identity moved here from the module root (DRIFT-03g).
package delivery
