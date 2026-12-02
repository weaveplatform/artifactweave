package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// EdgeRefusal is an edge's 400 for saving c, a create when stored is nil
// and otherwise an update of stored (decision 0023, "Edge role"): a remote
// repository that is not a Smart Remote (artifactsapi.SmartRemote), as
// 7.161.26's CreateRepoConfigHelper.java:301-306 and
// UpdateRepoConfigHelper.java:194-199 refuse every save of one, and a
// federated repository that is new or converted from another class. A
// federated repository that predates the role keeps its updates, since it
// stays defined and is blocked at use. That the repositories API answers as
// those UI helpers do, and the federated create's check, are [I].
func EdgeRefusal(c repo.Config, stored *repo.Config) error {
	switch {
	case c.Class == repo.Remote && !artifactsapi.SmartRemote(c):
		return badRequestf("%s", artifactsapi.MsgEdgeRemote)
	case c.Class == repo.Federated && (stored == nil || stored.Class != repo.Federated):
		return badRequestf("%s", artifactsapi.MsgEdgeFederation)
	}
	return nil
}

// OnEdge returns r with the edge's refusals (EdgeRefusal) added to its
// PrepareCreate and Merge, for the descriptor and every other caller that
// validates through the Repositories contract.
func OnEdge(r artifactsapi.Repositories) artifactsapi.Repositories {
	return edgeRepositories{Repositories: r}
}

type edgeRepositories struct {
	artifactsapi.Repositories
}

func (r edgeRepositories) PrepareCreate(c repo.Config, existing []repo.Config) (repo.Config, error) {
	c, err := r.Repositories.PrepareCreate(c, existing)
	if err != nil {
		return c, err //nolint:wrapcheck // the binding's own answer
	}
	return c, EdgeRefusal(c, nil)
}

func (r edgeRepositories) Merge(stored repo.Config, patch map[string]json.RawMessage) (repo.Config, error) {
	c, err := r.Repositories.Merge(stored, patch)
	if err != nil {
		return c, err //nolint:wrapcheck // the binding's own answer
	}
	return c, EdgeRefusal(c, &stored)
}

// EnsureEdgeUploads creates artifactory-edge-uploads (artifactsapi.EdgeUploads)
// when no repository has its key, as an edge does at start and after a
// descriptor import (7.161.26 RepositoryServiceImpl.java:3947-3990). A
// repository of another class or package type under the key is kept, with
// a warning, and nothing is created. Another node creating it first is not
// an error. log nil is slog.Default().
func EnsureEdgeUploads(ctx context.Context, st port.RepoStore, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	c, err := st.Get(ctx, artifactsapi.EdgeUploadsRepository)
	switch {
	case err == nil && artifactsapi.IsEdgeUploads(c):
		return nil
	case err == nil:
		log.WarnContext(ctx, "edge uploads repository not created: its key is taken by another kind of repository",
			"repository", c.Key, "class", c.Class, "package_type", c.PackageType)
		return nil
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("edge uploads repository: %w", err)
	}
	err = st.Create(ctx, artifactsapi.EdgeUploads())
	switch {
	case errors.Is(err, kernel.ErrConflict):
		return nil
	case err != nil:
		return fmt.Errorf("edge uploads repository: create: %w", err)
	}
	log.InfoContext(ctx, "edge uploads repository created", "repository", artifactsapi.EdgeUploadsRepository)
	return nil
}

// ReportEdge logs, at an edge's start, each remote repository that is not a
// Smart Remote: it stays defined, and a request through it is refused while
// its upstream responds (decision 0023: configuration that predates the role
// is blocked at use, never at start).
func ReportEdge(ctx context.Context, st port.RepoStore, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	remotes, err := st.List(ctx, port.RepoFilter{Class: repo.Remote})
	if err != nil {
		return fmt.Errorf("edge: list remote repositories: %w", err)
	}
	for _, c := range remotes {
		if !artifactsapi.SmartRemote(c) {
			log.WarnContext(ctx, "edge: remote repository is not a Smart Remote; requests through it are refused",
				"repository", c.Key)
		}
	}
	return nil
}
