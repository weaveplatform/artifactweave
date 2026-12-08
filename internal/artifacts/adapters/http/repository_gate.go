package artifactshttp

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// repositoryGate is the registered workers gate (HOOK-06), nil without
// one or without a kit.
func (s ArtifactoryAPI) repositoryGate() artifactsapi.Gate {
	if s.Kit == nil || s.Gate == nil {
		return nil
	}
	return s.Gate
}

// gatedRepositoryMutation is repositoryMutation with the BEFORE_REPO_*
// workers asked outside its transaction (repos.GateWrites): fn's
// repos.GateChanges defers them to between two passes. A refusal is 403
// with the worker's message in the Artifactory envelope.
func gatedRepositoryMutation[T any](ctx context.Context, s ArtifactoryAPI, fn func(context.Context) (T, error)) (T, error) {
	out, err := repos.GateWrites(ctx, s.repositoryGate(), func(ctx context.Context) (T, error) {
		return repositoryMutation(ctx, s, fn)
	})
	return out, itemkit.GateRefusalError(err) //nolint:wrapcheck // the answer, or repositoryMutation's error as it is
}

// creates are the BEFORE_REPO_CREATE changes of cs.
func creates(cs ...repo.Config) []repos.Change {
	out := make([]repos.Change, 0, len(cs))
	for _, c := range cs {
		out = append(out, repos.Change{Action: artifactsapi.ActionBeforeRepoCreate, Config: c})
	}
	return out
}

// updates are the BEFORE_REPO_UPDATE changes of updated, each the update
// of stored's entry at the same index.
func updates(stored, updated []repo.Config) []repos.Change {
	out := make([]repos.Change, 0, len(updated))
	for i := range updated {
		out = append(out, repos.Change{
			Action: artifactsapi.ActionBeforeRepoUpdate, Config: updated[i], Stored: &stored[i],
		})
	}
	return out
}

// gateDeletes asks BEFORE_REPO_DELETE about each of keys that exists,
// reading their configurations only when a worker could want one.
func (s ArtifactoryAPI) gateDeletes(ctx context.Context, st Store, keys []string) error {
	gate := s.repositoryGate()
	if !repos.Wanted(gate, artifactsapi.ActionBeforeRepoDelete, keys...) {
		return nil
	}
	changes := make([]repos.Change, 0, len(keys))
	for _, key := range keys {
		c, err := st.Repos().Get(ctx, key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return s.InternalError(ctx, "get repository", err)
		}
		changes = append(changes, repos.Change{Action: artifactsapi.ActionBeforeRepoDelete, Config: c})
	}
	if err := repos.GateChanges(ctx, gate, changes); err != nil {
		return fmt.Errorf("repositories: %w", err)
	}
	return nil
}

// gateBatchDelete runs gateDeletes for a batch delete's keys under
// repos.GateWrites, in its own authority transaction, before the first
// delete; refused is the worker's message when one refuses.
func (s ArtifactoryAPI) gateBatchDelete(ctx context.Context, keys []string) (refused string, err error) {
	_, err = repos.GateWrites(ctx, s.repositoryGate(), func(ctx context.Context) (struct{}, error) {
		return repositoryMutation(ctx, s, func(ctx context.Context) (struct{}, error) {
			st, err := s.content()
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, s.gateDeletes(ctx, st, keys)
		})
	})
	if r, ok := gateRefusal(err); ok {
		return r.Message, nil
	}
	if err != nil {
		return "", fmt.Errorf("repositories: %w", err)
	}
	return "", nil
}

// gateRefusal returns the worker's refusal in err, if any.
func gateRefusal(err error) (*artifactsapi.GateRefusal, bool) {
	var refused *artifactsapi.GateRefusal
	return refused, errors.As(err, &refused)
}
