package vcshttp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// refusingGate wants every download and refuses it.
type refusingGate struct{ paths []string }

func (*refusingGate) Wants(action, _, _ string) bool { return action == artapi.ActionBeforeDownload }

func (g *refusingGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.paths = append(g.paths, req.RepoKey+"/"+req.Path)
	return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "vcs refused", Worker: "w"}, nil
}

type closed struct {
	io.Reader
	n int
}

func (c *closed) Close() error { c.n++; return nil }

// TestUnitVCSDownloadIsGated: a VCS archive is gated before it is sent; a
// refusal answers 403 with the worker's message and closes the archive;
// a file without a path is sent as it is.
func TestUnitVCSDownloadIsGated(t *testing.T) {
	gate := &refusingGate{}
	s := VCSAPI{Kit: itemkit.New(itemkit.Deps{Gate: gate})}
	body := &closed{Reader: strings.NewReader("archive")}
	f := vcsServed{
		body: body, size: 7, name: "a.tar.gz", repo: repo.Config{Key: "vcs-remote", Class: repo.Remote},
		path: "o/n/refs/tags/v1/n-abc.tar.gz",
	}
	rec := httptest.NewRecorder()
	resp := vcsResponse{file: f, r: httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil), gate: s.gate}
	if err := resp.visit(rec); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "vcs refused") || body.n != 1 ||
		len(gate.paths) != 1 || gate.paths[0] != "vcs-remote/o/n/refs/tags/v1/n-abc.tar.gz" {
		t.Fatalf("%d %s, closed %d, gated %v", rec.Code, rec.Body, body.n, gate.paths)
	}
	f.path = ""
	if r, ok := s.gate(httptest.NewRecorder(), resp.r, f); !ok || r != resp.r {
		t.Fatal("a file without a path was gated")
	}
}
