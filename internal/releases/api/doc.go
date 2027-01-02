// Package api is the releases module's published interface: bundles,
// lifecycle, distribution and the module's events.
//
// # Role
//
// releases module, api layer. It may import only kernel, platform/outbox and
// its own api subpackages (decision 0044, dependency rules).
//
// # Inputs
//
// None. An api package declares contracts; its callers are other modules
// and the gateways.
//
// # Outputs
//
//   - API, the struct of contracts releases.Module.API returns. Each P15
//     ticket that needs a contract adds it here.
//   - Distribution (distribution.go): DistributionApplier, the edge's side
//     of a distribution stream, which the peer engine's applier calls;
//     DistributionTransport, the source's side (bound by DIST-04);
//     StatusSink, which API.StatusSink fills with the source's
//     distribution (DIST-05), and DistributionContent, which it also
//     implements (#2164); the stream's Entry with its types and payloads
//     (ManifestEntry, ArtifactEntry, CompleteEntry, AbortEntry,
//     DeleteEntry, StatusEntry), NewEntry and Decode; the job statuses and general
//     error texts the edge reports.
//   - Bundles (bundles.go): BundleReader, the release bundle v1 versions
//     the Artifactory bundle view holds, with ReleaseRow and
//     ReleaseArtifactRow, which the artifacts module's AQL releases and
//     release_artifacts domains read (RB-08). The module root's BundlesOf
//     binds it over the store.
//   - Versions (versions.go): VersionReader, the release bundle v2 versions
//     with their files and the builds they were made from, for a caller who
//     may read the bundle, with VersionView, VersionArtifact,
//     VersionProperty, VersionBuild and ErrNoRepository. API.Versions holds
//     it, and the OneModel gateway reads it (GQL-01, #2859).
//   - Events (events.go): the module event topics of the release_bundle,
//     distribution, artifactory_release_bundle and destination webhook
//     domains, <domain>.<event type>, and their payloads (BundleEvent,
//     DistributionEvent, DestinationEvent, ArtifactoryBundleEvent with
//     EventMetadata, EventBundle and EventSite), which P19a's delivery
//     (#1767) consumes as module topics (DIST-08); and those of the
//     release_bundle_v2 and release_bundle_v2_promotion domains, with the
//     payload BundleV2Event (PRO-04, #2848).
//
// Planned (target layout, "Full package tree"): releases.go with the Bundles,
// Lifecycle and Distribution contracts.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan:
//     docs/implementation/plan.md#p15-release-bundles-v1-and-distribution,
//     #p24-lifecycle-and-release-bundles-v2.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// P15: the API struct (RB-01); the distribution stream's contracts and
// Distribution, an edge's receiver (DIST-03, #2095); BundleReader (RB-08,
// #2090); StatusSink, the source's distribution (DIST-05, #2099); the
// delete entry of a remote delete (DIST-06, #2100); the release_bundle,
// distribution, artifactory_release_bundle and destination events
// (DIST-08, #2102). P24: VersionReader (GQL-01, #2859).
package api
