package accessfed_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	gosync "sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	fedinmem "github.com/weaveplatform/artifactweave/internal/federation/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	platforminmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// stale is the nodes' stale window.
const stale = 10 * time.Minute

// store is one instance's metadata: the federation and platform stores
// over one shared in-memory database.
type store struct {
	*fedinmem.Store
	platform *platforminmem.Store
}

func (s store) Outbox() outbox.OutboxStore       { return s.platform.Outbox() }
func (s store) Instance() instance.InstanceStore { return s.platform.Instance() }
func (s store) WorkQueue() work.WorkQueue        { return s.platform.WorkQueue() }

type ref struct {
	entity accessapi.IdentityEntity
	key    string
}

type held struct {
	change accessapi.IdentityChange
	origin string
}

// identity is the access module's IdentityApplier over a map, with the
// AFED-01 rules a stream depends on: a user needs its groups, a token its
// user (named by Subject) and a permission its grantees, or the change is
// pending; another origin's or a local entity is a conflict unless
// overridden; an equal change is a no-op.
type identity struct {
	mu       gosync.Mutex
	entities map[ref]held
	// fail, when set, fails every Apply with itself.
	fail error
}

func newIdentity() *identity { return &identity{entities: map[ref]held{}} }

func pending(what, name string) error {
	return fmt.Errorf("%s %q: %w: %w", what, name, accessapi.ErrIdentityPending, kernel.ErrNotFound)
}

func (f *identity) Apply(_ context.Context, a accessapi.IdentityApply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	c := a.Change
	if !c.Entity.Valid() || c.Key == "" || a.Origin == "" {
		return fmt.Errorf("change %s %q: %w", c.Entity, c.Key, kernel.ErrInvalid)
	}
	r := ref{c.Entity, c.Key}
	cur, exists := f.entities[r]
	owned := exists && cur.origin == a.Origin
	if c.Operation == accessapi.IdentityDelete {
		if exists && !owned && !a.Override {
			return nil
		}
		delete(f.entities, r)
		return nil
	}
	p := c.Payload
	switch {
	case p.User != nil:
		for _, g := range p.User.Groups {
			if _, ok := f.entities[ref{accessapi.IdentityGroups, g}]; !ok {
				return pending("group", g)
			}
		}
	case p.Token != nil:
		if _, ok := f.entities[ref{accessapi.IdentityUsers, p.Token.Subject}]; !ok {
			return pending("user", p.Token.Subject)
		}
	case p.Permission != nil:
		for _, res := range p.Permission.Resources {
			for g := range res.Actions.Groups {
				if _, ok := f.entities[ref{accessapi.IdentityGroups, g}]; !ok {
					return pending("group", g)
				}
			}
		}
	}
	if exists && !owned && !a.Override && !equal(cur.change, c) {
		return fmt.Errorf("%s %q: %w: %w", c.Entity, c.Key, accessapi.ErrIdentityConflict, kernel.ErrConflict)
	}
	if exists && !owned && !a.Override {
		return nil
	}
	f.entities[r] = held{change: c, origin: a.Origin}
	return nil
}

func equal(a, b accessapi.IdentityChange) bool {
	x, _ := json.Marshal(a.Payload)
	y, _ := json.Marshal(b.Payload)
	return string(x) == string(y)
}

func (f *identity) Snapshot(_ context.Context, e accessapi.IdentityEntity, _ string, _ int) ([]accessapi.IdentityChange, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !e.Valid() {
		return nil, "", kernel.ErrInvalid
	}
	var out []accessapi.IdentityChange
	// Reverse order: the stream must sort what the store lists.
	for _, r := range slices.Backward(slices.SortedFunc(maps.Keys(f.entities), cmpRef)) {
		if r.entity == e {
			out = append(out, f.entities[r].change)
		}
	}
	return out, "", nil
}

func cmpRef(a, b ref) int {
	return strings.Compare(string(a.entity)+"/"+a.key, string(b.entity)+"/"+b.key)
}

func (*identity) Reconcile(context.Context, accessapi.IdentityReconcile) ([]string, error) {
	return nil, errors.New("the stream reconciles through Apply")
}

func (f *identity) Keys(_ context.Context, origin string, e accessapi.IdentityEntity) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for r, h := range f.entities {
		if r.entity == e && h.origin == origin {
			out = append(out, r.key)
		}
	}
	slices.Sort(out)
	return out, nil
}

// has reports what the instance holds of e: each key with its origin, ""
// for its own.
func (f *identity) has(e accessapi.IdentityEntity) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for r, h := range f.entities {
		if r.entity == e {
			out[r.key] = h.origin
		}
	}
	return out
}

func (f *identity) get(e accessapi.IdentityEntity, key string) (accessapi.IdentityChange, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.entities[ref{e, key}]
	return h.change, ok
}

// node is one instance.
type node struct {
	t        *testing.T
	id       string
	store    store
	engine   *streamsync.Engine
	queue    *work.Queue
	kind     accessfed.Stream
	targets  accessfed.Targets
	identity *identity
	clock    *time.Time
}

// world joins the nodes with a remote that calls the other node's engine
// directly, as the peer API would.
type world struct {
	mu    gosync.Mutex
	nodes map[string]*node
	down  map[string]bool
	// refuse answers every resync request with itself.
	refuse error
	// served, when set, runs once a page of what servedOn names
	// ("snapshot" or "events") has been served and before the caller has
	// it: what the source does while the page is on the wire.
	served   func()
	servedOn string
}

// serve runs the served hook, once, after a page of what was served.
func (w *world) serve(what string) {
	w.mu.Lock()
	served := w.served
	if served == nil || w.servedOn != what {
		w.mu.Unlock()
		return
	}
	w.served = nil
	w.mu.Unlock()
	served()
}

func newWorld() *world { return &world{nodes: map[string]*node{}, down: map[string]bool{}} }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func (w *world) add(t *testing.T) *node {
	t.Helper()
	shared := memtx.New()
	st := store{Store: fedinmem.New(shared), platform: platforminmem.New(shared)}
	if err := instance.EnsureInstance(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	id := must(st.Instance().Get(t.Context())).InstanceID
	clock := t0
	now := func() time.Time { return clock }
	q, err := work.New(st, work.Options{
		Workers: 1, Lease: time.Minute, MaxAttempts: 3, Holder: id,
		Backoff: func(int) time.Duration { return 0 }, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	n := &node{t: t, id: id, store: st, queue: q, identity: newIdentity(), clock: &clock}
	n.engine = &streamsync.Engine{Store: st, Kinds: &streamsync.Registry{}, Remote: remote{w: w, from: n}, Queue: q, Now: now}
	n.kind = accessfed.Stream{Store: st, Engine: n.engine, Identity: n.identity, StaleAfter: stale, Now: now}
	if err := n.engine.Kinds.Register(n.kind); err != nil {
		t.Fatal(err)
	}
	n.targets = accessfed.Targets{Store: st, Remote: remote{w: w, from: n}, Status: remote{w: w, from: n}, Now: now}
	if err := n.engine.Register(t.Context(), q, st.WorkQueue()); err != nil {
		t.Fatal(err)
	}
	if err := q.Handle(accessfed.BroadcastKind, n.targets.SendBroadcast); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.nodes[id] = n
	w.mu.Unlock()
	return n
}

// pair records a and b as each other's access-federation peers.
func pair(t *testing.T, a, b *node) {
	t.Helper()
	for _, x := range [][2]*node{{a, b}, {b, a}} {
		n, p := x[0], x[1]
		if err := n.store.Peers().Put(t.Context(), model.Peer{
			InstanceID: p.id, BaseURL: "http://" + p.id, PublicKey: must(p.store.Instance().Get(t.Context())).PublicKey,
			ProtocolVersion: 1, UseCases: []model.UseCase{model.UseAccessFederation}, LastSeen: t0,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// advance moves n's clock and keeps its peers seen, as probes would.
func (n *node) advance(d time.Duration, seen bool) {
	n.t.Helper()
	*n.clock = n.clock.Add(d)
	if !seen {
		return
	}
	peers := must(n.store.Peers().List(n.t.Context(), port.PeerFilter{}))
	for _, p := range peers {
		if err := n.store.Peers().SetLiveness(n.t.Context(), p.InstanceID, model.Liveness{
			Status: model.PeerOnline, LastSeen: *n.clock,
		}); err != nil {
			n.t.Fatal(err)
		}
	}
}

// write makes c on n as a local write does: the entity in n's store, its
// change on the feed, in one transaction.
func (n *node) write(c accessapi.IdentityChange) {
	n.t.Helper()
	if c.Operation == "" {
		c.Operation = accessapi.IdentityUpsert
	}
	err := n.store.Tx(n.t.Context(), func(ctx context.Context) error {
		n.identity.mu.Lock()
		if c.Operation == accessapi.IdentityDelete {
			delete(n.identity.entities, ref{c.Entity, c.Key})
		} else {
			n.identity.entities[ref{c.Entity, c.Key}] = held{change: c}
		}
		n.identity.mu.Unlock()
		return n.kind.IdentityChanged(ctx, c)
	})
	if err != nil {
		n.t.Fatal(err)
	}
}

// run runs n's due items of kind until none is due, or for 20 passes:
// work asked again with no backoff stays due.
func (n *node) run(kind string) {
	n.t.Helper()
	for range 20 {
		ran, err := n.queue.RunDue(n.t.Context(), kind)
		if err != nil {
			n.t.Logf("%s: %v", kind, err)
		}
		if ran == 0 {
			return
		}
	}
}

// settle runs every node's delivery and broadcast work until none is due.
func (w *world) settle(t *testing.T) {
	t.Helper()
	for range 10 {
		w.mu.Lock()
		nodes := slices.Collect(maps.Values(w.nodes))
		w.mu.Unlock()
		for _, n := range nodes {
			for _, kind := range []string{accessfed.BroadcastKind, streamsync.SendKind, streamsync.FullSyncKind, streamsync.PullKind} {
				n.run(kind)
			}
		}
	}
}

func (n *node) register(t model.AccessFederationTarget) model.AccessFederationTarget {
	n.t.Helper()
	got, err := n.targets.Register(n.t.Context(), t)
	if err != nil {
		n.t.Fatal(err)
	}
	return got
}

func (n *node) target(name string) model.AccessFederationTarget {
	n.t.Helper()
	return must(n.targets.Get(n.t.Context(), name))
}

func (n *node) held(origin string) []model.HeldIdentityChange {
	n.t.Helper()
	return must(n.store.Platform().HeldIdentityChanges(n.t.Context(), origin))
}

// remote is the other node's peer API.
type remote struct {
	w    *world
	from *node
}

func (r remote) to(peer model.Peer) (*node, model.Peer, error) {
	r.w.mu.Lock()
	to := r.w.nodes[peer.InstanceID]
	down := r.w.down[peer.InstanceID]
	r.w.mu.Unlock()
	if to == nil || down {
		return nil, model.Peer{}, fmt.Errorf("%w: %s: connection refused", federated.ErrUnavailable, peer.InstanceID)
	}
	caller, err := to.store.Peers().Get(context.Background(), r.from.id)
	if err != nil {
		return nil, model.Peer{}, fmt.Errorf("401: %w", err)
	}
	return to, caller, nil
}

func (r remote) Push(ctx context.Context, peer model.Peer, b streamsync.Batch) (outbox.StreamPosition, error) {
	to, caller, err := r.to(peer)
	if err != nil {
		return outbox.StreamPosition{}, err
	}
	entries := make([]outbox.OutboxEntry, len(b.Entries))
	for i, en := range b.Entries {
		en.Origin, en.Stream = "", ""
		entries[i] = en
	}
	b.Entries = entries
	return to.engine.Receive(ctx, caller, b) //nolint:wrapcheck // the fake peer API
}

func (r remote) Pull(ctx context.Context, peer model.Peer, s string, after outbox.StreamPosition, limit int) (streamsync.Page, error) {
	to, caller, err := r.to(peer)
	if err != nil {
		return streamsync.Page{}, err
	}
	page, err := to.engine.Events(ctx, caller, s, after, limit)
	r.w.serve("events")
	return page, err //nolint:wrapcheck // the fake peer API
}

func (r remote) Snapshot(ctx context.Context, peer model.Peer, s, cursor string, at outbox.StreamPosition, limit int) (streamsync.SnapshotPage, error) {
	to, caller, err := r.to(peer)
	if err != nil {
		return streamsync.SnapshotPage{}, err
	}
	page, err := to.engine.Snapshot(ctx, caller, s, cursor, at, limit)
	r.w.serve("snapshot")
	return page, err //nolint:wrapcheck // the fake peer API
}

func (remote) FetchBlob(context.Context, model.Peer, string, func(io.Reader) error) error {
	return errors.New("the access stream refers to no content")
}

func (r remote) RequestResync(ctx context.Context, peer model.Peer, s string, forced bool) error {
	if r.w.refuse != nil {
		return r.w.refuse
	}
	to, caller, err := r.to(peer)
	if err != nil {
		return err
	}
	_, err = to.engine.FullSync(ctx, caller.InstanceID, s, forced)
	return err //nolint:wrapcheck // the fake peer API
}

func (r remote) Status(_ context.Context, peer model.Peer, _ *model.DistributionSite) (pairing.PeerStatus, error) {
	to, caller, err := r.to(peer)
	if err != nil {
		return pairing.PeerStatus{}, err
	}
	return pairing.PeerStatus{InstanceID: to.id, UseCases: caller.UseCases}, nil
}

func jsonOf(c accessapi.IdentityChange) ([]byte, error) { return json.Marshal(c) }
