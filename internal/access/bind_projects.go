package access

import (
	"context"
	"errors"
	"fmt"
	"slices"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	projectcore "github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ accessapi.Projects = projects{}

// projects reads project definitions and coordinates repository bindings
// (decision 0013). Reads preserve store errors; binding writes add operation
// context and share the caller's guarded transaction. errors.Is still finds
// the store's sentinels through each caller's wrapping.
type projects struct{ st port.Store }

func (b projects) Guard(ctx context.Context) error {
	return b.st.Projects().Guard(ctx) //nolint:wrapcheck // preserve the shared guard failure
}

func (b projects) BindRepository(ctx context.Context, key, project string, environments []string, fresh bool) error {
	return projectcore.BindRepository(ctx, b.st, key, project, environments, fresh) //nolint:wrapcheck // binding steps preserve their own error context
}

func (b projects) RemoveRepository(ctx context.Context, key string, removed accessapi.RemovedRepository) error {
	return projectcore.RemoveRepository(ctx, b.st, key, removed) //nolint:wrapcheck // binding steps preserve their own error context
}

func (b projects) Environments(ctx context.Context, project string) ([]string, error) {
	envs, err := b.st.Projects().Environments(ctx, project)
	if err != nil {
		return nil, err //nolint:wrapcheck // the store's errors are the contract's
	}
	names := make([]string, 0, len(envs))
	for _, e := range envs {
		names = append(names, e.Name)
	}
	return names, nil
}

func (b projects) Member(ctx context.Context, project, user string) error {
	_, err := b.st.Projects().Member(ctx, project, model.PrincipalUser, user)
	return err //nolint:wrapcheck // the store's errors are the contract's
}

func (b projects) Exists(ctx context.Context, project string) error {
	_, err := b.st.Projects().Get(ctx, project)
	return err //nolint:wrapcheck // the store's errors are the contract's
}

func (b projects) Shared(ctx context.Context, key, project string) (bool, error) {
	a, err := b.st.Projects().Assignment(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err //nolint:wrapcheck // the store's errors are the contract's
	}
	return a.SharedWithAll || slices.Contains(a.SharedWith, project), nil
}

func (b projects) ProjectShare(ctx context.Context, key, project string) (accessapi.ProjectShare, error) {
	return projectcore.RepositoryShare(ctx, b.st, key, project) //nolint:wrapcheck // the store's errors are the contract's
}

func (b projects) ProjectShares(ctx context.Context, project string) ([]accessapi.ProjectShare, error) {
	assignments, err := b.st.Projects().Assignments(ctx, project)
	if err != nil {
		return nil, err //nolint:wrapcheck // the store's errors are the contract's
	}
	var out []accessapi.ProjectShare
	for _, a := range assignments {
		if share, ok := projectcore.ShareOf(a, project); ok {
			out = append(out, share)
		}
	}
	return out, nil
}

func (b projects) DisplayName(ctx context.Context, project string) (string, error) {
	p, err := b.st.Projects().Get(ctx, project)
	if err != nil {
		return "", err //nolint:wrapcheck // descriptive reads preserve the store's failure classification
	}
	return p.DisplayName, nil
}

func (b projects) Incarnation(ctx context.Context, project string) (string, error) {
	authority, err := b.st.Projects().Authority(ctx, project)
	if err != nil {
		return "", err //nolint:wrapcheck // retain the store's identity and failure classification
	}
	if authority.Incarnation == "" {
		return "", fmt.Errorf("project has no lifetime identity: %w", kernel.ErrStore)
	}
	return string(authority.Incarnation), nil
}
