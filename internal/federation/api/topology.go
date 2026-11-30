package api

import "context"

// JPDStatus is a JPD's reachability as this instance last observed it over
// the peer protocol (decision 0025). The values are the Grid and pfed
// specs' status codes, so they travel to the wire unchanged.
type JPDStatus string

// JPD statuses.
const (
	JPDOnline       JPDStatus = "ONLINE"
	JPDOffline      JPDStatus = "OFFLINE"
	JPDPartial      JPDStatus = "PARTIAL"
	JPDUnauthorized JPDStatus = "UNAUTHORIZED"
)

// Known reports whether s is one of the four statuses.
func (s JPDStatus) Known() bool {
	switch s {
	case JPDOnline, JPDOffline, JPDPartial, JPDUnauthorized:
		return true
	default:
		return false
	}
}

// JPDLocation is where a JPD runs, as an administrator set it; empty
// fields were never set.
type JPDLocation struct {
	CityName    string
	CountryCode string
}

// JPD is one JFrog Platform Deployment as artifactweave knows it: this
// instance (Local) or a paired peer (decision 0025, "JPD means peer").
type JPD struct {
	// ID is the instance's peer-protocol identity, stable across renames.
	ID string
	// Name is the administrator's display name, or else the follower id,
	// or else ID, so every JPD can be listed and filtered by a name.
	Name string
	// FollowerID is the id pfed gave the JPD when this instance added it
	// as a follower (POST /pfed/api/v1/jpd), and "" for any other JPD,
	// the local instance included.
	FollowerID string
	// URL is the base URL this instance reaches the JPD at; for the local
	// instance, the base URL it pairs as.
	URL      string
	Local    bool
	Status   JPDStatus
	Location JPDLocation
	// StatusMessage explains any status other than ONLINE; it is empty for
	// ONLINE.
	StatusMessage string
}

// Topology reads the JPDs this instance knows. It authorises no caller:
// a consuming module decides who may see what it derives from them.
type Topology interface {
	// JPDs returns the local instance and every paired peer, ordered by
	// name and then ID, each with its status derived now.
	JPDs(ctx context.Context) ([]JPD, error)
	// JPD returns one of them by ID; kernel.ErrNotFound when this instance
	// is not, and has no peer, of that ID.
	JPD(ctx context.Context, id string) (JPD, error)
}
