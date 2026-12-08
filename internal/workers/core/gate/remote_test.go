package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// recordingAfter records what an after-hook was asked to stage.
type recordingAfter struct {
	mu   sync.Mutex
	reqs []artapi.AfterRequest
}

func (*recordingAfter) Wants(string, string, string) bool { return true }

func (a *recordingAfter) After(_ context.Context, req artapi.AfterRequest) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reqs = append(a.reqs, req)
}

func remoteRequest() artapi.RemoteRequest {
	p := artapi.NewGateRepoPath("remote-repo", "a.tgz", false)
	return artapi.RemoteRequest{
		RepoKey: "remote-repo", Path: "a.tgz", Principal: kernel.Principal{Name: "reader"},
		Metadata: artapi.DownloadMetadata{RepoPath: p, OriginalRepoPath: p, Name: "a.tgz", RepoType: 2},
		Header:   http.Header{"Accept": {"*/*"}, "Authorization": {"Bearer caller"}},
	}
}

// TestUnitRemoteHooksRunTheBeforeActions (HOOK-10): the remote hooks run
// the workers of each before-remote action, a worker saved under the
// BEFORE_REMOTE_INFO_REQUEST alias as BEFORE_REMOTE_INFO, with JFrog's
// payload; the workers' headers are combined, the first in key order
// winning, and those a worker may not set are dropped with a WARN line;
// a STOP refuses with the worker's key.
func TestUnitRemoteHooksRunTheBeforeActions(t *testing.T) {
	st := newStore()
	filter := model.WorkerFilter{Present: true, RepoKeys: []string{"remote-repo"}}
	action := func(a string) func(*model.Worker) { return func(w *model.Worker) { w.Action = model.WorkerAction(a) } }
	save(t, st, "a-info", filter, action("BEFORE_REMOTE_INFO_REQUEST"))
	save(t, st, "b-info", filter, action("BEFORE_REMOTE_INFO"))
	save(t, st, "c-download", filter, action("BEFORE_REMOTE_DOWNLOAD"))
	runner := &fakeRunner{answers: map[string]func() (model.Outcome, error){
		"a-info": func() (model.Outcome, error) {
			return model.Outcome{
				Decision: model.Warn, Message: "careful", Ran: true,
				RequestHeaders: json.RawMessage(`{"X-One":{"value":["a"]},"Authorization":{"value":["x"]}}`),
			}, nil
		},
		"b-info": func() (model.Outcome, error) {
			return model.Outcome{
				Decision: model.Proceed, Ran: true,
				RequestHeaders: json.RawMessage(`{"x-one":"b","X-Two":["b1","b2"]}`),
			}, nil
		},
		"c-download": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Stop, Message: "no", Ran: true}, nil
		},
	}}
	var logs bytes.Buffer
	g := New(Deps{Store: st, Runner: runner, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	after := &recordingAfter{}
	r := g.Remote(after)
	if !r.Wants(artapi.ActionBeforeRemoteInfo, "", "") || !r.Wants(artapi.ActionBeforeRemoteDownload, "remote-repo", "a.tgz") ||
		r.Wants(artapi.ActionBeforeRemoteDownload, "other", "a.tgz") || r.Wants(artapi.ActionAfterRemoteDownload, "", "") {
		t.Fatal("wants")
	}

	d, err := r.BeforeRemoteInfo(t.Context(), remoteRequest())
	if err != nil || d.Outcome != artapi.GateWarn || d.Message != "careful" {
		t.Fatalf("info %+v %v", d, err)
	}
	if d.Headers.Get("X-One") != "a" || strings.Join(d.Headers.Values("X-Two"), ",") != "b1,b2" ||
		d.Headers.Get("Authorization") != "" {
		t.Fatalf("headers %v", d.Headers)
	}
	if !strings.Contains(logs.String(), "header=Authorization") {
		t.Fatalf("the dropped header was not logged: %s", logs.String())
	}
	var payload struct {
		Metadata    artapi.DownloadMetadata      `json:"metadata"`
		UserContext artapi.GateUserContext       `json:"userContext"`
		Headers     map[string]artapi.GateHeader `json:"headers"`
	}
	if err := json.Unmarshal(runner.payload, &payload); err != nil || payload.Metadata.RepoPath.Key != "remote-repo" ||
		payload.UserContext.ID != "reader" || payload.Headers["Accept"].Value[0] != "*/*" ||
		payload.Headers["Authorization"].Value != nil {
		t.Fatalf("payload %s", runner.payload)
	}
	if runner.opts[0].Target.Class != repo.Remote {
		t.Fatalf("target %+v", runner.opts[0].Target)
	}

	d, err = r.BeforeRemoteDownload(t.Context(), remoteRequest())
	if err != nil || d.Outcome != artapi.GateRefuse || d.Message != "no" || d.Worker != "c-download" {
		t.Fatalf("download %+v %v", d, err)
	}

	r.AfterRemoteDownload(t.Context(), remoteRequest(), http.Header{"Etag": {`"e"`}, "Set-Cookie": {"s=1"}})
	if len(after.reqs) != 1 {
		t.Fatalf("after %+v", after.reqs)
	}
	got := after.reqs[0]
	p, ok := got.Payload.(artapi.AfterRemoteDownloadPayload)
	if got.Action != artapi.ActionAfterRemoteDownload || got.Class != repo.Remote || !ok ||
		p.ResponseHeaders["Etag"].Value[0] != `"e"` || p.ResponseHeaders["Set-Cookie"].Value != nil {
		t.Fatalf("after %+v", got)
	}
	g.Remote(nil).AfterRemoteDownload(t.Context(), remoteRequest(), nil)
}

// TestUnitRequestHeaders: JFrog's {value: []} form, a bare string and an
// array are read; anything else, an invalid name or value, is refused.
func TestUnitRequestHeaders(t *testing.T) {
	h, err := RequestHeaders(json.RawMessage(`{"A":{"value":["1","2"]},"B":"3","C":["4"],"D":{"value":[]}}`))
	if err != nil || strings.Join(h.Values("A"), ",") != "1,2" || h.Get("B") != "3" || h.Get("C") != "4" || len(h) != 3 {
		t.Fatalf("%v %v", h, err)
	}
	for _, raw := range []string{`[1]`, `{"A":1}`, `{"A B":"x"}`, `{"A":"x\r\ny"}`} {
		if _, err := RequestHeaders(json.RawMessage(raw)); err == nil {
			t.Errorf("%s accepted", raw)
		}
	}
	var logs bytes.Buffer
	g := New(Deps{Store: newStore(), Log: slog.New(slog.NewTextHandler(&logs, nil))})
	var d artapi.GateDecision
	g.addRequestHeaders(t.Context(), &d, "w", "BEFORE_REMOTE_INFO", model.Outcome{RequestHeaders: json.RawMessage(`[]`)})
	if d.RequestHeaders != nil || !strings.Contains(logs.String(), "unusable headers") {
		t.Fatalf("%v %s", d.RequestHeaders, logs.String())
	}
}
