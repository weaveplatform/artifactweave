package repos

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// UnitOfWork is the transaction a storing repository is found or created in.
type UnitOfWork interface {
	Tx(ctx context.Context, fn func(context.Context) error) error
	InTx(ctx context.Context) bool
}

// NewReleaseBundleRepositories returns the artifacts module's
// ReleaseBundleRepositories over its Repositories, so a storing repository is
// created as any other is: with its project binding and its lifetime, in one
// transaction of store. Without projects no project is known.
func NewReleaseBundleRepositories(
	store UnitOfWork,
	repositories artifactsapi.Repositories,
	projects accessapi.Projects,
) artifactsapi.ReleaseBundleRepositories {
	return releaseBundleRepositories{store: store, repos: repositories, projects: projects}
}

type releaseBundleRepositories struct {
	store    UnitOfWork
	repos    artifactsapi.Repositories
	projects accessapi.Projects
}

// storingProject is the project key as the repositories hold it: none for
// "default", which the Lifecycle API sends for no project.
func storingProject(project string) string {
	if project == "default" {
		return ""
	}
	return project
}

// storingConfig is the storing repository Ensure creates for project: a
// local releasebundles repository with the simple layout that Xray does not
// index, in the project's DEV environment as 7.x creates a project's. The
// global one takes the same settings without a project.
func storingConfig(project string) repo.Config {
	notIndexed := false
	c := repo.Config{
		Key: repo.StoringRepositoryKey(project), Class: repo.Local, PackageType: repo.ReleaseBundles,
		RepoLayoutRef: repo.LayoutSimple, XrayIndex: &notIndexed,
	}
	if project != "" {
		c.ProjectKey, c.Environments = project, []string{accessapi.EnvironmentDev}
	}
	return *repo.Defaults(&c)
}

// known reports whether project exists, as CheckEnvironments learns
// it: kernel.ErrNotFound for an unknown one. No project always exists.
func (b releaseBundleRepositories) known(ctx context.Context, project string) error {
	switch {
	case project == "":
		return nil
	case b.projects == nil:
		return fmt.Errorf("project %s: %w", project, kernel.ErrNotFound)
	}
	if err := b.projects.Exists(ctx, project); err != nil {
		return fmt.Errorf("project %s: %w", project, err)
	}
	return nil
}

// read returns the storing repository of project: kernel.ErrNotFound when
// no repository has its key, kernel.ErrConflict when the key's holder is
// not project's storing repository. The project is read from the
// repository, never from its key: a project key may hold a hyphen.
func (b releaseBundleRepositories) read(ctx context.Context, project string) (repo.Config, error) {
	key := repo.StoringRepositoryKey(project)
	c, err := b.repos.Get(ctx, key)
	if err != nil {
		return repo.Config{}, fmt.Errorf("storing repository %s: %w", key, err)
	}
	switch {
	case !c.StoresBundlesV2() || (c.Class != repo.Local && c.Class != repo.Federated):
		return repo.Config{}, fmt.Errorf(
			"repository %s is a %s %s repository, not a release bundles one: %w",
			c.Key, c.Class, c.PackageType, kernel.ErrConflict,
		)
	case c.ProjectKey != project:
		return repo.Config{}, fmt.Errorf(
			"repository %s belongs to project %q, not %q: %w", c.Key, c.ProjectKey, project, kernel.ErrConflict,
		)
	}
	return c, nil
}

// find is read for a project that must exist.
func (b releaseBundleRepositories) find(ctx context.Context, project string) (repo.Config, error) {
	if err := b.known(ctx, project); err != nil {
		return repo.Config{}, err
	}
	return b.read(ctx, project)
}

func (b releaseBundleRepositories) Find(ctx context.Context, project string) (repo.Config, error) {
	return b.find(ctx, storingProject(project))
}

func (b releaseBundleRepositories) Ensure(ctx context.Context, project string) (repo.Config, error) {
	if b.store.InTx(ctx) {
		// The create a concurrent caller wins fails, and PostgreSQL reads
		// nothing more in a transaction a statement failed in: the read
		// that follows must be in a new one, which a joined transaction
		// cannot give.
		return repo.Config{}, fmt.Errorf("ensure a storing repository inside a transaction: %w", kernel.ErrStore)
	}
	project = storingProject(project)
	var (
		c    repo.Config
		lost bool
	)
	err := b.store.Tx(ctx, func(ctx context.Context) error {
		if err := b.known(ctx, project); err != nil {
			return err
		}
		found, err := b.read(ctx, project)
		if !errors.Is(err, kernel.ErrNotFound) {
			c = found
			return err
		}
		want := storingConfig(project)
		// Created as the system, as the first-start seed creates
		// release-bundles: no client asked for this repository, so no
		// client's permission is asked and no repository event is staged.
		// The mark is the create's alone, not the reads'.
		if err := b.repos.Create(artifactsapi.Seeding(ctx), want); err != nil {
			lost = errors.Is(err, kernel.ErrConflict)
			return fmt.Errorf("create storing repository %s: %w", want.Key, err)
		}
		c, err = b.read(ctx, project)
		return err
	})
	if !lost {
		return c, err //nolint:wrapcheck // the transaction returns the callback's own
	}
	// Another caller created it first. Its repository is read in a new
	// transaction, the failed one being over.
	won, readErr := b.find(ctx, project)
	if errors.Is(readErr, kernel.ErrNotFound) {
		// The create met a holder the read does not find: a key that
		// differs only in case, which the store keeps unique. Reporting
		// the read's answer would say the repository is merely absent.
		return repo.Config{}, fmt.Errorf("%w: %w", kernel.ErrConflict, err)
	}
	return won, readErr
}
