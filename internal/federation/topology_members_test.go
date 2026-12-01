package federation_test

import (
	"context"
	"errors"
	"maps"
	"slices"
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

// configs is artifacts/api's Repositories over a map, counting updates.
type configs struct {
	artifactsapi.Repositories
	all     map[string]repo.Config
	updates int
	listErr error
	updErr  error
}

func (c *configs) List(context.Context, artifactsapi.RepoFilter) ([]repo.Config, error) {
	if c.listErr != nil {
		return nil, c.listErr
	}
	out := make([]repo.Config, 0, len(c.all))
	for _, k := range slices.Sorted(maps.Keys(c.all)) {
		out = append(out, c.all[k])
	}
	return out, nil
}

func (c *configs) Get(_ context.Context, key string) (repo.Config, error) {
	r, ok := c.all[key]
	if !ok {
		return repo.Config{}, kernel.ErrNotFound
	}
	return r, nil
}

func (c *configs) Update(_ context.Context, r repo.Config) error {
	if c.updErr != nil {
		return c.updErr
	}
	c.updates++
	c.all[r.Key] = r
	return nil
}

func memberURLs(c repo.Config) []string {
	out := make([]string, 0, len(c.Members))
	for _, m := range c.Members {
		out = append(out, m.URL)
	}
	return out
}

// TestUnitTopologyUpdateFollowsLinkedRepositories updates a topology whose
// sites a federated repository follows: added and removed sites change its
// stored members and the membership table at once, an update that changes
// no site writes nothing, a repository of another class or without the
// link is left alone, and a site the repository cannot take as a member
// refuses the update with the repository named.
func TestUnitTopologyUpdateFollowsLinkedRepositories(t *testing.T) {
	store := inmem.New()
	ctx := t.Context()
	if err := instance.EnsureInstance(ctx, store); err != nil {
		t.Fatal(err)
	}
	local, err := store.Instance().ID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const (
		bID = "jfrt@00000000-0000-4000-8000-00000000000b"
		cID = "jfrt@00000000-0000-4000-8000-00000000000c"
		dID = "jfrt@00000000-0000-4000-8000-00000000000d"
	)
	for id, use := range map[string]model.UseCase{bID: model.UseFederatedRepo, cID: model.UseFederatedRepo, dID: model.UseAccessFederation} {
		if err := store.Peers().Put(ctx, model.Peer{
			InstanceID: id, BaseURL: "https://" + id[len(id)-1:] + ".example", ProtocolVersion: instance.ProtocolVersion,
			UseCases: []model.UseCase{use}, Status: model.PeerOnline, LastSeen: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	admin := kernel.WithPrincipal(ctx, kernel.Principal{Name: "admin", Admin: true})
	repos := &configs{all: map[string]repo.Config{
		"fed":   {Key: "fed", Class: repo.Federated, GridTopologyID: "grid"},
		"loc":   {Key: "loc", Class: repo.Local, GridTopologyID: "grid"},
		"plain": {Key: "plain", Class: repo.Federated},
	}}
	access := pushAccess()
	access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
		return &accessapitest.Decider{Admin: true}, nil
	}}
	m, err := federation.New(federation.Deps{Store: store, Access: access, BaseURL: "https://local.example/", Repositories: repos})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.JPDs().CreateTopology(admin, topology.TopologyInput{Name: "grid", Sites: []string{local, bID}}); err != nil {
		t.Fatal(err)
	}
	update := func(sites ...string) error {
		_, err := m.JPDs().UpdateTopology(admin, "grid", topology.TopologyPatch{Sites: &sites}, false)
		return err
	}
	peersOf := func() []string {
		ms, err := store.Federation().Members(ctx, "fed")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, mem := range ms {
			out = append(out, mem.PeerInstanceID)
		}
		return out
	}

	if err := update(local, bID, cID); err != nil {
		t.Fatal(err)
	}
	if got, want := memberURLs(repos.all["fed"]), []string{
		"https://b.example/artifactory/fed", "https://c.example/artifactory/fed", repo.SelfMemberURL("fed"),
	}; !slices.Equal(got, want) || !slices.Equal(peersOf(), []string{bID, cID}) {
		t.Fatalf("after adding C: %v %v", got, peersOf())
	}
	if repos.updates != 1 || repos.all["loc"].Members != nil || repos.all["plain"].Members != nil {
		t.Fatalf("updates %d, others %+v", repos.updates, repos.all)
	}

	// A rename changes no site, so nothing is written.
	name := "Grid"
	if _, err := m.JPDs().UpdateTopology(admin, "grid", topology.TopologyPatch{Name: &name}, false); err != nil || repos.updates != 1 {
		t.Fatalf("rename: %v, %d updates", err, repos.updates)
	}

	if err := update(local, cID); err != nil {
		t.Fatal(err)
	}
	if got := memberURLs(repos.all["fed"]); !slices.Equal(got, []string{"https://c.example/artifactory/fed", repo.SelfMemberURL("fed")}) ||
		!slices.Equal(peersOf(), []string{cID}) {
		t.Fatalf("after removing B: %v %v", got, peersOf())
	}

	// D is a JPD paired only for Access Federation.
	err = update(local, cID, dID)
	var refusal *topology.Error
	if !errors.As(err, &refusal) || !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(refusal.Message, "Repository 'fed'") ||
		!strings.Contains(refusal.Message, "is not a paired peer") {
		t.Fatalf("unpairable site: %v", err)
	}

	repos.updErr = errors.New("repositories are down")
	if err := update(local, bID); !errors.Is(err, repos.updErr) {
		t.Fatalf("update failure: %v", err)
	}
	repos.updErr, repos.listErr = nil, errors.New("listing is down")
	if err := update(local, bID); !errors.Is(err, repos.listErr) {
		t.Fatalf("list failure: %v", err)
	}

	// Without the repositories contract nothing follows the topology.
	bare, err := federation.New(federation.Deps{Store: store, Access: access, BaseURL: "https://local.example/"})
	if err != nil {
		t.Fatal(err)
	}
	sites := []string{local, bID}
	if _, err := bare.JPDs().UpdateTopology(admin, "grid", topology.TopologyPatch{Sites: &sites}, false); err != nil {
		t.Fatal(err)
	}
}
