package model

import "time"

// DistributionRole is which end of a distribution stream this instance is
// (decision 0023, "Transfer"): the source that sends a job's entries, or
// the edge that applies them and answers with its status entry.
type DistributionRole string

// Distribution roles. The strings are stored, so they never change.
const (
	DistributionSource DistributionRole = "source"
	DistributionEdge   DistributionRole = "edge"
)

// DistributionState is whether a distribution stream still takes entries.
type DistributionState string

// Distribution stream states. The strings are stored, so they never change.
const (
	// DistributionOpen takes entries: the source's job is running, or the
	// edge has not had its status entry acknowledged.
	DistributionOpen DistributionState = "open"
	// DistributionClosed takes no new local entries. A cancelled source
	// can still receive the edge's reply after pruning its own entries.
	DistributionClosed DistributionState = "closed"
)

// DistributionJob registers one distribution stream on this instance,
// distribution:<tracker>:<edge>, from the job's Open on the source, or its
// first entry on the edge, until the stream is forgotten. The engine walks
// the registered streams to deliver, prune and serve blobs (Kind.Streams),
// which the outbox cannot say once a stream has ended: it lists every
// stream that ever held a sequence.
type DistributionJob struct {
	Stream string
	// Peer is the one instance the stream is exchanged with: the edge on
	// the source, the source on the edge.
	Peer string
	Role DistributionRole
	// Priority orders the job's dispatch on the source; 0 on the edge.
	Priority int
	State    DistributionState
	Created  time.Time
	// On the source Touched records cancellation and is otherwise zero.
	// On the edge it dates the last entry, content arrival or status
	// append that restarted the idle window (#2136).
	Touched time.Time
}
