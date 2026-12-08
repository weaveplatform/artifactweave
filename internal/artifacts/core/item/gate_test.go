package item

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// fakeGate stands in for the workers module's gate (HOOK-03): it wants
// the actions in decide for the repository repo, answers each with its
// decision, and records every call.
type fakeGate struct {
	mu     sync.Mutex
	repo   string
	decide map[string]artapi.GateDecision
	wanted int
	calls  []artapi.GateRequest
}

func (g *fakeGate) Wants(action, repoKey, _ string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.wanted++
	_, ok := g.decide[action]
	return ok && (g.repo == "" || g.repo == repoKey)
}

func (g *fakeGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, req)
	return g.decide[req.Action], nil
}

// actions returns the action and path of each call, in order.
func (g *fakeGate) actions() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.calls))
	for _, c := range g.calls {
		out = append(out, c.Action+" "+c.RepoKey+"/"+c.Path)
	}
	return out
}

var (
	refuse = artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "not here", Worker: "guard"}
	warn   = artapi.GateDecision{Outcome: artapi.GateWarn, Message: "careful"}
)

// countingBlobs counts the uploads begun, so a refusal is seen to stream
// nothing.
type countingBlobs struct {
	blob.Store
	mu    sync.Mutex
	begun int
}

func (b *countingBlobs) BeginUpload(ctx context.Context, opts ...blob.UploadOption) (blob.Upload, error) {
	b.mu.Lock()
	b.begun++
	b.mu.Unlock()
	return b.Store.BeginUpload(ctx, opts...) //nolint:wrapcheck // the test's pass-through
}

// gated is a world whose service asks g, with its blob store counted.
func gated(t *testing.T, decide map[string]artapi.GateDecision) (*world, *fakeGate, *countingBlobs) {
	t.Helper()
	w := newWorld(t)
	g := &fakeGate{decide: decide}
	blobs := &countingBlobs{Store: w.svc.Blobs}
	w.svc.Blobs, w.svc.Gate = blobs, g
	return w, g, blobs
}

// wantRefused fails unless err is the worker's 403 carrying the refusal.
func wantRefused(t *testing.T, what, action string, err error) {
	t.Helper()
	var rejected *format.RejectionError
	var refusal *artapi.GateRefusal
	if !errors.As(err, &rejected) || rejected.Status != http.StatusForbidden ||
		!errors.As(err, &refusal) || refusal.Action != action || refusal.Message != "not here" ||
		!errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("%s: %v", what, err)
	}
}

// A BEFORE_UPLOAD STOP refuses a deploy before its body is read: no
// upload is begun and no item stored. A BEFORE_CREATE STOP refuses it
// once the content is committed, before the metadata transaction.
func TestUnitUploadAndCreateGatesRefuse(t *testing.T) {
	ctx := t.Context()
	w, g, blobs := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeUpload: refuse})
	_, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: w.loc, Path: "a.jar"}, Body: strings.NewReader("a")})
	wantRefused(t, "upload", artapi.ActionBeforeUpload, err)
	if blobs.begun != 0 {
		t.Fatalf("a refused upload began %d uploads", blobs.begun)
	}
	if _, ok := w.get(w.loc, "a.jar"); ok {
		t.Fatal("a refused upload stored its item")
	}
	if got := g.actions(); len(got) != 1 || got[0] != "BEFORE_UPLOAD libs/a.jar" {
		t.Fatalf("calls %v", got)
	}

	g.decide = map[string]artapi.GateDecision{artapi.ActionBeforeCreate: refuse}
	_, err = w.svc.Deploy(ctx, Deploy{Target: Target{Repo: w.loc, Path: "a.jar"}, Body: strings.NewReader("a")})
	wantRefused(t, "create", artapi.ActionBeforeCreate, err)
	if _, ok := w.get(w.loc, "a.jar"); ok {
		t.Fatal("a refused create stored its item")
	}
	// The committed content is an orphan no item references, which garbage
	// collection takes.
	if _, err := w.db.Blobs().Get(ctx, sums("a").SHA256); blobs.begun != 1 || !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("begun %d, reference %v", blobs.begun, err)
	}
}

// Each create method asks its gates with the item's path, and stores what
// a WARN lets through with the warning on the request's carrier.
func TestUnitCreateMethodsAskTheirGates(t *testing.T) {
	held := "held"
	cases := []struct {
		name  string
		write func(ctx context.Context, w *world) error
		calls []string
	}{
		{"deploy", func(ctx context.Context, w *world) error {
			_, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: w.loc, Path: "d/a.jar"}, Body: strings.NewReader("a")})
			return err
		}, []string{"BEFORE_UPLOAD libs/d/a.jar", "BEFORE_CREATE libs/d/a.jar"}},
		{"checksum deploy", func(ctx context.Context, w *world) error {
			_, err := w.svc.DeployByChecksum(ctx, Deploy{
				Target: Target{Repo: w.loc, Path: "c.jar"}, Declared: kernel.Checksums{SHA256: sums(held).SHA256},
			})
			return err
		}, []string{"BEFORE_UPLOAD libs/c.jar", "BEFORE_CREATE libs/c.jar"}},
		{"committed deploy", func(ctx context.Context, w *world) error {
			info, err := w.svc.Upload(ctx, Deploy{Target: Target{Repo: w.loc, Path: "u.jar"}, Body: strings.NewReader("u")})
			if err != nil {
				return err
			}
			_, err = w.svc.DeployCommitted(ctx, Deploy{Target: Target{Repo: w.loc, Path: "u.jar"}}, info)
			return err
		}, []string{"BEFORE_UPLOAD libs/u.jar", "BEFORE_CREATE libs/u.jar"}},
		{"folder", func(ctx context.Context, w *world) error {
			_, err := w.svc.MakeFolder(ctx, Target{Repo: w.loc, Path: "x/y"}, nil, "alice")
			return err
		}, []string{"BEFORE_CREATE libs/x", "BEFORE_CREATE libs/x/y"}},
		{"explode", func(ctx context.Context, w *world) error {
			_, err := w.svc.Explode(ctx, Explode{Deploy: Deploy{
				Target: Target{Repo: w.loc, Path: "arc/a.zip"},
				Body:   bytes.NewReader(zipOf(t, entry{name: "e/"}, entry{name: "e/f.txt", body: "f"})),
			}})
			return err
		}, []string{"BEFORE_UPLOAD libs/arc/a.zip", "BEFORE_CREATE libs/arc/e", "BEFORE_CREATE libs/arc/e/f.txt"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, g, _ := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeUpload: warn, artapi.ActionBeforeCreate: warn})
			w.svc.Gate = nil
			w.must("held.txt", held)
			w.svc.Gate = g
			ctx := artapi.WithGateWarnings(kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice"}))
			if err := c.write(ctx, w); err != nil {
				t.Fatal(err)
			}
			if got := g.actions(); strings.Join(got, ",") != strings.Join(c.calls, ",") {
				t.Fatalf("calls %v, want %v", got, c.calls)
			}
			if got := artapi.GateWarnings(ctx); len(got) != len(c.calls) || got[0] != "careful" {
				t.Fatalf("warnings %v", got)
			}
			for _, call := range g.calls {
				if call.Principal.Name != "alice" {
					t.Fatalf("principal %+v", call.Principal)
				}
			}
		})
	}
}

// A refusal of any entry refuses the whole explode, before anything is
// written; an existing folder is not created, so it is not asked about.
func TestUnitExplodeRefusedByOneEntry(t *testing.T) {
	w, g, _ := gated(t, map[string]artapi.GateDecision{})
	w.svc.Gate = nil
	if _, err := w.svc.MakeFolder(t.Context(), Target{Repo: w.loc, Path: "arc/old"}, nil, "alice"); err != nil {
		t.Fatal(err)
	}
	w.svc.Gate = &refusePath{fakeGate: g, path: "arc/b.txt"}
	g.decide = map[string]artapi.GateDecision{artapi.ActionBeforeCreate: {}}
	body := zipOf(t, entry{name: "old/"}, entry{name: "a.txt", body: "a"}, entry{name: "b.txt", body: "b"})
	for _, atomic := range []bool{true, false} {
		_, err := w.explode("arc/x.zip", body, atomic)
		wantRefused(t, "explode", artapi.ActionBeforeCreate, err)
		if _, ok := w.get(w.loc, "arc/a.txt"); ok {
			t.Fatalf("atomic %v: an entry was written", atomic)
		}
	}
	for _, call := range g.actions() {
		if call == "BEFORE_CREATE libs/arc/old" {
			t.Fatal("an existing folder was asked about")
		}
	}
}

// refusePath refuses BEFORE_CREATE of one path and proceeds elsewhere.
type refusePath struct {
	*fakeGate
	path string
}

func (g *refusePath) Before(ctx context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	d, _ := g.fakeGate.Before(ctx, req)
	if req.Path == g.path {
		return refuse, nil
	}
	return d, nil
}

// Remote cache fills, the server's own writes, release bundle writes, a
// federated member's change and writes their caller gated ask nothing, and
// neither does a write no worker wants: the gate's Before is never called
// and no payload is built.
func TestUnitExemptWritesAskNoGate(t *testing.T) {
	ctx := t.Context()
	for name, ctx := range map[string]context.Context{
		"server write": artifactevents.WithServerWrite(ctx),
		"bundle write": artifactevents.WithBundleWrite(ctx),
		"federated":    artifactevents.WithRemote(ctx),
		"gated":        WithCreatesGated(ctx),
	} {
		w, g, _ := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeUpload: refuse, artapi.ActionBeforeCreate: refuse})
		if _, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: w.loc, Path: "a"}, Body: strings.NewReader("a")}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := w.svc.MakeFolder(ctx, Target{Repo: w.loc, Path: "f"}, nil, "alice"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if g.wanted != 0 || len(g.calls) != 0 {
			t.Fatalf("%s: wanted %d, calls %v", name, g.wanted, g.actions())
		}
	}
	w, g, _ := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeUpload: refuse, artapi.ActionBeforeCreate: refuse})
	if _, err := w.svc.Upload(ctx, Deploy{
		Target: Target{Repo: w.loc, Path: "c", Cached: true}, Body: strings.NewReader("c"),
	}); err != nil {
		t.Fatalf("cache fill: %v", err)
	}
	g.repo = "elsewhere"
	if _, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: w.loc, Path: "a"}, Body: strings.NewReader("a")}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.MakeFolder(ctx, Target{Repo: w.loc, Path: "p/q"}, nil, "alice"); err != nil {
		t.Fatal(err)
	}
	if len(g.calls) != 0 {
		t.Fatalf("calls %v", g.actions())
	}
}

// A write that is not wanted reads no store and allocates nothing in the
// gate check.
func TestUnitUnwantedGateAllocatesNothing(t *testing.T) {
	w, g, _ := gated(t, map[string]artapi.GateDecision{})
	ctx := t.Context()
	d := Deploy{Target: Target{Repo: w.loc, Path: "a/b.jar"}}
	allocs := testing.AllocsPerRun(100, func() {
		if err := w.svc.beforeUpload(ctx, &d, true); err != nil {
			t.Fatal(err)
		}
		if err := w.svc.beforeCreate(ctx, d, 1, false); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 || len(g.calls) != 0 {
		t.Fatalf("allocs %v, calls %d", allocs, len(g.calls))
	}
}

// No gate runs inside a metadata transaction (baseline rule 13): a gate
// asked there fails the write loudly.
func TestUnitGateInsideATransactionFails(t *testing.T) {
	w, g, _ := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeCreate: {}})
	err := w.db.Tx(t.Context(), func(ctx context.Context) error {
		_, err := w.svc.DeployCommitted(ctx, Deploy{Target: Target{Repo: w.loc, Path: "a"}}, blob.Info{Size: 1})
		return err
	})
	if !errors.Is(err, ErrGateInTransaction) || len(g.calls) != 0 {
		t.Fatalf("err %v, calls %v", err, g.actions())
	}
}

// retargetTo is a Retarget that moves a deploy to the repository key
// names when allowed; otherwise it refuses as the item route does.
func retargetTo(w *world, allowed map[string]bool) func(context.Context, Deploy, string, string) (Deploy, error) {
	return func(ctx context.Context, d Deploy, key, p string) (Deploy, error) {
		c, err := w.db.Repos().Get(ctx, key)
		if err != nil {
			return d, err //nolint:wrapcheck // the test's pass-through
		}
		if !allowed[key] {
			return d, kernel.ErrForbidden
		}
		d.Target = Target{Repo: c, Path: p}
		return d, nil
	}
}

// modifiedRepoPath moves a deploy to a writable place and asks
// BEFORE_CREATE there, never BEFORE_UPLOAD again; to a repository the
// caller may not deploy to, a virtual or a missing one, or for a write
// that cannot move, it refuses with 403 and stores nothing anywhere.
func TestUnitModifiedRepoPath(t *testing.T) {
	ctx := t.Context()
	w, g, _ := gated(t, nil)
	other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
	w.addRepo(repo.Config{Key: "closed", Class: repo.Local})
	w.addRepo(repo.Config{Key: "virt", Class: repo.Virtual})
	allowed := map[string]bool{"other": true, "virt": true}
	move := func(to string) {
		g.decide = map[string]artapi.GateDecision{
			artapi.ActionBeforeUpload: {ModifiedRepoPath: to},
			artapi.ActionBeforeCreate: {},
		}
		g.calls = nil
	}
	move("other/moved/a.jar")
	it, err := w.svc.Deploy(ctx, Deploy{
		Target: Target{Repo: w.loc, Path: "a.jar"}, Body: strings.NewReader("a"), Retarget: retargetTo(w, allowed),
	})
	if err != nil || it.RepoKey != "other" || it.FullPath() != "moved/a.jar" {
		t.Fatalf("moved: %+v %v", it, err)
	}
	if _, ok := w.get(w.loc, "a.jar"); ok {
		t.Fatal("stored at the requested path too")
	}
	if got := strings.Join(g.actions(), ","); got != "BEFORE_UPLOAD libs/a.jar,BEFORE_CREATE other/moved/a.jar" {
		t.Fatalf("calls %s", got)
	}
	if _, ok := w.get(other, "moved/a.jar"); !ok {
		t.Fatal("not stored at the new path")
	}
	for _, to := range []string{"closed/b.jar", "virt/b.jar", "missing/b.jar"} {
		move(to)
		_, err := w.svc.Deploy(ctx, Deploy{
			Target: Target{Repo: w.loc, Path: "b.jar"}, Body: strings.NewReader("b"), Retarget: retargetTo(w, allowed),
		})
		var rejected *format.RejectionError
		if !errors.As(err, &rejected) || rejected.Status != http.StatusForbidden ||
			!strings.Contains(rejected.Message, "moved the upload to '"+to[:strings.Index(to, "/")]) {
			t.Fatalf("%s: %v", to, err)
		}
		if _, ok := w.get(w.loc, "b.jar"); ok {
			t.Fatalf("%s: stored at the requested path", to)
		}
	}
	// Upload's caller stores the item itself, and an explode's entries land
	// beside the archive: neither can move.
	move("other/c.jar")
	if _, err := w.svc.Upload(ctx, Deploy{Target: Target{Repo: w.loc, Path: "c.jar"}, Body: strings.NewReader("c"), Retarget: retargetTo(w, allowed)}); err == nil {
		t.Fatal("an upload moved")
	}
	if _, err := w.explode("c.zip", zipOf(t, entry{name: "c.txt", body: "c"}), true); err == nil {
		t.Fatal("an explode moved")
	}
	// A path the worker does not change is no move.
	move("libs/d.jar")
	if _, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: w.loc, Path: "d.jar"}, Body: strings.NewReader("d")}); err != nil {
		t.Fatal(err)
	}
}

// The payloads carry the item, the caller, the headers without
// credentials, and the matrix parameters.
func TestUnitGatePayloads(t *testing.T) {
	w, g, _ := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeUpload: {}, artapi.ActionBeforeCreate: {}})
	req, _ := http.NewRequest(http.MethodPut, "/artifactory/libs/a.jar", nil)
	req.Header.Set("Authorization", "Basic x")
	req.Header.Set("X-JFrog-Art-Api", "key")
	req.Header.Set("Cookie", "c")
	req.Header.Set("User-Agent", "jfrog-cli-go")
	req.ContentLength = 1
	ctx := artapi.WithGateClient(kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice", TokenID: "t"}),
		req, "http://host/artifactory")
	if _, err := w.svc.Deploy(ctx, Deploy{
		Target: Target{Repo: w.loc, Path: "a.jar"}, Body: bytes.NewReader([]byte("a")),
		Properties: model.Properties{"build.status": {"release"}},
	}); err != nil {
		t.Fatal(err)
	}
	up, ok := g.calls[0].Payload.(artapi.UploadPayload)
	if !ok || up.Metadata.RepoPath.ID != "libs:a.jar" || up.Metadata.ContentLength != 1 ||
		up.Metadata.ServletContextURL != "http://host/artifactory" || up.Metadata.RepoType != artapi.GateRepoTypeLocal ||
		up.UserContext.ID != "alice" || !up.UserContext.IsToken || up.Class != repo.Local ||
		up.ArtifactProperties["build.status"].Value[0] != "release" {
		t.Fatalf("upload payload %+v", g.calls[0].Payload)
	}
	if len(up.Headers) != 1 || up.Headers["User-Agent"].Value[0] != "jfrog-cli-go" {
		t.Fatalf("headers %v", up.Headers)
	}
	cr, ok := g.calls[1].Payload.(artapi.CreatePayload)
	if !ok || cr.ItemInfo.Name != "a.jar" || cr.ItemInfo.Created != at.UnixMilli() || cr.Metadata.ContentLength != 1 ||
		cr.ItemInfo.RepoPath.IsFolder || cr.UserContext.ID != "alice" {
		t.Fatalf("create payload %+v", g.calls[1].Payload)
	}
	if _, err := w.svc.MakeFolder(ctx, Target{Repo: w.loc, Path: "f"}, nil, "alice"); err != nil {
		t.Fatal(err)
	}
	if f := g.calls[2].Payload.(artapi.CreatePayload); !f.ItemInfo.RepoPath.IsFolder || f.Metadata.ContentLength != 0 {
		t.Fatalf("folder payload %+v", f)
	}
}

// A refusal without a message names the item and the worker; a gate that
// cannot decide lets the write through.
func TestUnitGateRefusalTextsAndFailures(t *testing.T) {
	w, g, _ := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeCreate: {Outcome: artapi.GateRefuse, Worker: "w1"}})
	_, err := w.svc.MakeFolder(t.Context(), Target{Repo: w.loc, Path: "f"}, nil, "alice")
	if err == nil || err.Error() != "Creation of 'libs/f' was refused by worker 'w1'" {
		t.Fatalf("refusal %v", err)
	}
	w.svc.Gate = failingGate{g}
	if _, err := w.svc.MakeFolder(t.Context(), Target{Repo: w.loc, Path: "f"}, nil, "alice"); err != nil {
		t.Fatalf("a failing gate refused: %v", err)
	}
}

type failingGate struct{ *fakeGate }

func (failingGate) Before(context.Context, artapi.GateRequest) (artapi.GateDecision, error) {
	return artapi.GateDecision{}, errors.New("cannot decide")
}

// GateCreate and GateUpload are the gates of callers that write in their
// own transaction; the upload gate refuses a move it cannot make.
func TestUnitPublicGates(t *testing.T) {
	w, g, _ := gated(t, map[string]artapi.GateDecision{artapi.ActionBeforeCreate: refuse})
	d := Deploy{Target: Target{Repo: w.loc, Path: "m"}}
	wantRefused(t, "create", artapi.ActionBeforeCreate, w.svc.GateCreate(t.Context(), d, 3, false))
	g.decide = map[string]artapi.GateDecision{artapi.ActionBeforeUpload: {ModifiedRepoPath: "libs/n"}}
	if err := w.svc.GateUpload(t.Context(), d); err == nil {
		t.Fatal("a manifest moved")
	}
}
