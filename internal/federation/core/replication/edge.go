package replication

import "errors"

// MsgEdge is the 400 an edge answers a replication create, update or run
// with. 7.161.26 refuses them through EdgeSmartRepoAddon.validateReplication
// ("On Edge instances ... replication is not allowed", EdgeSmartRepoAddon
// .java:19-23, called by CreateReplicationService.java:83 and
// UpdateReplicationService.java:84), whose implementation is closed, so the
// text and the status are [I] (decision 0023, "Edge role").
const MsgEdge = "On Edge instances replication is not allowed"

// ErrEdge refuses replication on an edge (Service.EdgeRole).
var ErrEdge = errors.New("replication: not allowed on an edge")

// edgeRefusal is ErrEdge on an edge, nil elsewhere.
func (s Service) edgeRefusal() error {
	if s.EdgeRole {
		return ErrEdge
	}
	return nil
}
