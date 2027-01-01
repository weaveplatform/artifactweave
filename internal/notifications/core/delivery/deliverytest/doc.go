// Package deliverytest holds the webhook payload fixtures and the verifier
// a receiver uses to check what artifactweave sends.
//
// # Role
//
// Test support for notifications delivery (#1766): the unit tests, the
// application acceptance tests and the chi qualification receiver check
// real payloads against the same fixtures.
//
// # Inputs
//
// testdata/*.json, built from JFrog's public documentation, release notes,
// Jira and the 7.161.26 source; no live server was captured. Each names
// its page and the page's updatedAt, the event types it covers, and what
// it infers ([I]).
//
// # Outputs
//
// Fixtures and For return them; Shape compares a payload's field names,
// their order and their JSON types with a fixture's, never its values;
// Verify checks an X-JFrog-Event-Auth value in constant time.
//
// # Invariants
//
// Values in the fixtures are artifactweave's own: only the names, the
// order and the types are the documented contract.
//
// # References
//
//   - https://docs.jfrog.com/integrations/docs/webhook-event-types.md.
//   - https://docs.jfrog.com/integrations/docs/predefined-webhooks.md.
//   - https://github.com/weaveplatform/artifactweave/issues/1766.
//
// # Status
//
// P19a OBS-01 (#1766). A JFrog trial (P19) compares the fixtures with
// captured payloads and settles their [I] items.
package deliverytest
