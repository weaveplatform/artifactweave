package pkgroute

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// TestUnitServeResultGatesAFileStream: a remote file's stream is gated
// before any of it is sent; a refusal is the protocol's error and closes
// the stream; a passed gate serves it; a document without a path is not
// gated.
func TestUnitServeResultGatesAFileStream(t *testing.T) {
	var gated []string
	refuse := true
	k := &Kit{p: Protocol{ErrorProfile: apierror.ProfileNPM}}
	k.o.GateDownload = func(_ http.ResponseWriter, r *http.Request, _ repo.Config, p string) (*http.Request, error) {
		gated = append(gated, p)
		if refuse {
			return r, apierror.New(http.StatusForbidden, "worker says no")
		}
		return r, nil
	}
	stream := func(p string) (source.Result, *closeCount) {
		body := &closeCount{Reader: strings.NewReader("body")}
		s := &source.Stream{Body: body, Status: http.StatusOK, Representation: source.Representation{Size: 4}}
		s.Path = p
		return source.Result{Stream: s}, body
	}
	result, body := stream("pkg/a.tgz")
	w := httptest.NewRecorder()
	k.ServeResult(w, httptest.NewRequest(http.MethodGet, "/", nil), result)
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "body") || body.n != 1 {
		t.Fatalf("refused: %d %s closed %d", w.Code, w.Body, body.n)
	}
	refuse = false
	result, _ = stream("pkg/a.tgz")
	w = httptest.NewRecorder()
	k.ServeResult(w, httptest.NewRequest(http.MethodGet, "/", nil), result)
	if w.Code != http.StatusOK || w.Body.String() != "body" {
		t.Fatalf("passed: %d %s", w.Code, w.Body)
	}
	result, _ = stream("")
	w = httptest.NewRecorder()
	k.ServeResult(w, httptest.NewRequest(http.MethodGet, "/", nil), result)
	if w.Code != http.StatusOK || len(gated) != 2 {
		t.Fatalf("document: %d, gated %v", w.Code, gated)
	}
}

type closeCount struct {
	io.Reader
	n int
}

func (c *closeCount) Close() error { c.n++; return nil }
