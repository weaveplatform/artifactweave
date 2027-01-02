package storetest

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
)

// runPeers covers the peer protocol's records (decision 0021), federated
// repository membership (0022) and platform federation (0025).
func runPeers(t *testing.T, newStore Factory) {
	t.Run("Peers", func(t *testing.T) { testPeers(t, newStore(t)) })
	t.Run("PairingNonces", func(t *testing.T) { testPairingNonces(t, newStore(t)) })
	t.Run("PairingNonceRace", func(t *testing.T) { testPairingNonceRace(t, newStore(t)) })
	t.Run("PeerProtocolVersion", func(t *testing.T) { testPeerProtocolVersion(t, newStore(t)) })
	t.Run("PeerRevisions", func(t *testing.T) { testPeerRevisions(t, newStore(t)) })
	t.Run("PeerLiveness", func(t *testing.T) { testPeerLiveness(t, newStore(t)) })
	t.Run("PeerDelivery", func(t *testing.T) { testPeerDelivery(t, newStore(t)) })
	t.Run("PeerDistributionSite", func(t *testing.T) { testPeerDistributionSite(t, newStore(t)) })
	t.Run("PeerFollowers", func(t *testing.T) { testPeerFollowers(t, newStore(t)) })
	t.Run("StreamResyncs", func(t *testing.T) { testStreamResyncs(t, newStore(t)) })
	t.Run("RequestNonces", func(t *testing.T) { testRequestNonces(t, newStore(t)) })
	t.Run("RequestNoncesConcurrent", func(t *testing.T) { testRequestNoncesConcurrent(t, newStore(t)) })
	t.Run("FederationMembers", func(t *testing.T) { testFederationMembers(t, newStore(t)) })
	t.Run("FederationConfigStamps", func(t *testing.T) { testFederationConfigStamps(t, newStore(t)) })
	t.Run("FederationConfigStampRace", func(t *testing.T) { testFederationConfigStampRace(t, newStore(t)) })
	t.Run("FullSyncs", func(t *testing.T) { testFullSyncs(t, newStore(t)) })
	t.Run("AccessTargets", func(t *testing.T) { testAccessTargets(t, newStore(t)) })
	t.Run("AccessTargetPause", func(t *testing.T) { testAccessTargetPause(t, newStore(t)) })
	t.Run("AccessSources", func(t *testing.T) { testAccessSources(t, newStore(t)) })
	t.Run("HeldIdentityChanges", func(t *testing.T) { testHeldIdentityChanges(t, newStore(t)) })
	t.Run("PlatformFederations", func(t *testing.T) { testPlatformFederations(t, newStore(t)) })
	t.Run("Topologies", func(t *testing.T) { testTopologies(t, newStore(t)) })
}

// cancelled returns a context that is already cancelled: every store call
// made with it must fail rather than read or write.
func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// failsCancelled asserts that each call fails on a cancelled context.
func failsCancelled(t *testing.T, calls map[string]func(context.Context) error) {
	t.Helper()
	ctx := cancelled()
	for name, call := range calls {
		if call(ctx) == nil {
			t.Errorf("%s succeeded on a cancelled context", name)
		}
	}
}

// peerID is the instance id of fixture instance i.
func peerID(i int) string {
	return fmt.Sprintf("jfrt@%08x-0000-4000-8000-%012x", i, i)
}

// peerKey is fixture instance i's Ed25519 key pair.
func peerKey(i int) (ed25519.PublicKey, ed25519.PrivateKey) {
	seed := make([]byte, ed25519.SeedSize)
	//nolint:gosec // G115: fixture numbers are small, so the byte is the number
	seed[0] = byte(i)
	priv := ed25519.NewKeyFromSeed(seed)
	return priv.Public().(ed25519.PublicKey), priv //nolint:forcetypeassert // ed25519 public keys are this type
}

// peer builds fixture peer i.
func peer(i int, uses ...model.UseCase) model.Peer {
	pub, _ := peerKey(i)
	return model.Peer{
		InstanceID:             peerID(i),
		BaseURL:                fmt.Sprintf("https://edge-%d.example.com", i),
		PublicKey:              pub,
		ProtocolVersion:        instance.ProtocolVersion,
		UseCases:               uses,
		Status:                 model.PeerOnline,
		LastSeen:               storekit.At(i),
		ClockSkew:              time.Duration(i-2) * 1500 * time.Millisecond,
		DisplayName:            fmt.Sprintf("Edge %d", i),
		CityName:               "Cardiff",
		CountryCode:            "GB",
		EdgeRole:               i%2 == 0,
		ReceivesFederationOnly: i%2 == 0,
		FollowerID:             []string{"", fmt.Sprintf("follower-%d", i)}[i%2],
		Delivery:               []model.Delivery{model.DeliveryPush, model.DeliveryPull, model.DeliveryPulled}[i%3],
	}
}

// testPeerDelivery: a peer recorded without a delivery is pushed to, and
// each delivery survives a round trip and a replacement.
func testPeerDelivery(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Peers()
	p := peer(4)
	p.Delivery = ""
	storekit.Must(t, ps.Put(ctx, p))
	if got := storekit.Get[model.Peer](t)(ps.Get(ctx, p.InstanceID)); got.Delivery != model.DeliveryPush {
		t.Fatalf("a peer put without a delivery reads %q, want push", got.Delivery)
	}
	for _, d := range []model.Delivery{model.DeliveryPull, model.DeliveryPulled, model.DeliveryPush} {
		p.Delivery = d
		storekit.Must(t, ps.Put(ctx, p))
		if got := storekit.Get[model.Peer](t)(ps.Get(ctx, p.InstanceID)); got.Delivery != d {
			t.Fatalf("delivery %q reads back %q", d, got.Delivery)
		}
		all := storekit.Get[[]model.Peer](t)(ps.List(ctx, port.PeerFilter{}))
		if len(all) != 1 || all[0].Delivery != d {
			t.Fatalf("List after delivery %q: %+v", d, all)
		}
	}
}

// testPeerFollowers: a follower id names one peer (TOPO-02). Another peer
// put with it is refused, while the peer holding it is replaced as usual,
// any number of peers have none, and a removed peer's id is free again.
func testPeerFollowers(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Peers()
	a, b, c := peer(1), peer(3), peer(2)
	b.FollowerID, c.FollowerID = "", ""
	for _, p := range []model.Peer{a, b, c} {
		storekit.Must(t, ps.Put(ctx, p))
	}
	taken := b
	taken.FollowerID = a.FollowerID
	storekit.WantErr(t, ps.Put(ctx, taken), kernel.ErrConflict)
	if got := storekit.Get[model.Peer](t)(ps.Get(ctx, b.InstanceID)); got.FollowerID != "" {
		t.Fatalf("a refused follower id was recorded: %+v", got)
	}
	moved := a
	moved.BaseURL = "https://moved.example.com"
	storekit.Must(t, ps.Put(ctx, moved))
	if got := storekit.Get[model.Peer](t)(ps.Get(ctx, a.InstanceID)); got.FollowerID != a.FollowerID ||
		got.BaseURL != moved.BaseURL {
		t.Fatalf("the follower replaced: %+v", got)
	}
	storekit.Must(t, ps.Delete(ctx, a.InstanceID))
	storekit.Must(t, ps.Put(ctx, taken))
	if got := storekit.Get[model.Peer](t)(ps.Get(ctx, b.InstanceID)); got.FollowerID != a.FollowerID {
		t.Fatalf("a removed follower's id was not freed: %+v", got)
	}
}

// testStreamResyncs: flags are keyed by origin, receiver and stream, listed
// for either side, replaced, cleared one at a time and dropped with a peer.
func testStreamResyncs(t *testing.T, s port.Store) {
	ctx := context.Background()
	rs := s.Resyncs()
	self, a, b := peerID(1), peerID(2), peerID(3)
	storekit.Same(t, "Resyncs of none", []model.StreamResync(nil),
		storekit.Get[[]model.StreamResync](t)(rs.Resyncs(ctx, "")))
	flags := []model.StreamResync{
		{Origin: self, Receiver: a, Stream: "repo:x", Position: 3, Flagged: storekit.At(1)},
		{Origin: self, Receiver: b, Stream: "repo:x", Position: 0, Flagged: storekit.At(2)},
		{Origin: a, Receiver: self, Stream: "repo:x", Position: 9, Flagged: storekit.At(3)},
		{Origin: a, Receiver: self, Stream: "repo:y", Position: 1, Flagged: storekit.At(4)},
	}
	for _, f := range flags {
		storekit.Must(t, rs.Flag(ctx, f))
	}
	storekit.Same(t, "Resyncs of every instance", flags,
		storekit.Get[[]model.StreamResync](t)(rs.Resyncs(ctx, "")))
	storekit.Same(t, "Resyncs naming a", []model.StreamResync{flags[0], flags[2], flags[3]},
		storekit.Get[[]model.StreamResync](t)(rs.Resyncs(ctx, a)))
	again := flags[0]
	again.Position, again.Flagged = 5, storekit.At(9)
	storekit.Must(t, rs.Flag(ctx, again))
	storekit.Same(t, "Resyncs naming b after a replacement", []model.StreamResync{flags[1]},
		storekit.Get[[]model.StreamResync](t)(rs.Resyncs(ctx, b)))
	storekit.Same(t, "the replaced flag", []model.StreamResync{again, flags[2], flags[3]},
		storekit.Get[[]model.StreamResync](t)(rs.Resyncs(ctx, a)))
	storekit.Must(t, rs.Clear(ctx, self, b, "repo:x"))
	storekit.Must(t, rs.Clear(ctx, self, b, "repo:x"))
	storekit.Same(t, "Resyncs naming b after Clear", []model.StreamResync(nil),
		storekit.Get[[]model.StreamResync](t)(rs.Resyncs(ctx, b)))
	storekit.Must(t, rs.DeletePeer(ctx, a))
	storekit.Same(t, "Resyncs after DeletePeer", []model.StreamResync(nil),
		storekit.Get[[]model.StreamResync](t)(rs.Resyncs(ctx, "")))
	failsCancelled(t, map[string]func(context.Context) error{
		"Flag":       func(ctx context.Context) error { return rs.Flag(ctx, flags[0]) },
		"Resyncs":    func(ctx context.Context) error { _, err := rs.Resyncs(ctx, ""); return err }, //nolint:wrapcheck // the error is the subject
		"Clear":      func(ctx context.Context) error { return rs.Clear(ctx, self, a, "repo:x") },
		"DeletePeer": func(ctx context.Context) error { return rs.DeletePeer(ctx, a) },
	})
}

func testPeers(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Peers()
	_, err := ps.Get(ctx, peerID(1))
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ps.Delete(ctx, peerID(1)), kernel.ErrNotFound)

	p1 := peer(1, model.UseFederatedRepo, model.UseDistribution, model.UseFederatedRepo)
	p2 := peer(2, model.UseDistribution)
	p3 := peer(3)
	for _, p := range []model.Peer{p3, p1, p2} {
		storekit.Must(t, ps.Put(ctx, p))
	}
	// Use cases are a set, returned sorted.
	wantP1 := p1
	wantP1.UseCases = []model.UseCase{model.UseDistribution, model.UseFederatedRepo}
	got := storekit.Get[model.Peer](t)(ps.Get(ctx, p1.InstanceID))
	storekit.Same(t, "Get", wantP1, got)

	// Neither the caller's input nor a returned value aliases the store.
	p1.UseCases[0] = model.UseAccessFederation
	got.UseCases[0] = model.UseAccessFederation
	got.PublicKey[0]++
	storekit.Same(
		t,
		"Get after mutating copies",
		wantP1,
		storekit.Get[model.Peer](t)(ps.Get(ctx, p1.InstanceID)),
	)

	all := storekit.Get[[]model.Peer](t)(ps.List(ctx, port.PeerFilter{}))
	storekit.Same(t, "List", []model.Peer{wantP1, p2, p3}, all)
	dist := storekit.Get[[]model.Peer](
		t,
	)(
		ps.List(ctx, port.PeerFilter{UseCase: model.UseDistribution}),
	)
	storekit.Same(t, "List distribution", []model.Peer{wantP1, p2}, dist)
	none := storekit.Get[[]model.Peer](
		t,
	)(
		ps.List(ctx, port.PeerFilter{UseCase: model.UsePlatformFederation}),
	)
	storekit.Same(t, "List platform-federation", []model.Peer(nil), none)

	// Put replaces, use cases included.
	moved := peer(1, model.UseAccessFederation)
	moved.BaseURL = "https://moved.example.com"
	moved.Status = model.PeerOffline
	moved.LastSeen = storekit.At(30)
	storekit.Must(t, ps.Put(ctx, moved))
	storekit.Same(
		t,
		"Get after replace",
		moved,
		storekit.Get[model.Peer](t)(ps.Get(ctx, moved.InstanceID)),
	)
	dist = storekit.Get[[]model.Peer](
		t,
	)(
		ps.List(ctx, port.PeerFilter{UseCase: model.UseDistribution}),
	)
	storekit.Same(t, "List distribution after replace", []model.Peer{p2}, dist)

	storekit.Must(t, ps.Delete(ctx, p2.InstanceID))
	_, err = ps.Get(ctx, p2.InstanceID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	dist = storekit.Get[[]model.Peer](
		t,
	)(
		ps.List(ctx, port.PeerFilter{UseCase: model.UseDistribution}),
	)
	storekit.Same(t, "List distribution after delete", []model.Peer(nil), dist)
	// A peer put again after deletion starts with only its new use cases.
	again := peer(2, model.UseFederatedRepo)
	storekit.Must(t, ps.Put(ctx, again))
	storekit.Same(
		t,
		"Get after re-adding",
		again,
		storekit.Get[model.Peer](t)(ps.Get(ctx, again.InstanceID)),
	)
	//nolint:wrapcheck // each case checks only that the call fails
	failsCancelled(t, map[string]func(context.Context) error{
		"Put":    func(ctx context.Context) error { return ps.Put(ctx, again) },
		"Get":    func(ctx context.Context) error { _, err := ps.Get(ctx, again.InstanceID); return err },
		"List":   func(ctx context.Context) error { _, err := ps.List(ctx, port.PeerFilter{}); return err },
		"Delete": func(ctx context.Context) error { return ps.Delete(ctx, again.InstanceID) },
	})
}

// testPeerProtocolVersion records the major version a peer last sent and
// leaves the rest of its record as it was (decision 0021, Versioning).
func testPeerProtocolVersion(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Peers()
	storekit.WantErr(t, ps.SetProtocolVersion(ctx, peerID(1), 2), kernel.ErrNotFound)
	p := peer(1, model.UseFederatedRepo)
	storekit.Must(t, ps.Put(ctx, p))
	storekit.Must(t, ps.SetProtocolVersion(ctx, p.InstanceID, 2))
	want := p
	want.ProtocolVersion = 2
	storekit.Same(t, "Get after SetProtocolVersion", want, storekit.Get[model.Peer](t)(ps.Get(ctx, p.InstanceID)))
	failsCancelled(t, map[string]func(context.Context) error{
		"SetProtocolVersion": func(ctx context.Context) error { return ps.SetProtocolVersion(ctx, p.InstanceID, 1) },
	})
}

// testPeerLiveness records a status read's outcome on a peer and nothing
// else: the key, use cases and what the administrator set stay. The skew
// keeps whole milliseconds, its sign included.
func testPeerLiveness(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Peers()
	l := model.Liveness{Status: model.PeerUnauthorized, LastSeen: storekit.At(7), ClockSkew: -2500 * time.Millisecond}
	storekit.WantErr(t, ps.SetLiveness(ctx, peerID(1), l), kernel.ErrNotFound)
	p := peer(1, model.UseFederatedRepo, model.UseFederatedRepoRead)
	storekit.Must(t, ps.Put(ctx, p))
	storekit.Must(t, ps.SetLiveness(ctx, p.InstanceID, model.Liveness{
		Status: l.Status, LastSeen: l.LastSeen, ClockSkew: l.ClockSkew - 400*time.Microsecond,
	}))
	want := p
	want.Status, want.LastSeen, want.ClockSkew = l.Status, l.LastSeen, l.ClockSkew
	storekit.Same(t, "Get after SetLiveness", want, storekit.Get[model.Peer](t)(ps.Get(ctx, p.InstanceID)))
	// A peer never seen keeps no time.
	storekit.Must(t, ps.SetLiveness(ctx, p.InstanceID, model.Liveness{Status: model.PeerOffline}))
	want.Status, want.LastSeen, want.ClockSkew = model.PeerOffline, time.Time{}, 0
	storekit.Same(t, "Get after SetLiveness unseen", want, storekit.Get[model.Peer](t)(ps.Get(ctx, p.InstanceID)))
	failsCancelled(t, map[string]func(context.Context) error{
		"SetLiveness": func(ctx context.Context) error { return ps.SetLiveness(ctx, p.InstanceID, l) },
	})
}

// testPeerDistributionSite records a peer's report of its distribution
// settings and nothing else: the key, use cases, liveness, delivery and
// follower id stay. A site name that is the peer's instance id, the
// default, is kept as no display name.
func testPeerDistributionSite(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Peers()
	site := model.DistributionSite{EdgeRole: true, SiteName: "edge-eu", CityName: "Lisbon", CountryCode: "PT"}
	storekit.WantErr(t, ps.SetDistributionSite(ctx, peerID(1), site), kernel.ErrNotFound)
	p := peer(1, model.UseDistribution, model.UseFederatedRepo)
	storekit.Must(t, ps.Put(ctx, p))
	storekit.Must(t, ps.SetDistributionSite(ctx, p.InstanceID, site))
	want := p
	want.DisplayName, want.CityName, want.CountryCode, want.EdgeRole = "edge-eu", "Lisbon", "PT", true
	got := storekit.Get[model.Peer](t)(ps.Get(ctx, p.InstanceID))
	storekit.Same(t, "Get after SetDistributionSite", want, got)
	if got.Site() != site {
		t.Errorf("Site() = %+v, want %+v", got.Site(), site)
	}
	// The default site name, an edge turned off and an unset location.
	def := model.DistributionSite{SiteName: p.InstanceID}
	storekit.Must(t, ps.SetDistributionSite(ctx, p.InstanceID, def))
	want.DisplayName, want.CityName, want.CountryCode, want.EdgeRole = "", "", "", false
	got = storekit.Get[model.Peer](t)(ps.Get(ctx, p.InstanceID))
	storekit.Same(t, "Get after SetDistributionSite default", want, got)
	if got.Site() != def {
		t.Errorf("Site() = %+v, want %+v", got.Site(), def)
	}
	failsCancelled(t, map[string]func(context.Context) error{
		"SetDistributionSite": func(ctx context.Context) error { return ps.SetDistributionSite(ctx, p.InstanceID, site) },
	})
}

// testRequestNonces covers the replay cache of signed peer requests: a live
// entry refuses its hash, an expired one is replaced, and pruning removes
// only expired entries.
func testRequestNonces(t *testing.T, s port.Store) {
	ctx := context.Background()
	rn := s.RequestNonces()
	a, b := []byte{0x01, 0xaa}, []byte{0x02, 0xbb}
	storekit.Must(t, rn.Remember(ctx, a, storekit.At(5), storekit.At(0)))
	storekit.Must(t, rn.Remember(ctx, b, storekit.At(20), storekit.At(0)))
	storekit.WantErr(t, rn.Remember(ctx, a, storekit.At(9), storekit.At(4)), kernel.ErrConflict)
	// At its expiry the entry no longer refuses, and the new one replaces it.
	storekit.Must(t, rn.Remember(ctx, a, storekit.At(10), storekit.At(5)))
	storekit.WantErr(t, rn.Remember(ctx, a, storekit.At(12), storekit.At(9)), kernel.ErrConflict)

	n := storekit.Get[int64](t)(rn.Prune(ctx, storekit.At(10)))
	if n != 0 {
		t.Errorf("Prune before every expiry removed %d", n)
	}
	if n = storekit.Get[int64](t)(rn.Prune(ctx, storekit.At(11))); n != 1 {
		t.Errorf("Prune removed %d, want the one expired entry", n)
	}
	storekit.Must(t, rn.Remember(ctx, a, storekit.At(15), storekit.At(11)))
	storekit.WantErr(t, rn.Remember(ctx, b, storekit.At(25), storekit.At(11)), kernel.ErrConflict)
	failsCancelled(t, map[string]func(context.Context) error{
		"Remember": func(ctx context.Context) error { return rn.Remember(ctx, []byte{9}, storekit.At(1), storekit.At(0)) },
		"Prune": func(ctx context.Context) error {
			_, err := rn.Prune(ctx, storekit.At(0))
			return err //nolint:wrapcheck // failsCancelled checks the store's own error
		},
	})
}

// testRequestNoncesConcurrent remembers one hash from many goroutines at
// once: exactly one succeeds, so one signed request is accepted once.
func testRequestNoncesConcurrent(t *testing.T, s port.Store) {
	const n = 16
	var (
		wg        sync.WaitGroup
		ok, taken atomic.Int32
	)
	for range n {
		wg.Go(func() {
			err := s.RequestNonces().Remember(context.Background(), []byte{0x42}, storekit.At(5), storekit.At(0))
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, kernel.ErrConflict):
				taken.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 || taken.Load() != n-1 {
		t.Errorf("%d remembered and %d refused, want 1 and %d", ok.Load(), taken.Load(), n-1)
	}
}

// nonce builds a pairing nonce with hash byte i expiring at minute exp.
func nonce(i, exp int) model.PairingNonce {
	return model.PairingNonce{
		//nolint:gosec // G115: fixture numbers are small, so the byte is the number
		NonceHash: []byte{0xaa, byte(i), 0x00, 0xff},
		UseCase:   model.UseFederatedRepo,
		ExpiresAt: storekit.At(exp),
	}
}

func testPairingNonces(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Peers()
	n1, n2, n3 := nonce(1, 10), nonce(2, 10), nonce(3, 30)
	for _, n := range []model.PairingNonce{n1, n2, n3} {
		storekit.Must(t, ps.AddNonce(ctx, n))
	}
	storekit.WantErr(t, ps.AddNonce(ctx, n1), kernel.ErrConflict)

	const (
		redeemer = "jfrt@00000001-0000-4000-8000-000000000001 key-a"
		other    = "jfrt@00000002-0000-4000-8000-000000000002 key-b"
	)
	_, err := ps.RedeemNonce(ctx, []byte{0x01}, redeemer, storekit.At(0))
	storekit.WantErr(t, err, kernel.ErrNotFound)
	// Expired: after the expiry, and at the very instant of it.
	_, err = ps.RedeemNonce(ctx, n1.NonceHash, redeemer, storekit.At(11))
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = ps.RedeemNonce(ctx, n1.NonceHash, redeemer, storekit.At(10))
	storekit.WantErr(t, err, kernel.ErrNotFound)

	got := storekit.Get[model.PairingNonce](t)(ps.RedeemNonce(ctx, n2.NonceHash, redeemer, storekit.At(5)))
	redeemed := n2
	redeemed.RedeemedAt, redeemed.RedeemedBy = storekit.At(5), redeemer
	storekit.Same(t, "RedeemNonce", redeemed, got)
	// Single use: another redeemer is refused, while the one that holds it
	// gets the same nonce back, unchanged, until it expires.
	_, err = ps.RedeemNonce(ctx, n2.NonceHash, other, storekit.At(6))
	storekit.WantErr(t, err, kernel.ErrConflict)
	again := storekit.Get[model.PairingNonce](t)(ps.RedeemNonce(ctx, n2.NonceHash, redeemer, storekit.At(7)))
	storekit.Same(t, "RedeemNonce repeated by its redeemer", redeemed, again)
	_, err = ps.RedeemNonce(ctx, n2.NonceHash, redeemer, storekit.At(10))
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// A nonce added already redeemed, the redeeming side's claim on a
	// token, keeps its redeemer.
	claim := nonce(4, 40)
	claim.RedeemedAt, claim.RedeemedBy = storekit.At(1), redeemer
	storekit.Must(t, ps.AddNonce(ctx, claim))
	storekit.WantErr(t, ps.AddNonce(ctx, claim), kernel.ErrConflict)
	_, err = ps.RedeemNonce(ctx, claim.NonceHash, other, storekit.At(2))
	storekit.WantErr(t, err, kernel.ErrConflict)
	storekit.Must(t, ps.DeleteNonce(ctx, claim.NonceHash))
	storekit.WantErr(t, ps.DeleteNonce(ctx, claim.NonceHash), kernel.ErrNotFound)
	storekit.Must(t, ps.AddNonce(ctx, claim))

	pruned, err := ps.PruneNonces(ctx, storekit.At(20))
	storekit.Must(t, err)
	if pruned != 2 {
		t.Fatalf("PruneNonces = %d, want 2", pruned)
	}
	_, err = ps.RedeemNonce(ctx, n2.NonceHash, redeemer, storekit.At(6))
	storekit.WantErr(t, err, kernel.ErrNotFound)
	got = storekit.Get[model.PairingNonce](t)(ps.RedeemNonce(ctx, n3.NonceHash, redeemer, storekit.At(25)))
	if !got.RedeemedAt.Equal(storekit.Want(storekit.At(25))) {
		t.Fatalf("RedeemedAt = %v", got.RedeemedAt)
	}
	//nolint:wrapcheck // each case checks only that the call fails
	failsCancelled(t, map[string]func(context.Context) error{
		"AddNonce": func(ctx context.Context) error { return ps.AddNonce(ctx, nonce(9, 90)) },
		"RedeemNonce": func(ctx context.Context) error {
			_, err := ps.RedeemNonce(ctx, n3.NonceHash, redeemer, storekit.At(26))
			return err
		},
		"DeleteNonce": func(ctx context.Context) error { return ps.DeleteNonce(ctx, n3.NonceHash) },
		"PruneNonces": func(ctx context.Context) error { _, err := ps.PruneNonces(ctx, storekit.At(99)); return err },
	})
}

// testPairingNonceRace redeems one nonce from many redeemers at once, and
// claims one token's nonce many times at once: of each, exactly one
// succeeds and every other is refused as a conflict, the single use that a
// pairing token's two concurrent redemptions rely on (decision 0021).
func testPairingNonceRace(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Peers()
	n := nonce(5, 50)
	storekit.Must(t, ps.AddNonce(ctx, n))
	const racers = 8
	redeem := make(chan error, racers)
	claim := make(chan error, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := ps.RedeemNonce(ctx, n.NonceHash, fmt.Sprintf("redeemer-%d", i), storekit.At(1))
			redeem <- err
		}()
		go func() {
			defer wg.Done()
			c := nonce(6, 50)
			c.RedeemedAt, c.RedeemedBy = storekit.At(1), fmt.Sprintf("claim-%d", i)
			claim <- ps.AddNonce(ctx, c)
		}()
	}
	wg.Wait()
	close(redeem)
	close(claim)
	for name, results := range map[string]chan error{"RedeemNonce": redeem, "AddNonce": claim} {
		won := 0
		for err := range results {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, kernel.ErrConflict):
				t.Errorf("%s: a losing racer got %v, want a conflict", name, err)
			}
		}
		if won != 1 {
			t.Errorf("%s: %d racers succeeded, want exactly 1", name, won)
		}
	}
}

func testFederationMembers(t *testing.T, s port.Store) {
	ctx := context.Background()
	fs := s.Federation()
	member := func(repoKey string, peer int, enabled bool) model.FederationMember {
		return model.FederationMember{
			RepoKey:        repoKey,
			PeerInstanceID: peerID(peer),
			BaseURL: fmt.Sprintf(
				"https://edge-%d.example.com",
				peer,
			),
			RemoteRepoKey: repoKey + "-remote",
			Enabled:       enabled,
		}
	}
	storekit.Same(t, "Members of a repository with none", []model.FederationMember(nil),
		storekit.Get[[]model.FederationMember](t)(fs.Members(ctx, "r1")))
	storekit.Same(t, "MemberRepositories with none", []string(nil),
		storekit.Get[[]string](t)(fs.MemberRepositories(ctx)))

	// RepoKey on the input is overwritten by the repository being set; the
	// mode is kept as given.
	b, a := member("wrong", 2, false), member("wrong", 1, true)
	b.Mode = repo.ModeReceiver
	storekit.Must(t, fs.SetMembers(ctx, "r1", []model.FederationMember{b, a}))
	a.RepoKey, b.RepoKey = "r1", "r1"
	storekit.Same(
		t,
		"Members",
		[]model.FederationMember{a, b},
		storekit.Get[[]model.FederationMember](t)(fs.Members(ctx, "r1")),
	)
	r2a := member("r2", 1, true)
	storekit.Must(t, fs.SetMembers(ctx, "r2", []model.FederationMember{r2a}))
	storekit.Same(t, "MembersWithPeer", []model.FederationMember{a, r2a},
		storekit.Get[[]model.FederationMember](t)(fs.MembersWithPeer(ctx, peerID(1))))
	// No peer record backs these members, as after an unpairing that left
	// the repositories listing them (#2148): they still name both, once.
	storekit.Same(t, "MemberRepositories", []string{"r1", "r2"},
		storekit.Get[[]string](t)(fs.MemberRepositories(ctx)))

	// Invalid sets change nothing.
	storekit.WantErr(
		t,
		fs.SetMembers(ctx, "r1", []model.FederationMember{{BaseURL: "https://x"}}),
		kernel.ErrInvalid,
	)
	storekit.WantErr(
		t,
		fs.SetMembers(
			ctx,
			"r1",
			[]model.FederationMember{member("r1", 3, true), member("r1", 3, false)},
		),
		kernel.ErrConflict,
	)
	storekit.Same(t, "Members after refused sets", []model.FederationMember{a, b},
		storekit.Get[[]model.FederationMember](t)(fs.Members(ctx, "r1")))

	c := member("r1", 3, true)
	storekit.Must(t, fs.SetMembers(ctx, "r1", []model.FederationMember{c}))
	storekit.Same(
		t,
		"Members after replace",
		[]model.FederationMember{c},
		storekit.Get[[]model.FederationMember](t)(fs.Members(ctx, "r1")),
	)
	storekit.Must(t, fs.SetMembers(ctx, "r1", nil))
	storekit.Same(
		t,
		"Members after clearing",
		[]model.FederationMember(nil),
		storekit.Get[[]model.FederationMember](t)(fs.Members(ctx, "r1")),
	)
	storekit.Same(t, "MembersWithPeer after clearing", []model.FederationMember{r2a},
		storekit.Get[[]model.FederationMember](t)(fs.MembersWithPeer(ctx, peerID(1))))
	storekit.Same(t, "MemberRepositories after clearing", []string{"r2"},
		storekit.Get[[]string](t)(fs.MemberRepositories(ctx)))
}

// testFederationConfigStamps holds ReplaceConfigStamp to compare-and-set:
// a caller whose comparison was made against a stamp since replaced must be
// told, or it stores an older configuration over a newer one (#2711).
func testFederationConfigStamps(t *testing.T, s port.Store) {
	ctx := context.Background()
	fs := s.Federation()
	var none model.ConfigStamp
	first, second := model.ConfigStamp{Counter: 1, Origin: peerID(1)}, model.ConfigStamp{Counter: 2, Origin: peerID(2)}
	replace := func(name string, prev, next model.ConfigStamp, want bool, held model.ConfigStamp) {
		t.Helper()
		storekit.Same(t, name, want, storekit.Get[bool](t)(fs.ReplaceConfigStamp(ctx, "r1", prev, next)))
		storekit.Same(t, name+": stamp held", held, storekit.Get[model.ConfigStamp](t)(fs.ConfigStamp(ctx, "r1")))
	}
	storekit.Same(t, "ConfigStamp of a repository never stamped", none,
		storekit.Get[model.ConfigStamp](t)(fs.ConfigStamp(ctx, "r1")))
	replace("a stamp that was never held", first, second, false, none)
	replace("the first stamp", none, first, true, first)
	replace("a second first stamp", none, second, false, first)
	replace("the stamp held", first, second, true, second)
	replace("the stamp replaced", first, none, false, second)
	replace("the same counter from another origin", model.ConfigStamp{Counter: 2, Origin: peerID(1)}, first, false, second)
	// A repository created anew from an unstamped member's configuration
	// goes back to no stamp, and is stamped again from there.
	replace("back to no stamp", second, none, true, none)
	replace("stamped again", none, first, true, first)
	storekit.Same(t, "ConfigStamp of another repository", none,
		storekit.Get[model.ConfigStamp](t)(fs.ConfigStamp(ctx, "r2")))
	// Members are replaced without the stamp: it orders the configuration,
	// whoever its members are.
	storekit.Must(t, fs.SetMembers(ctx, "r1", nil))
	storekit.Same(t, "ConfigStamp after clearing members", first,
		storekit.Get[model.ConfigStamp](t)(fs.ConfigStamp(ctx, "r1")))
	failsCancelled(t, map[string]func(context.Context) error{
		"ConfigStamp": func(ctx context.Context) error { _, err := fs.ConfigStamp(ctx, "r1"); return err }, //nolint:wrapcheck // the error is the subject
		"ReplaceConfigStamp": func(ctx context.Context) error {
			_, err := fs.ReplaceConfigStamp(ctx, "r1", first, second)
			return err //nolint:wrapcheck // the error is the subject
		},
	})
}

// testFederationConfigStampRace races the two writers the compare-and-set
// exists for: several transactions that all compared against the same stamp
// and each store a configuration over it. Exactly one may, first on a
// repository never stamped and then on one that is; the rest are told the
// stamp moved and compare again.
func testFederationConfigStampRace(t *testing.T, s port.Store) {
	ctx := context.Background()
	fs := s.Federation()
	const racers = 8
	for _, prev := range []model.ConfigStamp{{}, {Counter: 1, Origin: peerID(0)}} {
		if prev.Stamped() {
			storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
				held, err := fs.ConfigStamp(ctx, "raced")
				if err != nil {
					return err //nolint:wrapcheck // the error is the subject
				}
				_, err = fs.ReplaceConfigStamp(ctx, "raced", held, prev)
				return err //nolint:wrapcheck // the error is the subject
			}))
		}
		won := make(chan int, racers)
		var wg sync.WaitGroup
		for i := range racers {
			wg.Go(func() {
				next := model.ConfigStamp{Counter: prev.Counter + 1, Origin: peerID(i + 1)}
				err := s.Tx(ctx, func(ctx context.Context) error {
					ok, err := fs.ReplaceConfigStamp(ctx, "raced", prev, next)
					if ok {
						won <- i + 1
					}
					return err //nolint:wrapcheck // the error is the subject
				})
				if err != nil {
					t.Errorf("racer %d: %v", i, err)
				}
			})
		}
		wg.Wait()
		close(won)
		var winners []int
		for w := range won {
			winners = append(winners, w)
		}
		if len(winners) != 1 {
			t.Fatalf("over %+v: %d racers replaced the stamp, want exactly 1", prev, len(winners))
		}
		storekit.Same(t, "the stamp held is the winner's", model.ConfigStamp{Counter: prev.Counter + 1, Origin: peerID(winners[0])},
			storekit.Get[model.ConfigStamp](t)(fs.ConfigStamp(ctx, "raced")))
	}
}

func testFullSyncs(t *testing.T, s port.Store) {
	ctx := context.Background()
	fs := s.Federation()
	_, err := fs.FullSync(ctx, 1)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, fs.UpdateFullSync(ctx, model.FullSyncRun{ID: 99}), kernel.ErrNotFound)

	const runs = 5
	created := make([]model.FullSyncRun, 0, runs)
	for i := range runs {
		repoKey := "r1"
		if i%2 == 1 {
			repoKey = "r2"
		}
		r := model.FullSyncRun{
			RepoKey: repoKey, PeerInstanceID: peerID(i), Forced: i == 0, SnapshotSeq: int64(10 * i),
			Started: storekit.At(i), Status: retentionapi.RunInProgress,
		}
		got := storekit.Get[model.FullSyncRun](t)(fs.CreateFullSync(ctx, r))
		if got.ID <= 0 || (len(created) > 0 && got.ID <= created[len(created)-1].ID) {
			t.Fatalf("CreateFullSync id = %d after %v", got.ID, created)
		}
		r.ID = got.ID
		storekit.Same(t, "CreateFullSync", r, got)
		created = append(created, r)
	}
	done := created[2]
	done.Finished, done.Status, done.ResultPaths = storekit.At(
		40,
	), retentionapi.RunCompleted, []string{
		"a/1.jar",
		"b/2.jar",
	}
	storekit.Must(t, fs.UpdateFullSync(ctx, done))
	got := storekit.Get[model.FullSyncRun](t)(fs.FullSync(ctx, done.ID))
	storekit.Same(t, "FullSync after update", done, got)
	got.ResultPaths[0] = "changed"
	storekit.Same(
		t,
		"FullSync after mutating a copy",
		done,
		storekit.Get[model.FullSyncRun](t)(fs.FullSync(ctx, done.ID)),
	)
	created[2] = done

	newest := slices.Clone(created)
	slices.Reverse(newest)
	all := storekit.Pages(
		t,
		2,
		func(p kernel.Page) ([]model.FullSyncRun, string, error) { return fs.FullSyncs(ctx, "", p) },
	)
	storekit.Same(t, "FullSyncs", newest, all)
	r1 := storekit.Pages(
		t,
		2,
		func(p kernel.Page) ([]model.FullSyncRun, string, error) { return fs.FullSyncs(ctx, "r1", p) },
	)
	storekit.Same(t, "FullSyncs of r1", []model.FullSyncRun{created[4], created[2], created[0]}, r1)

	_, _, err = fs.FullSyncs(ctx, "", kernel.Page{After: kernel.Cursor("not-a-number")})
	storekit.WantErr(t, err, kernel.ErrInvalidCursor)
	_, _, err = fs.FullSyncs(ctx, "", kernel.Page{After: kernel.Cursor("1", "2")})
	storekit.WantErr(t, err, kernel.ErrInvalidCursor)
	_, _, err = fs.FullSyncs(ctx, "", kernel.Page{After: "%%%"})
	storekit.WantErr(t, err, kernel.ErrInvalidCursor)
	//nolint:wrapcheck // each case checks only that the call fails
	failsCancelled(t, map[string]func(context.Context) error{
		"CreateFullSync": func(ctx context.Context) error { _, err := fs.CreateFullSync(ctx, done); return err },
		"FullSync":       func(ctx context.Context) error { _, err := fs.FullSync(ctx, done.ID); return err },
		"FullSyncs": func(ctx context.Context) error {
			_, _, err := fs.FullSyncs(ctx, "", kernel.Page{})
			return err
		},
		"SetMembers": func(ctx context.Context) error { return fs.SetMembers(ctx, "r1", nil) },
		"Members":    func(ctx context.Context) error { _, err := fs.Members(ctx, "r1"); return err },
	})
}

func testAccessTargets(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Platform()
	_, err := ps.AccessTarget(ctx, "edge")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ps.DeleteAccessTarget(ctx, "edge"), kernel.ErrNotFound)

	edge := model.AccessFederationTarget{
		Name:           "edge",
		PeerInstanceID: peerID(2),
		Active:         true,
		Entities:       []model.FederatedEntity{model.EntityUsers, model.EntityGroups},
		PermissionFilters: model.PatternFilter{
			Include: []string{"team-*"},
			Exclude: []string{"team-x"},
		},
		GroupFilters:  model.PatternFilter{Include: []string{"*"}},
		Created:       storekit.At(1),
		ForceOverride: true,
		PausedAt:      storekit.At(2),
		BroadcastAt:   storekit.At(3),
	}
	bare := model.AccessFederationTarget{Name: "bare", PeerInstanceID: peerID(3)}
	for _, v := range []model.AccessFederationTarget{edge, bare} {
		storekit.Must(t, ps.PutAccessTarget(ctx, v))
	}
	got := storekit.Get[model.AccessFederationTarget](t)(ps.AccessTarget(ctx, "edge"))
	storekit.Same(t, "AccessTarget", edge, got)
	got.Entities[0] = model.EntityTokens
	storekit.Same(
		t,
		"AccessTarget after mutating a copy",
		edge,
		storekit.Get[model.AccessFederationTarget](t)(ps.AccessTarget(ctx, "edge")),
	)
	storekit.Same(t, "AccessTargets", []model.AccessFederationTarget{bare, edge},
		storekit.Get[[]model.AccessFederationTarget](t)(ps.AccessTargets(ctx)))

	edge.Active, edge.Entities = false, []model.FederatedEntity{model.EntityPermissions}
	storekit.Must(t, ps.PutAccessTarget(ctx, edge))
	storekit.Same(
		t,
		"AccessTarget after replace",
		edge,
		storekit.Get[model.AccessFederationTarget](t)(ps.AccessTarget(ctx, "edge")),
	)
	storekit.Must(t, ps.DeleteAccessTarget(ctx, "bare"))
	storekit.Same(t, "AccessTargets after delete", []model.AccessFederationTarget{edge},
		storekit.Get[[]model.AccessFederationTarget](t)(ps.AccessTargets(ctx)))
}

// testAccessTargetPause covers the stale window's pause and the full
// broadcast that ends it, which change those fields alone.
func testAccessTargetPause(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Platform()
	storekit.WantErr(t, ps.PauseAccessTarget(ctx, "edge", storekit.At(1)), kernel.ErrNotFound)
	storekit.WantErr(t, ps.ResumeAccessTarget(ctx, "edge", storekit.At(1)), kernel.ErrNotFound)
	edge := model.AccessFederationTarget{
		Name: "edge", PeerInstanceID: peerID(2), Active: true,
		Entities: []model.FederatedEntity{model.EntityProjects, model.EntityEnvironments}, Created: storekit.At(1),
	}
	storekit.Must(t, ps.PutAccessTarget(ctx, edge))
	storekit.Must(t, ps.PauseAccessTarget(ctx, "edge", storekit.At(5)))
	want := edge
	want.PausedAt = storekit.At(5)
	storekit.Same(t, "paused target", want, storekit.Get[model.AccessFederationTarget](t)(ps.AccessTarget(ctx, "edge")))
	if !want.Paused() {
		t.Fatal("a target with PausedAt is not Paused")
	}
	storekit.Must(t, ps.ResumeAccessTarget(ctx, "edge", storekit.At(7)))
	want.PausedAt, want.BroadcastAt = time.Time{}, storekit.At(7)
	storekit.Same(t, "resumed target", want, storekit.Get[model.AccessFederationTarget](t)(ps.AccessTarget(ctx, "edge")))
}

func testAccessSources(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Platform()
	_, err := ps.AccessSource(ctx, peerID(1))
	storekit.WantErr(t, err, kernel.ErrNotFound)
	src := model.AccessFederationSource{
		Origin: peerID(1), Entities: []model.FederatedEntity{model.EntityUsers, model.EntityGroups},
		GroupFilters:      model.PatternFilter{Include: []string{"team-*"}},
		PermissionFilters: model.PatternFilter{Exclude: []string{"secret"}},
		ForceOverride:     true, BroadcastAt: storekit.At(4),
	}
	storekit.Must(t, ps.PutAccessSource(ctx, src))
	storekit.Same(t, "AccessSource", src, storekit.Get[model.AccessFederationSource](t)(ps.AccessSource(ctx, peerID(1))))
	src.Entities, src.ForceOverride = []model.FederatedEntity{model.EntityTokens}, false
	storekit.Must(t, ps.PutAccessSource(ctx, src))
	storekit.Same(t, "AccessSource after replace", src,
		storekit.Get[model.AccessFederationSource](t)(ps.AccessSource(ctx, peerID(1))))
}

func testHeldIdentityChanges(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Platform()
	storekit.Same(t, "nothing held", []model.HeldIdentityChange(nil),
		storekit.Get[[]model.HeldIdentityChange](t)(ps.HeldIdentityChanges(ctx, "")))
	held := []model.HeldIdentityChange{
		{
			Origin: peerID(1), Entity: "groups", Key: "b", Reason: model.HoldConflict, Change: []byte(`{"key":"b"}`),
			Message: "local group", Held: storekit.At(1),
		},
		{
			Origin: peerID(1), Entity: "users", Key: "a", Reason: model.HoldPending, Override: true,
			Change: []byte(`{"key":"a"}`), Held: storekit.At(2),
		},
		{Origin: peerID(2), Entity: "groups", Key: "a", Reason: model.HoldPending, Change: []byte(`{}`), Held: storekit.At(3)},
	}
	for _, h := range []model.HeldIdentityChange{held[2], held[1], held[0]} {
		storekit.Must(t, ps.HoldIdentityChange(ctx, h))
	}
	storekit.Same(t, "every origin's", held, storekit.Get[[]model.HeldIdentityChange](t)(ps.HeldIdentityChanges(ctx, "")))
	storekit.Same(t, "one origin's", held[:2],
		storekit.Get[[]model.HeldIdentityChange](t)(ps.HeldIdentityChanges(ctx, peerID(1))))
	held[1].Reason, held[1].Message = model.HoldConflict, "replaced"
	storekit.Must(t, ps.HoldIdentityChange(ctx, held[1]))
	storekit.Must(t, ps.ReleaseIdentityChange(ctx, peerID(1), "groups", "b"))
	storekit.Must(t, ps.ReleaseIdentityChange(ctx, peerID(1), "groups", "missing"))
	storekit.Same(t, "after replace and release", held[1:2],
		storekit.Get[[]model.HeldIdentityChange](t)(ps.HeldIdentityChanges(ctx, peerID(1))))

	// PostgreSQL refuses the text as it is, and the record with it (#2898).
	held[1].Message = storekit.ErrorText
	storekit.Must(t, ps.HoldIdentityChange(ctx, held[1]))
	held[1].Message = storekit.StoredErrorText
	storekit.Same(t, "the stored message", held[1:2],
		storekit.Get[[]model.HeldIdentityChange](t)(ps.HeldIdentityChanges(ctx, peerID(1))))
}

func testPlatformFederations(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Platform()
	_, err := ps.Federation(ctx, "f1")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ps.DeleteFederation(ctx, "f1"), kernel.ErrNotFound)

	f2 := model.PlatformFederation{
		ID: "f2", Name: "Europe", Description: "EU edges",
		ConnectionGroups: map[string][]string{"eu": {peerID(1), peerID(2)}, "uk": {peerID(3)}},
		Entities:         []string{"CURATION_POLICIES"},
	}
	f1 := model.PlatformFederation{ID: "f1", Name: "Empty"}
	for _, v := range []model.PlatformFederation{f2, f1} {
		storekit.Must(t, ps.PutFederation(ctx, v))
	}
	got := storekit.Get[model.PlatformFederation](t)(ps.Federation(ctx, "f2"))
	storekit.Same(t, "Federation", f2, got)
	got.ConnectionGroups["eu"][0] = "changed"
	storekit.Same(
		t,
		"Federation after mutating a copy",
		f2,
		storekit.Get[model.PlatformFederation](t)(ps.Federation(ctx, "f2")),
	)
	storekit.Same(
		t,
		"Federations",
		[]model.PlatformFederation{f1, f2},
		storekit.Get[[]model.PlatformFederation](t)(ps.Federations(ctx)),
	)

	f1.Description, f1.ConnectionGroups = "now with a group", map[string][]string{
		"all": {peerID(4)},
	}
	storekit.Must(t, ps.PutFederation(ctx, f1))
	storekit.Same(
		t,
		"Federation after replace",
		f1,
		storekit.Get[model.PlatformFederation](t)(ps.Federation(ctx, "f1")),
	)
	taken := model.PlatformFederation{ID: "f3", Name: f2.Name}
	storekit.WantErr(t, ps.PutFederation(ctx, taken), kernel.ErrConflict)
	if _, err := ps.Federation(ctx, "f3"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a federation refused for its name was stored: %v", err)
	}
	storekit.Must(t, ps.DeleteFederation(ctx, "f2"))
	storekit.Same(t, "Federations after delete", []model.PlatformFederation{f1},
		storekit.Get[[]model.PlatformFederation](t)(ps.Federations(ctx)))
	// The name is free again once its federation is gone.
	storekit.Must(t, ps.PutFederation(ctx, taken))
}

func testTopologies(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Platform()
	_, err := ps.Topology(ctx, "eu")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ps.DeleteTopology(ctx, "eu"), kernel.ErrNotFound)

	site := func(name string, peer int) model.TopologySite {
		return model.TopologySite{SiteName: name, PeerInstanceID: peerID(peer)}
	}
	eu := model.Topology{
		Key: "eu", Name: "Europe", Description: "EU sites",
		Sites:   []model.TopologySite{site("paris", 2), site("cardiff", 1)},
		Created: storekit.At(1), Modified: storekit.At(2),
	}
	bare := model.Topology{Key: "bare", Name: "No sites"}
	for _, v := range []model.Topology{eu, bare} {
		storekit.Must(t, ps.PutTopology(ctx, v))
	}
	// Sites come back ordered by name.
	wantEU := eu
	wantEU.Sites = []model.TopologySite{site("cardiff", 1), site("paris", 2)}
	got := storekit.Get[model.Topology](t)(ps.Topology(ctx, "eu"))
	storekit.Same(t, "Topology", wantEU, got)
	got.Sites[0].SiteName = "changed"
	storekit.Same(
		t,
		"Topology after mutating a copy",
		wantEU,
		storekit.Get[model.Topology](t)(ps.Topology(ctx, "eu")),
	)
	storekit.Same(
		t,
		"Topologies",
		[]model.Topology{bare, wantEU},
		storekit.Get[[]model.Topology](t)(ps.Topologies(ctx)),
	)

	// Duplicate site names are refused without touching the stored topology.
	dup := eu
	dup.Sites = []model.TopologySite{site("x", 1), site("x", 2)}
	storekit.WantErr(t, ps.PutTopology(ctx, dup), kernel.ErrConflict)
	storekit.Same(
		t,
		"Topology after a refused put",
		wantEU,
		storekit.Get[model.Topology](t)(ps.Topology(ctx, "eu")),
	)

	wantEU.Sites, wantEU.Modified = []model.TopologySite{site("berlin", 3), site("paris", 2)}, storekit.At(9)
	storekit.Must(t, ps.PutTopology(ctx, wantEU))
	storekit.Same(
		t,
		"Topology after replace",
		wantEU,
		storekit.Get[model.Topology](t)(ps.Topology(ctx, "eu")),
	)
	storekit.Must(t, ps.DeleteTopology(ctx, "eu"))
	_, err = ps.Topology(ctx, "eu")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(
		t,
		"Topologies after delete",
		[]model.Topology{bare},
		storekit.Get[[]model.Topology](t)(ps.Topologies(ctx)),
	)
	// Re-creating a deleted topology starts with only its new sites.
	storekit.Must(t, ps.PutTopology(ctx, model.Topology{Key: "eu"}))
	storekit.Same(
		t,
		"Topology re-created",
		model.Topology{Key: "eu"},
		storekit.Get[model.Topology](t)(ps.Topology(ctx, "eu")),
	)
	//nolint:wrapcheck // each case checks only that the call fails
	failsCancelled(t, map[string]func(context.Context) error{
		"PutTopology":    func(ctx context.Context) error { return ps.PutTopology(ctx, bare) },
		"Topology":       func(ctx context.Context) error { _, err := ps.Topology(ctx, "eu"); return err },
		"Topologies":     func(ctx context.Context) error { _, err := ps.Topologies(ctx); return err },
		"DeleteTopology": func(ctx context.Context) error { return ps.DeleteTopology(ctx, "eu") },
		"AccessTargets":  func(ctx context.Context) error { _, err := ps.AccessTargets(ctx); return err },
		"Federations":    func(ctx context.Context) error { _, err := ps.Federations(ctx); return err },
	})
}
