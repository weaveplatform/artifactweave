// Package events captures the artifacts module's typed durable transition
// facts without binding them to a vendor webhook representation.
//
// # Role
//
// Module-owned shared support for item, registry and build mutations. Topics
// and payloads are published by artifacts/api; platform owns only their opaque
// durable storage and transaction finalization.
//
// # Inputs
//
// The owning mutation's context, typed immutable facts, time, public instance
// identity and a secret-free repository context projection.
//
// # Outputs
//
// Sanitized outcome/actor metadata, descriptive repository/item snapshots,
// bounded unambiguous entity keys and transaction-staged events. Three write
// markers ride the mutation's context: WithRemote/IsRemote, a federated
// member's change applied here, which the item feed does not report back;
// WithBundleWrite/IsBundleWrite, a write release bundle signing or
// distribution places through artifacts/api.BundleItems, which the
// releasebundles format admits and an edge's read-only rule lets through,
// and which the feed and events report as any local change; and
// WithServerWrite/IsServerWrite, a write the server makes of its own (a
// build-info document, a virtual registry's import, generated package
// metadata), which no item write gate asks a worker about (HOOK-03). All
// three exempt a write from the item gates. A change of a file below a
// repository's .evidence folder is published as
// artifacts/api.EvidenceFileChanged and under no artifact or property topic
// (evidence.go, P23 LIFE-01 #2780): EmitArtifact turns every such event
// into that one, so no webhook or worker hears of a file no client
// uploaded. One a federated member made publishes nothing. LIFE-01b
// (#2783) makes the same true of the files below a remote repository's
// cache's .evidence folder.
//
// # Invariants
//
// Caller credentials and full repository configurations never enter payloads.
// Repository context is descriptive, not an authorization or lifetime fence;
// it adds no late row lock. Facts are encoded during business work, and final
// callbacks only append them. Append failure rolls back the business unit.
// Only internal application paths set the write markers; no request header
// or client route carries them.
//
// # References
//
// docs/research/decisions/0011-webhooks.md, 0033-persistent-work-queue.md,
// 0022-federated-repositories.md, 0023-release-bundles-and-distribution.md and
// 0044-modular-monolith-migration.md; implementation tickets #1750 and #2083.
//
// # Status
//
// P11 EVT-02 producer support. Vendor envelopes and signatures are internal/notifications/core/delivery's.
// P15 RB-04 adds the bundle-write marker (bundle.go). P17 HOOK-03 (#2258)
// adds the server-write marker (server.go). P23 LIFE-01 (#2780) adds the
// evidence file topic (evidence.go).
//
// # Testing
//
// Owning-service tests assert committed topics/facts and append-failure
// rollback; platform contracts prove finalization and stable source identity.
// bundle_test.go keeps the write markers apart.
package events
