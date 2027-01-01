// Package lifecycle promotes release bundle v2 versions to the stages of a
// lifecycle: it chooses the repositories and the files of a promotion,
// records it, places the files as one work item, reads the promotions
// back, deletes a promotion, rolls a version back to its earlier stage,
// and answers which files a promotion protects.
//
// # Role
//
// releases module, core layer.
//
// # Inputs
//
//   - Service.Promote takes a PromoteRequest: the version's key, the stage,
//     the operation (copy or move), the overwrite strategy as sent, the
//     signing key's name, the repository keys and the source path patterns
//     that narrow the targets and the files, the properties to add, and
//     whether the request waits. It reads the lifecycle through
//     access/api.Stages, the repositories of the stage through
//     artifacts/api.Repositories, the target paths through
//     artifacts/api.BundleItems, and the caller's permissions through
//     core/authority. A draft is made final through core/bundlev2
//     (Finalizer).
//   - Promoter takes a promotion's key, "<repository>/<name>/<version>/
//     <created millis>", from the work queue (Handle) or from a request
//     that waits (Run).
//   - The reads take a bundle name, a version with a creation time, a
//     stage, or a repository path.
//
// # Outputs
//
//   - Service.Promote (service.go): a core/model.Promotion, STARTED with
//     the PromoteKind item queued in the transaction that records it, and
//     COMPLETED when the request waited. Its refusals are
//     httpkit/apierror errors with the texts research 47 captured. A
//     refusal of the bundle's permissions, the version, its status, the
//     signing key, the stage, the targets or the files leaves no record. An
//     overwrite strategy that is none, a missing right on a target path and
//     other content at one leave a FAILED record with the refusal as its
//     message; the last two are answered only to a request that waits.
//   - The targets (plan.go): the local and federated repositories assigned
//     to the stage, of the bundle's project or of none for a bundle of no
//     project, never one that stores release bundles or build-info; the
//     included keys narrow them and the excluded leave them. Each selected
//     file goes to every target of its package type, at its path.
//   - Promoter (promoter.go): each file stored by its SHA-256 with its
//     recorded properties and the added ones, in batches under the
//     version's lock, each with its core/model.PromotedFile row; then the
//     promotion COMPLETED and the version's stage, promotion time and
//     release status written from its newest COMPLETED promotion. A target
//     that holds the same content keeps the file and gets the properties;
//     one that holds other content fails the promotion, or has the file
//     replaced under the strategy "all", with the property
//     promotion.overwrittenBy. A move marks the version's previous
//     promotion MOVED and removes the files it placed. A promotion that
//     fails ends FAILED with its rows dropped and the files it placed
//     removed.
//   - DeletePromotion, RemoveAll (remove.go) and RollbackPromotion
//     (rollback.go): each one transaction that changes the rows, then the
//     files, then the version's stage. DeletePromotion removes one
//     promotion, RemoveAll every promotion of a version that is deleted,
//     and RollbackPromotion the newest COMPLETED one, putting back at the
//     earlier stage what its move took. A rollback's strategy "all"
//     replaces other content there; "skip" and "latest" leave it.
//   - Protector (protect.go): the answer the artifacts module asks for in
//     the transaction of a write or a removal: the newest live promotion
//     that holds the file with its present content, or for a folder the
//     first such file below it.
//   - The reads (reads.go): Promotions, Promotion, Status and
//     PromotedFiles for a bundle the caller may read; ByStage and
//     ByArtifact, which refuse no caller and leave out what the caller may
//     not read before they cut the window.
//
// # Invariants
//
//   - Promoting needs Read and distribute on the bundle, asked before the
//     version is looked up and again in the transaction that records the
//     promotion; write and annotate on every target path; and delete on a
//     path whose other content is replaced (decision 79 as replaced).
//     Deleting a promotion needs Delete on the bundle and delete on each
//     path it removes; a rollback needs Read, distribute and Delete on the
//     bundle and, on the paths it changes, what placing and removing need.
//   - A promotion that is STARTED is neither deleted nor rolled back: its
//     work could place files after the rows that protect them are gone.
//   - Rows before files: wherever a file a promotion lists is removed or
//     replaced (a move, a failure, an "all" replacement), the row is
//     dropped or marked first and the file changed after, in one
//     transaction. The protection of promoted files is answered from the
//     rows in that transaction, so the module's own change is never
//     refused and nothing is exempt by context.
//   - A file is removed only when the promotion placed it, still holds it,
//     no other live promotion holds the same content at the path, and the
//     path still has that content.
//   - Stage names are compared with regard to case. Stage order is not
//     enforced.
//   - The version's CurrentStage, CurrentPromotion and ReleaseStatus are
//     written here and by no store.
//   - A promotion's work is safe to run twice and at once: each batch
//     counts the rows recorded and continues after them.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan: docs/implementation/plan.md#p24-lifecycle-and-release-bundles-v2.
//   - Research 47: docs/research/47-release-lifecycle.md, "Promotion" and
//     "Artifactweave choices".
//   - Decision 0046:
//     docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// Promotion and its reads are implemented (PRO-01), as are the protection
// of promoted files, deleting a promotion and rollback (PRO-02, #2846).
// PRO-03 (#2847): evidence.go, the signed record of a completed promotion,
// written with its last transaction and removed with it
// (TestUnitPromotionEvidence, TestUnitPromotionEvidenceFaults and
// TestUnitPromotionEvidencePairGone).
// PRO-04 (#2848): the release_bundle_v2_promotion events, staged with the
// record and with its end (TestUnitReleaseBundleV2PromotionEvents).
package lifecycle
