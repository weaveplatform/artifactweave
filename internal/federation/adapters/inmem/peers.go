package inmem

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// The tables have the SQL tables' names.
const (
	tPeers         = "peers"
	tPairingNonces = "pairing_nonces"
	tRequestNonces = "peer_request_nonces"
	tResyncs       = "stream_resyncs"
	tFedMembers    = "federation_members"
	tConfigStamps  = "federation_config_stamps"
	tFullSyncs     = "full_sync_runs"
	tAccessTargets = "access_federation_targets"
	tPlatformFeds  = "platform_federations"
	tTopologies    = "topologies"
	tAccessSources = "access_federation_sources"
	tAccessHeld    = "access_federation_held"
)

// heldKey is a held identity change's key: its origin, entity type and key.
type heldKey struct{ origin, entity, key string }

// peersPair is a federation member's key: a repository and a peer.
type peersPair struct{ a, b string }

// Peers returns the peer store: paired instances and the pairing nonces
// that admit new ones (decision 0021).
func (s *Store) Peers() port.PeerStore { return peerStore{s} }

type peerStore struct{ s *Store }

func (p peerStore) t() *memtx.Table[string, model.Peer] {
	return memtx.TableOf[string, model.Peer](p.s.Store, tPeers)
}

func (p peerStore) nonces() *memtx.Table[string, model.PairingNonce] {
	return memtx.TableOf[string, model.PairingNonce](p.s.Store, tPairingNonces)
}

// useCaseSet sorts and deduplicates use cases, the form they are stored in.
func useCaseSet(in []model.UseCase) []model.UseCase {
	if in == nil {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func (p peerStore) Put(ctx context.Context, peer model.Peer) error {
	return p.s.Do(ctx, func() error {
		peer.UseCases = useCaseSet(peer.UseCases)
		if peer.Delivery == "" {
			peer.Delivery = model.DeliveryPush
		}
		peer.ClockSkew = peer.ClockSkew.Truncate(time.Millisecond)
		// The SQL stores' unique index on follower_id.
		if peer.FollowerID != "" && len(p.t().Sorted(func(id string, v model.Peer) bool {
			return id != peer.InstanceID && v.FollowerID == peer.FollowerID
		}, nil)) > 0 {
			return memtx.Conflict("peer follower id", peer.FollowerID)
		}
		p.t().Put(peer.InstanceID, peer)
		p.revisions().Put(peer.InstanceID, port.PeerRevision{Grant: rand.Text(), Failure: "initial"})
		return nil
	})
}

func (p peerStore) Get(ctx context.Context, instanceID string) (model.Peer, error) {
	var out model.Peer
	err := p.s.Do(ctx, func() error {
		var ok bool
		if out, ok = p.t().Get(instanceID); !ok {
			return memtx.NotFound("peer", instanceID)
		}
		return nil
	})
	return out, err
}

func (p peerStore) List(ctx context.Context, f port.PeerFilter) ([]model.Peer, error) {
	var out []model.Peer
	err := p.s.Do(ctx, func() error {
		out = p.t().All(func(_ string, v model.Peer) bool {
			return f.UseCase == "" || v.Has(f.UseCase)
		}, func(a, b model.Peer) int { return strings.Compare(a.InstanceID, b.InstanceID) })
		return nil
	})
	return out, err
}

func (p peerStore) Delete(ctx context.Context, instanceID string) error {
	return p.s.Do(ctx, func() error {
		p.revisions().Del(instanceID)
		if !p.t().Del(instanceID) {
			return memtx.NotFound("peer", instanceID)
		}
		return nil
	})
}

func (p peerStore) SetProtocolVersion(ctx context.Context, instanceID string, major int) error {
	return p.s.Do(ctx, func() error {
		peer, ok := p.t().Get(instanceID)
		if !ok {
			return memtx.NotFound("peer", instanceID)
		}
		if major != instance.ProtocolVersion {
			revision, _ := p.revisions().Get(instanceID)
			revision.Failure = rand.Text()
			p.revisions().Put(instanceID, revision)
		}
		peer.ProtocolVersion = major
		p.t().Put(instanceID, peer)
		return nil
	})
}

func (p peerStore) SetLiveness(ctx context.Context, instanceID string, l model.Liveness) error {
	return p.s.Do(ctx, func() error {
		peer, ok := p.t().Get(instanceID)
		if !ok {
			return memtx.NotFound("peer", instanceID)
		}
		if l.Status != model.PeerOnline {
			revision, _ := p.revisions().Get(instanceID)
			revision.Failure = rand.Text()
			p.revisions().Put(instanceID, revision)
		}
		// The SQL store keeps the skew in whole milliseconds.
		peer.Status, peer.LastSeen, peer.ClockSkew = l.Status, l.LastSeen, l.ClockSkew.Truncate(time.Millisecond)
		p.t().Put(instanceID, peer)
		return nil
	})
}

func (p peerStore) SetDistributionSite(ctx context.Context, instanceID string, s model.DistributionSite) error {
	return p.s.Do(ctx, func() error {
		peer, ok := p.t().Get(instanceID)
		if !ok {
			return memtx.NotFound("peer", instanceID)
		}
		p.t().Put(instanceID, peer.WithSite(s))
		return nil
	})
}

func (p peerStore) AddNonce(ctx context.Context, n model.PairingNonce) error {
	return p.s.Do(ctx, func() error {
		k := string(n.NonceHash)
		if p.nonces().Has(k) {
			return memtx.Conflict("pairing nonce", fmt.Sprintf("%x", n.NonceHash))
		}
		p.nonces().Put(k, n)
		return nil
	})
}

func (p peerStore) RedeemNonce(
	ctx context.Context,
	hash []byte,
	redeemer string,
	now time.Time,
) (model.PairingNonce, error) {
	var out model.PairingNonce
	err := p.s.Do(ctx, func() error {
		n, ok := p.nonces().Get(string(hash))
		switch {
		case !ok:
			return memtx.NotFound("pairing nonce", fmt.Sprintf("%x", hash))
		case !kernel.Normalise(now).Before(n.ExpiresAt):
			return memtx.NotFound("pairing nonce expired", fmt.Sprintf("%x", hash))
		case !n.RedeemedAt.IsZero() && n.RedeemedBy == redeemer:
			out = n
			return nil
		case !n.RedeemedAt.IsZero():
			return memtx.Conflict("pairing nonce already redeemed", fmt.Sprintf("%x", hash))
		}
		n.RedeemedAt, n.RedeemedBy = now, redeemer
		p.nonces().Put(string(hash), n)
		out, _ = p.nonces().Get(string(hash))
		return nil
	})
	return out, err
}

func (p peerStore) DeleteNonce(ctx context.Context, hash []byte) error {
	return p.s.Do(ctx, func() error {
		if !p.nonces().Del(string(hash)) {
			return memtx.NotFound("pairing nonce", fmt.Sprintf("%x", hash))
		}
		return nil
	})
}

func (p peerStore) PruneNonces(ctx context.Context, before time.Time) (int64, error) {
	var n int64
	err := p.s.Do(ctx, func() error {
		before = kernel.Normalise(before)
		n = p.nonces().DeleteWhere(func(_ string, v model.PairingNonce) bool {
			return v.ExpiresAt.Before(before)
		})
		return nil
	})
	return n, err
}

// RequestNonces returns the replay cache of signed peer requests (decision
// 0021, Transport).
func (s *Store) RequestNonces() port.RequestNonceStore { return requestNonceStore{s} }

type requestNonceStore struct{ s *Store }

func (n requestNonceStore) t() *memtx.Table[string, time.Time] {
	return memtx.TableOf[string, time.Time](n.s.Store, tRequestNonces)
}

func (n requestNonceStore) Remember(ctx context.Context, hash []byte, expires, now time.Time) error {
	return n.s.Do(ctx, func() error {
		if live, ok := n.t().Get(string(hash)); ok && live.After(kernel.Normalise(now)) {
			return fmt.Errorf("remember peer request nonce: %w", kernel.ErrConflict)
		}
		n.t().Put(string(hash), expires)
		return nil
	})
}

func (n requestNonceStore) Prune(ctx context.Context, before time.Time) (int64, error) {
	var out int64
	err := n.s.Do(ctx, func() error {
		before = kernel.Normalise(before)
		out = n.t().DeleteWhere(func(_ string, expires time.Time) bool { return expires.Before(before) })
		return nil
	})
	return out, err
}

// Federation returns the federated repository store: members and full
// syncs (decision 0022).
func (s *Store) Federation() port.FederationStore { return federationStore{s} }

type federationStore struct{ s *Store }

func (f federationStore) members() *memtx.Table[peersPair, model.FederationMember] {
	return memtx.TableOf[peersPair, model.FederationMember](f.s.Store, tFedMembers)
}

func (f federationStore) runs() *memtx.Table[int64, model.FullSyncRun] {
	return memtx.TableOf[int64, model.FullSyncRun](f.s.Store, tFullSyncs)
}

func (f federationStore) SetMembers(
	ctx context.Context,
	repoKey string,
	members []model.FederationMember,
) error {
	return f.s.Do(ctx, func() error {
		seen := make(map[string]bool, len(members))
		for _, m := range members {
			if m.PeerInstanceID == "" {
				return fmt.Errorf(
					"federation member %q of %s has no peer: %w",
					m.BaseURL,
					repoKey,
					kernel.ErrInvalid,
				)
			}
			if seen[m.PeerInstanceID] {
				return memtx.Conflict("federation member of "+repoKey, m.PeerInstanceID)
			}
			seen[m.PeerInstanceID] = true
		}
		f.members().
			DeleteWhere(func(k peersPair, _ model.FederationMember) bool { return k.a == repoKey })
		for _, m := range members {
			m.RepoKey = repoKey
			f.members().Put(peersPair{repoKey, m.PeerInstanceID}, m)
		}
		return nil
	})
}

func (f federationStore) Members(
	ctx context.Context,
	repoKey string,
) ([]model.FederationMember, error) {
	var out []model.FederationMember
	err := f.s.Do(ctx, func() error {
		out = f.members().
			All(func(k peersPair, _ model.FederationMember) bool { return k.a == repoKey },
				func(a, b model.FederationMember) int { return strings.Compare(a.PeerInstanceID, b.PeerInstanceID) })
		return nil
	})
	return out, err
}

func (f federationStore) MembersWithPeer(
	ctx context.Context,
	peer string,
) ([]model.FederationMember, error) {
	var out []model.FederationMember
	err := f.s.Do(ctx, func() error {
		out = f.members().
			All(func(k peersPair, _ model.FederationMember) bool { return k.b == peer },
				func(a, b model.FederationMember) int { return strings.Compare(a.RepoKey, b.RepoKey) })
		return nil
	})
	return out, err
}

func (f federationStore) configStamps() *memtx.Table[string, model.ConfigStamp] {
	return memtx.TableOf[string, model.ConfigStamp](f.s.Store, tConfigStamps)
}

func (f federationStore) ConfigStamp(ctx context.Context, repoKey string) (model.ConfigStamp, error) {
	var out model.ConfigStamp
	err := f.s.Do(ctx, func() error {
		out, _ = f.configStamps().Get(repoKey)
		return nil
	})
	return out, err
}

func (f federationStore) ReplaceConfigStamp(ctx context.Context, repoKey string, prev, next model.ConfigStamp) (bool, error) {
	var replaced bool
	err := f.s.Do(ctx, func() error {
		if held, _ := f.configStamps().Get(repoKey); held != prev {
			return nil
		}
		f.configStamps().Put(repoKey, next)
		replaced = true
		return nil
	})
	return replaced, err
}

func (f federationStore) MemberRepositories(ctx context.Context) ([]string, error) {
	var out []string
	err := f.s.Do(ctx, func() error {
		for _, m := range f.members().Sorted(nil, func(a, b model.FederationMember) int {
			return strings.Compare(a.RepoKey, b.RepoKey)
		}) {
			if len(out) == 0 || out[len(out)-1] != m.RepoKey {
				out = append(out, m.RepoKey)
			}
		}
		return nil
	})
	return out, err
}

func (f federationStore) CreateFullSync(
	ctx context.Context,
	r model.FullSyncRun,
) (model.FullSyncRun, error) {
	var out model.FullSyncRun
	err := f.s.Do(ctx, func() error {
		r.ID = f.s.NextID(tFullSyncs)
		r.Message = kernel.StoredErrorText(r.Message)
		f.runs().Put(r.ID, r)
		out, _ = f.runs().Get(r.ID)
		return nil
	})
	return out, err
}

func (f federationStore) FullSync(ctx context.Context, id int64) (model.FullSyncRun, error) {
	var out model.FullSyncRun
	err := f.s.Do(ctx, func() error {
		var ok bool
		if out, ok = f.runs().Get(id); !ok {
			return memtx.NotFound("full sync run", id)
		}
		return nil
	})
	return out, err
}

func (f federationStore) UpdateFullSync(ctx context.Context, r model.FullSyncRun) error {
	return f.s.Do(ctx, func() error {
		if !f.runs().Has(r.ID) {
			return memtx.NotFound("full sync run", r.ID)
		}
		r.Message = kernel.StoredErrorText(r.Message)
		f.runs().Put(r.ID, r)
		return nil
	})
}

func (f federationStore) FullSyncs(
	ctx context.Context, repoKey string, p kernel.Page,
) ([]model.FullSyncRun, string, error) {
	var (
		out  []model.FullSyncRun
		next string
	)
	err := f.s.Do(ctx, func() error {
		var err error
		out, next, err = f.runs().Page(func(_ int64, v model.FullSyncRun) bool {
			return repoKey == "" || v.RepoKey == repoKey
		}, func(a, b model.FullSyncRun) int { return cmp.Compare(b.ID, a.ID) },
			p,
			true,
			func(v model.FullSyncRun) []any { return []any{v.ID} },
		)
		return err //nolint:wrapcheck // Page's error wraps kernel.ErrInvalidCursor
	})
	return out, next, err
}

// Platform returns the platform federation store: access federation
// targets, platform federations and topologies (decision 0025).
func (s *Store) Platform() port.PlatformStore { return platformStore{s} }

type platformStore struct{ s *Store }

func (p platformStore) targets() *memtx.Table[string, model.AccessFederationTarget] {
	return memtx.TableOf[string, model.AccessFederationTarget](p.s.Store, tAccessTargets)
}

func (p platformStore) feds() *memtx.Table[string, model.PlatformFederation] {
	return memtx.TableOf[string, model.PlatformFederation](p.s.Store, tPlatformFeds)
}

func (p platformStore) topologies() *memtx.Table[string, model.Topology] {
	return memtx.TableOf[string, model.Topology](p.s.Store, tTopologies)
}

func (p platformStore) PutAccessTarget(ctx context.Context, t model.AccessFederationTarget) error {
	return p.s.Do(ctx, func() error {
		p.targets().Put(t.Name, t)
		return nil
	})
}

func (p platformStore) AccessTarget(
	ctx context.Context,
	name string,
) (model.AccessFederationTarget, error) {
	var out model.AccessFederationTarget
	err := p.s.Do(ctx, func() error {
		var ok bool
		if out, ok = p.targets().Get(name); !ok {
			return memtx.NotFound("access federation target", name)
		}
		return nil
	})
	return out, err
}

func (p platformStore) AccessTargets(ctx context.Context) ([]model.AccessFederationTarget, error) {
	var out []model.AccessFederationTarget
	err := p.s.Do(ctx, func() error {
		out = p.targets().
			All(nil, func(a, b model.AccessFederationTarget) int { return strings.Compare(a.Name, b.Name) })
		return nil
	})
	return out, err
}

func (p platformStore) DeleteAccessTarget(ctx context.Context, name string) error {
	return p.s.Do(ctx, func() error {
		if !p.targets().Del(name) {
			return memtx.NotFound("access federation target", name)
		}
		return nil
	})
}

func (p platformStore) PauseAccessTarget(ctx context.Context, name string, at time.Time) error {
	return p.s.Do(ctx, func() error {
		t, ok := p.targets().Get(name)
		if !ok {
			return memtx.NotFound("access federation target", name)
		}
		t.PausedAt = at
		p.targets().Put(name, t)
		return nil
	})
}

func (p platformStore) ResumeAccessTarget(ctx context.Context, name string, at time.Time) error {
	return p.s.Do(ctx, func() error {
		t, ok := p.targets().Get(name)
		if !ok {
			return memtx.NotFound("access federation target", name)
		}
		t.PausedAt, t.BroadcastAt = time.Time{}, at
		p.targets().Put(name, t)
		return nil
	})
}

func (p platformStore) sources() *memtx.Table[string, model.AccessFederationSource] {
	return memtx.TableOf[string, model.AccessFederationSource](p.s.Store, tAccessSources)
}

func (p platformStore) held() *memtx.Table[heldKey, model.HeldIdentityChange] {
	return memtx.TableOf[heldKey, model.HeldIdentityChange](p.s.Store, tAccessHeld)
}

func (p platformStore) PutAccessSource(ctx context.Context, src model.AccessFederationSource) error {
	return p.s.Do(ctx, func() error {
		p.sources().Put(src.Origin, src)
		return nil
	})
}

func (p platformStore) AccessSource(ctx context.Context, origin string) (model.AccessFederationSource, error) {
	var out model.AccessFederationSource
	err := p.s.Do(ctx, func() error {
		var ok bool
		if out, ok = p.sources().Get(origin); !ok {
			return memtx.NotFound("access federation source", origin)
		}
		return nil
	})
	return out, err
}

func (p platformStore) HoldIdentityChange(ctx context.Context, h model.HeldIdentityChange) error {
	return p.s.Do(ctx, func() error {
		h.Message = kernel.StoredErrorText(h.Message)
		p.held().Put(heldKey{h.Origin, h.Entity, h.Key}, h)
		return nil
	})
}

func (p platformStore) ReleaseIdentityChange(ctx context.Context, origin, entity, key string) error {
	return p.s.Do(ctx, func() error {
		p.held().Del(heldKey{origin, entity, key})
		return nil
	})
}

func (p platformStore) HeldIdentityChanges(ctx context.Context, origin string) ([]model.HeldIdentityChange, error) {
	var out []model.HeldIdentityChange
	err := p.s.Do(ctx, func() error {
		out = p.held().All(
			func(k heldKey, _ model.HeldIdentityChange) bool { return origin == "" || k.origin == origin },
			func(a, b model.HeldIdentityChange) int {
				return cmp.Or(strings.Compare(a.Origin, b.Origin), strings.Compare(a.Entity, b.Entity), strings.Compare(a.Key, b.Key))
			})
		return nil
	})
	return out, err
}

func (p platformStore) PutFederation(ctx context.Context, f model.PlatformFederation) error {
	return p.s.Do(ctx, func() error {
		// The SQL stores' unique index on name.
		if len(p.feds().Sorted(func(id string, v model.PlatformFederation) bool {
			return id != f.ID && v.Name == f.Name
		}, nil)) > 0 {
			return memtx.Conflict("platform federation name", f.Name)
		}
		p.feds().Put(f.ID, f)
		return nil
	})
}

func (p platformStore) Federation(
	ctx context.Context,
	id string,
) (model.PlatformFederation, error) {
	var out model.PlatformFederation
	err := p.s.Do(ctx, func() error {
		var ok bool
		if out, ok = p.feds().Get(id); !ok {
			return memtx.NotFound("platform federation", id)
		}
		return nil
	})
	return out, err
}

func (p platformStore) Federations(ctx context.Context) ([]model.PlatformFederation, error) {
	var out []model.PlatformFederation
	err := p.s.Do(ctx, func() error {
		out = p.feds().
			All(nil, func(a, b model.PlatformFederation) int { return strings.Compare(a.ID, b.ID) })
		return nil
	})
	return out, err
}

func (p platformStore) DeleteFederation(ctx context.Context, id string) error {
	return p.s.Do(ctx, func() error {
		if !p.feds().Del(id) {
			return memtx.NotFound("platform federation", id)
		}
		return nil
	})
}

func (p platformStore) PutTopology(ctx context.Context, t model.Topology) error {
	return p.s.Do(ctx, func() error {
		if t.Sites != nil {
			t.Sites = slices.Clone(t.Sites)
			slices.SortFunc(
				t.Sites,
				func(a, b model.TopologySite) int { return strings.Compare(a.SiteName, b.SiteName) },
			)
			for i := 1; i < len(t.Sites); i++ {
				if t.Sites[i].SiteName == t.Sites[i-1].SiteName {
					return memtx.Conflict("topology "+t.Key+" site", t.Sites[i].SiteName)
				}
			}
		}
		p.topologies().Put(t.Key, t)
		return nil
	})
}

func (p platformStore) Topology(ctx context.Context, key string) (model.Topology, error) {
	var out model.Topology
	err := p.s.Do(ctx, func() error {
		var ok bool
		if out, ok = p.topologies().Get(key); !ok {
			return memtx.NotFound("topology", key)
		}
		return nil
	})
	return out, err
}

func (p platformStore) Topologies(ctx context.Context) ([]model.Topology, error) {
	var out []model.Topology
	err := p.s.Do(ctx, func() error {
		out = p.topologies().
			All(nil, func(a, b model.Topology) int { return strings.Compare(a.Key, b.Key) })
		return nil
	})
	return out, err
}

func (p platformStore) DeleteTopology(ctx context.Context, key string) error {
	return p.s.Do(ctx, func() error {
		if !p.topologies().Del(key) {
			return memtx.NotFound("topology", key)
		}
		return nil
	})
}
