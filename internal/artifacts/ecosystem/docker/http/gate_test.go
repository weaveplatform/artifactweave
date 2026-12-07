package dockerhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

// TestAccPullRefusedByAWorker: a download gate's refusal of a manifest or
// a blob answers 403 DENIED with the worker's message, on GET and HEAD,
// before anything of it is served; a path the gate lets through is pulled;
// another error is the registry's own.
func TestAccPullRefusedByAWorker(t *testing.T) {
	var gated []string
	refuse := func(p string) bool { return strings.Contains(p, "/secret/") }
	var fault error
	w := newBlobWorld(t, func(o *Options) {
		o.GateDownload = func(_ http.ResponseWriter, r *http.Request, c repo.Config, p string) (*http.Request, error) {
			gated = append(gated, c.Key+"/"+p)
			if fault != nil {
				return r, fault
			}
			if refuse(p) {
				return r, &artapi.GateRefusal{Action: artapi.ActionBeforeDownload, Worker: "w", Message: "pull refused"}
			}
			return r, nil
		}
	})
	w.uploadBlobs("team/app", imageConfig, "layer")
	body := image("layer")
	for _, tag := range []string{"secret", "open"} {
		expect(t, w.do(http.MethodPut, "/v2/docker-local/team/app/manifests/"+tag, body, ociManifest),
			http.StatusCreated, "")
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := w.do(method, "/v2/docker-local/team/app/manifests/secret", "", nil)
		if rec.Code != http.StatusForbidden || rec.Header().Get(contentDigestHeader) != "" {
			t.Fatalf("%s refused manifest: %d %v %s", method, rec.Code, rec.Header(), rec.Body)
		}
		if method == http.MethodGet {
			var env struct {
				Errors []struct{ Code, Message string } `json:"errors"`
			}
			if json.Unmarshal(rec.Body.Bytes(), &env) != nil || len(env.Errors) != 1 ||
				env.Errors[0].Code != CodeDenied || env.Errors[0].Message != "pull refused" {
				t.Fatalf("refusal body %s", rec.Body)
			}
		}
		expect(t, w.do(method, "/v2/docker-local/team/app/manifests/open", "", nil), http.StatusOK, "")
	}
	if !strings.Contains(strings.Join(gated, ","), "docker-local/team/app/secret/"+layout.ManifestFile) {
		t.Fatalf("gated %v", gated)
	}
	refuse = func(p string) bool {
		return strings.Contains(p, layout.BlobFile(strings.TrimPrefix(digestOf("layer"), "sha256:")))
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := w.do(method, "/v2/docker-local/team/app/blobs/"+digestOf("layer"), "", nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s refused blob: %d %s", method, rec.Code, rec.Body)
		}
	}
	expect(t, w.do(http.MethodGet, "/v2/docker-local/team/app/blobs/"+digestOf(imageConfig), "", nil),
		http.StatusOK, "")
	fault = errors.New("boom")
	if rec := w.do(http.MethodGet, "/v2/docker-local/team/app/manifests/open", "", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("fault: %d %s", rec.Code, rec.Body)
	}
}

// pushGate refuses BEFORE_CREATE of the paths refuse names.
type pushGate struct {
	refuse func(p string) bool
	asked  []string
}

func (g *pushGate) Wants(action, _, _ string) bool { return action == artapi.ActionBeforeCreate }

func (g *pushGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.asked = append(g.asked, req.RepoKey+"/"+req.Path)
	if g.refuse(req.Path) {
		return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "push refused", Worker: "w"}, nil
	}
	return artapi.GateDecision{}, nil
}

// TestAccPushRefusedByAWorker: a BEFORE_CREATE refusal of a manifest or of
// a blob's upload answers 403 DENIED with the worker's message (HOOK-03),
// and stores neither; a push the gate lets through is stored.
func TestAccPushRefusedByAWorker(t *testing.T) {
	g := &pushGate{refuse: func(p string) bool {
		return strings.Contains(p, "/secret/") || strings.Contains(p, strings.TrimPrefix(digestOf("refused"), "sha256:"))
	}}
	w := newBlobWorld(t, func(o *Options) { o.Gate = g })
	w.uploadBlobs("team/app", imageConfig, "layer")
	denied := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		var env struct {
			Errors []struct{ Code, Message string } `json:"errors"`
		}
		if rec.Code != http.StatusForbidden || json.Unmarshal(rec.Body.Bytes(), &env) != nil || len(env.Errors) != 1 ||
			env.Errors[0].Code != CodeDenied || env.Errors[0].Message != "push refused" {
			t.Fatalf("refusal %d %s", rec.Code, rec.Body)
		}
	}
	body := image("layer")
	denied(w.do(http.MethodPut, "/v2/docker-local/team/app/manifests/secret", body, ociManifest))
	expect(t, w.do(http.MethodGet, "/v2/docker-local/team/app/manifests/secret", "", nil), http.StatusNotFound, CodeManifestUnknown)
	expect(t, w.do(http.MethodPut, "/v2/docker-local/team/app/manifests/open", body, ociManifest), http.StatusCreated, "")
	denied(w.do(http.MethodPost, "/v2/docker-local/team/app/blobs/uploads/?digest="+digestOf("refused"), "refused", nil))
	expect(t, w.do(http.MethodGet, "/v2/docker-local/team/app/blobs/"+digestOf("refused"), "", nil),
		http.StatusNotFound, CodeBlobUnknown)
	if !strings.Contains(strings.Join(g.asked, ","), "docker-local/team/app/open/"+layout.ManifestFile) {
		t.Fatalf("asked %v", g.asked)
	}
}

// TestUnitRemoteItemPath names the cached copy, then the stream, then the
// path a refused pull names.
func TestUnitRemoteItemPath(t *testing.T) {
	q := Request{Kind: KindManifest, Name: "img", Reference: "v1", Repo: repo.Config{Key: "r", Class: repo.Remote}}
	it := model.Item{Path: "img/v1", Name: "manifest.json"}
	if got := remoteItemPath(q, source.Result{Item: &it}); got != "img/v1/manifest.json" {
		t.Fatalf("item: %q", got)
	}
	stream := &source.Stream{}
	stream.Path = "img/v1/list.manifest.json"
	if got := remoteItemPath(q, source.Result{Stream: stream}); got != stream.Path {
		t.Fatalf("stream: %q", got)
	}
	if got := remoteItemPath(q, source.Result{Stream: &source.Stream{}}); got != q.storagePath() {
		t.Fatalf("storage path: %q", got)
	}
}
