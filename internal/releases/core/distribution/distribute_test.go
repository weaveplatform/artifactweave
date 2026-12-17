package distribution

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// edgePeers lists fixed edges and this instance.
type edgePeers struct {
	edges []fedapi.DistributionPeer
	err   error
}

func (p edgePeers) Edges(context.Context) ([]fedapi.DistributionPeer, error) { return p.edges, p.err }

func (p edgePeers) Edge(_ context.Context, id string) (fedapi.DistributionPeer, error) {
	for _, e := range p.edges {
		if e.InstanceID == id {
			return e, nil
		}
	}
	return fedapi.DistributionPeer{}, kernel.ErrNotFound
}

func (p edgePeers) Self(context.Context) (fedapi.DistributionPeer, error) {
	if p.err != nil {
		return fedapi.DistributionPeer{}, p.err
	}
	return fedapi.DistributionPeer{InstanceID: "jfrt@source", SiteName: "source"}, nil
}

// recTransport records what distribution asks of the transport; its
// streams are named as DIST-04's are.
type recTransport struct {
	opened   []string
	levels   map[string]int
	entries  map[string][]releasesapi.Entry
	woken    []string
	canceled []string
	closed   []string
	progress map[string][2]int64
	openErr  error
	// diverged are the streams Diverged reports, abandoned those Abandon
	// was asked to forget; abandonErr fails Abandon.
	diverged    map[string]bool
	divergedErr error
	abandoned   []string
	abandonErr  error
}

func newTransport() *recTransport {
	return &recTransport{levels: map[string]int{}, entries: map[string][]releasesapi.Entry{}, progress: map[string][2]int64{}}
}

func (r *recTransport) Open(_ context.Context, tracker int64, edge string, priority int) (string, error) {
	if r.openErr != nil {
		return "", r.openErr
	}
	s := fmt.Sprintf("distribution:%d:%s", tracker, edge)
	r.opened, r.levels[s] = append(r.opened, s), priority
	return s, nil
}

func (r *recTransport) Append(_ context.Context, stream string, e releasesapi.Entry) error {
	r.entries[stream] = append(r.entries[stream], e)
	return nil
}

func (r *recTransport) Wake(_ context.Context, stream string) error {
	r.woken = append(r.woken, stream)
	return nil
}

func (r *recTransport) Cancel(_ context.Context, stream string) error {
	r.canceled = append(r.canceled, stream)
	return nil
}

func (r *recTransport) Progress(_ context.Context, stream string) (int64, int64, error) {
	p, ok := r.progress[stream]
	if !ok {
		return 0, 0, kernel.ErrNotFound
	}
	return p[0], p[1], nil
}

func (r *recTransport) Close(_ context.Context, stream string) error {
	r.closed = append(r.closed, stream)
	return nil
}

func (r *recTransport) Diverged(_ context.Context, stream string) (bool, error) {
	return r.diverged[stream], r.divergedErr
}

func (r *recTransport) Abandon(_ context.Context, stream string) error {
	if r.abandonErr != nil {
		return r.abandonErr
	}
	r.abandoned = append(r.abandoned, stream)
	return nil
}

// sourceRepos knows libs, a maven repository.
type sourceRepos struct{}

func (sourceRepos) Get(_ context.Context, key string) (repo.Config, error) {
	if key == "libs" {
		return repo.Config{Key: key, PackageType: repo.Maven}, nil
	}
	return repo.Config{}, kernel.ErrNotFound
}

// ids yields the tracker ids given, as the random source would.
func ids(v ...uint64) *bytes.Reader {
	var b []byte
	for _, id := range v {
		b = binary.BigEndian.AppendUint64(b, id<<1)
	}
	return bytes.NewReader(b)
}

var (
	lisbon = fedapi.DistributionPeer{InstanceID: "jfrt@lisbon", SiteName: "edge-lisbon", CityName: "Lisbon", CountryCode: "PT", EdgeRole: true}
	paris  = fedapi.DistributionPeer{InstanceID: "jfrt@paris", SiteName: "edge-paris", CityName: "Paris", CountryCode: "FR", EdgeRole: true}
	former = fedapi.DistributionPeer{InstanceID: "jfrt@former", SiteName: "edge-former", CountryCode: "PT"}
	admin  = kernel.Principal{Name: "admin", Admin: true}
)

type distRig struct {
	d     *Distributor
	store *relinmem.Store
	tr    *recTransport
	perms *sites
}

func newDistRig(t *testing.T, rnd ...uint64) *distRig {
	t.Helper()
	g := &distRig{store: relinmem.New(memtx.New()), tr: newTransport(), perms: &sites{covered: map[string]accessapi.Actions{}}}
	g.d = &Distributor{
		Store: g.store, Peers: edgePeers{edges: []fedapi.DistributionPeer{lisbon, paris, former}}, Transport: g.tr,
		Repositories: sourceRepos{}, Authoriser: Authoriser{Permissions: g.perms}, InstanceID: "jfrt@source",
		Now: func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC) },
	}
	if len(rnd) > 0 {
		g.d.Rand = ids(rnd...)
	}
	return g
}

// version stores name/version in state with two artifacts, one from libs
// and one from a repository since deleted, signed when state is not OPEN.
func (g *distRig) version(t *testing.T, name, version string, state model.BundleState) model.ReleaseBundle {
	t.Helper()
	arts := []model.BundleArtifact{
		{
			SourcePath: "libs/a.jar", TargetPath: "prod/app/a.jar", Size: 10,
			Checksums: kernel.Checksums{SHA256: strings.Repeat("a", 64), SHA1: "s1", MD5: "m5"},
			Props:     []model.PropertyValues{{Key: "release", Values: []string{"1"}}},
		},
		{SourcePath: "gone/b.txt", TargetPath: "prod/app/b.txt", Size: 5, Checksums: kernel.Checksums{SHA256: strings.Repeat("b", 64)}},
	}
	b := model.ReleaseBundle{
		Name: name, Version: version, State: state, Origin: model.BundleSource, CreatedBy: "creator",
		Notes: model.ReleaseNotes{Syntax: "markdown", Content: "notes"},
	}
	if state != model.BundleOpen {
		b.Signature, b.ManifestJWS = []byte("armoured"), "jws"
		b.ManifestSHA256 = signing.Digest(signing.Canonical(b, arts))
	}
	if err := g.store.Bundles().Create(t.Context(), b, arts); err != nil {
		t.Fatal(err)
	}
	return b
}

func decode[T any](t *testing.T, e releasesapi.Entry) T {
	t.Helper()
	var v T
	if err := releasesapi.Decode(e, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func wantRefusal(t *testing.T, err error, kind error, text string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || !errors.Is(err, kind) || !strings.Contains(r.Msg, text) {
		t.Fatalf("got %v, want a refusal of %v naming %q", err, kind, text)
	}
}

// TestUnitDistributeDryRun: a dry run answers the edges the rules select,
// only edge-role peers among them, and writes and sends nothing.
func TestUnitDistributeDryRun(t *testing.T) {
	g := newDistRig(t)
	g.version(t, "app", "1", model.BundleSigned)
	res, err := g.d.Distribute(t.Context(), admin, "app", "1", Request{
		DryRun: true, Rules: []model.DistributionRule{{CountryCodes: []string{"*"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Tracker != 0 || !slices.Equal(res.Sites, []Site{
		{ServiceID: "jfrt@lisbon", Name: "edge-lisbon", Type: SiteEdge}, {ServiceID: "jfrt@paris", Name: "edge-paris", Type: SiteEdge},
	}) {
		t.Fatalf("dry run: %+v", res)
	}
	if trackers, _ := g.store.Distribution().Trackers(t.Context(), "", ""); len(trackers) != 0 || len(g.tr.opened) != 0 {
		t.Fatalf("a dry run wrote %d trackers and opened %v", len(trackers), g.tr.opened)
	}
}

// TestUnitDistribute: a distribution creates a tracker under a drawn id
// with one In queue job per selected edge, opens the streams high
// priority first and fills each with the manifest, the artifacts and
// complete; the reads follow its progress and the edges' statuses to
// Failed when one edge fails, and the streams are closed.
func TestUnitDistribute(t *testing.T) {
	g := newDistRig(t, 0, 77) // 0 is never an id: the second draw is taken
	b := g.version(t, "app", "1", model.BundleStored)
	ctx := t.Context()
	res, err := g.d.Distribute(ctx, admin, "app", "1", Request{
		Rules: []model.DistributionRule{
			{SiteName: "edge-*", CityName: "*"},
			{CountryCodes: []string{"fr"}, Priority: model.PriorityHigh},
		},
		Priority: model.PriorityLow, AutoCreate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Tracker != 77 || len(res.Sites) != 2 {
		t.Fatalf("result %+v", res)
	}
	lis, par := "distribution:77:jfrt@lisbon", "distribution:77:jfrt@paris"
	if !slices.Equal(g.tr.opened, []string{par, lis}) || g.tr.levels[par] != 2 || g.tr.levels[lis] != 0 {
		t.Fatalf("opened %v at %v: want paris (high) before lisbon (low)", g.tr.opened, g.tr.levels)
	}
	if !slices.Equal(g.tr.woken, []string{par, lis}) {
		t.Fatalf("woken %v", g.tr.woken)
	}
	entries := g.tr.entries[lis]
	if len(entries) != 4 || entries[0].Type != releasesapi.EntryManifest || entries[3].Type != releasesapi.EntryComplete {
		t.Fatalf("entries %+v", entries)
	}
	m := decode[releasesapi.ManifestEntry](t, entries[0])
	if m.TrackerID != 77 || m.Name != "app" || m.Version != "1" || m.Signature != "armoured" || m.JWS != "jws" ||
		!m.AutoCreateMissingRepositories || m.SourceArtifactoryID != "jfrt@source" || m.ReleaseNotes == nil ||
		signing.Digest(m.Manifest) != b.ManifestSHA256 {
		t.Fatalf("manifest entry %+v", m)
	}
	a := decode[releasesapi.ArtifactEntry](t, entries[1])
	if a.Repository != "prod" || a.Path != "app/a.jar" || a.PackageType != string(repo.Maven) || a.Size != 10 ||
		a.SHA1 != "s1" || a.MD5 != "m5" || len(a.Properties) != 1 || entries[1].BlobSHA256 != a.SHA256 {
		t.Fatalf("artifact entry %+v", a)
	}
	if gone := decode[releasesapi.ArtifactEntry](t, entries[2]); gone.PackageType != string(repo.Generic) {
		t.Fatalf("a deleted source repository's artifact: %+v", gone)
	}
	if c := decode[releasesapi.CompleteEntry](t, entries[3]); c.ArtifactCount != 2 || c.ManifestSHA256 != b.ManifestSHA256 {
		t.Fatalf("complete entry %+v", c)
	}
	if got, _ := g.store.Bundles().Get(ctx, "app", "1"); got.DistributedBy != "admin" {
		t.Fatalf("distributed by %q", got.DistributedBy)
	}

	// Queued: In queue throughout, priorities per edge.
	v, err := g.d.Tracker(ctx, admin, "app", "1", 77)
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != model.JobInQueue || v.Tracker.FriendlyID != 1 || v.Tracker.Priority != model.PriorityLow ||
		v.VersionCreatedBy != "creator" || v.Jobs[0].Priority != model.PriorityLow || v.Jobs[1].Priority != model.PriorityHigh {
		t.Fatalf("queued view %+v", v)
	}
	// The manifest and the first artifact are acknowledged, the second sent.
	g.tr.progress[lis] = [2]int64{3, 2}
	v, _ = g.d.Tracker(ctx, admin, "app", "1", 77)
	j := v.Jobs[0]
	if v.Status != model.JobInProgress || j.Status != model.JobInProgress || j.DistributedFiles != 1 || j.DistributedBytes != 10 ||
		!slices.Equal(j.FilesInProgress, []string{"prod/app/b.txt"}) || j.TotalFiles != 2 || j.TotalBytes != 15 {
		t.Fatalf("in progress %+v", j)
	}

	// Lisbon completes, a stray status changes nothing, Paris fails.
	must(t, g.d.Received(ctx, "jfrt@lisbon", lis, releasesapi.StatusEntry{
		V: 1, Status: releasesapi.StatusCompleted, TotalFiles: 2, TotalBytes: 15, DistributedFiles: 2, DistributedBytes: 15,
	}))
	must(t, g.d.Received(ctx, "jfrt@paris", lis, releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusFailed}))
	must(t, g.d.Received(ctx, "jfrt@paris", "distribution:1:jfrt@paris", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusFailed}))
	v, _ = g.d.Tracker(ctx, admin, "app", "1", 77)
	if v.Status != model.JobInQueue || v.Jobs[0].Status != model.JobCompleted || !v.Tracker.Finished.IsZero() {
		t.Fatalf("after Lisbon: %+v", v)
	}
	must(t, g.d.Received(ctx, "jfrt@paris", par, releasesapi.StatusEntry{
		V: 1, Status: releasesapi.StatusFailed, GeneralError: releasesapi.GeneralSignature, FileErrors: []string{"x"},
	}))
	// A repeat of a final job's status changes nothing.
	must(t, g.d.Received(ctx, "jfrt@lisbon", lis, releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusFailed}))
	v, _ = g.d.Tracker(ctx, admin, "app", "1", 77)
	if v.Status != model.JobFailed || v.Tracker.Status != model.JobFailed || v.Tracker.Finished.IsZero() ||
		v.Jobs[0].Status != model.JobCompleted || v.Jobs[1].GeneralError != releasesapi.GeneralSignature ||
		!slices.Equal(v.Jobs[1].FileErrors, []string{"x"}) {
		t.Fatalf("after Paris: %+v", v)
	}
	if !slices.Equal(g.tr.closed, []string{lis, par}) {
		t.Fatalf("closed %v", g.tr.closed)
	}
	// An unknown status word fails the job naming it.
	g2 := newDistRig(t, 5)
	g2.version(t, "app", "1", model.BundleSigned)
	if _, err := g2.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{SiteName: "edge-paris"}}}); err != nil {
		t.Fatal(err)
	}
	must(t, g2.d.Received(ctx, "jfrt@paris", "distribution:5:jfrt@paris", releasesapi.StatusEntry{V: 1, Status: "Exploded"}))
	if v, _ := g2.d.Tracker(ctx, admin, "app", "1", 5); v.Status != model.JobFailed || !strings.Contains(v.Jobs[0].GeneralError, "Exploded") {
		t.Fatalf("unknown word: %+v", v)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestUnitDistributeRefusals: who and what distribution refuses, and in
// which order (baseline rule 10).
func TestUnitDistributeRefusals(t *testing.T) {
	g := newDistRig(t, 9, 10)
	ctx := t.Context()
	g.version(t, "app", "1", model.BundleSigned)
	g.version(t, "app", "open", model.BundleOpen)
	received := g.version(t, "app", "got", model.BundleSigned)
	received.Origin = model.BundleReceived
	must(t, g.store.Bundles().Update(ctx, received))
	all := Request{Rules: []model.DistributionRule{{}}}

	if _, err := g.d.Distribute(ctx, kernel.Anonymous, "app", "1", all); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("anonymous: %v", err)
	}
	ann := kernel.Principal{Name: "ann"}
	// Covered for no edge: refused before the version is read.
	if _, err := g.d.Distribute(ctx, ann, "app", "missing", all); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("no permission: %v", err)
	}
	wantRefusal(t, func() error { _, err := g.d.Distribute(ctx, admin, "app", "missing", all); return err }(), kernel.ErrNotFound, "does not exist")
	wantRefusal(t, func() error { _, err := g.d.Distribute(ctx, admin, "app", "open", all); return err }(), kernel.ErrInvalid, "is not signed")
	wantRefusal(t, func() error { _, err := g.d.Distribute(ctx, admin, "app", "got", all); return err }(), kernel.ErrInvalid, "received")
	wantRefusal(t, func() error {
		_, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{SiteName: "nowhere"}}})
		return err
	}(), kernel.ErrInvalid, "select no edge")
	wantRefusal(t, func() error {
		_, err := g.d.Distribute(ctx, admin, "app", "1", Request{Priority: "urgent", Rules: all.Rules})
		return err
	}(), kernel.ErrInvalid, "urgent")
	wantRefusal(t, func() error {
		_, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{Priority: "soon"}}})
		return err
	}(), kernel.ErrInvalid, "soon")

	// Covered for Lisbon alone: Lisbon passes, both edges do not.
	g.perms.covered["edge-lisbon"] = ActionDistribute
	if _, err := g.d.Distribute(ctx, ann, "app", "1", all); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("one edge not covered: %v", err)
	}
	res, err := g.d.Distribute(ctx, ann, "app", "1", Request{Rules: []model.DistributionRule{{SiteName: "edge-lisbon"}}})
	if err != nil || res.Tracker != 9 {
		t.Fatalf("covered: %+v %v", res, err)
	}
	// The distributor reads their tracker; another user does not learn of it.
	if _, err := g.d.Tracker(ctx, ann, "app", "1", 9); err != nil {
		t.Errorf("own tracker: %v", err)
	}
	bob := kernel.Principal{Name: "bob"}
	wantRefusal(t, func() error { _, err := g.d.Tracker(ctx, bob, "app", "1", 9); return err }(), kernel.ErrNotFound, "9")
	wantRefusal(t, func() error { _, err := g.d.Trackers(ctx, bob, "app", "1"); return err }(), kernel.ErrNotFound, "app/1")
	if views, err := g.d.Trackers(ctx, bob, "", ""); err != nil || len(views) != 0 {
		t.Errorf("another user's list: %d %v", len(views), err)
	}
	if views, err := g.d.Trackers(ctx, ann, "app", "1"); err != nil || len(views) != 1 {
		t.Errorf("the distributor's list: %d %v", len(views), err)
	}

	// A failing permission check is not a refusal.
	g.perms.covered = map[string]accessapi.Actions{}
	g.d.Peers = edgePeers{edges: []fedapi.DistributionPeer{{InstanceID: "x", SiteName: "broken", EdgeRole: true}}}
	if _, err := g.d.Distribute(ctx, ann, "app", "1", all); !errors.Is(err, errBroken) {
		t.Errorf("failing check: %v", err)
	}
	// Without permissions only an administrator distributes.
	g.d.Authoriser = Authoriser{}
	if _, err := g.d.Distribute(ctx, ann, "app", "1", all); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("no permissions: %v", err)
	}
	// The edge list failing fails the request.
	g.d.Peers = edgePeers{err: errBroken}
	if _, err := g.d.Distribute(ctx, admin, "app", "1", all); !errors.Is(err, errBroken) {
		t.Errorf("edges failing: %v", err)
	}
	// A transport that refuses the stream writes nothing.
	g.d.Peers = edgePeers{edges: []fedapi.DistributionPeer{lisbon}}
	g.tr.openErr = fmt.Errorf("peer is not an edge: %w", kernel.ErrInvalid)
	if _, err := g.d.Distribute(ctx, admin, "app", "1", all); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("refused stream: %v", err)
	}
	if trackers, _ := g.store.Distribution().Trackers(ctx, "app", "1"); len(trackers) != 1 {
		t.Errorf("%d trackers after a refused stream, want 1", len(trackers))
	}
}

// TestUnitDistributeTrackerIDs: ids are drawn, not counted, so two sources
// do not send an edge the same stream name; a taken id or 0 is drawn
// again, and the draws are bounded.
func TestUnitDistributeTrackerIDs(t *testing.T) {
	ctx := t.Context()
	// Two sources with fresh stores draw different ids from crypto/rand,
	// where counting would give both 1.
	seen := map[int64]bool{}
	for range 2 {
		g := newDistRig(t)
		g.version(t, "app", "1", model.BundleSigned)
		res, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{SiteName: "edge-lisbon"}}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Tracker <= 1 || seen[res.Tracker] {
			t.Fatalf("tracker id %d after %v", res.Tracker, seen)
		}
		seen[res.Tracker] = true
	}
	// A taken id is drawn again.
	g := newDistRig(t, 42, 42, 43)
	g.version(t, "app", "1", model.BundleSigned)
	for _, want := range []int64{42, 43} {
		res, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{SiteName: "edge-lisbon"}}})
		if err != nil || res.Tracker != want {
			t.Fatalf("got %d %v, want %d", res.Tracker, err, want)
		}
	}
	if v, _ := g.d.Tracker(ctx, admin, "app", "1", 43); v.Tracker.FriendlyID != 2 {
		t.Fatalf("friendly id %d", v.Tracker.FriendlyID)
	}
	// Every draw taken, and a failing source.
	g.d.Rand = ids(42, 43, 42, 43, 42)
	if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{}}}); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("exhausted draws: %v", err)
	}
	g.d.Rand = bytes.NewReader(nil)
	if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{}}}); err == nil {
		t.Fatal("an empty random source drew an id")
	}
}

// TestUnitDistributeAbort: abort cancels the version's active jobs and
// records them aborted, read Failed with "Distribution aborted"; an edge's
// later report changes nothing, and a second abort finds nothing active.
func TestUnitDistributeAbort(t *testing.T) {
	g := newDistRig(t, 7, 8)
	ctx := t.Context()
	g.version(t, "app", "1", model.BundleSigned)
	g.version(t, "app", "2", model.BundleSigned)
	for _, version := range []string{"1", "2"} {
		if _, err := g.d.Distribute(ctx, admin, "app", version, Request{Rules: []model.DistributionRule{{}}}); err != nil {
			t.Fatal(err)
		}
	}
	must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:7:jfrt@lisbon", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
	ann := kernel.Principal{Name: "ann"}
	g.perms.covered["edge-lisbon"] = ActionDistribute
	if _, err := g.d.Abort(ctx, ann, "app", "1"); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("Paris not covered: %v", err)
	}
	sites, err := g.d.Abort(ctx, admin, "app", "1")
	if err != nil || !slices.Equal(sites, []Site{{ServiceID: "jfrt@paris", Name: "edge-paris", Type: SiteEdge}}) {
		t.Fatalf("abort: %+v %v", sites, err)
	}
	if !slices.Equal(g.tr.canceled, []string{"distribution:7:jfrt@paris"}) {
		t.Fatalf("canceled %v", g.tr.canceled)
	}
	before, err := g.d.Tracker(ctx, admin, "app", "1", 7)
	if err != nil || len(before.Jobs) != 2 || before.Jobs[1].Status != model.JobAborted || before.Tracker.Finished.IsZero() {
		t.Fatalf("before the edge reported the abort: %+v %v", before, err)
	}
	if status, general := before.Jobs[1].Wire(); status != model.JobFailed || general != model.GeneralAborted {
		t.Fatalf("abort on the wire before the edge reported: %q %q", status, general)
	}
	must(t, g.d.Received(ctx, "jfrt@paris", "distribution:7:jfrt@paris", releasesapi.StatusEntry{
		V: 1, Status: releasesapi.StatusFailed, GeneralError: releasesapi.GeneralAborted,
	}))
	v, _ := g.d.Tracker(ctx, admin, "app", "1", 7)
	status, general := v.Jobs[1].Wire()
	if v.Status != model.JobFailed || v.Jobs[1].Status != model.JobAborted || status != model.JobFailed ||
		general != model.GeneralAborted || v.Tracker.Finished.IsZero() || v.Jobs[0].Status != model.JobCompleted {
		t.Fatalf("aborted %+v", v)
	}
	if sites, err := g.d.Abort(ctx, admin, "app", "1"); err != nil || len(sites) != 0 {
		t.Fatalf("second abort: %+v %v", sites, err)
	}
	// Version 2 is untouched by version 1's abort.
	if v, _ := g.d.Tracker(ctx, admin, "app", "2", 8); v.Status != model.JobInQueue {
		t.Fatalf("version 2: %s", v.Status)
	}
	wantRefusal(t, func() error { _, err := g.d.Abort(ctx, admin, "app", "9"); return err }(), kernel.ErrNotFound, "app/9")
	if _, err := g.d.Abort(ctx, kernel.Anonymous, "app", "1"); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("anonymous abort: %v", err)
	}
}

// TestUnitDistributeReads: the lists by bundle, name and version, the
// version read's 404 and edge_nodes with the source and a limit.
func TestUnitDistributeReads(t *testing.T) {
	g := newDistRig(t, 1, 2, 3)
	ctx := t.Context()
	g.version(t, "app", "1", model.BundleSigned)
	g.version(t, "app", "2", model.BundleSigned)
	g.version(t, "lib", "1", model.BundleSigned)
	for _, nv := range [][2]string{{"app", "1"}, {"app", "2"}, {"lib", "1"}} {
		if _, err := g.d.Distribute(ctx, admin, nv[0], nv[1], Request{Rules: []model.DistributionRule{{SiteName: "edge-paris"}}}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(name, version string) int {
		t.Helper()
		views, err := g.d.Trackers(ctx, admin, name, version)
		if err != nil {
			t.Fatal(err)
		}
		return len(views)
	}
	if count("", "") != 3 || count("app", "") != 2 || count("app", "1") != 1 || count("nothing", "") != 0 {
		t.Fatal("tracker lists")
	}
	wantRefusal(t, func() error { _, err := g.d.Trackers(ctx, admin, "app", "9"); return err }(), kernel.ErrNotFound, "app/9")
	wantRefusal(t, func() error { _, err := g.d.Tracker(ctx, admin, "app", "2", 1); return err }(), kernel.ErrNotFound, "1")
	wantRefusal(t, func() error { _, err := g.d.Tracker(ctx, admin, "app", "1", 99); return err }(), kernel.ErrNotFound, "99")
	if _, err := g.d.Trackers(ctx, kernel.Anonymous, "", ""); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("anonymous list: %v", err)
	}
	if _, err := g.d.Tracker(ctx, kernel.Anonymous, "app", "1", 1); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("anonymous read: %v", err)
	}
	// A deleted version's trackers still read, without its creator.
	must(t, g.store.Bundles().Delete(ctx, "lib", "1"))
	if v, err := g.d.Tracker(ctx, admin, "lib", "1", 3); err != nil || v.VersionCreatedBy != "" || v.Status != model.JobInQueue {
		t.Fatalf("deleted version's tracker: %+v %v", v, err)
	}

	nodes, err := g.d.EdgeNodes(ctx, kernel.Principal{Name: "ann"}, true, 0)
	if err != nil || len(nodes) != 3 || nodes[0] != (Site{ServiceID: "jfrt@source", Name: "source", Type: SiteArtifactory}) ||
		nodes[1].ServiceID != "jfrt@lisbon" {
		t.Fatalf("edge nodes %+v %v", nodes, err)
	}
	if nodes, _ := g.d.EdgeNodes(ctx, admin, false, 1); len(nodes) != 1 || nodes[0].Type != SiteEdge {
		t.Fatalf("limited %+v", nodes)
	}
	if _, err := g.d.EdgeNodes(ctx, kernel.Anonymous, false, 0); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("anonymous edge nodes: %v", err)
	}
	g.d.Peers = edgePeers{err: errBroken}
	if _, err := g.d.EdgeNodes(ctx, admin, true, 0); !errors.Is(err, errBroken) {
		t.Fatalf("failing self: %v", err)
	}
	if _, err := g.d.EdgeNodes(ctx, admin, false, 0); !errors.Is(err, errBroken) {
		t.Fatalf("failing edges: %v", err)
	}
}
