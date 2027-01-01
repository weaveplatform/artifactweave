// Package releasebundles holds the storage rules of the releasebundles
// repository type: generic content that only release bundle signing and
// distribution write. A client reads and downloads what such a repository
// holds as from any local repository, and every write it attempts is
// refused.
//
// Two kinds of repository have the type, and they refuse the same requests
// with different answers. A release bundle v2 storing repository
// (repo.Config.StoresBundlesV2: the key is release-bundles-v2 or ends in
// -release-bundles-v2, decision 0046) gives the answers captured from JFrog
// 7.x against release-bundles-v2. Every other one, release bundles v1's
// release-bundles first, gives the answers traced to 7.161.26's code. Both
// are right for their repository, and neither is made to match the other.
//
// # Role
//
// artifacts module, ecosystem layer: one slice per package type. Its
// Handler plugs into the item service through the format hooks (decision
// 0032). The releases module writes into this repository type only through
// artifacts/api.BundleItems, whose binding marks each write.
//
// # Inputs
//
//   - Driving: the format registry (artifacts/ecosystem), which hands the
//     item service's hooks for releasebundles repositories to Handler.
//   - Driven: the bundle-write marker (artifacts/core/events.IsBundleWrite,
//     set by the artifacts/api.BundleItems binding) and the federation
//     marker (IsRemote, set while a member's change is applied); and the
//     generic deploy policy (artifacts/ecosystem/generic), which Handler
//     embeds and applies to the writes it admits.
//   - Settings: none.
//
// # Outputs
//
//   - Serves: whether a package type is releasebundles.
//   - Handler: the hooks that refuse a client's file write (Admit: a
//     deploy, a checksum deploy or sidecar with 7.x's 404, a copy or move
//     landing with item.ReleaseBundlesTransfer's 400), folder create
//     (AdmitFolder, the deploy's 404), property change (AdmitAnnotation)
//     and file delete (Deleting), the last two with Refusal's 403 and
//     Message. item.Service.Transfer refuses a copy or move from or to the
//     repository before any hook runs. It keeps no package index.
//   - In a v2 storing repository the same hooks answer 400 with the
//     captured texts: item.StoringDeploy for a deploy of any kind and a
//     folder create, item.StoringTransfer for a copy or move landing,
//     item.StoringProperty for a property change and
//     item.StoringDeleteRefusal for a file delete. A client's delete
//     there is refused earlier and whole by item.Service.StoringGate, so
//     a folder that holds no file is refused too.
//
// # Invariants
//
//   - Only a write marked by BundleItems, or a delete that a federated
//     member's change repeats, passes the hooks; no client route carries
//     either marker.
//   - Reads, listings, storage information and downloads are the generic
//     format's, so stored bundle content is readable by whoever may read
//     the repository.
//   - A delete is refused before anything is removed: Deleting runs inside
//     the delete's transaction ahead of the removal.
//   - The answers are chosen by the repository's package type and key
//     together. A repository of another package type under a storing
//     repository's key never reaches this package.
//   - AdmitAnnotation is the one place a client's property change in a v2
//     storing repository is decided, which is where RB-04 opens
//     <name>/<version>/release-bundle.json.evd.
//
// # References
//
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md
//     ("Storing repository and search").
//   - Decision 0046:
//     docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md
//     (the v2 storing repositories), and research 47,
//     docs/research/47-release-lifecycle.md ("Snapshot and storing
//     repository": the captured answers; "Artifactweave choices": the
//     requests answered by extension).
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (the format hooks).
//   - Decision 0022: docs/research/decisions/0022-federated-repositories.md
//     (a federated repository's changes, which bundle writes are).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan: docs/implementation/plan.md#p15-release-bundles-v1-and-distribution;
//     https://github.com/weaveplatform/artifactweave/issues/2083 (RB-04);
//     docs/implementation/plan.md#p24-lifecycle-and-release-bundles-v2;
//     https://github.com/weaveplatform/artifactweave/issues/2835 (FND-03).
//
// # Status
//
// Implemented P15 (RB-04). The deploy and the copy and move refusals are
// 7.161.26's (#2504); the property change and delete refusals' status and
// text stay [I]. Implemented P24 (FND-03): the v2 storing repositories'
// answers. The deploy, file delete, property set and copy out are
// captured; the folder create and delete, the delete text's path, the
// property removal and AQL update, the copy in and the moves are [I].
// P24 RB-04 (#2842): AdmitAnnotation opens one path of a v2 storing
// repository, the signed statement of a version, to the storage API's
// property routes, where the releases module decides through
// format.Env.ManifestAnnotation; the route is captured, who may use it is
// [I] (research 47, "Artifactweave choices").
//
// # Testing
//
//   - releasebundles_test.go: every client write refused through the item
//     service with and without the markers, reads unchanged, and the
//     hooks' answers to a federated delete; the same for a v2 storing
//     repository under three keys, and a generic repository under such a
//     key (TestUnitV2ClientWritesAreRefused); the one open path, asked
//     of the environment's function and of nothing else
//     (TestUnitManifestAnnotationAdmitted).
//   - store_test.go: a bundle's put and delete inside the caller's
//     transaction on every store, in release-bundles and in a v2 storing
//     repository.
package releasebundles
