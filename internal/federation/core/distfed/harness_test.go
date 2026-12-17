package distfed_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	gosync "sync"
	"testing"
	"time"

	fedinmem "github.com/weaveplatform/artifactweave/internal/federation/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	platforminmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

var t0 = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// retention is every node's outbox retention window.
const retention = time.Hour

// store is one instance's metadata: the federation and platform stores
// over one shared in-memory database.
type store struct {
	*fedinmem.Store
	platform *platforminmem.Store
}

func (s store) Outbox() outbox.OutboxStore       { return s.platform.Outbox() }
func (s store) Instance() instance.InstanceStore { return s.platform.Instance() }
func (s store) WorkQueue() work.WorkQueue        { return s.platform.WorkQueue() }

// job is what the fake applier has staged of one origin's job.
type job struct {
	manifest, complete bool
	waiting            map[string]int64
	held               int
	outcome            *releasesapi.StatusEntry
}

// applier is releases' DistributionApplier reduced to what the stream
// depends on: a job completes once its manifest, complete entry and every
// artifact's content are in, and an abort fails it; either way its status
// entry goes back through the transport, as the releases module's does.
type applier struct {
	mu        gosync.Mutex
	transport releasesapi.DistributionTransport
	jobs      map[jobKey]*job
	// entries are the entry types applied, by stream.
	entries   map[string][]string
	discarded []string
}

type jobKey struct{ origin, stream string }

func newApplier() *applier {
	return &applier{jobs: map[jobKey]*job{}, entries: map[string][]string{}}
}

func (a *applier) job(origin, stream string) *job {
	j := a.jobs[jobKey{origin, stream}]
	if j == nil {
		j = &job{waiting: map[string]int64{}}
		a.jobs[jobKey{origin, stream}] = j
	}
	return j
}

func (a *applier) Apply(ctx context.Context, origin, stream string, e releasesapi.Entry, held bool) error {
	a.mu.Lock()
	a.entries[stream] = append(a.entries[stream], e.Type)
	j := a.job(origin, stream)
	if j.outcome != nil {
		a.mu.Unlock()
		return nil
	}
	switch e.Type {
	case releasesapi.EntryManifest:
		j.manifest = true
	case releasesapi.EntryArtifact:
		if held {
			j.held++
		} else {
			j.waiting[e.BlobSHA256] = e.BlobSize
		}
	case releasesapi.EntryComplete:
		j.complete = true
	case releasesapi.EntryAbort:
		a.mu.Unlock()
		return a.finish(ctx, origin, stream, releasesapi.StatusEntry{
			V: 1, Status: releasesapi.StatusFailed, GeneralError: releasesapi.GeneralAborted,
		})
	}
	a.mu.Unlock()
	return a.ready(ctx, origin, stream)
}

func (a *applier) ready(ctx context.Context, origin, stream string) error {
	a.mu.Lock()
	j := a.job(origin, stream)
	done := j.manifest && j.complete && len(j.waiting) == 0 && j.outcome == nil
	files := int64(j.held)
	a.mu.Unlock()
	if !done {
		return nil
	}
	return a.finish(ctx, origin, stream, releasesapi.StatusEntry{
		V: 1, Status: releasesapi.StatusCompleted, TotalFiles: files, DistributedFiles: files,
	})
}

func (a *applier) finish(ctx context.Context, origin, stream string, s releasesapi.StatusEntry) error {
	a.mu.Lock()
	a.job(origin, stream).outcome = &s
	a.mu.Unlock()
	e, err := releasesapi.NewEntry(releasesapi.EntryStatus, s)
	if err != nil {
		return err
	}
	return a.transport.Append(ctx, stream, e)
}

func (a *applier) Publish(ctx context.Context, stream, sha string, size int64) error {
	a.mu.Lock()
	var origins []string
	for k, j := range a.jobs {
		if s, ok := j.waiting[sha]; ok && s == size && k.stream == stream {
			delete(j.waiting, sha)
			j.held++
			origins = append(origins, k.origin)
		}
	}
	a.mu.Unlock()
	for _, o := range origins {
		if err := a.ready(ctx, o, stream); err != nil {
			return err
		}
	}
	return nil
}

func (a *applier) Pending(_ context.Context, stream, sha string) ([]int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []int64
	for k, j := range a.jobs {
		if s, ok := j.waiting[sha]; ok && k.stream == stream {
			out = append(out, s)
		}
	}
	return out, nil
}

func (a *applier) Outcome(_ context.Context, origin, stream string) (releasesapi.StatusEntry, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j := a.jobs[jobKey{origin, stream}]
	if j == nil || j.outcome == nil {
		return releasesapi.StatusEntry{}, false, nil
	}
	return *j.outcome, true, nil
}

func (a *applier) Discard(_ context.Context, origin, stream string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.jobs, jobKey{origin, stream})
	a.discarded = append(a.discarded, stream)
	return nil
}

// Expire fails an unfinished job with GeneralLost, as releases' does.
func (a *applier) Expire(ctx context.Context, origin, stream string) error {
	a.mu.Lock()
	j := a.job(origin, stream)
	done := j.outcome != nil
	a.mu.Unlock()
	if done {
		return nil
	}
	return a.finish(ctx, origin, stream, releasesapi.StatusEntry{
		V: 1, Status: releasesapi.StatusFailed, GeneralError: releasesapi.GeneralLost,
	})
}

// Jobs lists every job the applier keeps, by stream then origin.
func (a *applier) Jobs(context.Context) ([]releasesapi.ReceivedJob, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]releasesapi.ReceivedJob, 0, len(a.jobs))
	for k := range a.jobs {
		out = append(out, releasesapi.ReceivedJob{Origin: k.origin, Stream: k.stream})
	}
	slices.SortFunc(out, func(x, y releasesapi.ReceivedJob) int {
		return cmp.Or(strings.Compare(x.Stream, y.Stream), strings.Compare(x.Origin, y.Origin))
	})
	return out, nil
}

// keeps reports whether the applier keeps origin's job on stream.
func (a *applier) keeps(origin, stream string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.jobs[jobKey{origin, stream}]
	return ok
}

func (a *applier) applied(stream string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.entries[stream])
}

// received is one status entry a sink was handed.
type received struct {
	edge, stream string
	status       releasesapi.StatusEntry
}

// sink is releases' StatusSink: it records what it is handed.
type sink struct {
	mu          gosync.Mutex
	got         []received
	fail        error
	carried     map[string]bool
	failCarries error
}

func (s *sink) Received(_ context.Context, edge, stream string, st releasesapi.StatusEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.got = append(s.got, received{edge, stream, st})
	return nil
}

// Carries is releases' DistributionContent: the content fill sent, on
// any stream.
func (s *sink) Carries(_ context.Context, _, sha string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failCarries != nil {
		return false, s.failCarries
	}
	return s.carried[sha], nil
}

func (s *sink) carry(sha string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.carried == nil {
		s.carried = map[string]bool{}
	}
	s.carried[sha] = true
}

func (s *sink) all() []received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

// node is one instance.
type node struct {
	t         *testing.T
	id        string
	store     store
	blobs     blob.Store
	engine    *streamsync.Engine
	queue     *work.Queue
	kind      distfed.Stream
	transport distfed.Transport
	applier   *applier
	sink      *sink
	clock     *time.Time
}

// world joins the nodes with a remote that calls the other node's engine
// directly, as the peer API would.
type world struct {
	mu      gosync.Mutex
	nodes   map[string]*node
	down    map[string]bool
	fetches int
	// noFetch fails every blob fetch while pushes still go through.
	noFetch bool
	// pushed is each push's stream, in the order they were sent.
	pushed []string
}

func newWorld() *world { return &world{nodes: map[string]*node{}, down: map[string]bool{}} }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// add starts a node; edge sets its own distribution.edge_role.
func (w *world) add(t *testing.T, edge bool) *node {
	t.Helper()
	shared := memtx.New()
	st := store{Store: fedinmem.New(shared), platform: platforminmem.New(shared)}
	if err := instance.EnsureInstance(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	id := must(st.Instance().Get(t.Context())).InstanceID
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := t0
	n := &node{t: t, id: id, store: st, blobs: blobs, applier: newApplier(), sink: &sink{}, clock: &clock}
	w.boot(n, edge)
	return n
}

// boot gives n a new queue, engine and kind over its store, as a process
// starting over the same database would, and makes it the world's node for
// its id.
func (w *world) boot(n *node, edge bool) {
	t := n.t
	t.Helper()
	now := func() time.Time { return *n.clock }
	q, err := work.New(n.store, work.Options{
		Workers: 1, Lease: time.Minute, MaxAttempts: 3, Holder: n.id,
		Backoff: func(int) time.Duration { return 0 }, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	n.queue = q
	n.engine = &streamsync.Engine{
		Store: n.store, Kinds: &streamsync.Registry{}, Blobs: n.blobs, Remote: remote{w: w, from: n}, Queue: q,
		Retention: retention, Now: now, Priority: distfed.Priority(n.store), Log: slog.New(slog.DiscardHandler),
	}
	n.kind = distfed.Stream{
		Store: n.store, Engine: n.engine, Applier: n.applier, Sink: n.sink, EdgeRole: edge, Now: now,
		Log: slog.New(slog.DiscardHandler),
	}
	n.transport = distfed.Transport{Stream: n.kind}
	n.applier.transport = n.transport
	if err := n.engine.Kinds.Register(n.kind); err != nil {
		t.Fatal(err)
	}
	if err := n.engine.Register(t.Context(), q, n.store.WorkQueue()); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.nodes[n.id] = n
	w.mu.Unlock()
}

// pair records a and b as each other's peers for uses, each with the edge
// role it reports.
func pair(t *testing.T, a, b *node, uses ...model.UseCase) {
	t.Helper()
	if len(uses) == 0 {
		uses = []model.UseCase{model.UseDistribution}
	}
	for _, x := range [][2]*node{{a, b}, {b, a}} {
		n, p := x[0], x[1]
		if err := n.store.Peers().Put(t.Context(), model.Peer{
			InstanceID: p.id, BaseURL: "http://" + p.id, PublicKey: must(p.store.Instance().Get(t.Context())).PublicKey,
			ProtocolVersion: 1, UseCases: uses, LastSeen: t0, EdgeRole: p.kind.EdgeRole,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// advance moves every node's clock.
func (w *world) advance(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, n := range w.nodes {
		*n.clock = n.clock.Add(d)
	}
}

// run runs n's due items of kind until none is due, or for 20 passes.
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

// settle runs every node's delivery work until none is due.
func (w *world) settle(t *testing.T) {
	t.Helper()
	for range 10 {
		w.mu.Lock()
		nodes := slices.Collect(maps.Values(w.nodes))
		w.mu.Unlock()
		for _, n := range nodes {
			for _, kind := range []string{streamsync.SweepKind, streamsync.SendKind, streamsync.FetchKind, streamsync.FullSyncKind, streamsync.PullKind} {
				n.run(kind)
			}
		}
	}
}

// tidy prunes and retires on every node, twice: an edge closes its stream
// in one pass and forgets it in the next, once pruning has run between.
func (w *world) tidy(t *testing.T) {
	t.Helper()
	for range 2 {
		w.mu.Lock()
		nodes := slices.Collect(maps.Values(w.nodes))
		w.mu.Unlock()
		for _, n := range nodes {
			if err := n.engine.Prune(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := n.kind.Retire(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// put stores content in n's blob store and returns its SHA-256.
func (n *node) put(content string) string {
	n.t.Helper()
	sum := sha256.Sum256([]byte(content))
	sha := hex.EncodeToString(sum[:])
	up := must(n.blobs.BeginUpload(n.t.Context()))
	if _, err := up.Append(n.t.Context(), bytes.NewReader([]byte(content))); err != nil {
		n.t.Fatal(err)
	}
	if _, err := up.Commit(n.t.Context(), blob.Digests{SHA256: sha}); err != nil {
		n.t.Fatal(err)
	}
	return sha
}

// open opens tracker's job for edge on n, as releases would.
func (n *node) open(tracker int64, edge *node, priority int) string {
	n.t.Helper()
	return must(n.transport.Open(n.t.Context(), tracker, edge.id, priority))
}

// appendEntry appends typ with payload to stream in a transaction of its own.
func (n *node) appendEntry(stream, typ string, payload any) {
	n.t.Helper()
	e := must(releasesapi.NewEntry(typ, payload))
	if err := n.store.Tx(n.t.Context(), func(ctx context.Context) error {
		return n.transport.Append(ctx, stream, e)
	}); err != nil {
		n.t.Fatal(err)
	}
}

// fill appends a whole job: its manifest, an artifact per content and
// complete.
func (n *node) fill(stream string, contents ...string) {
	n.t.Helper()
	n.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1, Name: "app", Version: "1"})
	for i, c := range contents {
		sha := n.put(c)
		n.sink.carry(sha)
		n.appendEntry(stream, releasesapi.EntryArtifact, releasesapi.ArtifactEntry{
			V: 1, Repository: "libs", Path: fmt.Sprintf("a/%d", i), SHA256: sha, Size: int64(len(c)),
		})
	}
	n.appendEntry(stream, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: 1, ArtifactCount: len(contents)})
}

func (n *node) jobs() []model.DistributionJob {
	n.t.Helper()
	return must(n.store.DistributionStreams().List(n.t.Context()))
}

// remote is the other node's peer API.
type remote struct {
	w    *world
	from *node
}

var errDown = errors.New("connection refused")

func (r remote) to(ctx context.Context, peer model.Peer) (*node, model.Peer, error) {
	r.w.mu.Lock()
	to := r.w.nodes[peer.InstanceID]
	down := r.w.down[peer.InstanceID] || r.w.down[r.from.id]
	r.w.mu.Unlock()
	if to == nil || down {
		return nil, model.Peer{}, fmt.Errorf("%s: %w", peer.InstanceID, errDown)
	}
	// ctx, not a fresh one: a restored node's peer may call it back
	// inside the transaction that rewinds it (restore).
	caller, err := to.store.Peers().Get(ctx, r.from.id)
	if err != nil {
		return nil, model.Peer{}, fmt.Errorf("401: %w", err)
	}
	return to, caller, nil
}

func (r remote) Push(ctx context.Context, peer model.Peer, b streamsync.Batch) (outbox.StreamPosition, error) {
	to, caller, err := r.to(ctx, peer)
	if err != nil {
		return outbox.StreamPosition{}, err
	}
	r.w.mu.Lock()
	r.w.pushed = append(r.w.pushed, b.Stream)
	r.w.mu.Unlock()
	entries := make([]outbox.OutboxEntry, len(b.Entries))
	for i, en := range b.Entries {
		en.Origin, en.Stream = "", ""
		entries[i] = en
	}
	b.Entries = entries
	return to.engine.Receive(ctx, caller, b) //nolint:wrapcheck // the fake peer API
}

func (r remote) Pull(ctx context.Context, peer model.Peer, s string, after outbox.StreamPosition, limit int) (streamsync.Page, error) {
	to, caller, err := r.to(ctx, peer)
	if err != nil {
		return streamsync.Page{}, err
	}
	return to.engine.Events(ctx, caller, s, after, limit) //nolint:wrapcheck // the fake peer API
}

func (r remote) Snapshot(ctx context.Context, peer model.Peer, s, cursor string, at outbox.StreamPosition, limit int) (streamsync.SnapshotPage, error) {
	to, caller, err := r.to(ctx, peer)
	if err != nil {
		return streamsync.SnapshotPage{}, err
	}
	return to.engine.Snapshot(ctx, caller, s, cursor, at, limit) //nolint:wrapcheck // the fake peer API
}

func (r remote) FetchBlob(ctx context.Context, peer model.Peer, sha string, into func(io.Reader) error) error {
	to, caller, err := r.to(ctx, peer)
	if err != nil {
		return err
	}
	r.w.mu.Lock()
	r.w.fetches++
	noFetch := r.w.noFetch
	r.w.mu.Unlock()
	if noFetch {
		return fmt.Errorf("fetch %s: %w", sha, errDown)
	}
	rc, _, err := to.engine.Blob(ctx, caller, sha)
	if err != nil {
		return fmt.Errorf("404: %w", err)
	}
	defer func() { _ = rc.Close() }()
	return into(rc)
}
