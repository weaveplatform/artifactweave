package api

import (
	"context"
	"time"
)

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

// JPDLocation is where a JPD runs, as its own distribution settings give
// it (DistributionSite): this instance's configuration for the local JPD,
// a peer's last report for a peer; empty fields were never set.
type JPDLocation struct {
	CityName    string
	CountryCode string
}

// JPD is one JFrog Platform Deployment as artifactweave knows it: this
// instance (Local) or a paired peer (decision 0025, "JPD means peer").
type JPD struct {
	// ID is the instance's peer-protocol identity, stable across renames.
	ID string
	// Name is the JPD's distribution site name (this instance's
	// distribution.site_name, or a peer's last report), or else, for a
	// peer, its follower id, or else ID, so every JPD can be listed and
	// filtered by a name.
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

// SiteStatus is a Grid topology site's state, in the Grid spec's words, so
// it travels to the wire unchanged.
type SiteStatus string

// Site statuses (decision 0025, "Topology and monitoring").
const (
	SiteConnected          SiteStatus = "Connected"
	SitePartiallyConnected SiteStatus = "Partially Connected"
	SiteDisconnected       SiteStatus = "Disconnected"
	// SitePendingRemoval is a site an update removed while it was not
	// reachable: the topology keeps it until a later update finds it
	// reachable and completes the removal.
	SitePendingRemoval SiteStatus = "Pending Removal"
)

// SiteStatusOf is the status of a site whose JPD has status s: Connected
// for ONLINE, Partially Connected for PARTIAL and Disconnected for OFFLINE,
// UNAUTHORIZED or anything else. A pending removal outranks it.
func SiteStatusOf(s JPDStatus) SiteStatus {
	switch s {
	case JPDOnline:
		return SiteConnected
	case JPDPartial:
		return SitePartiallyConnected
	default:
		return SiteDisconnected
	}
}

// GridSite is one site of a Grid topology with its state derived now.
type GridSite struct {
	// Name is the JPD name the site was added under; it stays as given
	// when the JPD is renamed later.
	Name string
	// JPDID is the backing JPD's ID: this instance's or a paired peer's.
	JPDID string
	// Local marks the site of the instance answering.
	Local    bool
	Location JPDLocation
	Status   SiteStatus
	// StatusDescription explains any status but Connected; it is empty for
	// Connected.
	StatusDescription string
}

// GridTopology is a named set of sites (decision 0025).
type GridTopology struct {
	// Key is derived from the name at creation and never changes.
	Key         string
	Name        string
	Description string
	// Sites are ordered by name.
	Sites    []GridSite
	Created  time.Time
	Modified time.Time
}

// Topology reads the JPDs this instance knows and the Grid topologies over
// them. It authorises no caller: a consuming module decides who may see
// what it derives from them.
type Topology interface {
	// JPDs returns the local instance and every paired peer, ordered by
	// name and then ID, each with its status derived now.
	JPDs(ctx context.Context) ([]JPD, error)
	// JPD returns one of them by ID; kernel.ErrNotFound when this instance
	// is not, and has no peer, of that ID.
	JPD(ctx context.Context, id string) (JPD, error)
	// GridTopologies returns every Grid topology ordered by key, each
	// site's status derived now.
	GridTopologies(ctx context.Context) ([]GridTopology, error)
	// GridTopology returns one by key; kernel.ErrNotFound when none has it.
	GridTopology(ctx context.Context, key string) (GridTopology, error)
}
