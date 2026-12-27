package port

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// PeerFilter narrows peer listings.
type PeerFilter struct {
	UseCase model.UseCase
}

// PeerStore persists paired peers and outstanding pairing nonces.
type PeerStore interface {
	// Put creates or replaces the peer with p.InstanceID. UseCases are a
	// set: duplicates are dropped and Get and List return them sorted. An
	// empty Delivery is stored, and returned, as model.DeliveryPush.
	Put(ctx context.Context, p model.Peer) error
	// Get returns the peer.
	Get(ctx context.Context, instanceID string) (model.Peer, error)
	// List returns matching peers ordered by instance ID.
	List(ctx context.Context, f PeerFilter) ([]model.Peer, error)
	// Delete removes the peer.
	Delete(ctx context.Context, instanceID string) error
	// SetProtocolVersion records the major protocol version the peer last
	// sent on a verified request, leaving the rest of its record as it is;
	// kernel.ErrNotFound when there is no such peer. A major version other
	// than this build's marks the peer unavailable (decision 0021,
	// Versioning).
	SetProtocolVersion(ctx context.Context, instanceID string, major int) error
	// SetLiveness records l, a status read's outcome, on the peer, leaving
	// the rest of its record as it is; kernel.ErrNotFound when there is no
	// such peer. A status read never rewrites what pairing or an
	// administrator set on the record, the key among them.
	SetLiveness(ctx context.Context, instanceID string, l model.Liveness) error
	// SetDistributionSite records s, the peer's own report of its
	// distribution settings, on the peer as model.Peer.WithSite does,
	// leaving the rest of its record as it is; kernel.ErrNotFound when
	// there is no such peer.
	SetDistributionSite(ctx context.Context, instanceID string, s model.DistributionSite) error

	// AddNonce stores an issued pairing nonce; kernel.ErrConflict when its
	// hash exists.
	AddNonce(ctx context.Context, n model.PairingNonce) error
	// RedeemNonce marks the nonce redeemed at now by redeemer and returns
	// it. A nonce is single-use: kernel.ErrNotFound when unknown or expired
	// at now, kernel.ErrConflict when another redeemer holds it. A repeat by
	// the redeemer that holds it, before it expires, returns it unchanged,
	// so a redeem whose answer was lost can be retried. Of concurrent
	// redeemers exactly one succeeds.
	RedeemNonce(
		ctx context.Context,
		hash []byte,
		redeemer string,
		now time.Time,
	) (model.PairingNonce, error)
	// DeleteNonce removes a nonce; kernel.ErrNotFound when there is none.
	DeleteNonce(ctx context.Context, hash []byte) error
	// PruneNonces removes nonces that expired before t and returns how many.
	PruneNonces(ctx context.Context, before time.Time) (int64, error)
}

// StreamResyncStore records the receivers that fell behind an origin's
// pruned floor on a stream and need a full sync (decision 0021, Ordered
// outbox; PEER-05 starts it).
type StreamResyncStore interface {
	// Flag records r, replacing the record of the same origin, receiver
	// and stream.
	Flag(ctx context.Context, r model.StreamResync) error
	// Get returns the record of origin, receiver and stream;
	// kernel.ErrNotFound when there is none.
	Get(ctx context.Context, origin, receiver, stream string) (model.StreamResync, error)
	// Resyncs returns the records whose origin or receiver is instanceID
	// ("" for every record), ordered by origin, receiver and stream.
	Resyncs(ctx context.Context, instanceID string) ([]model.StreamResync, error)
	// Clear removes one record; clearing one that does not exist is not an
	// error, since a caught-up receiver clears whatever is there.
	Clear(ctx context.Context, origin, receiver, stream string) error
	// DeletePeer removes every record naming instanceID as origin or
	// receiver, when the peer is removed.
	DeletePeer(ctx context.Context, instanceID string) error
}

// SnapshotStore keeps the stream snapshots this instance has taken for its
// receivers (decision 0021, Full sync): each a copy of a stream's items at
// one sequence, which the receiver reads a page at a time.
type SnapshotStore interface {
	// CreateSnapshot stores s with its ID assigned and no entries, and
	// removes s.Receiver's earlier snapshots of s.Stream with theirs.
	CreateSnapshot(ctx context.Context, s model.StreamSnapshot) (model.StreamSnapshot, error)
	// Snapshot returns one snapshot; kernel.ErrNotFound when there is none.
	Snapshot(ctx context.Context, id int64) (model.StreamSnapshot, error)
	// SnapshotFor returns the retained snapshot for this receiver and
	// stream, or kernel.ErrNotFound if it has been pruned or never taken.
	SnapshotFor(ctx context.Context, receiver, stream string) (model.StreamSnapshot, error)
	// AddSnapshotEntries adds entries to snapshot id; kernel.ErrConflict
	// when it holds an entry of the same key.
	AddSnapshotEntries(ctx context.Context, id int64, entries []model.SnapshotEntry) error
	// SnapshotEntries returns up to limit of snapshot id's entries whose
	// key is after after, in byte order of key.
	SnapshotEntries(ctx context.Context, id int64, after string, limit int) ([]model.SnapshotEntry, error)
	// ReadSnapshot records that a page of snapshot id was served at;
	// kernel.ErrNotFound when there is no such snapshot.
	ReadSnapshot(ctx context.Context, id int64, at time.Time) error
	// PruneSnapshots removes the snapshots last read, or taken and never
	// read, before before, with their entries, and returns how many.
	PruneSnapshots(ctx context.Context, before time.Time) (int64, error)
}

// RequestNonceStore is the replay cache of signed peer requests (decision
// 0021, Transport). It holds a hash of each accepted request's key id and
// nonce until the request could no longer pass the clock skew check, and
// it is persistent, so a request accepted before a restart, or by another
// node on the same database, is refused when replayed.
type RequestNonceStore interface {
	// Remember records hash until expires. kernel.ErrConflict when hash is
	// recorded and has not expired at now; an expired entry is replaced.
	// Of concurrent calls with one hash, exactly one succeeds.
	Remember(ctx context.Context, hash []byte, expires, now time.Time) error
	// Prune removes entries that expired before t and returns how many.
	Prune(ctx context.Context, before time.Time) (int64, error)
}

// FederationStore persists federated repository membership (decision 0022)
// and full-sync runs.
type FederationStore interface {
	// SetMembers replaces a repository's members; each member's RepoKey is
	// set to repoKey. kernel.ErrInvalid when a member has no PeerInstanceID
	// (members are resolved to peers first), kernel.ErrConflict when two
	// name the same peer.
	SetMembers(ctx context.Context, repoKey string, members []model.FederationMember) error
	// Members returns a repository's members ordered by peer.
	Members(ctx context.Context, repoKey string) ([]model.FederationMember, error)
	// MembersWithPeer returns every membership naming peer, ordered by
	// repository.
	MembersWithPeer(ctx context.Context, peer string) ([]model.FederationMember, error)
	// MemberRepositories returns the key of every repository with at least
	// one member, ordered. It reads the memberships alone, so a member
	// whose peer record is gone still names its repository.
	MemberRepositories(ctx context.Context) ([]string, error)

	// ConfigStamp returns the stamp of repoKey's stored configuration; the
	// zero stamp when none was ever recorded.
	ConfigStamp(ctx context.Context, repoKey string) (model.ConfigStamp, error)
	// ReplaceConfigStamp is a compare-and-set: it records next only while
	// the stamp is still prev, and reports whether it did. Transactions run
	// at read committed on PostgreSQL, so a stamp read earlier in one may
	// have been replaced by another since; the caller that compared against
	// prev must not store over what it never saw.
	ReplaceConfigStamp(ctx context.Context, repoKey string, prev, next model.ConfigStamp) (bool, error)

	// CreateFullSync stores r and returns it with its assigned ID.
	CreateFullSync(ctx context.Context, r model.FullSyncRun) (model.FullSyncRun, error)
	// FullSync returns the run with id.
	FullSync(ctx context.Context, id int64) (model.FullSyncRun, error)
	// UpdateFullSync replaces a run.
	UpdateFullSync(ctx context.Context, r model.FullSyncRun) error
	// FullSyncs returns a repository's runs ("" for all) newest first.
	FullSyncs(
		ctx context.Context,
		repoKey string,
		p kernel.Page,
	) ([]model.FullSyncRun, string, error)
}

// PlatformStore persists Access Federation targets, platform federations
// and topologies (decision 0025).
type PlatformStore interface {
	// PutAccessTarget creates or replaces the target with t.Name.
	PutAccessTarget(ctx context.Context, t model.AccessFederationTarget) error
	// AccessTarget returns one target.
	AccessTarget(ctx context.Context, name string) (model.AccessFederationTarget, error)
	// AccessTargets returns every target ordered by name.
	AccessTargets(ctx context.Context) ([]model.AccessFederationTarget, error)
	// DeleteAccessTarget removes a target.
	DeleteAccessTarget(ctx context.Context, name string) error
	// PauseAccessTarget records the target paused at at, leaving its other
	// fields as they are; kernel.ErrNotFound when there is none.
	PauseAccessTarget(ctx context.Context, name string, at time.Time) error
	// ResumeAccessTarget ends the target's pause and records at as its last
	// full broadcast; kernel.ErrNotFound when there is none.
	ResumeAccessTarget(ctx context.Context, name string, at time.Time) error

	// PutAccessSource creates or replaces the record of the source s.Origin.
	PutAccessSource(ctx context.Context, s model.AccessFederationSource) error
	// AccessSource returns the record of one source; kernel.ErrNotFound when
	// none has broadcast to this instance.
	AccessSource(ctx context.Context, origin string) (model.AccessFederationSource, error)

	// HoldIdentityChange creates or replaces the change held for
	// (h.Origin, h.Entity, h.Key).
	HoldIdentityChange(ctx context.Context, h model.HeldIdentityChange) error
	// ReleaseIdentityChange removes a held change; none is not an error.
	ReleaseIdentityChange(ctx context.Context, origin, entity, key string) error
	// HeldIdentityChanges returns the changes held from origin, every
	// origin's for "", ordered by origin, entity type and key.
	HeldIdentityChanges(ctx context.Context, origin string) ([]model.HeldIdentityChange, error)

	// PutFederation creates or replaces the federation with f.ID;
	// kernel.ErrConflict when another federation holds f.Name.
	PutFederation(ctx context.Context, f model.PlatformFederation) error
	// Federation returns one federation.
	Federation(ctx context.Context, id string) (model.PlatformFederation, error)
	// Federations returns every federation ordered by ID.
	Federations(ctx context.Context) ([]model.PlatformFederation, error)
	// DeleteFederation removes a federation.
	DeleteFederation(ctx context.Context, id string) error

	// PutTopology creates or replaces the topology with t.Key and its sites;
	// kernel.ErrConflict when two sites share a name.
	PutTopology(ctx context.Context, t model.Topology) error
	// Topology returns one topology with its sites ordered by site name.
	Topology(ctx context.Context, key string) (model.Topology, error)
	// Topologies returns every topology ordered by key.
	Topologies(ctx context.Context) ([]model.Topology, error)
	// DeleteTopology removes a topology and its sites.
	DeleteTopology(ctx context.Context, key string) error
}
