// Package releases is the releases module: release bundles v1 and v2,
// lifecycle stages, promotion and distribution to edges.
//
// # Role
//
// releases module, module root. Only app imports a module root; other modules
// reach releases through releases/api (decision 0044, dependency rules).
//
// # Inputs
//
// Deps, which app passes to New: the module's Store (the releases stores,
// the instance settings and the work queue), the access module's API, the
// artifacts module's BundleQueries (without which the version operations
// answer 501) and BundleItems (without which the Artifactory bundle view
// answers 501), its ReleaseBundleRepositories (the storing repositories of
// release bundles v2, which no operation reads yet), the access module's
// BundleSigningKeys (without which the
// keys/pgp operations answer 501) and TrustedKeys, the artifacts module's
// Repositories and the work queue (without which a sign answers 501, and
// which with BundleItems an edge needs to receive distributed versions),
// the DistributionTransport (app binds federation's distribution stream
// transport, DIST-04), the instance's jfrt@<uuid>
// identity and a logger. New refuses only a nil store and does no I/O.
//
// # Outputs
//
//   - The Distribution metrics endpoint exposes process-lifetime release and distribution
//     counters recorded after their transactions commit.
//   - API: the module's releasesapi.API, whose Distribution is the edge's
//     receiver (core/distribution) when its dependencies are given, and
//     whose StatusSink is the source's distribution when the
//     DistributionTransport and DistributionPeers are. Its Versions reads
//     release bundle v2 versions for a caller (bind_versions.go) where the
//     release bundle v2 service is built.
//   - RegisterWork: the receiver's completion handler on the work queue.
//   - Authoriser: the destination check for distribution and its deletion,
//     over the access module's DestinationPermissions.
//   - HTTP: the partial strict servers app composes into its router, the
//     Distribution spec's (releaseshttp.DistributionAPI) and the
//     Artifactory spec's release bundle operations
//     (releaseshttp.ReleaseBundlesAPI).
//   - Keys: the bundle signing key service (core/signing), which also signs
//     manifests, and Verifier, the trusted keys a received signature is
//     checked against.
//   - RegisterWork: the handler that stores a signed version
//     (core/bundlev1's Storer) and the one that copies a release bundle v2
//     version's files (core/bundlev2's Snapshotter), registered on the
//     runtime's queue. bind_bundles_v2.go builds core/bundlev2's Service,
//     Signer and Snapshotter over the access and artifacts ports, and the
//     Lifecycle partial over them; without the key pairs, the sources, the
//     item writes, the storing repositories or the queue there is no
//     Service, and the create and the status read answer 501.
//     bind_promotions.go builds core/lifecycle's Service and Promoter over
//     the same ports, the stages and the repositories, and registers the
//     work that places a promotion's files; without one of them the
//     promotion operations answer 501.
//   - ScheduleHandlers: the bundle retention run, which app merges into the
//     shared scheduler's handlers at start.
//   - BundlesOf and Bundles: the releasesapi.BundleReader of the versions
//     the Artifactory bundle view holds, over a store alone, which app gives
//     the artifacts module for the AQL release domains before this module
//     exists. bind_bundles.go binds it to core/bundlev1's Reader, which
//     holds the listing and stored-path rules.
//   - PrepareClone: the module's clone hook, which module_clone.go binds to
//     core/distribution's PrepareClone.
//
// The module's layers are its subpackages: api, core/bundlev1, core/retention,
// core/distribution, core/signing and core/events (P15), core/bundlev2 and core/lifecycle
// (P24), and adapters/http (P15, P24).
//
// # References
//
//   - Context map, releases row, as
//     https://github.com/weaveplatform/artifactweave/issues/958 records it:
//     owns release bundles v1 and v2, lifecycle stages, promotion and
//     distribution to edges; phases P15 and P24.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders" and "Composition and HTTP".
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Plan:
//     docs/implementation/plan.md#p15-release-bundles-v1-and-distribution,
//     #p24-lifecycle-and-release-bundles-v2.
//
// # Status
//
// The module binds immediate bundle signing to the same alias-aware key service as key administration.
//
// P18 registers release-bundle and distribution instruments on the shared metric provider.
//
// P15: the module is assembled and serves the Distribution system operations
// (RB-01), the release bundle v1 versions (RB-03), the Distribution
// permissions and tokens (RB-09), the signing keys with manifest signing
// and verification (KEY-03), their propagation to the edges through
// federation/api's DistributionPeers and TrustedKeyPush (KEY-04), bundle
// retention v1 (RET-01), the Artifactory bundle view (RB-06), signing and
// storing versions (RB-05), an edge's receipt of distributed versions
// (DIST-03), the reader of the AQL release domains (RB-08), and
// distribution from the source with its trackers, abort and status
// (DIST-05), its remote delete from the edges (DIST-06), release bundle
// export and import (RB-07), and dynamic distribution with the
// maintenance operations (DIST-07), and the typed release_bundle,
// distribution, artifactory_release_bundle and destination events,
// committed with their writes (DIST-08). The deletes' archive flag marks
// the versions archived and keeps them, as Distribution 1.x documented it
// (#2146). Release bundles v2 and lifecycle are P24's. RB-01 (#2839): core/bundlev2
// builds, signs and verifies a version's statement, and the signature read is
// served. RB-02 (#2840): the create from artifacts and from an AQL query,
// the copy of a version's files on the work queue, and the status read.
// RB-03 (#2841): the create from builds, packages and other release bundle
// versions, from several sources at once, and with the files a registry
// manifest links. RB-04 (#2842): the reads, lists and tags of versions, and
// bind_manifest_annotations.go, which lets the artifacts module ask whether
// a caller may set properties on a version's signed statement
// (TestUnitManifestAnnotationsBinding). RB-06 (#2844): the delete of a
// version, the list of deleted versions and the restore, with two work
// kinds that bind_bundles_v2_delete.go registers:
// releases.delete-bundle-v2, the delete a request did not wait for, and
// releases.purge-deleted-bundles-v2, hourly, which forgets the deleted
// versions older than the trash can's retention (Deps.StoragePolicies; it
// is registered only with that port). RepositoryLifecycle is the module's
// artifacts/api.RepositoryLifecycle: a storing repository that is deleted
// takes its versions and deleted versions with it, and its versions follow
// its project (TestUnitBundlesV2DeleteBinding); RepositoryLifecycleOver is
// the same over a store alone. PRO-01 (#2845): the promotion of a
// version to a stage and the promotion reads, with the work kind
// releases.promote-bundle that bind_promotions.go registers
// (TestUnitPromotionsBinding). PRO-02 (#2846): Protector
// (bind_protector.go), the answer to the artifacts module's
// ItemProtector, which internal/app registers with that module and which
// needs only the stores, so a module built without the work queue still
// protects what was promoted before. PRO-03 (#2847): bind_evidence.go,
// which takes the evidence module's Recorder and gives that module the
// versions as subjects (TestUnitEvidenceBinding and TestUnitBundleVersions).
// PRO-04 (#2848): the release_bundle_v2 and release_bundle_v2_promotion
// events, which internal/app's webhooks_bundles_v2_test.go receives.
// GQL-01 (#2859): bind_versions.go, which the OneModel gateway reads
// versions through (TestUnitVersionReader).
//
// P37 CLONE-01 (#2395): PrepareClone fails every source job that was not final
// with GeneralCloned, "Instance was cloned" [I], through Distributor.Received
// over a transport that sends nothing, and discards the received jobs the edge
// had not finished through Receiver.Discard; finished trackers, receipts and
// bundles stay as history.
//
// DRIFT-03e (#2704): the root holds its constructor, wiring, bindings and
// instrument registration only. The release listing and stored-path rules
// moved to core/bundlev1 (Reader) and the clone preparation to
// core/distribution (PrepareClone), with their tests; bind_bundles_test.go
// keeps TestUnitBundlesOf and TestAccBundlesOf, which read real rows through
// the binding, and module_clone_test.go TestUnitPrepareClone.
// bind_bundles_v2_test.go: TestUnitBundlesV2Binding, which dependencies the
// release bundle v2 service needs and that its work is registered.
package releases
