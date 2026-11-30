package model

import (
	"path"
	"slices"
	"time"
)

// FederatedEntity is an entity type Access Federation streams.
type FederatedEntity string

// Federated entity types. Projects and environments are artifactweave's
// extension of the 7.x set (DV-211).
const (
	EntityUsers        FederatedEntity = "USERS"
	EntityGroups       FederatedEntity = "GROUPS"
	EntityPermissions  FederatedEntity = "PERMISSIONS"
	EntityTokens       FederatedEntity = "TOKENS"
	EntityProjects     FederatedEntity = "PROJECTS"
	EntityEnvironments FederatedEntity = "ENVIRONMENTS"
)

// FederatedEntities is every federated entity type.
func FederatedEntities() []FederatedEntity {
	return []FederatedEntity{
		EntityUsers, EntityGroups, EntityPermissions, EntityTokens, EntityProjects, EntityEnvironments,
	}
}

// PatternFilter includes and excludes names by glob; an empty include list
// includes everything.
type PatternFilter struct {
	Include []string `json:"include_patterns,omitempty"`
	Exclude []string `json:"exclude_patterns,omitempty"`
}

// Matches reports whether name passes the filter.
func (f PatternFilter) Matches(name string) bool {
	match := func(p string) bool { ok, err := path.Match(p, name); return err == nil && ok }
	if len(f.Include) > 0 && !slices.ContainsFunc(f.Include, match) {
		return false
	}
	return !slices.ContainsFunc(f.Exclude, match)
}

// AccessFederationTarget is a peer that receives this instance's identity
// changes on the access stream (decision 0025).
type AccessFederationTarget struct {
	Name              string
	PeerInstanceID    string
	Active            bool
	Entities          []FederatedEntity
	PermissionFilters PatternFilter
	GroupFilters      PatternFilter
	Created           time.Time
	// ForceOverride makes every full broadcast to the target replace the
	// target's conflicting entities: its own, or another source's.
	ForceOverride bool
	// PausedAt is when the target was paused for staying silent beyond the
	// stale window; zero while it is not. Only a full broadcast ends it.
	PausedAt time.Time
	// BroadcastAt is when the target last took a full broadcast's
	// snapshot; zero before its first.
	BroadcastAt time.Time
}

// Paused reports whether the stale window paused the target.
func (t AccessFederationTarget) Paused() bool { return !t.PausedAt.IsZero() }

// AccessFederationSource is a target's record of one source that sends it
// the access stream: the selection the source's last full broadcast
// declared, which the broadcast's reconcile keeps to, so that entities of
// a type or name the source no longer selects stay on the target.
type AccessFederationSource struct {
	Origin            string
	Entities          []FederatedEntity
	PermissionFilters PatternFilter
	GroupFilters      PatternFilter
	ForceOverride     bool
	BroadcastAt       time.Time
}

// HoldReason is why a target holds an identity change instead of
// applying it.
type HoldReason string

// Hold reasons.
const (
	// HoldPending: the change names an entity the target does not hold
	// yet; it applies once a later change brings that entity.
	HoldPending HoldReason = "pending"
	// HoldConflict: the change would replace an entity that is not the
	// source's, without force_override; the target keeps its own and
	// reports the conflict.
	HoldConflict HoldReason = "conflict"
)

// HeldIdentityChange is an identity change a target received from Origin
// and holds: its entity type and key, the change as it arrived, and why.
type HeldIdentityChange struct {
	Origin   string
	Entity   string
	Key      string
	Reason   HoldReason
	Override bool
	Change   []byte
	Message  string
	Held     time.Time
}

// Streams reports whether the target receives entity e.
func (t AccessFederationTarget) Streams(e FederatedEntity) bool {
	return t.Active && slices.Contains(t.Entities, e)
}

// PlatformFederation is a named set of connection groups of follower JPDs.
// The entity types are Curation's and carry no data in artifactweave; they
// are stored so the federation round-trips.
type PlatformFederation struct {
	ID               string
	Name             string
	Description      string
	ConnectionGroups map[string][]string
	Entities         []string
}

// TopologySite is one site of a topology, backed by a peer.
type TopologySite struct {
	PeerInstanceID string
	SiteName       string
	// PendingRemoval marks a site an update removed while it was not
	// reachable; the topology keeps it until a later update can complete
	// the removal (decision 0025).
	PendingRemoval bool
}

// Topology is a named arrangement of sites.
type Topology struct {
	Key         string
	Name        string
	Description string
	Sites       []TopologySite
	Created     time.Time
	Modified    time.Time
}
