package source

import (
	"context"
	"errors"
	"net/http"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func projectRead(network bool) ProjectRead {
	on := true
	return ProjectRead{
		Consumer: repo.Config{Key: "beta-npm", Class: repo.Remote, ProjectKey: "beta", ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-npm"},
		Producer: accessapi.Repo{Key: "alpha-npm", Class: "remote"},
		Mode:     "READ_WRITE_PROXIED", Revision: "r1", Network: network,
		Chain:   []string{"beta-npm"},
		Subject: kernel.Principal{Name: "bob"},
	}
}

// TestUnitProjectDeciderAllowsOnTheProducerWhatTheConsumerAllows holds owner
// decision 1: the in-process read may do on the shared repository only what
// the caller may do on the project-scoped remote at the same path, within
// the share's ceiling, and nothing else.
func TestUnitProjectDeciderAllowsOnTheProducerWhatTheConsumerAllows(t *testing.T) {
	outer := &accessapitest.Decider{
		Admin:      true,
		GroupNames: []string{"devs"},
		AllowsFunc: func(_ accessapi.ResourceType, r accessapi.Repo, path string, _ accessapi.Actions) bool {
			return r.Key == "beta-npm" && path != "private/x"
		},
		AllowsFolderFunc: func(_ accessapi.ResourceType, r accessapi.Repo, _ string, _ accessapi.Actions) bool {
			return r.Key == "beta-npm"
		},
		AllowsAllFunc: func(_ accessapi.ResourceType, r accessapi.Repo, _ string, _ accessapi.Actions) bool {
			return r.Key == "beta-npm"
		},
	}
	art := accessapi.ResourceArtifact
	producer, cache := accessapi.Repo{Key: "alpha-npm", Class: "remote"}, accessapi.Repo{Key: "alpha-npm-cache", Class: "remote"}
	d := ProjectDecider(outer, projectRead(false))
	for name, got := range map[string]bool{
		"read on the producer":          d.Allows(art, producer, "a/b", accessapi.ActionRead),
		"read on the producer's cache":  d.Allows(art, cache, "a/b", accessapi.ActionRead),
		"folder on the producer":        d.AllowsFolder(art, producer, "a", accessapi.ActionRead),
		"all of the producer":           d.AllowsAll(art, producer, "", accessapi.ActionRead),
		"producer visible":              d.IsRepoVisible(producer),
		"producer visible in a listing": d.VisibleRepos().Has(producer),
	} {
		if !got {
			t.Errorf("%s: refused", name)
		}
	}
	for name, got := range map[string]bool{
		"a path the caller may not read":    d.Allows(art, producer, "private/x", accessapi.ActionRead),
		"write without network":             d.Allows(art, producer, "a/b", accessapi.ActionWrite),
		"another repository":                d.Allows(art, accessapi.Repo{Key: "other"}, "a/b", accessapi.ActionRead),
		"the consumer itself":               d.Allows(art, accessapi.Repo{Key: "beta-npm"}, "a/b", accessapi.ActionRead),
		"another resource type":             d.Allows(accessapi.ResourceBuild, producer, "a/b", accessapi.ActionRead),
		"no action":                         d.Allows(art, producer, "a/b", 0),
		"administration":                    d.IsAdmin(),
		"system":                            d.System("info", kernel.ScopeRead),
		"repository management":             d.ManagesRepository("alpha", "local", accessapi.RepositoryCreate),
		"project management":                d.ManagesProject("alpha", accessapi.ProjectManage),
		"project administration":            d.HasProjectAdministration(),
		"webhooks":                          d.ManagesWebhook("alpha", "artifact", "", kernel.ScopeRead),
		"webhook access":                    d.HasWebhookAccess("", kernel.ScopeRead),
		"another repository visible":        d.IsRepoVisible(accessapi.Repo{Key: "other"}),
		"another repository in the listing": d.VisibleRepos().Has(accessapi.Repo{Key: "other"}),
	} {
		if got {
			t.Errorf("%s: allowed", name)
		}
	}
	if groups := d.Groups(); len(groups) != 1 || groups[0] != "devs" {
		t.Errorf("groups %v", groups)
	}
	if !ProjectDecider(outer, projectRead(true)).Allows(art, producer, "a/b", accessapi.ActionWrite) {
		t.Error("a read that may reach the network cannot fill the producer")
	}
	gone := producer
	gone.Withheld = true
	if d.Allows(art, gone, "a/b", accessapi.ActionRead) || d.AllowsFolder(art, gone, "a", accessapi.ActionRead) || d.AllowsAll(art, gone, "", accessapi.ActionRead) {
		t.Error("a shared repository whose own share is gone is read")
	}
	none := ProjectDecider(nil, projectRead(true))
	if none.Allows(art, producer, "a/b", accessapi.ActionRead) || none.Groups() != nil {
		t.Error("a nil caller decider allows something")
	}
}

func TestUnitProjectReadContextChainAndPartition(t *testing.T) {
	ctx := context.Background()
	if _, ok := ProjectReadFrom(ctx); ok {
		t.Fatal("an empty context carries a read")
	}
	if FlightPartition(ctx) != "" {
		t.Fatal("an ordinary read has a flight partition")
	}
	chain, ok := NextChain(ctx, "beta-npm")
	if !ok || len(chain) != 1 {
		t.Fatalf("first hop: %v %v", chain, ok)
	}
	in := WithIncomingRead(ctx, projectRead(false))
	if _, ok := NextChain(in, "BETA-NPM"); ok {
		t.Fatal("a read that returns to a remote it came through is admitted")
	}
	if chain, ok := NextChain(in, "alpha-npm"); !ok || len(chain) != 2 || chain[1] != "alpha-npm" {
		t.Fatalf("second hop: %v %v", chain, ok)
	}
	long := projectRead(false)
	long.Chain = make([]string, MaxProjectChain)
	for i := range long.Chain {
		long.Chain[i] = string(rune('a' + i))
	}
	if _, ok := NextChain(WithIncomingRead(ctx, long), "z"); ok {
		t.Fatal("a chain past its bound is admitted")
	}
	cache, network := WithProjectRead(ctx, projectRead(false)), WithProjectRead(ctx, projectRead(true))
	if FlightPartition(cache) == "" || FlightPartition(cache) == FlightPartition(network) {
		t.Fatal("flights with and without network share a partition")
	}

	// The producer's own read loses its network unless the share and the
	// caller allow it.
	q := Request{Repo: repo.Config{Key: "alpha-npm", Class: repo.Remote}}
	p := Permit{UpstreamNetworkAllowed: true}
	projectNetwork(in, q, &p)
	if p.UpstreamNetworkAllowed {
		t.Fatal("a read without network capability may fetch")
	}
	p.UpstreamNetworkAllowed = true
	projectNetwork(WithIncomingRead(ctx, projectRead(true)), q, &p)
	projectNetwork(in, Request{Repo: repo.Config{Key: "other", Class: repo.Remote}}, &p)
	if !p.UpstreamNetworkAllowed {
		t.Fatal("network was taken from a read that may fetch")
	}
}

// TestUnitServiceAdmitsAProjectScopedReadThroughItsHook holds the source
// service's part: a project-scoped remote's read is refused without the
// Project hook, takes the hook's refusal, and otherwise carries the read
// to its backend.
func TestUnitServiceAdmitsAProjectScopedReadThroughItsHook(t *testing.T) {
	read := projectRead(false)
	q := Request{
		Repo:     read.Consumer,
		Resource: Resource{Kind: ResourceKindArtifact, Path: "a/b.tgz", Method: http.MethodGet},
		Access:   &accessapitest.Decider{Admin: true},
	}
	identity := model.SourceIdentity{Kind: model.ExternalHTTP, Repository: "r", ID: "i", Generation: "g"}
	resolve := func(context.Context, repo.Config) (model.SourceIdentity, error) { return identity, nil }
	s := &Service{Resolve: resolve}
	if _, err := s.Read(context.Background(), q); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("without a hook: %v", err)
	}
	s.Project = func(context.Context, Request) (ProjectRead, error) { return ProjectRead{}, ErrDenied }
	if _, err := s.Read(context.Background(), q); !errors.Is(err, ErrDenied) {
		t.Fatalf("a refused share: %v", err)
	}
	var seen ProjectRead
	s.Project = func(context.Context, Request) (ProjectRead, error) { return read, nil }
	s.HTTP = backendFunc(func(ctx context.Context, _ Request, p Permit) (Result, error) {
		seen, _ = ProjectReadFrom(ctx)
		if got, ok := p.Project(); !ok || got.Revision != "r1" {
			t.Errorf("permit read %v %v", got, ok)
		}
		return Result{}, kernel.ErrNotFound
	})
	if _, err := s.Read(context.Background(), q); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("admitted read: %v", err)
	}
	if seen.Revision != "r1" {
		t.Fatalf("the backend's context carries %+v", seen)
	}
	if _, ok := (Permit{}).Project(); ok {
		t.Fatal("a plain permit carries a project read")
	}
}

type backendFunc func(context.Context, Request, Permit) (Result, error)

func (f backendFunc) Read(ctx context.Context, q Request, p Permit) (Result, error) {
	return f(ctx, q, p)
}
