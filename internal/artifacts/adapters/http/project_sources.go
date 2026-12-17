package artifactshttp

import (
	"context"
	"errors"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// GetConnectableRepositories lists the repositories a project-scoped remote
// of the path project can read: those another project shares with it in a
// proxied mode, by name or with every project, that are local or remote
// (getconnectablerepositories.md). A repository already connected stays
// listed, since another remote may connect to it too
// (share-repositories-across-multiple-projects.md). targetPackageType
// matches as the repository list's packageType filter does, keySearch is a
// case-insensitive substring of the key, and limit keeps the first in key
// order; none of the three is specified further, nor is the answer for a
// missing project, here a 400 [I].
func (s ArtifactoryAPI) GetConnectableRepositories(
	ctx context.Context,
	req artgen.GetConnectableRepositoriesRequestObject,
) (artgen.GetConnectableRepositoriesResponseObject, error) {
	if err := s.projectAdministrator(ctx, req.ProjectKey); err != nil {
		return nil, err
	}
	limit, err := discoveryLimit(req.Params.Limit)
	if err != nil {
		return nil, err
	}
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	projects := s.cfg.Access.Projects
	if err := requireProject(ctx, projects, req.ProjectKey); err != nil {
		return nil, s.discoveryError(ctx, err)
	}
	var types []repo.PackageType
	if t := req.Params.TargetPackageType; t != nil && *t != "" {
		types = repo.PackageTypesNamed(*t)
	}
	search := strings.ToLower(httpkit.Deref(req.Params.KeySearch))
	// requireProject has refused a server without projects.
	out := artgen.GetConnectableRepositories200JSONResponse{Repos: []artgen.ConnectableRepo{}}
	shares, err := projects.ProjectShares(ctx, req.ProjectKey)
	if err != nil {
		return nil, s.InternalError(ctx, "read project shares", err)
	}
	for _, share := range shares {
		if limit > 0 && len(out.Repos) >= limit {
			break
		}
		if !repos.Proxied(share.Mode) || !strings.Contains(strings.ToLower(share.RepoKey), search) {
			continue
		}
		producer, err := st.Repos().Get(ctx, share.RepoKey)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return nil, s.InternalError(ctx, "read shared repository", err)
		}
		if types != nil && !slices.Contains(types, producer.PackageType) ||
			!repos.Connectable(producer, req.ProjectKey, "", share) {
			continue
		}
		out.Repos = append(out.Repos, artgen.ConnectableRepo{RepoKey: producer.Key})
	}
	return out, nil
}

// GetProjectScopedConsumers lists the project-scoped remotes of other
// projects whose upstreamRepoKey is the path repository, with when it was
// shared with each one's project (getprojectscopedconsumers.md). A remote
// whose project no longer has a proxied share of the repository is not
// connected, and is left out [I]. stages are the remote's environments,
// the stages its connection was made for (owner decision 7, #487) [I].
// Without projectKey only a platform administrator may call it; with one,
// an administrator of that project too, who sees only its rows.
func (s ArtifactoryAPI) GetProjectScopedConsumers(
	ctx context.Context,
	req artgen.GetProjectScopedConsumersRequestObject,
) (artgen.GetProjectScopedConsumersResponseObject, error) {
	project := httpkit.Deref(req.Params.ProjectKey)
	if project == "" {
		if err := httpkit.AdminOnly(ctx); err != nil {
			return nil, err //nolint:wrapcheck // the platform's refusal is the answer
		}
	} else if err := s.projectAdministrator(ctx, project); err != nil {
		return nil, err
	}
	limit, err := discoveryLimit(req.Params.Limit)
	if err != nil {
		return nil, err
	}
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	projects := s.cfg.Access.Projects
	producer, err := st.Repos().Get(ctx, string(req.RepoKey))
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil, httpkit.BadRequestf("Repository '%s' does not exist", req.RepoKey)
	case err != nil:
		return nil, s.InternalError(ctx, "read repository", err)
	}
	if project != "" {
		if err := requireProject(ctx, projects, project); err != nil {
			return nil, s.discoveryError(ctx, err)
		}
	}
	out := artgen.GetProjectScopedConsumers200JSONResponse{Consumers: []artgen.ProjectScopedConsumer{}}
	if projects == nil {
		return out, nil
	}
	remotes, err := st.Repos().List(ctx, port.RepoFilter{Class: repo.Remote, ProjectKey: project})
	if err != nil {
		return nil, s.InternalError(ctx, "list repositories", err)
	}
	for _, c := range remotes {
		if limit > 0 && len(out.Consumers) >= limit {
			break
		}
		if !c.ProjectScoped() || !strings.EqualFold(c.UpstreamRepoKey, producer.Key) || c.ProjectKey == "" {
			continue
		}
		share, err := projects.ProjectShare(ctx, producer.Key, c.ProjectKey)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return nil, s.InternalError(ctx, "read project share", err)
		}
		if !repos.Connectable(producer, c.ProjectKey, c.PackageType, share) {
			continue
		}
		name, err := projects.DisplayName(ctx, c.ProjectKey)
		if err != nil {
			return nil, s.InternalError(ctx, "read project", err)
		}
		out.Consumers = append(out.Consumers, artgen.ProjectScopedConsumer{
			RepoKey: c.Key, ProjectKey: c.ProjectKey, ProjectName: name,
			Created: share.SharedAt.UnixMilli(), Stages: orEmpty(slices.Clone(c.Environments)),
		})
	}
	return out, nil
}

// projectAdministrator admits a platform administrator, or an
// administrator of project; anonymous is told to authenticate.
func (s ArtifactoryAPI) projectAdministrator(ctx context.Context, project string) error {
	p, err := httpkit.Principal(ctx)
	if err != nil {
		return err //nolint:wrapcheck // the refusal is the answer
	}
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok && s.cfg.Access.Authorizer != nil {
		if d, err = s.cfg.Access.Authorizer.For(ctx, p); err != nil {
			return s.InternalError(ctx, "project administration rights", err)
		}
	}
	if d != nil && d.ManagesProject(project, accessapi.ProjectManage) {
		return nil
	}
	return httpkit.Denied(p) //nolint:wrapcheck // the refusal is the answer
}

// discoveryLimit is the limit query parameter, 0 for none.
func discoveryLimit(limit *int) (int, error) {
	if limit == nil {
		return 0, nil
	}
	if *limit < 1 {
		return 0, httpkit.BadRequestf("limit must be greater than 0") //nolint:wrapcheck // the refusal is the answer
	}
	return *limit, nil
}

// errNoProject marks a missing project, which discovery answers 400 [I].
var errNoProject = errors.New("project does not exist")

func requireProject(ctx context.Context, projects accessapi.Projects, project string) error {
	if projects == nil {
		return errNoProject
	}
	err := projects.Exists(ctx, project)
	if errors.Is(err, kernel.ErrNotFound) {
		return errNoProject
	}
	return err //nolint:wrapcheck // discoveryError classifies it
}

func (s ArtifactoryAPI) discoveryError(ctx context.Context, err error) error {
	if errors.Is(err, errNoProject) {
		return httpkit.BadRequestf("Project does not exist") //nolint:wrapcheck // the refusal is the answer
	}
	return s.InternalError(ctx, "read project", err)
}
