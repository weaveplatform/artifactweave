// Package releasebundles holds the storage rules of the releasebundles
// repository type: generic content that only release bundle signing and
// distribution write. A client reads and downloads what such a repository
// holds as from any local repository, and every write it attempts is
// refused.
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
//
// # References
//
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md
//     ("Storing repository and search").
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (the format hooks).
//   - Decision 0022: docs/research/decisions/0022-federated-repositories.md
//     (a federated repository's changes, which bundle writes are).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", lines 237-238 and 387.
//   - Plan: docs/implementation/plan.md#p15-release-bundles-v1-and-distribution;
//     https://github.com/weaveplatform/artifactweave/issues/2083 (RB-04).
//
// # Status
//
// Implemented P15 (RB-04). The deploy and the copy and move refusals are
// 7.161.26's (#2504); the property change and delete refusals' status and
// text stay [I].
//
// # Testing
//
//   - releasebundles_test.go: every client write refused through the item
//     service with and without the markers, reads unchanged, and the
//     hooks' answers to a federated delete.
package releasebundles
