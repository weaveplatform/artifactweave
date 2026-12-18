package artifactshttp

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// discoveryProjects is the fake projects with failures the fake has no
// field for: a share list, one share and a project's name.
type discoveryProjects struct {
	*accessapitest.Projects
	sharesErr, shareErr, nameErr error
}

func (p discoveryProjects) ProjectShares(ctx context.Context, project string) ([]accessapi.ProjectShare, error) {
	if p.sharesErr != nil {
		return nil, p.sharesErr
	}
	return p.Projects.ProjectShares(ctx, project) //nolint:wrapcheck // a test double
}

func (p discoveryProjects) ProjectShare(ctx context.Context, key, project string) (accessapi.ProjectShare, error) {
	if p.shareErr != nil {
		return accessapi.ProjectShare{}, p.shareErr
	}
	s, err := p.Projects.ProjectShare(ctx, key, project)
	s.SharedAt = time.UnixMilli(1234)
	return s, err //nolint:wrapcheck // a test double
}

func (p discoveryProjects) DisplayName(ctx context.Context, project string) (string, error) {
	if p.nameErr != nil {
		return "", p.nameErr
	}
	return p.Projects.DisplayName(ctx, project) //nolint:wrapcheck // a test double
}

// discoveryStore fails reading the repository named get, and listing.
type discoveryStore struct {
	*inmem.Store
	get     string
	listErr error
}

func (s discoveryStore) Repos() port.RepoStore {
	return discoveryRepos{RepoStore: s.Store.Repos(), get: s.get, listErr: s.listErr}
}

type discoveryRepos struct {
	port.RepoStore
	get     string
	listErr error
}

var errDiscovery = errors.New("discovery store failure")

func (r discoveryRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if key == r.get {
		return repo.Config{}, errDiscovery
	}
	return r.RepoStore.Get(ctx, key) //nolint:wrapcheck // a test double
}

func (r discoveryRepos) List(ctx context.Context, f port.RepoFilter) ([]repo.Config, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.RepoStore.List(ctx, f) //nolint:wrapcheck // a test double
}

func discoveryStatus(t *testing.T, name string, err error, want int) {
	t.Helper()
	var ae *apierror.Error
	switch {
	case want == http.StatusUnauthorized && errors.Is(err, kernel.ErrUnauthenticated),
		want == http.StatusForbidden && errors.Is(err, kernel.ErrForbidden):
	case errors.As(err, &ae) && ae.Status == want:
	case want == http.StatusInternalServerError && err != nil && !errors.As(err, &ae):
	default:
		t.Errorf("%s: %v, want %d", name, err, want)
	}
}

// TestUnitProjectDiscoveryEdges holds the edges of the two discovery
// routes (#487) the server tests do not reach: callers, limits, a server
// without a store or projects, a share of a missing or unconnectable
// repository, and every store failure, which is the server's fault.
func TestUnitProjectDiscoveryEdges(t *testing.T) {
	ctx := context.Background()
	db := inmem.New()
	on := true
	for _, c := range []repo.Config{
		{Key: "alpha-npm", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "alpha"},
		{Key: "alpha-maven", Class: repo.Local, PackageType: repo.Maven, ProjectKey: "alpha"},
		{Key: "alpha-direct", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "alpha"},
		{Key: "beta-npm", Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "beta", ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-npm", Environments: []string{"DEV"}},
		{Key: "gamma-npm", Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "gamma", ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-npm"},
		{Key: "plain", Class: repo.Remote, PackageType: repo.NPM, URL: "https://registry.npmjs.org"},
	} {
		if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	fake := &accessapitest.Projects{
		Projects: map[string]accessapitest.Project{"alpha": {}, "beta": {}, "gamma": {}},
		Shares: map[string][]string{
			"alpha-npm": {"beta", "gamma"}, "alpha-maven": {"beta"}, "alpha-direct": {"beta"}, "absent": {"beta"},
		},
		Modes: map[string]string{
			"alpha-npm": "READ_ONLY_PROXIED", "alpha-maven": "READ_WRITE_PROXIED", "absent": "READ_ONLY_PROXIED",
		},
	}
	admin := accessapi.WithDecider(kernel.WithPrincipal(ctx, kernel.Principal{Name: "admin", Admin: true}), &accessapitest.Decider{Admin: true})
	member := accessapi.WithDecider(kernel.WithPrincipal(ctx, kernel.Principal{Name: "bob"}), &accessapitest.Decider{})
	api := func(st serverStore, p accessapi.Projects) ArtifactoryAPI {
		return newArtifactoryAPI(Config{Store: st, Access: accessapi.API{Projects: p}})
	}
	svc := api(db, discoveryProjects{Projects: fake})
	one, zero, npm := 1, 0, "npm"

	connectable := func(s ArtifactoryAPI, ctx context.Context, p artgen.GetConnectableRepositoriesParams) ([]artgen.ConnectableRepo, error) {
		res, err := s.GetConnectableRepositories(ctx, artgen.GetConnectableRepositoriesRequestObject{ProjectKey: "beta", Params: p})
		if err != nil {
			return nil, err
		}
		return res.(artgen.GetConnectableRepositories200JSONResponse).Repos, nil
	}
	got, err := connectable(svc, admin, artgen.GetConnectableRepositoriesParams{})
	if err != nil || len(got) != 2 {
		t.Fatalf("connectable: %v %v", got, err)
	}
	if got, err = connectable(svc, admin, artgen.GetConnectableRepositoriesParams{TargetPackageType: &npm, Limit: &one}); err != nil ||
		len(got) != 1 || got[0].RepoKey != "alpha-npm" {
		t.Fatalf("filtered: %v %v", got, err)
	}
	_, err = connectable(svc, ctx, artgen.GetConnectableRepositoriesParams{})
	discoveryStatus(t, "anonymous", err, http.StatusUnauthorized)
	_, err = connectable(svc, member, artgen.GetConnectableRepositoriesParams{})
	discoveryStatus(t, "member", err, http.StatusForbidden)
	_, err = connectable(svc, admin, artgen.GetConnectableRepositoriesParams{Limit: &zero})
	discoveryStatus(t, "limit 0", err, http.StatusBadRequest)
	_, err = connectable(api(nil, fake), admin, artgen.GetConnectableRepositoriesParams{})
	discoveryStatus(t, "no store", err, http.StatusNotImplemented)
	_, err = connectable(api(db, nil), admin, artgen.GetConnectableRepositoriesParams{})
	discoveryStatus(t, "no projects", err, http.StatusBadRequest)
	_, err = connectable(api(db, &accessapitest.Projects{Err: errDiscovery}), admin, artgen.GetConnectableRepositoriesParams{})
	discoveryStatus(t, "project read", err, http.StatusInternalServerError)
	_, err = connectable(api(db, discoveryProjects{Projects: fake, sharesErr: errDiscovery}), admin, artgen.GetConnectableRepositoriesParams{})
	discoveryStatus(t, "shares read", err, http.StatusInternalServerError)
	_, err = connectable(api(discoveryStore{Store: db, get: "alpha-maven"}, fake), admin, artgen.GetConnectableRepositoriesParams{})
	discoveryStatus(t, "repository read", err, http.StatusInternalServerError)

	// An administrator whose decider the request lacks is evaluated.
	withAuthz := newArtifactoryAPI(Config{Store: db, Access: accessapi.API{
		Projects: fake,
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return nil, errDiscovery
		}},
	}})
	_, err = connectable(withAuthz, kernel.WithPrincipal(ctx, kernel.Principal{Name: "bob"}), artgen.GetConnectableRepositoriesParams{})
	discoveryStatus(t, "evaluation", err, http.StatusInternalServerError)

	consumers := func(s ArtifactoryAPI, ctx context.Context, key string, p artgen.GetProjectScopedConsumersParams) ([]artgen.ProjectScopedConsumer, error) {
		res, err := s.GetProjectScopedConsumers(ctx, artgen.GetProjectScopedConsumersRequestObject{RepoKey: artgen.RepoKey(key), Params: p})
		if err != nil {
			return nil, err
		}
		return res.(artgen.GetProjectScopedConsumers200JSONResponse).Consumers, nil
	}
	rows, err := consumers(svc, admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{})
	if err != nil || len(rows) != 2 || rows[0].Created != 1234 {
		t.Fatalf("consumers: %+v %v", rows, err)
	}
	beta := "beta"
	if rows, err = consumers(svc, admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{ProjectKey: &beta}); err != nil ||
		len(rows) != 1 || rows[0].Stages[0] != "DEV" {
		t.Fatalf("beta's consumers: %+v %v", rows, err)
	}
	if rows, err = consumers(svc, admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{Limit: &one}); err != nil || len(rows) != 1 {
		t.Fatalf("limited consumers: %+v %v", rows, err)
	}
	if rows, err = consumers(api(db, nil), admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{}); err != nil || len(rows) != 0 {
		t.Fatalf("consumers without projects: %+v %v", rows, err)
	}
	unshared := &accessapitest.Projects{Projects: fake.Projects, Shares: map[string][]string{"alpha-npm": {"beta"}}}
	if rows, err = consumers(api(db, discoveryProjects{Projects: unshared}), admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{}); err != nil || len(rows) != 0 {
		t.Fatalf("consumers of a direct share: %+v %v", rows, err)
	}
	for name, c := range map[string]struct {
		svc  ArtifactoryAPI
		ctx  context.Context
		key  string
		p    artgen.GetProjectScopedConsumersParams
		want int
	}{
		"anonymous":      {svc, ctx, "alpha-npm", artgen.GetProjectScopedConsumersParams{}, http.StatusUnauthorized},
		"member":         {svc, member, "alpha-npm", artgen.GetProjectScopedConsumersParams{}, http.StatusForbidden},
		"member of beta": {svc, member, "alpha-npm", artgen.GetProjectScopedConsumersParams{ProjectKey: &beta}, http.StatusForbidden},
		"limit 0":        {svc, admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{Limit: &zero}, http.StatusBadRequest},
		"no store":       {api(nil, fake), admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{}, http.StatusNotImplemented},
		"missing":        {svc, admin, "absent", artgen.GetProjectScopedConsumersParams{}, http.StatusBadRequest},
		"repository read": {
			api(discoveryStore{Store: db, get: "alpha-npm"}, fake), admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{}, http.StatusInternalServerError,
		},
		"missing project": {api(db, nil), admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{ProjectKey: &beta}, http.StatusBadRequest},
		"list": {
			api(discoveryStore{Store: db, listErr: errDiscovery}, fake), admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{}, http.StatusInternalServerError,
		},
		"share read": {
			api(db, discoveryProjects{Projects: fake, shareErr: errDiscovery}), admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{}, http.StatusInternalServerError,
		},
		"name read": {
			api(db, discoveryProjects{Projects: fake, nameErr: errDiscovery}), admin, "alpha-npm", artgen.GetProjectScopedConsumersParams{}, http.StatusInternalServerError,
		},
	} {
		_, err := consumers(c.svc, c.ctx, c.key, c.p)
		discoveryStatus(t, name, err, c.want)
	}
}
