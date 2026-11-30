package federation_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// linking answers List with fixed repositories, or err.
type linking struct {
	artifactsapi.Repositories
	repos []repo.Config
	err   error
}

func (l linking) List(context.Context, artifactsapi.RepoFilter) ([]repo.Config, error) {
	return l.repos, l.err
}

// TestUnitTopologyDeleteReadsLinksThroughArtifacts binds the delete guard
// to the repositories artifacts/api lists: a repository whose
// gridTopologyId names the topology keeps it, one naming another does not,
// a failed listing fails the delete, and without the contract nothing
// links a topology.
func TestUnitTopologyDeleteReadsLinksThroughArtifacts(t *testing.T) {
	store := inmem.New()
	if err := instance.EnsureInstance(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	local, err := store.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const peerID = "jfrt@00000000-0000-4000-8000-000000000002"
	if err := store.Peers().Put(t.Context(), model.Peer{
		InstanceID: peerID, BaseURL: "https://b.example", ProtocolVersion: instance.ProtocolVersion,
		UseCases: []model.UseCase{model.UseFederatedRepo}, Status: model.PeerOnline, LastSeen: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	admin := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	module := func(repos artifactsapi.Repositories) *federation.Module {
		access := pushAccess()
		access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return &accessapitest.Decider{Admin: true}, nil
		}}
		m, err := federation.New(federation.Deps{
			Store: store, Access: access, BaseURL: "https://local.example/", Repositories: repos,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.JPDs().CreateTopology(admin, topology.TopologyInput{Name: "grid", Sites: []string{local, peerID}})
		if err != nil && !errors.Is(err, kernel.ErrConflict) {
			t.Fatal(err)
		}
		return m
	}
	linked := linking{repos: []repo.Config{
		{Key: "fed-a", GridTopologyID: "grid"}, {Key: "other", GridTopologyID: "elsewhere"}, {Key: "plain"},
	}}
	if err := module(linked).JPDs().DeleteTopology(admin, "grid"); !errors.Is(err, kernel.ErrConflict) ||
		!strings.Contains(err.Error(), "fed-a") || strings.Contains(err.Error(), "other") {
		t.Fatalf("linked delete: %v", err)
	}
	down := linking{err: errors.New("repositories are down")}
	if err := module(down).JPDs().DeleteTopology(admin, "grid"); !errors.Is(err, down.err) {
		t.Fatalf("listing failure: %v", err)
	}
	if got, err := module(nil).Topology().GridTopologies(t.Context()); err != nil || len(got) != 1 {
		t.Fatalf("topologies through the contract: %v, %v", got, err)
	}
	if err := module(linking{repos: linked.repos[1:]}).JPDs().DeleteTopology(admin, "grid"); err != nil {
		t.Fatalf("unlinked delete: %v", err)
	}
	if err := module(nil).JPDs().DeleteTopology(admin, "grid"); err != nil {
		t.Fatalf("delete without the repositories contract: %v", err)
	}
}
