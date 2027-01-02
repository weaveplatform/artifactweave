package api

// API is the releases module's published contracts, which the module binds
// in its constructor.
type API struct {
	// Distribution applies distribution stream entries on an edge (DIST-03),
	// for DIST-04's stream kind; nil when the module was built without what
	// receiving needs (the artifacts module's BundleItems and Repositories,
	// and the work queue).
	Distribution DistributionApplier
	// StatusSink records the status entries edges return on the source
	// (DIST-05), for DIST-04's stream kind; nil when the module was built
	// without a DistributionTransport or DistributionPeers.
	StatusSink StatusSink
	// Versions reads release bundle v2 versions for the caller, for the
	// OneModel gateway; nil when the module was built without what its
	// release bundle v2 operations need, which then answer 501.
	Versions VersionReader
}
