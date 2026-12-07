package itemkit_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactshttp "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit/kittest"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// fakeGate is an artapi.Gate whose workers want what wants says and
// decide what decide returns; it records every Before.
type fakeGate struct {
	wants  func(action, repoKey, path string) bool
	decide func(artapi.GateRequest) artapi.GateDecision
	mu     sync.Mutex
	calls  []artapi.GateRequest
	asked  atomic.Int32
}

func (g *fakeGate) Wants(action, repoKey, path string) bool {
	g.asked.Add(1)
	return g.wants(action, repoKey, path)
}

func (g *fakeGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.mu.Lock()
	g.calls = append(g.calls, req)
	g.mu.Unlock()
	return g.decide(req), nil
}

func (g *fakeGate) actions() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, c := range g.calls {
		out = append(out, c.Action)
	}
	return out
}

// downloadsOnly wants BEFORE_DOWNLOAD alone, for every path.
func downloadsOnly(action, _, _ string) bool { return action == artapi.ActionBeforeDownload }

// countingBlobs counts opens and signs a URL for every download, so a
// repository that redirects would redirect.
type countingBlobs struct {
	blob.Store
	opens, signs atomic.Int32
}

func (c *countingBlobs) Open(ctx context.Context, sha256 string) (io.ReadSeekCloser, blob.Info, error) {
	c.opens.Add(1)
	return c.Store.Open(ctx, sha256) //nolint:wrapcheck // a pass-through store
}

func (c *countingBlobs) Signs(blob.Via) bool { return true }

func (c *countingBlobs) SignURL(context.Context, string, blob.SignOptions) (string, error) {
	c.signs.Add(1)
	return "https://cdn.example/signed", nil
}

// gateWorld is a kittest world served through the item routes with gate.
type gateWorld struct {
	world *kittest.World[*inmem.Store]
	blobs *countingBlobs
	kit   *itemkit.Kit
	h     http.Handler
}

func newGateWorld(t *testing.T, gate artapi.Gate) *gateWorld {
	t.Helper()
	w := kittest.New(t, inmem.New())
	blobs := &countingBlobs{Store: w.Blobs}
	api := artifactshttp.New(artifactshttp.Deps{
		Store: w.Store,
		Deps: itemkit.Deps{
			Blobs: blobs, Gate: gate,
			Access: accessapi.API{Authorizer: &accessapitest.Authorizer{}},
			Logger: slog.New(slog.DiscardHandler),
		},
	})
	router := chi.NewRouter()
	api.RegisterItemRoutes(router)
	return &gateWorld{world: w, blobs: blobs, kit: api.Kit, h: router}
}

func (g *gateWorld) do(t *testing.T, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	g.h.ServeHTTP(rec, r)
	return rec
}

// errorMessage reads the Artifactory envelope's one message.
func errorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Errors []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Errors) != 1 ||
		body.Errors[0].Status != rec.Code {
		t.Fatalf("not the Artifactory envelope: %d %s", rec.Code, rec.Body)
	}
	return body.Errors[0].Message
}

// TestUnitDownloadWithoutWorkersAsksNothing: with no worker that wants a
// download, the item route serves it without running the gate.
func TestUnitDownloadWithoutWorkersAsksNothing(t *testing.T) {
	gate := &fakeGate{
		wants:  func(string, string, string) bool { return false },
		decide: func(artapi.GateRequest) artapi.GateDecision { t.Fatal("ran the gate"); return artapi.GateDecision{} },
	}
	g := newGateWorld(t, gate)
	g.world.Put(t, g.world.Local, false, "a.txt", []byte("a"))
	rec := g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt"))
	if rec.Code != http.StatusOK || rec.Body.String() != "a" || rec.Header().Get(artapi.GateWarningHeader) != "" {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, rec.Header())
	}
	if gate.asked.Load() == 0 {
		t.Fatal("the gate was never asked whether it wants the download")
	}
}

// TestUnitDownloadRefusedBeforeAnything: a BEFORE_DOWNLOAD STOP answers 403
// with the worker's message in the Artifactory envelope, on a repository
// that would redirect and to a request that would be answered 304: no blob
// is opened, no URL signed, nothing counted, and no 304 sent. An empty
// message names the file and the worker. A HEAD is gated with headOnly and
// answers 403 with no body.
func TestUnitDownloadRefusedBeforeAnything(t *testing.T) {
	message := "secrets stay here"
	gate := &fakeGate{
		wants: downloadsOnly,
		decide: func(req artapi.GateRequest) artapi.GateDecision {
			return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: message, Worker: "guard"}
		},
	}
	g := newGateWorld(t, gate)
	ctx := t.Context()
	redirecting := repo.Config{
		Key: "redirect-local", Class: repo.Local, DownloadRedirect: repo.Flex(true), CDNRedirect: repo.Flex(true),
	}
	if err := g.world.Store.Repos().Create(ctx, *repo.Defaults(&redirecting)); err != nil {
		t.Fatal(err)
	}
	it := g.world.Put(t, redirecting, false, "a.secret", []byte("secret"))

	r := kittest.Request(t, http.MethodGet, "/artifactory/redirect-local/a.secret")
	r.Header.Set("If-None-Match", `"`+it.Actual.SHA1+`"`)
	rec := g.do(t, r)
	if rec.Code != http.StatusForbidden || errorMessage(t, rec) != message {
		t.Fatalf("refused: %d %s", rec.Code, rec.Body)
	}
	if g.blobs.opens.Load() != 0 || g.blobs.signs.Load() != 0 || rec.Header().Get("Location") != "" {
		t.Fatalf("opened %d, signed %d, location %q", g.blobs.opens.Load(), g.blobs.signs.Load(),
			rec.Header().Get("Location"))
	}
	if stats, err := g.world.Store.Items().Stats(ctx, it.ID); err != nil || stats.DownloadCount != 0 ||
		!stats.LastDownloaded.IsZero() {
		t.Fatalf("counted: %+v %v", stats, err)
	}
	gate.mu.Lock()
	req := gate.calls[0]
	gate.mu.Unlock()
	payload, ok := req.Payload.(artapi.DownloadPayload)
	if !ok || req.RepoKey != "redirect-local" || req.Path != "a.secret" || req.Principal.Name != kittest.Admin.Name ||
		payload.Metadata == nil || payload.Metadata.HeadOnly || payload.Metadata.RepoType != artapi.GateRepoTypeLocal ||
		payload.Class != repo.Local || payload.Metadata.Name != "a.secret" {
		t.Fatalf("request %+v", req)
	}

	message = ""
	head := g.do(t, kittest.Request(t, http.MethodHead, "/artifactory/redirect-local/a.secret"))
	if head.Code != http.StatusForbidden {
		t.Fatalf("HEAD: %d", head.Code)
	}
	gate.mu.Lock()
	last := gate.calls[len(gate.calls)-1].Payload.(artapi.DownloadPayload)
	gate.mu.Unlock()
	if !last.Metadata.HeadOnly {
		t.Fatal("HEAD without headOnly")
	}
	rec = g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/redirect-local/a.secret"))
	if got := errorMessage(t, rec); got != "Download of 'redirect-local/a.secret' was refused by worker 'guard'" {
		t.Fatalf("empty message: %q", got)
	}
}

// TestUnitDownloadWarnsAndProceeds: a WARN serves the file with its
// message in X-JFrog-Worker-Warning; a PROCEED serves it unchanged.
func TestUnitDownloadWarnsAndProceeds(t *testing.T) {
	outcome := artapi.GateWarn
	gate := &fakeGate{
		wants: downloadsOnly,
		decide: func(artapi.GateRequest) artapi.GateDecision {
			return artapi.GateDecision{Outcome: outcome, Message: map[artapi.GateOutcome]string{artapi.GateWarn: "old; tmp"}[outcome]}
		},
	}
	g := newGateWorld(t, gate)
	g.world.Put(t, g.world.Local, false, "a.tmp", []byte("tmp"))
	rec := g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.tmp"))
	if rec.Code != http.StatusOK || rec.Body.String() != "tmp" || rec.Header().Get(artapi.GateWarningHeader) != "old; tmp" {
		t.Fatalf("warn: %d %s %v", rec.Code, rec.Body, rec.Header())
	}
	outcome = artapi.GateProceed
	rec = g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.tmp"))
	if rec.Code != http.StatusOK || rec.Header().Get(artapi.GateWarningHeader) != "" {
		t.Fatalf("proceed: %d %v", rec.Code, rec.Header())
	}
}

// TestUnitVirtualDownloadGatesTheMember: through a virtual repository the
// filter and repoPath are the member's, and originalRepoPath the virtual
// repository's.
func TestUnitVirtualDownloadGatesTheMember(t *testing.T) {
	var wanted []string
	var mu sync.Mutex
	gate := &fakeGate{
		wants: func(action, key, p string) bool {
			mu.Lock()
			wanted = append(wanted, key)
			mu.Unlock()
			return action == artapi.ActionBeforeDownload && key == kittest.LocalKey
		},
		decide: func(artapi.GateRequest) artapi.GateDecision { return artapi.GateDecision{} },
	}
	g := newGateWorld(t, gate)
	g.world.Put(t, g.world.Local, false, "v/a.txt", []byte("a"))
	rec := g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs/v/a.txt"))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if len(gate.calls) != 1 {
		t.Fatalf("calls %v (wanted %v)", gate.calls, wanted)
	}
	m := gate.calls[0].Payload.(artapi.DownloadPayload).Metadata
	if gate.calls[0].RepoKey != kittest.LocalKey || m.RepoPath.Key != kittest.LocalKey ||
		m.OriginalRepoPath.Key != kittest.VirtualKey || m.OriginalRepoPath.Path != "v/a.txt" ||
		m.RepoPath.ID != kittest.LocalKey+":v/a.txt" {
		t.Fatalf("metadata %+v", m)
	}
}

// TestUnitDownloadRequestGate: BEFORE_DOWNLOAD_REQUEST runs on the item
// route before the path is resolved, once: a STOP is 403, a WARN adds the
// header, and a modifiedRepoPath serves the other path, which is
// authorised and gated by BEFORE_DOWNLOAD as if asked for; a path the
// caller may not read answers as that path would.
func TestUnitDownloadRequestGate(t *testing.T) {
	var request artapi.GateDecision
	gate := &fakeGate{
		wants: func(string, string, string) bool { return true },
		decide: func(req artapi.GateRequest) artapi.GateDecision {
			if req.Action == artapi.ActionBeforeDownloadRequest {
				return request
			}
			return artapi.GateDecision{}
		},
	}
	g := newGateWorld(t, gate)
	g.world.Put(t, g.world.Local, false, "asked.txt", []byte("asked"))
	g.world.Put(t, g.world.Local, false, "other.txt", []byte("other"))
	g.world.Put(t, g.world.Federated, false, "hidden.txt", []byte("hidden"))

	request = artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "not today", Worker: "req"}
	rec := g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/asked.txt"))
	if rec.Code != http.StatusForbidden || errorMessage(t, rec) != "not today" {
		t.Fatalf("refused: %d %s", rec.Code, rec.Body)
	}
	if got := gate.actions(); len(got) != 1 || got[0] != artapi.ActionBeforeDownloadRequest {
		t.Fatalf("ran %v", got)
	}
	if p := gate.calls[0].Payload.(artapi.DownloadPayload); p.Metadata != nil || p.RepoPath.Key != kittest.LocalKey {
		t.Fatalf("request payload %+v", p)
	}

	request = artapi.GateDecision{Outcome: artapi.GateWarn, Message: "careful"}
	rec = g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/asked.txt"))
	if rec.Code != http.StatusOK || rec.Body.String() != "asked" || rec.Header().Get(artapi.GateWarningHeader) != "careful" {
		t.Fatalf("warned: %d %s %v", rec.Code, rec.Body, rec.Header())
	}

	gate.mu.Lock()
	gate.calls = nil
	gate.mu.Unlock()
	request = artapi.GateDecision{ModifiedRepoPath: kittest.LocalKey + "/other.txt"}
	rec = g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/asked.txt"))
	if rec.Code != http.StatusOK || rec.Body.String() != "other" {
		t.Fatalf("rewritten: %d %s", rec.Code, rec.Body)
	}
	gate.mu.Lock()
	if len(gate.calls) != 2 || gate.calls[0].Action != artapi.ActionBeforeDownloadRequest ||
		gate.calls[1].Action != artapi.ActionBeforeDownload || gate.calls[1].Path != "other.txt" {
		t.Fatalf("rewrite ran %+v", gate.calls)
	}
	gate.mu.Unlock()

	// The caller may read libs-local alone: a rewrite into the federated
	// repository is refused as a direct read of it would be.
	request = artapi.GateDecision{ModifiedRepoPath: kittest.FederatedKey + "/hidden.txt"}
	r := kittest.Request(t, http.MethodGet, "/artifactory/libs-local/asked.txt")
	decider := &accessapitest.Decider{
		AllowsFunc: func(_ accessapi.ResourceType, rp accessapi.Repo, _ string, _ accessapi.Actions) bool {
			return rp.Key == kittest.LocalKey
		},
		AllowsFolderFunc: func(_ accessapi.ResourceType, rp accessapi.Repo, _ string, _ accessapi.Actions) bool {
			return rp.Key == kittest.LocalKey
		},
		IsRepoVisibleFunc: func(rp accessapi.Repo) bool { return rp.Key == kittest.LocalKey },
	}
	r = r.WithContext(accessapi.WithCaller(r.Context(), kernel.Principal{Name: "reader"}, decider))
	rec = g.do(t, r)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Fatalf("rewrite past the caller's rights: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "hidden") && rec.Code == http.StatusOK {
		t.Fatal("served a file the caller may not read")
	}

	// A malformed rewrite is ignored.
	request = artapi.GateDecision{ModifiedRepoPath: "no-path"}
	rec = g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/asked.txt"))
	if rec.Code != http.StatusOK || rec.Body.String() != "asked" {
		t.Fatalf("malformed rewrite: %d %s", rec.Code, rec.Body)
	}
}

// TestUnitArchiveEntryAndRemoteStreamAreGated: an archive entry's download
// and a remote stream are refused before they are read, and a refused
// stream is closed.
func TestUnitArchiveEntryAndRemoteStreamAreGated(t *testing.T) {
	gate := &fakeGate{
		wants: downloadsOnly,
		decide: func(artapi.GateRequest) artapi.GateDecision {
			return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "no", Worker: "w"}
		},
	}
	g := newGateWorld(t, gate)
	var zipped bytes.Buffer
	zw := zip.NewWriter(&zipped)
	if f, err := zw.Create("in.txt"); err != nil {
		t.Fatal(err)
	} else if _, err := io.WriteString(f, "inside"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	g.world.Put(t, g.world.Local, false, "b.zip", zipped.Bytes())
	rec := g.do(t, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/b.zip!/in.txt"))
	if rec.Code != http.StatusForbidden || g.blobs.opens.Load() != 0 {
		t.Fatalf("archive entry: %d %s, %d opens", rec.Code, rec.Body, g.blobs.opens.Load())
	}
	gate.mu.Lock()
	m := gate.calls[0].Payload.(artapi.DownloadPayload).Metadata
	gate.mu.Unlock()
	if !m.ZipResourceRequest || m.ZipResourcePath != "in.txt" || gate.calls[0].Path != "b.zip" {
		t.Fatalf("archive metadata %+v", m)
	}

	body := &closeCounter{Reader: strings.NewReader("upstream")}
	stream := &source.Stream{Body: body, Status: http.StatusOK}
	stream.Size = 8
	rec = httptest.NewRecorder()
	g.kit.ServeRemoteStream(rec, kittest.Request(t, http.MethodGet, "/artifactory/libs-remote/r.bin"),
		source.Result{Stream: stream}, g.world.Remote, itemkit.ItemRequest{Key: kittest.RemoteKey, Path: "r.bin"},
		source.Resource{}, "", false)
	if rec.Code != http.StatusForbidden || body.closed.Load() != 1 || rec.Body.Len() == 0 ||
		strings.Contains(rec.Body.String(), "upstream") {
		t.Fatalf("remote stream: %d %s, closed %d", rec.Code, rec.Body, body.closed.Load())
	}
}

type closeCounter struct {
	io.Reader
	closed atomic.Int32
}

func (c *closeCounter) Close() error { c.closed.Add(1); return nil }

// TestUnitGateRefusalError maps a refusal onto the Artifactory 403 and
// leaves any other error.
func TestUnitGateRefusalError(t *testing.T) {
	err := itemkit.GateRefusalError(&artapi.GateRefusal{Message: "m"})
	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	httpkit.WriteErr(rec, r, err)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"m"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if other := io.EOF; itemkit.GateRefusalError(other) != other || itemkit.GateRefusalError(nil) != nil {
		t.Fatal("changed another error")
	}
}

// BenchmarkUnitServeFileWithoutWorkers measures a download through the
// item route with a gate that wants nothing (HOOK-01: the added cost of
// Wants must stay under 1 µs), beside one without a gate.
func BenchmarkUnitServeFileWithoutWorkers(b *testing.B) {
	for _, tc := range []struct {
		name string
		gate artapi.Gate
	}{
		{"no gate", nil},
		{"gate wanting nothing", &fakeGate{wants: func(string, string, string) bool { return false }}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			w := kittest.New(b, inmem.New())
			api := artifactshttp.New(artifactshttp.Deps{
				Store: w.Store,
				Deps: itemkit.Deps{
					Blobs: w.Blobs, Gate: tc.gate,
					Access: accessapi.API{Authorizer: &accessapitest.Authorizer{}},
					Logger: slog.New(slog.DiscardHandler),
				},
			})
			router := chi.NewRouter()
			api.RegisterItemRoutes(router)
			w.Put(b, w.Local, false, "a.txt", []byte("a"))
			r := kittest.Request(b, http.MethodGet, "/artifactory/libs-local/a.txt")
			b.ReportAllocs()
			for b.Loop() {
				router.ServeHTTP(httptest.NewRecorder(), r)
			}
		})
	}
}
