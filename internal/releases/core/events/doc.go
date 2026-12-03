// Package events stages the releases module's typed producer events on the
// module event stream, in the transaction of the write each describes.
//
// # Role
//
// releases module, core layer: shared support for the bundle, distribution
// and receive services. The topics and payloads are releases/api's
// (events.go); the platform owns only their durable storage and the
// transaction's finalization (platform/outbox.Stage).
//
// # Inputs
//
// The owning write's context, with its transaction; the module's
// port.Store, whose Instance names the events' origin and whose Events is
// the stream; the transition's facts and time.
//
// # Outputs
//
//   - Metadata, the payload's version, time and public actor (the user
//     name, or the system's).
//   - Bundle, a version's name, version and project key.
//   - BundleKey (release_bundle:<name>:<version>) and TrackerKey
//     (distribution:<tracker>[:<edge>]), the readable entity keys, a digest
//     past the outbox's 1024-byte bound.
//   - Emit and EmitBundle, which stage one event.
//
// # Invariants
//
//   - An event is appended just before its transaction commits and rolls
//     back with it; outside a transaction Emit fails, which fails the
//     write rather than emitting early.
//   - Payloads never carry a signature, a key, a passphrase or manifest
//     bytes: the api types have no field for them.
//   - Each caller emits on the state change, not on the request, so a dry
//     run, a refusal and a redelivered entry or status stage nothing.
//
// # References
//
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md,
//     "Events".
//   - Decision 0011: docs/research/decisions/0011-webhooks.md.
//   - Research 07: docs/research/07-webhooks-retention-projects.md,
//     "Webhooks".
//   - https://github.com/weaveplatform/artifactweave/issues/2102
//
// # Status
//
// P15: DIST-08 (#2102) publishes the release_bundle, distribution,
// artifactory_release_bundle and destination events. Delivering them to
// receivers is P19a's (#1767).
//
// # Testing
//
// events_test.go covers the keys, the actor and a stage outside a
// transaction; the owning services' tests assert the committed topics and
// payloads, rollback, dry runs and redelivery, and payloads_test.go in the
// distribution package scans every payload for secret material.
package events
