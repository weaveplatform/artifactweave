package project

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// RepositoryStatus returns the canonical repository binding and its stored
// shares in one guarded snapshot. The caller authorizes status administration
// before invoking it; an absent assignment does not make an existing repository
// disappear from the status API.
func (s Service) RepositoryStatus(ctx context.Context, key string) (model.RepositoryAssignment, error) {
	var out model.RepositoryAssignment
	err := s.repositoryTransaction(ctx, key, false, func(_ context.Context, _ repo.Config, a model.RepositoryAssignment) error {
		out = a
		return nil
	})
	if err != nil {
		return model.RepositoryAssignment{}, err
	}
	return out, nil
}

// AttachRepository binds the existing key without renaming it. Configuration,
// canonical environments and assignment publication share the same transaction;
// a validation or persistence failure leaves both representations unchanged.
//
// A repository that force takes from another project leaves that project first,
// as DetachRepository does it, so it keeps the global environments and loses
// the old project's own, captured on JFrog 7.184.0. Checked in the new project
// alone, they would be unknown names there and refuse the move. With none left
// it takes DEV, as any repository given to a project without one does [I].
func (s Service) AttachRepository(ctx context.Context, key, projectKey string, force bool) error {
	return s.repositoryTransaction(ctx, key, true, func(ctx context.Context, c repo.Config, _ model.RepositoryAssignment) error {
		if err := s.requireProject(ctx, projectKey); err != nil {
			return err
		}
		if c.ProjectKey != "" && c.ProjectKey != projectKey && !force {
			return fmt.Errorf("repository %q already belongs to project %q: %w", key, c.ProjectKey, ErrInvalid)
		}
		if c.ProjectKey != "" && c.ProjectKey != projectKey {
			c.ProjectKey = ""
			if err := s.Repositories.CheckEnvironments(ctx, &c); err != nil {
				return fmt.Errorf("project: environments repository %q keeps: %w", key, err)
			}
		}
		c.ProjectKey = projectKey
		if err := s.Repositories.CheckEnvironments(ctx, &c); err != nil {
			return fmt.Errorf("project: validate repository environments: %w", err)
		}
		return s.publishRepositoryBinding(ctx, c)
	})
}

// DetachRepository removes the owner while keeping standard shares. The
// repository keeps the global environments it had and loses the project's
// own, which name nothing outside the project; JFrog keeps an internal name
// in their place, a fault that is not copied (decision 0013). Its content,
// key and unrelated configuration remain unchanged.
func (s Service) DetachRepository(ctx context.Context, key string) error {
	return s.repositoryTransaction(ctx, key, true, func(ctx context.Context, c repo.Config, _ model.RepositoryAssignment) error {
		// The environment check sees the stored owner go, and drops the
		// project's own environments with it.
		c.ProjectKey = ""
		if err := s.Repositories.CheckEnvironments(ctx, &c); err != nil {
			return fmt.Errorf("project: validate detached repository: %w", err)
		}
		return s.publishRepositoryBinding(ctx, c)
	})
}

// buildInfoRepository returns the key of the build-info repository the server
// creates with the project.
func buildInfoRepository(projectKey string) string { return projectKey + "-build-info" }

// storesForProject reports whether c is one of the two repositories the server
// keeps for the project c belongs to: its build-info repository, and its
// release bundle v2 storing repository. Both the type and the key decide: a
// user may create a releasebundles or a federated buildinfo repository under
// another key and give it to the project, or move another project's in, and
// those are ordinary ones. Release bundles v1 have no repository of a project.
func storesForProject(c repo.Config) bool {
	switch c.PackageType {
	case repo.BuildInfo:
		return c.Key == buildInfoRepository(c.ProjectKey)
	case repo.ReleaseBundles:
		return c.Key == artifactsapi.StoringRepositoryKey(c.ProjectKey)
	default:
		return false
	}
}

// leaveProject takes the owned repository c out of a project that goes, whose
// own environments the check drops as it does for DetachRepository. The
// repositories the server kept for the project lose the global ones too, as on
// JFrog 7.184.0 (decision 0013). The caller holds the project guard and the
// transaction.
func (s Service) leaveProject(ctx context.Context, c repo.Config) error {
	// Asked first: it goes by the project c still belongs to.
	if storesForProject(c) {
		c.Environments = nil
	}
	c.ProjectKey = ""
	if err := s.Repositories.CheckEnvironments(ctx, &c); err != nil {
		return fmt.Errorf("project: environments of repository %q: %w", c.Key, err)
	}
	if err := s.Repositories.Update(ctx, c); err != nil {
		return fmt.Errorf("project: unassign repository %q: %w", c.Key, err)
	}
	return nil
}

// ShareMode is a repository sharing mode, as the mode query parameter and the
// status API's share_permissions name it (Artifactory 7.174.0).
type ShareMode string

// The four sharing modes. The proxied modes grant the consumer project no
// direct permission; its access goes through a project-scoped smart remote.
const (
	ShareReadWrite        ShareMode = "READ_WRITE"
	ShareReadOnly         ShareMode = "READ_ONLY"
	ShareReadOnlyProxied  ShareMode = "READ_ONLY_PROXIED"
	ShareReadWriteProxied ShareMode = "READ_WRITE_PROXIED"
)

var shareModes = []ShareMode{ShareReadWrite, ShareReadOnly, ShareReadOnlyProxied, ShareReadWriteProxied}

// Proxied reports whether the mode reaches the repository through a
// project-scoped smart remote rather than direct permissions.
func (m ShareMode) Proxied() bool { return m == ShareReadOnlyProxied || m == ShareReadWriteProxied }

// ParseShareMode resolves the mode and legacy readOnly query parameters. mode
// is case-insensitive and wins; a direct mode with a readOnly that disagrees is
// invalid, and a proxied mode ignores readOnly, which has no proxied equivalent.
// Without mode, readOnly=true is READ_ONLY and anything else READ_WRITE.
func ParseShareMode(mode *string, readOnly *bool) (ShareMode, error) {
	if mode == nil {
		if readOnly != nil && *readOnly {
			return ShareReadOnly, nil
		}
		return ShareReadWrite, nil
	}
	i := slices.IndexFunc(shareModes, func(m ShareMode) bool { return strings.EqualFold(string(m), *mode) })
	if i < 0 {
		return "", fmt.Errorf("unsupported `mode` query parameter `%s`; supported values are [READ_WRITE, READ_ONLY, READ_ONLY_PROXIED, READ_WRITE_PROXIED]: %w",
			*mode, ErrInvalid)
	}
	m := shareModes[i]
	if !m.Proxied() && readOnly != nil && *readOnly != (m == ShareReadOnly) {
		return "", fmt.Errorf("`mode` query parameter `%s` disagrees with `readOnly=%t`; drop one of the two: %w", m, *readOnly, ErrInvalid)
	}
	return m, nil
}

// SharedMode is the effective mode of a stored share: the mode it was made
// with. A repository shared with no one has none, and reads as its read-only
// flag says, as the status API answered before mode existed.
func SharedMode(a model.RepositoryAssignment) ShareMode {
	if a.ShareMode != "" {
		return ShareMode(a.ShareMode)
	}
	if a.SharedReadOnly {
		return ShareReadOnly
	}
	return ShareReadWrite
}

// ShareRepository adds a target or the all-project target without changing the
// owner. Sharing has one repository-wide mode, as represented by the status
// API, which every current share was made with. A missing repository is
// invalid input, not an absent path resource, as 7.x answers it. An explicit
// share refuses a repository already shared with every project and a target
// it already has; the all-project share refuses only a switch to or from
// READ_ONLY, which needs an unshare first, and may otherwise change the mode
// by sharing again (sharerepositorywithallprojects.md). A share whose mode
// differs from the repository's other current shares is refused: direct and
// project-aware sharing never mix on one repository
// (share-repositories-across-multiple-projects.md), and changing the mode
// under other targets would change their access unasked [I].
func (s Service) ShareRepository(ctx context.Context, key, target string, all bool, mode ShareMode) error {
	err := s.repositoryTransaction(ctx, key, false, func(ctx context.Context, c repo.Config, a model.RepositoryAssignment) error {
		if c.Class != repo.Local && c.Class != repo.Remote {
			return fmt.Errorf("only local and remote repositories can be shared: %w", ErrInvalid)
		}
		current, now := SharedMode(a), time.Now().UTC()
		if all {
			if a.SharedWithAll && (current == ShareReadOnly) != (mode == ShareReadOnly) {
				return fmt.Errorf("can't change readOnly value, already shared: %w", ErrInvalid)
			}
			if len(a.SharedWith) > 0 && current != mode {
				return mixedModes(key, current, mode)
			}
			if !a.SharedWithAll {
				a.SharedWithAllAt = now
			}
			a.SharedWithAll = true
		} else {
			if err := s.requireProject(ctx, target); err != nil {
				return err
			}
			if a.SharedWithAll {
				return fmt.Errorf("resource `%s` is already shared with all projects; cannot share with a specific project: %w", key, ErrInvalid)
			}
			if slices.Contains(a.SharedWith, target) {
				return fmt.Errorf("resource `%s` is already shared with project `%s`: %w", key, target, ErrConflict)
			}
			if len(a.SharedWith) > 0 && current != mode {
				return mixedModes(key, current, mode)
			}
			a.SharedWith = append(a.SharedWith, target)
			a.SharedAt = maps.Clone(a.SharedAt)
			if a.SharedAt == nil {
				a.SharedAt = map[string]time.Time{}
			}
			a.SharedAt[target] = now
		}
		a.ShareMode, a.SharedReadOnly = string(mode), mode == ShareReadOnly
		return s.publishRepositoryShares(ctx, a)
	})
	if errors.Is(err, errRepositoryNotFound) {
		return fmt.Errorf("failed to verify repository exist '%s': %w", key, ErrInvalid)
	}
	return err
}

// mixedModes refuses a share whose mode differs from the repository's other
// current shares. No source words this refusal [I].
func mixedModes(key string, current, mode ShareMode) error {
	return fmt.Errorf("resource `%s` is already shared with mode `%s`; unshare it before sharing it with mode `%s`: %w",
		key, current, mode, ErrInvalid)
}

// UnshareRepository removes only the selected target kind. Removing the
// all-project share keeps explicit targets, and removing an explicit target
// keeps the all-project share. Neither operation changes canonical ownership.
// Once nothing is shared the repository has no mode, so a later share may
// choose any.
func (s Service) UnshareRepository(ctx context.Context, key, target string, all bool) error {
	return s.repositoryTransaction(ctx, key, false, func(ctx context.Context, _ repo.Config, a model.RepositoryAssignment) error {
		if all {
			a.SharedWithAll, a.SharedWithAllAt = false, time.Time{}
		} else {
			if err := s.requireProject(ctx, target); err != nil {
				return err
			}
			a.SharedWith = slices.DeleteFunc(a.SharedWith, func(project string) bool { return project == target })
			a.SharedAt = maps.Clone(a.SharedAt)
			delete(a.SharedAt, target)
		}
		if !a.SharedWithAll && len(a.SharedWith) == 0 {
			a.ShareMode = ""
		}
		return s.publishRepositoryShares(ctx, a)
	})
}

func (s Service) publishRepositoryShares(ctx context.Context, a model.RepositoryAssignment) error {
	a.Updated = time.Now().UTC()
	if err := s.Store.Projects().PutAssignment(ctx, a); err != nil {
		return fmt.Errorf("project: publish repository shares: %w", err)
	}
	return nil
}

// errRepositoryNotFound is the ErrNotFound of the repository a binding names,
// so ShareRepository can tell it from a missing target project, which stays 404.
var errRepositoryNotFound = fmt.Errorf("%w", ErrNotFound)

func (s Service) repositoryTransaction(
	ctx context.Context, key string, configuration bool,
	fn func(context.Context, repo.Config, model.RepositoryAssignment) error,
) error {
	if s.Repositories == nil {
		return fmt.Errorf("project: repository binding is unavailable: %w", kernel.ErrStore)
	}
	return s.tx(ctx, func(ctx context.Context) error {
		if err := s.Guard(ctx); err != nil {
			return err
		}
		var c repo.Config
		metadata, err := s.Repositories.ProjectRepository(ctx, key)
		if errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("repository %q: %w", key, errRepositoryNotFound)
		}
		if err != nil {
			return fmt.Errorf("project: read repository %q: %w", key, err)
		}
		c.Key, c.Class, c.ProjectKey, c.Environments = metadata.Key, metadata.Class, metadata.ProjectKey, metadata.Environments
		if configuration {
			c, err = s.Repositories.Get(ctx, key)
			if err != nil {
				return fmt.Errorf("project: read repository binding %q: %w", key, err)
			}
		}
		a, err := s.Store.Projects().Assignment(ctx, c.Key)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("project: read repository assignment: %w", err)
		}
		// Repository configuration is the owner/environment authority, including
		// records created through the repository API before any explicit attach.
		a.RepoKey, a.ProjectKey = c.Key, c.ProjectKey
		a.Environments = slices.Clone(c.Environments)
		return fn(ctx, c, a)
	})
}

func (s Service) publishRepositoryBinding(ctx context.Context, c repo.Config) error {
	if err := s.Repositories.Update(ctx, c); err != nil {
		return fmt.Errorf("project: update repository binding: %w", err)
	}
	return nil
}
