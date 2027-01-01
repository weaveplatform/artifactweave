package project

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// UnassignMissingProjects clears the project and the environments of every
// repository whose project does not exist, as DeleteProject leaves them, so
// that a project made later under the key does not own them. Their content,
// the rest of their configuration and their shares stay. It logs one line for
// each and changes nothing on a second run.
//
// Each repository has a transaction of its own, which takes the project guard
// and reads the repository and the project again: an SQL store fails the whole
// transaction for one refused update (tx.Runner), and a repository that cannot
// be updated is logged and left rather than keeping the others, or the server
// that calls this as it starts, waiting.
func (s Service) UnassignMissingProjects(ctx context.Context, log *slog.Logger) error {
	if s.Repositories == nil {
		return nil
	}
	all, err := s.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return fmt.Errorf("project: list repositories of missing projects: %w", err)
	}
	known := map[string]bool{"": true}
	for _, c := range all {
		if known[c.ProjectKey] {
			continue
		}
		_, err := s.Project(ctx, c.ProjectKey)
		if err == nil {
			known[c.ProjectKey] = true
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		switch done, err := s.unassignMissing(ctx, c.Key, c.ProjectKey); {
		case ctx.Err() != nil:
			return fmt.Errorf("project: unassign repositories of missing projects: %w", ctx.Err())
		case err != nil:
			log.WarnContext(ctx, "repository still names a project that does not exist",
				"repository", c.Key, "project", c.ProjectKey, "error", err)
		case done:
			log.InfoContext(ctx, "repository unassigned from a project that does not exist",
				"repository", c.Key, "project", c.ProjectKey)
		}
	}
	return nil
}

// unassignMissing unassigns repository key when it still names project and the
// project still does not exist, and reports whether it did.
func (s Service) unassignMissing(ctx context.Context, key, project string) (bool, error) {
	var done bool
	err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.Guard(ctx); err != nil {
			return err
		}
		if _, err := s.Project(ctx, project); !errors.Is(err, ErrNotFound) {
			return err
		}
		c, err := s.Repositories.Get(ctx, key)
		if errors.Is(err, kernel.ErrNotFound) || err == nil && c.ProjectKey != project {
			return nil
		}
		if err != nil {
			return fmt.Errorf("project: read repository %q: %w", key, err)
		}
		c.ProjectKey, c.Environments = "", nil
		if err := s.Repositories.Update(ctx, c); err != nil {
			return fmt.Errorf("project: unassign repository %q: %w", key, err)
		}
		done = true
		return nil
	})
	return done && err == nil, err
}
