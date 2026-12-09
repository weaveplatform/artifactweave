package definitions

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Reach tells which repositories a project worker reaches (#2331): the
// project's own and those shared with it. It reads ownership and sharing
// as access's project roles do (authz.Decider's project and sharedProject):
// the owner from the artifacts module, which stays canonical for it, and
// the shares from the access module's binding, counted only for a local or
// remote repository owned by another project.
type Reach struct {
	Repositories artifactsapi.ProjectRepositoryLookup
	Projects     accessapi.Projects
}

// errNoReach is a Reach without its readers: a store that cannot be read.
var errNoReach = fmt.Errorf("project reach readers are unavailable: %w", kernel.ErrStore)

// Includes reports whether repository key is project's or shared with it.
// An error matching kernel.ErrNotFound means no repository has the key,
// which leaves the answer to the caller: a save accepts such a key, and a
// run judges a removed repository by the owner its event recorded.
func (r Reach) Includes(ctx context.Context, project, key string) (bool, error) {
	if r.Repositories == nil || r.Projects == nil {
		return false, errNoReach
	}
	got, err := r.Repositories.ProjectRepository(ctx, key)
	if err != nil {
		return false, fmt.Errorf("repository %q: %w", key, err)
	}
	if got.ProjectKey == project {
		return true, nil
	}
	if got.Class != repo.Local && got.Class != repo.Remote {
		return false, nil
	}
	shared, err := r.Projects.Shared(ctx, key, project)
	if err != nil {
		return false, fmt.Errorf("repository %q shares: %w", key, err)
	}
	return shared, nil
}

// Reacher is Reach's contract, for the save check and the engine.
type Reacher interface {
	Includes(ctx context.Context, project, key string) (bool, error)
}

// reachable refuses a project worker whose repoKeys names a repository
// outside its project (#2331, the user's decision of 2026-12-09 [I]). A key
// no repository has is accepted, as for a platform worker: the run-time
// check still keeps the worker from a repository created later in another
// project.
func (s *Service) reachable(ctx context.Context, project string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if s.d.Reach == nil {
		return fmt.Errorf("project %q repositories: %w", project, errNoReach)
	}
	for _, key := range keys {
		in, err := s.d.Reach.Includes(ctx, project, key)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("project %q repositories: %w", project, err)
		}
		if !in {
			return invalid("filterCriteria.artifactFilterCriteria.repoKeys names repository %q, "+
				"which is neither in project %q nor shared with it", key, project)
		}
	}
	return nil
}
