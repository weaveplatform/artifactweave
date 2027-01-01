package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/trash"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

var _ artifactsapi.Repositories = repositories{}

// Store is what the repositories read and write: the repository
// configurations, the work queue a reindex request goes to, and what Remove
// deletes with a repository, its items and package index, and the trash can
// its content moves to (trash.Store). Every call joins the transaction ctx
// carries. Each composite store in app is a Store.
type Store interface {
	artifactevents.CacheStore
	trash.Store
	Repos() port.RepoStore
	Packages() port.PackageStore
	WorkQueue() work.WorkQueue
}

// NewRepositories returns the artifacts module's Repositories over st, which
// reads key pairs through keys and environments through projects for
// CheckKeypairs and CheckEnvironments. Create, Update and Remove coordinate
// canonical configuration with access-owned bindings and shares when projects
// is supplied; their writes and failures commit or roll back together. Reads
// and validation preserve the underlying operation's error identity. Every
// call joins the transaction ctx carries; keys and projects must use that same
// unit of work. Nothing is read or checked until a method is called.
func NewRepositories(
	st Store,
	keys accessapi.Keys,
	projects accessapi.Projects,
	lifecycles ...artifactsapi.RepositoryLifecycle,
) artifactsapi.Repositories {
	return repositories{st: st, keys: keys, projects: projects, lifecycles: slices.Clone(lifecycles)}
}

type repositories struct {
	st         Store
	keys       accessapi.Keys
	projects   accessapi.Projects
	lifecycles []artifactsapi.RepositoryLifecycle
}

func (r repositories) ProjectRepository(ctx context.Context, key string) (artifactsapi.ProjectRepository, error) {
	return r.st.Repos().ProjectRepository(ctx, key) //nolint:wrapcheck // preserves upstream error identity
}

func (r repositories) Get(ctx context.Context, key string) (repo.Config, error) {
	//nolint:wrapcheck // preserves upstream error identity
	return r.st.Repos().Get(ctx, key)
}

func (r repositories) List(ctx context.Context, f artifactsapi.RepoFilter) ([]repo.Config, error) {
	//nolint:wrapcheck // preserves upstream error identity
	return r.st.Repos().List(ctx, port.RepoFilter(f))
}

func (r repositories) UsingKeypair(ctx context.Context, name string) ([]string, error) {
	//nolint:wrapcheck // preserves upstream error identity
	return r.st.Repos().UsingKeypair(ctx, name)
}

func (r repositories) Create(ctx context.Context, c repo.Config) error {
	return r.tx(ctx, func(ctx context.Context) error {
		if err := checkProjectPrefix(c); err != nil {
			return err
		}
		if err := r.admit(ctx, &c); err != nil {
			return err
		}
		if err := r.prepareProjectSource(ctx, &c, nil); err != nil {
			return err
		}
		if err := r.st.Repos().Create(ctx, c); err != nil {
			return err //nolint:wrapcheck // preserves upstream error identity
		}
		if err := r.resetRepository(ctx, c.Key); err != nil {
			return err
		}
		if r.projects != nil {
			if err := r.projects.BindRepository(ctx, c.Key, c.ProjectKey, c.Environments, true); err != nil {
				return err //nolint:wrapcheck // access owns binding context
			}
		}
		for _, lifecycle := range r.lifecycles {
			if a, ok := lifecycle.(artifactsapi.RepositoryAdmission); ok {
				if err := a.CreatedRepository(ctx, c.Key); err != nil {
					return fmt.Errorf("created repository consumers: %w", err)
				}
			}
		}
		return r.emit(ctx, artifactsapi.RepositoryCreated, c, nil)
	})
}

func (r repositories) Update(ctx context.Context, c repo.Config) error {
	return r.tx(ctx, func(ctx context.Context) error {
		if err := r.admit(ctx, &c); err != nil {
			return err
		}
		stored, err := r.st.Repos().Get(ctx, c.Key)
		if err != nil {
			return err //nolint:wrapcheck // preserves upstream error identity
		}
		if err := r.prepareProjectSource(ctx, &c, &stored); err != nil {
			return err
		}
		if err := r.st.Repos().Update(ctx, c); err != nil {
			return err //nolint:wrapcheck // preserves upstream error identity
		}
		// In this transaction, so that nobody finds the remote with its URL
		// and the cache it filled through the share without the work that is
		// owed for it, by which readers know the cache is not its own.
		if stored.ProjectScoped() && c.LeftProjectSource() {
			if err := item.QueueCacheLeaving(ctx, r.st, c.Key, time.Now().UTC()); err != nil {
				return err //nolint:wrapcheck // item names the operation
			}
		}
		// Queued, not run here: a state that does not open must not refuse
		// the update, as 7.161.26's PackageConfigurationChangesInterceptorImpl
		// hands the change on only after the save and logs what fails.
		if terraformbackend.OwesDecrypt(stored, c) {
			if err := r.st.WorkQueue().Enqueue(ctx, terraformbackend.KindDecrypt, c.Key, nil, time.Now().UTC()); err != nil {
				return fmt.Errorf("queue the decryption of %s: %w", c.Key, err)
			}
		}
		if r.projects != nil {
			if err := r.projects.BindRepository(ctx, c.Key, c.ProjectKey, c.Environments, false); err != nil {
				return err //nolint:wrapcheck // access owns binding context
			}
		}
		for _, lifecycle := range r.lifecycles {
			if lifecycle != nil {
				if err := lifecycle.RefreshRepository(ctx, c.Key); err != nil {
					return fmt.Errorf("refresh repository consumers: %w", err)
				}
			}
		}
		return r.emit(ctx, artifactsapi.RepositoryUpdated, c, ChangeAttributes(stored, c))
	})
}

func (r repositories) Remove(ctx context.Context, key, by string) (int64, bool, error) {
	var removed int64
	var trashed bool
	err := r.tx(ctx, func(ctx context.Context) error {
		if err := r.prepareRemoval(ctx, key); err != nil {
			return err
		}
		c, err := r.st.Repos().Get(ctx, key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			// Nothing to remove: Remove reports it, and no event is staged.
		case err != nil:
			return fmt.Errorf("get repository: %w", err)
		}
		removed, trashed, err = Remove(ctx, r.st, key, by)
		if err == nil && r.projects != nil {
			err = r.projects.RemoveRepository(ctx, key, removedFrom(c))
		}
		if err == nil && c.Key != "" {
			err = r.emit(artifactevents.WithActor(ctx, by), artifactsapi.RepositoryDeleted, c, nil)
		}
		return err //nolint:wrapcheck // preserves removal/binding error identity for the caller
	})
	return removed, trashed, err
}

// removedFrom is what deleting c takes out of permission targets: nothing
// when no repository was stored under the key.
func removedFrom(c repo.Config) accessapi.RemovedRepository {
	switch {
	case c.Key == "":
		return accessapi.RemovedNone
	case c.PackageType == repo.ReleaseBundles:
		return accessapi.RemovedReleaseBundles
	default:
		return accessapi.RemovedArtifacts
	}
}

// emit stages topic's RepositoryEvent for c in the change's transaction,
// for every caller, the server's own creators included: the event is the
// committed fact, whoever asked for it (HOOK-06). The first-start seed is
// the one exception (artifactsapi.Seeding). A failure rolls the change back.
func (r repositories) emit(ctx context.Context, topic string, c repo.Config, changes []artifactsapi.RepoChangeAttribute) error {
	if artifactsapi.IsSeeding(ctx) {
		return nil
	}
	facts := artifactsapi.RepositoryEvent{
		EventMetadata: artifactevents.Metadata(ctx, ""),
		Repository:    artifactsapi.EventRepository{Key: c.Key, ProjectKey: c.ProjectKey, PackageType: c.PackageType},
		Class:         c.Class,
		Environments:  c.Environments,
		Changes:       changes,
	}
	if err := artifactevents.Emit(ctx, r.st, topic, artifactevents.Key("repository", c.Key), time.Now().UTC(), facts); err != nil {
		return fmt.Errorf("stage %s: %w", topic, err)
	}
	return nil
}

// admit lets each lifecycle that takes part in writes check c and rewrite it
// to its stored form. Its refusal is returned unwrapped, as the answer the
// caller gives.
func (r repositories) admit(ctx context.Context, c *repo.Config) error {
	for _, lifecycle := range r.lifecycles {
		if a, ok := lifecycle.(artifactsapi.RepositoryAdmission); ok {
			if err := a.AdmitRepository(ctx, c); err != nil {
				return err //nolint:wrapcheck // the consumer's refusal is the answer
			}
		}
	}
	return nil
}

func (r repositories) resetRepository(ctx context.Context, key string) error {
	for _, lifecycle := range r.lifecycles {
		if lifecycle != nil {
			if err := lifecycle.ResetRepository(ctx, key); err != nil {
				return fmt.Errorf("reset repository lifetime: %w", err)
			}
		}
	}
	return nil
}

func (r repositories) prepareRemoval(ctx context.Context, key string) error {
	if !slices.ContainsFunc(r.lifecycles, func(lifecycle artifactsapi.RepositoryLifecycle) bool { return lifecycle != nil }) {
		return nil
	}
	// Missing-key deletion keeps its existing response/effects. For an existing
	// key, reset dependent rows before Remove can emit content events: acquiring
	// their domain locks after the stream lock would reverse producer ordering.
	_, err := r.ProjectRepository(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read repository lifetime: %w", err)
	}
	return r.resetRepository(ctx, key)
}

func (r repositories) tx(ctx context.Context, fn func(context.Context) error) error {
	//nolint:wrapcheck // preserves upstream error identity
	return r.st.Tx(ctx, func(ctx context.Context) error {
		if r.projects != nil {
			if err := r.projects.Guard(ctx); err != nil {
				return err //nolint:wrapcheck // preserves authority-store error identity
			}
		}
		return fn(ctx)
	})
}

func (r repositories) RequestReindex(ctx context.Context, key, by string, at time.Time) error {
	// The payload is the one the configuration descriptor has always queued.
	// A WorkRequest that sets only By always encodes, so the error is nil.
	payload, _ := json.Marshal(format.WorkRequest{By: by})
	//nolint:wrapcheck // preserves upstream error identity
	return r.st.WorkQueue().Enqueue(ctx, format.KindReindex, key, payload, at)
}

func (repositories) Protected(key string) bool { return Protected(key) }

func (repositories) PrepareCreate(c repo.Config, existing []repo.Config) (repo.Config, error) {
	return PrepareCreate(c, existing)
}

func (repositories) CheckMembers(c, stored *repo.Config, known []repo.Config) error {
	return CheckMembers(c, stored, known)
}

func (r repositories) CheckKeypairs(ctx context.Context, c repo.Config) error {
	return CheckKeypairs(ctx, r.keys, c)
}

// CheckEnvironments applies the rule to c, after LeaveProject when c takes
// the stored repository of its key out of its project: a caller of the
// port has no stored configuration to hand over, and every one of them
// (the attach and the detach of a project, the descriptor) names an
// existing repository by its key.
func (r repositories) CheckEnvironments(ctx context.Context, c *repo.Config) error {
	stored, err := r.st.Repos().Get(ctx, c.Key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return fmt.Errorf("repos: repository %s: %w", c.Key, err)
	default:
		if err := LeaveProject(ctx, r.projects, stored, c); err != nil {
			return err
		}
	}
	return CheckEnvironments(ctx, r.projects, c)
}

func (repositories) Merge(
	stored repo.Config,
	patch map[string]json.RawMessage,
) (repo.Config, error) {
	return Merge(stored, patch)
}

func (repositories) OwesReindex(stored, updated repo.Config) bool {
	return OwesReindex(stored, updated)
}
