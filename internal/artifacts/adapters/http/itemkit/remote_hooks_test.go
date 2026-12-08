package itemkit_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit/kittest"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

// wantedRemote is remote hooks whose Wants answers wants for every action;
// the policies, not the middleware, run the rest.
type wantedRemote struct{ wants bool }

func (r wantedRemote) Wants(string, string, string) bool { return r.wants }

func (wantedRemote) BeforeRemoteInfo(context.Context, artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return artapi.RemoteDecision{}, nil
}

func (wantedRemote) BeforeRemoteDownload(context.Context, artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return artapi.RemoteDecision{}, nil
}

func (wantedRemote) AfterRemoteDownload(context.Context, artapi.RemoteRequest, http.Header) {}

func (wantedRemote) AltRemotePath(context.Context, artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return artapi.RemoteDecision{}, nil
}

func (wantedRemote) AltAllResponses(context.Context, artapi.RemoteRequest, http.Header) (artapi.RemoteDecision, error) {
	return artapi.RemoteDecision{}, nil
}

func (wantedRemote) AltResponse(context.Context, artapi.RemoteRequest, http.Header) (artapi.RemoteDecision, error) {
	return artapi.RemoteDecision{}, nil
}

func (wantedRemote) AltRemoteContent(context.Context, artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return artapi.RemoteDecision{}, nil
}

// oneAction is remote hooks with a worker of one action only.
type oneAction struct {
	wantedRemote

	action string
}

func (r oneAction) Wants(action, _, _ string) bool { return action == r.action }

// TestUnitTrackRemoteReadsSeesEveryRemoteAction (HOOK-11): a worker of any
// one of the seven remote actions makes the middleware hand the request
// on, so the alternative actions' payloads describe it too.
func TestUnitTrackRemoteReadsSeesEveryRemoteAction(t *testing.T) {
	for _, action := range []string{
		artapi.ActionAltRemotePath, artapi.ActionBeforeRemoteInfo, artapi.ActionBeforeRemoteDownload,
		artapi.ActionAltAllResponses, artapi.ActionAltResponse, artapi.ActionAltRemoteContent,
		artapi.ActionAfterRemoteDownload,
	} {
		var client artapi.GateClient
		next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			client = artapi.GateClientFrom(r.Context())
		})
		h := (&itemkit.Kit{Deps: itemkit.Deps{Remote: oneAction{action: action}}}).TrackRemoteReads(next)
		h.ServeHTTP(httptest.NewRecorder(), kittest.Request(t, http.MethodGet, "/artifactory/remote-repo/a.txt"))
		if client.Method != http.MethodGet {
			t.Errorf("%s: the request was not handed on (%+v)", action, client)
		}
	}
}

// TestUnitTrackRemoteReadsWithoutWorkers (HOOK-10): with no enabled worker
// of a remote action, TrackRemoteReads hands the request on as it came,
// allocating nothing; without hooks it is not a middleware at all.
func TestUnitTrackRemoteReadsWithoutWorkers(t *testing.T) {
	var seenW http.ResponseWriter
	var seenR *http.Request
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seenW, seenR = w, r })
	h := (&itemkit.Kit{Deps: itemkit.Deps{Remote: wantedRemote{}}}).TrackRemoteReads(next)
	w := httptest.NewRecorder()
	r := kittest.Request(t, http.MethodGet, "/artifactory/remote-repo/a.txt")
	if allocs := testing.AllocsPerRun(100, func() { h.ServeHTTP(w, r) }); allocs != 0 {
		t.Fatalf("%v allocations per read without workers", allocs)
	}
	if seenW != w || seenR != r {
		t.Fatal("the request was wrapped without workers")
	}
	bare := (&itemkit.Kit{}).TrackRemoteReads(next)
	bare.ServeHTTP(w, r)
	if seenR != r {
		t.Fatal("a kit without hooks wrapped the request")
	}
}

// TestUnitTrackRemoteReadsHandsTheRequestOn: with a worker, a GET or HEAD
// carries its request's facts and a warning carrier to the policy below,
// whose warnings go out with the status line; a write is left alone.
func TestUnitTrackRemoteReadsHandsTheRequestOn(t *testing.T) {
	var client artapi.GateClient
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client = artapi.GateClientFrom(r.Context())
		artapi.AddGateWarning(r.Context(), "careful")
		w.WriteHeader(http.StatusOK)
	})
	h := (&itemkit.Kit{Deps: itemkit.Deps{Remote: wantedRemote{wants: true}}}).TrackRemoteReads(next)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := httptest.NewRecorder()
		r := kittest.Request(t, method, "/artifactory/remote-repo/a.txt")
		r.Header.Set("Accept", "*/*")
		h.ServeHTTP(w, r)
		if client.Method != method || client.URI != "/artifactory/remote-repo/a.txt" ||
			client.Header.Get("Accept") != "*/*" || client.ClientAddress == "" {
			t.Fatalf("%s client %+v", method, client)
		}
		if got := w.Header().Get(artapi.GateWarningHeader); got != "careful" {
			t.Fatalf("%s warning %q", method, got)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, kittest.Request(t, http.MethodPut, "/artifactory/remote-repo/a.txt"))
	if client.Method != "" || w.Header().Get(artapi.GateWarningHeader) != "" {
		t.Fatalf("a write was tracked: %+v", client)
	}
}
