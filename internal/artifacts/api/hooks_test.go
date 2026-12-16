package api_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitGateWarningCarrier: warnings added anywhere in a request reach
// one header, joined by "; "; without a carrier nothing is kept, and a
// second WithGateWarnings shares the first carrier.
func TestUnitGateWarningCarrier(t *testing.T) {
	bare := context.Background()
	artapi.AddGateWarning(bare, "lost")
	if artapi.GateWarnings(bare) != nil {
		t.Fatal("a context without a carrier kept a warning")
	}
	ctx := artapi.WithGateWarnings(bare)
	artapi.AddGateWarning(ctx, "first")
	artapi.AddGateWarning(ctx, "")
	inner := artapi.WithGateWarnings(ctx)
	artapi.AddGateWarning(inner, "second")
	if got := artapi.GateWarnings(ctx); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("warnings %v", got)
	}
	h := http.Header{}
	artapi.SetGateWarningHeader(bare, h)
	if len(h) != 0 {
		t.Fatalf("header without warnings: %v", h)
	}
	artapi.SetGateWarningHeader(ctx, h)
	if h.Get(artapi.GateWarningHeader) != "first; second" {
		t.Fatalf("header %v", h)
	}
}

// TestUnitGateRefusalIsConflict: a refusal is ErrConflict with the
// worker's message, as 7.x answers every STOP with 409.
func TestUnitGateRefusalIsConflict(t *testing.T) {
	var err error = &artapi.GateRefusal{Action: artapi.ActionBeforeDownload, Worker: "w", Message: "no"}
	if !errors.Is(err, kernel.ErrConflict) || errors.Is(err, kernel.ErrForbidden) || errors.Is(err, kernel.ErrNotFound) || err.Error() != "no" {
		t.Fatalf("%v", err)
	}
}

// TestUnitGatePayloadParts: the payload's repository path, user context,
// headers and repository type.
func TestUnitGatePayloadParts(t *testing.T) {
	if p := artapi.NewGateRepoPath("r", "", false); !p.IsRoot || !p.IsFolder || p.ID != "r:" {
		t.Fatalf("root %+v", p)
	}
	if p := artapi.NewGateRepoPath("r", "a/b", false); p.IsRoot || p.IsFolder || p.ID != "r:a/b" {
		t.Fatalf("file %+v", p)
	}
	if u := artapi.NewGateUserContext(kernel.Principal{Anonymous: true}); u.ID != "anonymous" || u.IsToken {
		t.Fatalf("anonymous %+v", u)
	}
	if u := artapi.NewGateUserContext(kernel.Principal{Name: "u", TokenID: "t"}); u.ID != "u" || !u.IsToken ||
		u.Realm != "internal" {
		t.Fatalf("token %+v", u)
	}
	h := artapi.GateHeaders(http.Header{
		"Authorization": {"Basic x"}, "Cookie": {"c"}, "Proxy-Authorization": {"p"}, "Accept": {"*/*"},
		"X-Jfrog-Art-Api": {"k"}, "X-Api-Key": {"k"}, "X-Nuget-Apikey": {"k"},
	})
	if len(h) != 1 || !slices.Equal(h["Accept"].Value, []string{"*/*"}) {
		t.Fatalf("headers %v", h)
	}
	for c, want := range map[repo.Class]int{
		repo.Local: artapi.GateRepoTypeLocal, repo.Remote: artapi.GateRepoTypeRemote,
		repo.Federated: artapi.GateRepoTypeFederated, repo.Virtual: 0,
	} {
		if got := artapi.GateRepoType(c); got != want {
			t.Errorf("%s: %d", c, got)
		}
	}
	if (artapi.DownloadPayload{Class: repo.Remote}).GateClass() != repo.Remote {
		t.Fatal("class")
	}
}
