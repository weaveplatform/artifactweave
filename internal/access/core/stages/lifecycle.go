package stages

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrRepeated refuses a lifecycle that names one stage twice.
var ErrRepeated = errors.New("a stage is listed twice")

// UnknownStageError refuses a lifecycle that names a stage its project does
// not see.
type UnknownStageError struct {
	// Name is the name as it was given.
	Name string
}

func (e *UnknownStageError) Error() string {
	return fmt.Sprintf("lifecycle stage %q: %s", e.Name, ErrNotFound)
}

// Unwrap makes the refusal an ErrNotFound.
func (e *UnknownStageError) Unwrap() error { return ErrNotFound }

// CategoryError refuses a lifecycle that promotes through a stage of another
// category than promote.
type CategoryError struct {
	// Name is the stage's stored name.
	Name string
	// Category is what the stage is for.
	Category accessapi.StageCategory
}

func (e *CategoryError) Error() string {
	return fmt.Sprintf("lifecycle stage %q is of category %s", e.Name, e.Category)
}

// Lifecycle is what a version of a project passes through: the promote
// stages in order, then the release stage.
type Lifecycle struct {
	// ProjectKey is the project, "" for the global lifecycle.
	ProjectKey string
	// Promote are the promote stages in order. It can be empty.
	Promote []model.Environment
	// Release is PROD.
	Release model.Environment
}

// Has reports whether name is a stage of l, without regard to case.
func (l Lifecycle) Has(name string) bool {
	return strings.EqualFold(l.Release.Name, name) ||
		slices.ContainsFunc(l.Promote, func(e model.Environment) bool { return strings.EqualFold(e.Name, name) })
}

// Lifecycle returns the lifecycle of projectKey, "" for the global one;
// kernel.ErrNotFound for an unknown project.
func (s Service) Lifecycle(ctx context.Context, projectKey string) (Lifecycle, error) {
	var out Lifecycle
	err := s.readTx(ctx, func(ctx context.Context) error {
		if err := s.requireProject(ctx, projectKey); err != nil {
			return err
		}
		names, err := s.promoteStages(ctx, projectKey)
		if err != nil {
			return err
		}
		all, err := s.environments(ctx, projectKey)
		if err != nil {
			return err
		}
		out = lifecycleOf(projectKey, names, all)
		return nil
	})
	return out, err
}

// SetLifecycle replaces the promote stages of projectKey's lifecycle, "" for
// the global one, with the stages names, in that order. A global lifecycle
// takes global stages alone. It stores nothing when it refuses: with an
// UnknownStageError, a CategoryError or ErrRepeated, for the first name at
// fault.
func (s Service) SetLifecycle(ctx context.Context, projectKey string, names []string) (Lifecycle, error) {
	var out Lifecycle
	err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.requireProject(ctx, projectKey); err != nil {
			return err
		}
		all, err := s.environments(ctx, projectKey)
		if err != nil {
			return err
		}
		stored := make([]string, 0, len(names))
		for _, name := range names {
			i := slices.IndexFunc(all, func(e model.Environment) bool { return strings.EqualFold(e.Name, name) })
			switch {
			case i < 0:
				return &UnknownStageError{Name: name}
			case all[i].Category != accessapi.StagePromote:
				return &CategoryError{Name: all[i].Name, Category: all[i].Category}
			case slices.Contains(stored, all[i].Name):
				return fmt.Errorf("lifecycle stage %q: %w", name, ErrRepeated)
			}
			stored = append(stored, all[i].Name)
		}
		if err := s.Store.Projects().PutLifecycle(ctx, projectKey, stored); err != nil {
			return fmt.Errorf("stages: store lifecycle: %w", err)
		}
		out = lifecycleOf(projectKey, stored, all)
		return nil
	})
	return out, err
}

func (s Service) requireProject(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	if _, err := s.Store.Projects().Get(ctx, key); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("project %q: %w", key, kernel.ErrNotFound)
		}
		return fmt.Errorf("stages: project %q: %w", key, err)
	}
	return nil
}

// promoteStages returns the names of a lifecycle's promote stages: those
// stored, or DEV for one never set.
func (s Service) promoteStages(ctx context.Context, projectKey string) ([]string, error) {
	names, stored, err := s.Store.Projects().Lifecycle(ctx, projectKey)
	if err != nil {
		return nil, fmt.Errorf("stages: lifecycle: %w", err)
	}
	if !stored {
		return []string{accessapi.EnvironmentDev}, nil
	}
	return names, nil
}

// lifecycleOf joins the stored names to the stages they name.
func lifecycleOf(projectKey string, promote []string, all []model.Environment) Lifecycle {
	out := Lifecycle{ProjectKey: projectKey}
	for _, name := range promote {
		for _, e := range all {
			if e.Name == name {
				out.Promote = append(out.Promote, e)
			}
		}
	}
	for _, e := range all {
		if e.Category == accessapi.StageRelease {
			out.Release = e
		}
	}
	return out
}

// lifecyclesOf returns, by stage name, the projects whose lifecycle each of
// envs is in: projectKey alone when a project asks, every project for "",
// in order. The global lifecycle has no key to show. DEV is in every
// lifecycle never set, and PROD in every one.
func (s Service) lifecyclesOf(
	ctx context.Context, projectKey string, envs []model.Environment,
) (map[string][]string, error) {
	out := map[string][]string{}
	if projectKey != "" {
		promote, err := s.promoteStages(ctx, projectKey)
		if err != nil {
			return nil, err
		}
		for _, name := range append(slices.Clone(promote), accessapi.EnvironmentProd) {
			out[name] = []string{projectKey}
		}
		return out, nil
	}
	for _, e := range envs {
		keys, err := s.projectsPromotingThrough(ctx, e.Name)
		if err != nil {
			return nil, err
		}
		out[e.Name] = keys
	}
	return out, nil
}

func (s Service) projectsPromotingThrough(ctx context.Context, name string) ([]string, error) {
	st := s.Store.Projects()
	keys, err := st.LifecyclesNaming(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("stages: lifecycles: %w", err)
	}
	if model.IsBuiltinEnvironment(name) {
		var set []string
		if name == accessapi.EnvironmentDev {
			if set, err = st.StoredLifecycles(ctx); err != nil {
				return nil, fmt.Errorf("stages: stored lifecycles: %w", err)
			}
		}
		projects, err := st.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("stages: projects: %w", err)
		}
		for _, p := range projects {
			if _, stored := slices.BinarySearch(set, p.Key); !stored {
				keys = append(keys, p.Key)
			}
		}
		slices.Sort(keys)
	}
	return slices.DeleteFunc(keys, func(key string) bool { return key == "" }), nil
}
