package remote_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The seven remote actions in the order a cold read with a HEAD preflight
// runs them (HOOK-10, HOOK-11): the preflight's response is not handed to
// the policy, so the response actions see the GET's [I].
var remoteOrder = []string{
	artapi.ActionAltRemotePath, artapi.ActionBeforeRemoteInfo, artapi.ActionBeforeRemoteDownload,
	artapi.ActionAltAllResponses, artapi.ActionAltResponse, artapi.ActionAltRemoteContent,
	artapi.ActionAfterRemoteDownload,
}

// moveTo answers ALT_REMOTE_PATH with modified, by worker "mover".
func moveTo(modified string) func(string, artapi.RemoteRequest) artapi.RemoteDecision {
	return func(action string, _ artapi.RemoteRequest) artapi.RemoteDecision {
		if action != artapi.ActionAltRemotePath {
			return artapi.RemoteDecision{}
		}
		return artapi.RemoteDecision{ModifiedRepoPath: modified, Worker: "mover"}
	}
}

// stopOn refuses action with "blocked by w".
func stopOn(action string) func(string, artapi.RemoteRequest) artapi.RemoteDecision {
	return func(a string, _ artapi.RemoteRequest) artapi.RemoteDecision {
		if a == action {
			return artapi.RemoteDecision{Outcome: artapi.GateRefuse, Message: "blocked by w", Worker: "w"}
		}
		return artapi.RemoteDecision{}
	}
}

// TestAccRemoteHooksRunInWorkflowOrder pins the order of all seven remote
// actions on a cold read, and that a read the cache answers runs none.
func TestAccRemoteHooksRunInWorkflowOrder(t *testing.T) {
	f := &fakeRemoteHooks{}
	f.set(remoteOrder...)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a")})
	q := w.request("a.txt", source.ResourceKindArtifact)
	w.mustRead(q, "a")
	if got := f.take(); !slices.Equal(got, remoteOrder) {
		t.Fatalf("order %v, want %v", got, remoteOrder)
	}
	w.mustRead(q, "a")
	if got := f.take(); len(got) != 0 {
		t.Fatalf("a cached read ran %v", got)
	}
}

// An ALT_REMOTE_PATH worker that maps old/a.jar to new/a.jar sends the
// HEAD, the GET and a later revalidation to new/a.jar; the copy is cached
// and served at old/a.jar, and a read the cache answers runs no worker.
// The later payloads name the alternative path as metadata.repoPath and the
// requested one as originalRepoPath [I].
func TestAccRemoteAltPathFetchesTheAlternativePath(t *testing.T) {
	f := &fakeRemoteHooks{decide: moveTo("remote/new/a.jar")}
	f.set(artapi.ActionAltRemotePath, artapi.ActionBeforeRemoteDownload)
	w := hooked(t, f)
	w.up.Set("/new/a.jar", fakeupstream.Resource{Body: []byte("new"), ETag: `"n1"`})
	w.up.Set("/old/a.jar", fakeupstream.Resource{Body: []byte("old")})
	q := w.request("old/a.jar", source.ResourceKindArtifact)
	q.Resource.Mutable = true
	w.mustRead(q, "new")
	if got := methods(w.up); !slices.Equal(got, []string{"HEAD /new/a.jar", "GET /new/a.jar"}) {
		t.Fatalf("exchanges %v", got)
	}
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionAltRemotePath, artapi.ActionBeforeRemoteDownload}) {
		t.Fatalf("calls %v", got)
	}
	md := f.reqs[1].Metadata
	if md.RepoPath.Path != "new/a.jar" || md.OriginalRepoPath.Path != "old/a.jar" || md.Name != "a.jar" ||
		f.reqs[0].Metadata.RepoPath.Path != "old/a.jar" {
		t.Fatalf("metadata %+v, path request %+v", md, f.reqs[0].Metadata)
	}
	if _, err := w.db.RemoteCache().Read(t.Context(), w.p.CacheKey(q, "credential-1")); err != nil {
		t.Fatalf("no entry under the requested path: %v", err)
	}

	sent := len(w.up.Requests())
	w.mustRead(q, "new")
	if got := f.take(); len(got) != 0 || len(w.up.Requests()) != sent {
		t.Fatalf("a cached read ran %v and sent %v", got, methods(w.up))
	}

	w.clock.Advance(time.Hour)
	w.mustRead(q, "new")
	reqs := w.up.Requests()
	if len(reqs) == 0 || reqs[len(reqs)-1].Path != "/new/a.jar" || !reqs[len(reqs)-1].HeaderMatches("If-None-Match", `"n1"`) {
		t.Fatalf("revalidation %v", methods(w.up))
	}
}

// A modifiedRepoPath naming another repository, one that is not a clean
// file path, and one for a read whose format maps the path itself, are
// ignored with a WARN line naming the worker; the upstream receives the
// requested path [I].
func TestAccRemoteAltPathIgnoresUnusablePaths(t *testing.T) {
	for name, tc := range map[string]struct {
		modified, upstream string
		mapped             bool
	}{
		"other repository": {modified: "libs-other/new/a.jar"},
		"dot segment":      {modified: "remote/../a.jar"},
		"inner dot":        {modified: "remote/new/../../x"},
		"folder":           {modified: "remote/new/"},
		"empty segment":    {modified: "remote/new//a.jar"},
		"backslash":        {modified: `remote/new\a.jar`},
		"mapped format":    {modified: "remote/new/a.jar", mapped: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRemoteHooks{decide: moveTo(tc.modified)}
			f.set(artapi.ActionAltRemotePath)
			w := hooked(t, f)
			var logs bytes.Buffer
			w.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
			w.up.Set("/old/a.jar", fakeupstream.Resource{Body: []byte("old")})
			w.up.Set("/new/a.jar", fakeupstream.Resource{Body: []byte("new")})
			q := w.request("old/a.jar", source.ResourceKindArtifact)
			if tc.mapped {
				q.Resource.UpstreamPath = "old/a.jar"
			}
			w.mustRead(q, "old")
			if got := methods(w.up); !slices.Equal(got, []string{"HEAD /old/a.jar", "GET /old/a.jar"}) {
				t.Fatalf("exchanges %v", got)
			}
			if !strings.Contains(logs.String(), "modifiedRepoPath ignored") || !strings.Contains(logs.String(), "worker=mover") {
				t.Fatalf("log %q", logs.String())
			}
		})
	}
}

// A modifiedRepoPath that names the requested path changes nothing and
// logs nothing, as JFrog's sample, which returns data.repoPath, expects,
// also for a read whose format maps its own upstream path.
func TestUnitRemoteAltPathSamePathIsNoChange(t *testing.T) {
	f := &fakeRemoteHooks{decide: moveTo("remote/old/a.jar")}
	f.set(artapi.ActionAltRemotePath)
	w := hooked(t, f)
	var logs bytes.Buffer
	w.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	w.up.Set("/old/a.jar", fakeupstream.Resource{Body: []byte("old")})
	w.mustRead(w.request("old/a.jar", source.ResourceKindArtifact), "old")
	mapped := w.request("old/b.jar", source.ResourceKindArtifact)
	mapped.Resource.UpstreamPath = "old/a.jar"
	f.decide = moveTo("remote/old/b.jar")
	w.mustRead(mapped, "old")
	if logs.Len() != 0 {
		t.Fatalf("log %q", logs.String())
	}
}

// A STOP from each alternative action answers 403 with its message and
// leaves no cache entry, negative entry or failure state; the next read
// without the worker fills as usual. ALT_REMOTE_PATH's sends nothing; the
// response actions' come after the GET, before any byte is admitted.
func TestAccRemoteAltStopRefusesWithoutATrace(t *testing.T) {
	for action, want := range map[string][]string{
		artapi.ActionAltRemotePath:    nil,
		artapi.ActionAltAllResponses:  {"HEAD /blocked.tgz", "GET /blocked.tgz"},
		artapi.ActionAltResponse:      {"HEAD /blocked.tgz", "GET /blocked.tgz"},
		artapi.ActionAltRemoteContent: {"HEAD /blocked.tgz", "GET /blocked.tgz"},
	} {
		t.Run(action, func(t *testing.T) {
			f := &fakeRemoteHooks{decide: stopOn(action)}
			f.set(remoteOrder...)
			w := hooked(t, f)
			w.up.Set("/blocked.tgz", fakeupstream.Resource{Body: []byte("b")})
			q := w.request("blocked.tgz", source.ResourceKindArtifact)
			_, err := w.read(q)
			refusal(t, err, "blocked by w")
			if got := methods(w.up); !slices.Equal(got, want) {
				t.Fatalf("exchanges %v, want %v", got, want)
			}
			if got := f.take(); slices.Contains(got, artapi.ActionAfterRemoteDownload) {
				t.Fatalf("a refused read ran %v", got)
			}
			noTrace(t, w, q)

			f.set()
			w.mustRead(q, "b")
		})
	}
}

// A remote that stores nothing streams each answer through the policy's
// direct path, where the response and content actions run too: an
// alternative path is fetched, and a content STOP answers 403 with nothing
// recorded.
func TestAccRemoteAltRunOnStreamsThatStoreNothing(t *testing.T) {
	f := &fakeRemoteHooks{decide: func(action string, req artapi.RemoteRequest) artapi.RemoteDecision {
		if action == artapi.ActionAltRemoteContent && req.Path == "blocked.tgz" {
			return artapi.RemoteDecision{Outcome: artapi.GateRefuse, Message: "blocked by w", Worker: "w"}
		}
		return moveTo("remote/new/a.jar")(action, req)
	}}
	f.set(artapi.ActionAltRemotePath, artapi.ActionAltAllResponses, artapi.ActionAltRemoteContent)
	w := hooked(t, f)
	w.up.Set("/new/a.jar", fakeupstream.Resource{Body: []byte("new")})
	w.up.Set("/blocked.tgz", fakeupstream.Resource{Body: []byte("b")})
	q := w.request("old/a.jar", source.ResourceKindArtifact)
	q.Repo.StoreArtifactsLocally = ptr(false)
	w.mustRead(q, "new")
	if got := methods(w.up); !slices.Contains(got, "GET /new/a.jar") || slices.Contains(got, "GET /old/a.jar") {
		t.Fatalf("exchanges %v", got)
	}
	blocked := w.request("blocked.tgz", source.ResourceKindArtifact)
	blocked.Repo.StoreArtifactsLocally = ptr(false)
	_, err := w.read(blocked)
	refusal(t, err, "blocked by w")
	noTrace(t, w, blocked)
}

// ALT_ALL_RESPONSES sees a 404 too, and its STOP answers 403 with no
// negative entry, so the next read asks the upstream again.
func TestAccRemoteAltAllResponsesStopOnAMiss(t *testing.T) {
	f := &fakeRemoteHooks{decide: stopOn(artapi.ActionAltAllResponses)}
	f.set(artapi.ActionAltAllResponses)
	w := hooked(t, f)
	q := w.request("missing.txt", source.ResourceKindArtifact)
	_, err := w.read(q)
	refusal(t, err, "blocked by w")
	noTrace(t, w, q)
	f.set()
	if _, err = w.read(q); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the read after the refusal: %v", err)
	}
	if got := len(w.up.Requests()); got != 2 {
		t.Fatalf("%d upstream requests, want one per read", got)
	}
}

// ALT_RESPONSE runs for a 200 and not for a 404, while ALT_ALL_RESPONSES
// runs for both, with the upstream response's headers.
func TestAccRemoteAltResponseSeesSuccessOnly(t *testing.T) {
	f := &fakeRemoteHooks{}
	f.set(artapi.ActionAltAllResponses, artapi.ActionAltResponse)
	w := hooked(t, f)
	if _, err := w.read(w.request("missing.txt", source.ResourceKindArtifact)); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionAltAllResponses}) {
		t.Fatalf("calls on a 404 %v", got)
	}
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a"), Header: http.Header{"X-Upstream": {"u1"}}})
	w.mustRead(w.request("a.txt", source.ResourceKindArtifact), "a")
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionAltAllResponses, artapi.ActionAltResponse}) {
		t.Fatalf("calls on a 200 %v", got)
	}
	if last := f.responses[len(f.responses)-1]; last.Get("X-Upstream") != "u1" {
		t.Fatalf("response headers %v", last)
	}
}

// ALT_REMOTE_CONTENT does not run for a 304 revalidation, nor for a HEAD
// sent as it is, which carry no content; ALT_ALL_RESPONSES runs for both.
func TestAccRemoteAltContentSkipsHeadAndNotModified(t *testing.T) {
	f := &fakeRemoteHooks{}
	f.set(artapi.ActionAltAllResponses, artapi.ActionAltRemoteContent)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a"), ETag: `"e1"`})
	q := w.request("a.txt", source.ResourceKindArtifact)
	q.Resource.Mutable = true
	w.mustRead(q, "a")
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionAltAllResponses, artapi.ActionAltRemoteContent}) {
		t.Fatalf("calls on a fill %v", got)
	}
	w.clock.Advance(time.Hour)
	w.mustRead(q, "a")
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionAltAllResponses}) {
		t.Fatalf("calls on a 304 %v", got)
	}

	head := w.request("b.txt", source.ResourceKindArtifact)
	head.Resource.Method, head.Resource.ChecksumRequest = http.MethodHead, true
	w.up.Set("/b.txt", fakeupstream.Resource{Body: []byte("b")})
	if _, err := w.read(head); err != nil {
		t.Fatal(err)
	}
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionAltAllResponses}) {
		t.Fatalf("calls on a HEAD %v", got)
	}
}

// A WARN from a response action proceeds and adds its message to the
// request's warnings; a decision that is not a STOP never refuses.
func TestAccRemoteAltWarnProceeds(t *testing.T) {
	f := &fakeRemoteHooks{decide: func(action string, _ artapi.RemoteRequest) artapi.RemoteDecision {
		return artapi.RemoteDecision{Outcome: artapi.GateWarn, Message: "careful " + action}
	}}
	f.set(artapi.ActionAltAllResponses, artapi.ActionAltRemoteContent)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a")})
	ctx := artapi.WithGateWarnings(t.Context())
	if _, err := w.p.Read(ctx, w.request("a.txt", source.ResourceKindArtifact), w.permit); err != nil {
		t.Fatal(err)
	}
	want := []string{"careful " + artapi.ActionAltAllResponses, "careful " + artapi.ActionAltRemoteContent}
	if got := artapi.GateWarnings(ctx); !slices.Equal(got, want) {
		t.Fatalf("warnings %v", got)
	}
}

// A read any alternative worker wants takes an exchange of its own rather
// than join or lead a flight, as a read a before-remote worker wants does.
func TestUnitRemoteAltReadsLeaveTheFlight(t *testing.T) {
	for _, action := range []string{
		artapi.ActionAltRemotePath, artapi.ActionAltAllResponses, artapi.ActionAltResponse, artapi.ActionAltRemoteContent,
	} {
		f := &fakeRemoteHooks{}
		f.set(action)
		if !remote.HooksFor(&remote.Policy{Hooks: f}, source.Request{}) {
			t.Errorf("%s: the read would share a flight", action)
		}
	}
}

// Without remote Workers the response and content checks read a context
// value and allocate nothing.
func TestUnitRemoteAltChecksWithoutWorkersAllocateNothing(t *testing.T) {
	ctx := t.Context()
	res := &http.Response{StatusCode: http.StatusOK}
	q := source.Request{}
	if allocs := testing.AllocsPerRun(100, func() {
		_ = remote.Responded(ctx, res)
		_ = remote.AdmitContent(ctx, q)
	}); allocs != 0 {
		t.Fatalf("%v allocations", allocs)
	}
}
