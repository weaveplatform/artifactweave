package stages

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/access/core/roles"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

var (
	// ErrNotFound reports a stage that does not exist, or that the caller's
	// scope does not hold. It is a kernel.ErrNotFound.
	ErrNotFound = fmt.Errorf("no such stage: %w", kernel.ErrNotFound)
	// ErrBuiltin refuses a change to DEV or PROD.
	ErrBuiltin = errors.New("built-in stage")
)

// Store is the access module's stores with their unit of work, and the
// settings that hold the seed marker.
type Store interface {
	port.Store
	Settings() settings.SettingsStore
}

// Service reads and writes lifecycle stages, which are the environments of
// roles.Service and project.Service. Its caller decides who may ask, and a
// project key names a project the caller has found: an unknown one has no
// stages of its own.
type Service struct {
	// Store holds the environments. Each change runs in one Tx of it.
	Store Store
	// Repositories lists and updates the repositories assigned to a stage,
	// in Store's transactions (roles.Service.Repositories).
	Repositories artifactsapi.Repositories
	// GlobalLimit is roles.Service.GlobalLimit.
	GlobalLimit int
}

// Stage is a stage with the repositories assigned to it and the lifecycles it
// is in.
type Stage struct {
	model.Environment
	// Repositories are the keys of the repositories whose environments hold
	// the stage, in order: one project's when the read named it, every
	// repository's otherwise.
	Repositories []string
	// Lifecycles are the keys of the projects whose lifecycle holds the stage,
	// in order: the one project when the read named it, every one otherwise.
	Lifecycles []string
}

// Filter narrows a list; the zero Filter keeps every stage.
type Filter struct {
	// GlobalOnly drops the project's own stages.
	GlobalOnly bool
	// ProjectOnly drops the global stages.
	ProjectOnly bool
	// Category keeps the stages of one category, "" of every one.
	Category accessapi.StageCategory
}

func (f Filter) keeps(e model.Environment) bool {
	return (!f.GlobalOnly || e.ProjectKey == "") &&
		(!f.ProjectOnly || e.ProjectKey != "") &&
		(f.Category == "" || e.Category == f.Category)
}

func (s Service) roles() roles.Service {
	return roles.Service{Store: s.Store, Repositories: s.Repositories, GlobalLimit: s.GlobalLimit}
}

func (s Service) projects() project.Service {
	return project.Service{Store: s.Store, Repositories: s.Repositories}
}

// Builtin returns the stages every installation has and none stores.
func Builtin() []model.Environment {
	return []model.Environment{
		{Name: accessapi.EnvironmentDev, Category: accessapi.StagePromote},
		{Name: accessapi.EnvironmentProd, Category: accessapi.StageRelease},
	}
}

// environments returns the stages projectKey sees: DEV and PROD, the other
// global ones by name, then the project's own by name. Unknown times read as
// the time the installation was seeded.
func (s Service) environments(ctx context.Context, projectKey string) ([]model.Environment, error) {
	seeded, err := authn.SeededAt(ctx, s.Store)
	if err != nil {
		return nil, fmt.Errorf("stages: %w", err)
	}
	out := Builtin()
	keys := []string{""}
	if projectKey != "" {
		keys = append(keys, projectKey)
	}
	for _, key := range keys {
		stored, err := s.Store.Projects().Environments(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("stages: environments: %w", err)
		}
		out = append(out, stored...)
	}
	for i := range out {
		out[i].Created = cmp.Or(out[i].Created, seeded)
		out[i].Modified = cmp.Or(out[i].Modified, seeded)
	}
	return out, nil
}

// Find returns the stage name that projectKey sees, a global one or its own,
// without its repositories; ErrNotFound otherwise. Names compare without
// regard to case.
func (s Service) Find(ctx context.Context, projectKey, name string) (model.Environment, error) {
	all, err := s.environments(ctx, projectKey)
	if err != nil {
		return model.Environment{}, err
	}
	for _, e := range all {
		if strings.EqualFold(e.Name, name) {
			return e, nil
		}
	}
	return model.Environment{}, fmt.Errorf("stage %q: %w", name, ErrNotFound)
}

// owned is Find for a change: the stage must be stored under projectKey
// itself, so that an administrator of a project cannot reach a global stage
// through it. DEV and PROD are refused whatever the scope.
func (s Service) owned(ctx context.Context, projectKey, name string) (model.Environment, error) {
	if model.IsBuiltinEnvironment(name) {
		return model.Environment{}, fmt.Errorf("stage %q: %w", name, ErrBuiltin)
	}
	e, err := s.Find(ctx, projectKey, name)
	if err != nil {
		return e, err
	}
	if e.ProjectKey != projectKey {
		return e, fmt.Errorf("stage %q: %w", name, ErrNotFound)
	}
	return e, nil
}

// List returns the stages projectKey sees, "" the global ones, that f keeps.
func (s Service) List(ctx context.Context, projectKey string, f Filter) ([]Stage, error) {
	out := []Stage{}
	err := s.tx(ctx, func(ctx context.Context) error {
		all, err := s.environments(ctx, projectKey)
		if err != nil {
			return err
		}
		all = slices.DeleteFunc(all, func(e model.Environment) bool { return !f.keeps(e) })
		out, err = s.described(ctx, projectKey, all...)
		return err
	})
	return out, err
}

// Stage returns the stage name that projectKey sees; ErrNotFound otherwise.
func (s Service) Stage(ctx context.Context, projectKey, name string) (Stage, error) {
	var out Stage
	err := s.tx(ctx, func(ctx context.Context) error {
		e, err := s.Find(ctx, projectKey, name)
		if err != nil {
			return err
		}
		return s.describe(ctx, projectKey, e, &out)
	})
	return out, err
}

// Create adds a stage of category to projectKey, or a global one for "". The
// errors are those of the environment services: a taken name is their
// ErrConflict, a full scope their LimitError.
func (s Service) Create(
	ctx context.Context, projectKey, name string, category accessapi.StageCategory,
) (Stage, error) {
	var out Stage
	err := s.tx(ctx, func(ctx context.Context) error {
		if projectKey == "" {
			if err := s.roles().CreateEnvironment(ctx, name); err != nil {
				return err //nolint:wrapcheck // the environment service names the refusal
			}
		} else if _, err := s.projects().CreateEnvironment(ctx, projectKey, name); err != nil {
			return err //nolint:wrapcheck // the environment service names the refusal
		}
		e, err := s.Find(ctx, projectKey, name)
		if err != nil {
			return err
		}
		if category != e.Category {
			e.Category = category
			if err := s.Store.Projects().UpdateEnvironment(ctx, e); err != nil {
				return fmt.Errorf("stages: store category: %w", err)
			}
		}
		return s.describe(ctx, projectKey, e, &out)
	})
	return out, err
}

// Update gives a stage of projectKey itself another category and a new
// modified time. With "" it changes nothing. A stage in a lifecycle keeps its
// category: roles.InLifecycleError otherwise, for a stage of either scope.
func (s Service) Update(
	ctx context.Context, projectKey, name string, category accessapi.StageCategory,
) (Stage, error) {
	var out Stage
	err := s.tx(ctx, func(ctx context.Context) error {
		e, err := s.owned(ctx, projectKey, name)
		if err != nil {
			return err
		}
		if category != "" && category != e.Category {
			naming, err := s.Store.Projects().LifecyclesNaming(ctx, e.Name)
			if err != nil {
				return fmt.Errorf("stages: lifecycles: %w", err)
			}
			if len(naming) > 0 {
				return &roles.InLifecycleError{Environment: e.Name}
			}
		}
		if category != "" {
			e.Category = category
			e = e.Changed(time.Now())
			if err := s.Store.Projects().UpdateEnvironment(ctx, e); err != nil {
				return fmt.Errorf("stages: update: %w", err)
			}
		}
		return s.describe(ctx, projectKey, e, &out)
	})
	return out, err
}

// Rename renames a stage of projectKey itself, with every repository and role
// that names it, and returns its new name. The environment services set the
// new modified time.
func (s Service) Rename(ctx context.Context, projectKey, name, to string) (string, error) {
	err := s.tx(ctx, func(ctx context.Context) error {
		e, err := s.owned(ctx, projectKey, name)
		if err != nil {
			return err
		}
		if projectKey == "" {
			return s.roles().RenameEnvironment(ctx, e.Name, to) //nolint:wrapcheck // the environment service names the refusal
		}
		_, err = s.projects().RenameEnvironment(ctx, projectKey, e.Name, to)
		return err //nolint:wrapcheck // the environment service names the refusal
	})
	return to, err
}

// Delete removes a stage of projectKey itself that no repository or role
// names; the environment services' InUseError otherwise.
func (s Service) Delete(ctx context.Context, projectKey, name string) error {
	return s.tx(ctx, func(ctx context.Context) error {
		e, err := s.owned(ctx, projectKey, name)
		if err != nil {
			return err
		}
		if projectKey == "" {
			return s.roles().DeleteEnvironment(ctx, e.Name) //nolint:wrapcheck // the environment service names the refusal
		}
		return s.projects().DeleteEnvironment(ctx, projectKey, e.Name) //nolint:wrapcheck // the environment service names the refusal
	})
}

func (s Service) describe(ctx context.Context, projectKey string, e model.Environment, out *Stage) error {
	all, err := s.described(ctx, projectKey, e)
	if err != nil {
		return err
	}
	*out = all[0]
	return nil
}

// described joins the repositories of projectKey, or every repository for "",
// to the stages their environments name, and the lifecycles each stage is in.
// One listing serves every stage.
func (s Service) described(ctx context.Context, projectKey string, envs ...model.Environment) ([]Stage, error) {
	all, err := s.Repositories.List(ctx, artifactsapi.RepoFilter{ProjectKey: projectKey})
	if err != nil {
		return nil, fmt.Errorf("stages: repositories: %w", err)
	}
	assigned := map[string][]string{}
	for _, c := range all {
		for _, name := range c.Environments {
			name = strings.ToUpper(name)
			assigned[name] = append(assigned[name], c.Key)
		}
	}
	lifecycles, err := s.lifecyclesOf(ctx, projectKey, envs)
	if err != nil {
		return nil, err
	}
	out := make([]Stage, 0, len(envs))
	for _, e := range envs {
		keys := assigned[strings.ToUpper(e.Name)]
		slices.Sort(keys)
		out = append(out, Stage{Environment: e, Repositories: slices.Compact(keys), Lifecycles: lifecycles[e.Name]})
	}
	return out, nil
}

func (s Service) tx(ctx context.Context, fn func(context.Context) error) error {
	return s.Store.Tx(ctx, fn) //nolint:wrapcheck // each operation supplies its own context
}

// readTx is tx for a read that other modules ask for outside a transaction.
func (s Service) readTx(ctx context.Context, fn func(context.Context) error) error {
	return s.Store.ReadTx(ctx, fn) //nolint:wrapcheck // each operation supplies its own context
}
