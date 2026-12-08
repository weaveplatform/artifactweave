package gate

import (
	"encoding/json"
	"net/http"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// altGate is a gate over workers of the four ALT_ actions on remote-repo,
// keyed so that key order runs them as listed, answered by answers.
func altGate(t *testing.T, answers map[string]func() (model.Outcome, error), workers ...[2]string) (*Remote, *fakeRunner) {
	t.Helper()
	st := newStore()
	filter := model.WorkerFilter{Present: true, RepoKeys: []string{"remote-repo"}}
	for _, w := range workers {
		save(t, st, w[0], filter, func(m *model.Worker) { m.Action = model.WorkerAction(w[1]) })
	}
	runner := &fakeRunner{answers: answers}
	g := New(Deps{Store: st, Runner: runner})
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	return g.Remote(nil), runner
}

// TestUnitRemoteAltRemotePath (HOOK-11): ALT_REMOTE_PATH sends 7.x's
// {repoPath, repoType, userContext} and returns the first modifiedRepoPath
// in key order, {key, path} or "repo/path", with its worker's key; one that
// names no repository path is skipped, and a STOP refuses with no path.
func TestUnitRemoteAltRemotePath(t *testing.T) {
	r, runner := altGate(t, map[string]func() (model.Outcome, error){
		"a-bad": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Proceed, Ran: true, ModifiedRepoPath: json.RawMessage(`{"key":"remote-repo"}`)}, nil
		},
		"b-move": func() (model.Outcome, error) {
			return model.Outcome{
				Decision: model.Proceed, Ran: true,
				ModifiedRepoPath: json.RawMessage(`{"key":"remote-repo","path":"new/a.tgz","id":"remote-repo:new/a.tgz"}`),
			}, nil
		},
		"c-later": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Proceed, Ran: true, ModifiedRepoPath: json.RawMessage(`"remote-repo/later.tgz"`)}, nil
		},
	}, [2]string{"a-bad", "ALT_REMOTE_PATH"}, [2]string{"b-move", "ALT_REMOTE_PATH"}, [2]string{"c-later", "ALT_REMOTE_PATH"})
	d, err := r.AltRemotePath(t.Context(), remoteRequest())
	if err != nil || d.Outcome != artapi.GateProceed || d.ModifiedRepoPath != "remote-repo/new/a.tgz" || d.Worker != "b-move" {
		t.Fatalf("decision %+v %v", d, err)
	}
	var payload map[string]json.RawMessage
	if err = json.Unmarshal(runner.payload, &payload); err != nil || len(payload) != 3 {
		t.Fatalf("payload %s", runner.payload)
	}
	var p artapi.RemotePathPayload
	if err = json.Unmarshal(runner.payload, &p); err != nil || p.RepoPath.ID != "remote-repo:a.tgz" ||
		p.RepoType != artapi.GateRepoTypeRemote || p.UserContext.ID != "reader" {
		t.Fatalf("payload %s", runner.payload)
	}

	stop, _ := altGate(t, map[string]func() (model.Outcome, error){
		"a-stop": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Stop, Message: "no", Ran: true}, nil
		},
	}, [2]string{"a-stop", "ALT_REMOTE_PATH"})
	d, err = stop.AltRemotePath(t.Context(), remoteRequest())
	if err != nil || d.Outcome != artapi.GateRefuse || d.Worker != "a-stop" || d.ModifiedRepoPath != "" {
		t.Fatalf("stop %+v %v", d, err)
	}
}

// TestUnitRemoteAltResponsesAndContent (HOOK-11): ALT_ALL_RESPONSES and
// the deprecated ALT_RESPONSE, which 7.x still accepts, send {metadata,
// userContext, headers} with the response's headers and no Set-Cookie;
// ALT_REMOTE_CONTENT sends {repoPath, repoType, userContext}. A
// modifiedRepoPath any of them returns is not passed on.
func TestUnitRemoteAltResponsesAndContent(t *testing.T) {
	moved := func() (model.Outcome, error) {
		return model.Outcome{Decision: model.Warn, Message: "w", Ran: true, ModifiedRepoPath: json.RawMessage(`"remote-repo/x"`)}, nil
	}
	r, runner := altGate(t, map[string]func() (model.Outcome, error){"all": moved, "one": moved, "content": moved},
		[2]string{"all", "ALT_ALL_RESPONSES"}, [2]string{"one", "ALT_RESPONSE"}, [2]string{"content", "ALT_REMOTE_CONTENT"})
	response := http.Header{"Etag": {`"e"`}, "Set-Cookie": {"s=1"}}
	for name, call := range map[string]func() (artapi.RemoteDecision, error){
		"ALT_ALL_RESPONSES": func() (artapi.RemoteDecision, error) {
			return r.AltAllResponses(t.Context(), remoteRequest(), response)
		},
		"ALT_RESPONSE": func() (artapi.RemoteDecision, error) { return r.AltResponse(t.Context(), remoteRequest(), response) },
	} {
		d, err := call()
		if err != nil || d.Outcome != artapi.GateWarn || d.ModifiedRepoPath != "" {
			t.Fatalf("%s %+v %v", name, d, err)
		}
		var p artapi.RemoteBeforePayload
		if err = json.Unmarshal(runner.payload, &p); err != nil || p.Headers["Etag"].Value[0] != `"e"` ||
			p.Headers["Set-Cookie"].Value != nil || p.Headers["Accept"].Value != nil ||
			p.Metadata.RepoPath.Key != "remote-repo" || p.UserContext.ID != "reader" {
			t.Fatalf("%s payload %s", name, runner.payload)
		}
	}
	d, err := r.AltRemoteContent(t.Context(), remoteRequest())
	if err != nil || d.Outcome != artapi.GateWarn || d.ModifiedRepoPath != "" {
		t.Fatalf("content %+v %v", d, err)
	}
	var p artapi.RemotePathPayload
	if err = json.Unmarshal(runner.payload, &p); err != nil || p.RepoPath.Path != "a.tgz" || p.RepoType != artapi.GateRepoTypeRemote {
		t.Fatalf("content payload %s", runner.payload)
	}
	if !r.Wants(artapi.ActionAltResponse, "remote-repo", "a.tgz") || r.Wants(artapi.ActionAltRemotePath, "", "") {
		t.Fatal("wants")
	}
}
