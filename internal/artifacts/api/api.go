package api

// API is the artifacts module's published surface for other modules: one
// implementation of each contract, as the module binds them.
type API struct {
	Repositories         Repositories
	Lifetimes            RepositoryLifetimes
	Layouts              Layouts
	PackageIndex         PackageIndex
	TransferSource       TransferSource
	PullSource           PullSource
	ItemRemoval          ItemRemoval
	ArchiveMover         ArchiveMover
	ArchiveRestoreSource ArchiveRestoreSource
	ArchiveRestorer      ArchiveRestore
	// StoragePolicies is the garbage collection schedule and trash can
	// policy, which the configuration descriptor applies and exports.
	StoragePolicies StoragePolicies
	// FederatedItems applies other members' changes to federated
	// repositories, which the federation module's repo:<key> streams carry.
	FederatedItems FederatedItems
	// BundleItems places and removes release bundle content, for the
	// releases module's signing and distribution.
	BundleItems BundleItems
	// ReleaseBundleRepositories finds and creates the storing repositories
	// of release bundles v2, for the releases module's Lifecycle operations.
	ReleaseBundleRepositories ReleaseBundleRepositories
	// EvidenceFiles reads evidence subjects and keeps the files below
	// EvidenceFolder, for the evidence module.
	EvidenceFiles EvidenceFiles
	// LeadFiles resolves a package version to the one file that stands for
	// it, among the files the caller may read.
	LeadFiles LeadFiles
	// BundleQueries resolves release bundle queries through AQL as the
	// caller, which the releases module freezes into a bundle.
	BundleQueries BundleQueries
	// BundleSources reads the files a release bundle v2 is created from,
	// as the caller.
	BundleSources BundleSources
	// PropertyReader reads a stored item's properties, for the workers
	// module's after-actions.
	PropertyReader PropertyReader
	// BuildDocuments reads a stored run's build-info document, for the
	// workers module's AFTER_BUILD_INFO_SAVE input.
	BuildDocuments BuildDocuments
	// BuildSubjects finds a run's stored document among the runs the
	// caller may read, for evidence about a build.
	BuildSubjects BuildSubjects
}
