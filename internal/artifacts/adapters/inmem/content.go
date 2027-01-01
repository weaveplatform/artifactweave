package inmem

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/storekit"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// Repos returns the repository store: repository configurations and each
// remote repository's source record, which Create, Update and Delete change
// in the same transaction (decisions 0003 and 0007). Delete also removes
// the repository's Git LFS locks, Bower registrations and remote cache
// entries, as the SQL tables' foreign keys do.
func (s *Store) Repos() port.RepoStore { return repos{s} }

type repos struct{ s *Store }

func (r repos) t() *memtx.Table[string, repo.Config] {
	return memtx.TableOf[string, repo.Config](r.s.Store, "repositories")
}

func (r repos) Create(ctx context.Context, c repo.Config) error {
	if c.Key == "" {
		return fmt.Errorf("create repository: key is required: %w", kernel.ErrInvalid)
	}
	return r.s.Tx(ctx, func(ctx context.Context) error {
		change, err := storekit.PrepareStorageOwnership(ctx, r.s.storage, artapi.StorageOwnership{Repository: c.Key, Project: c.ProjectKey})
		if err != nil {
			return err //nolint:wrapcheck // storekit names the accounting boundary
		}
		if r.t().Has(c.Key) {
			return memtx.Conflict("repository", c.Key)
		}
		r.t().Put(c.Key, c)
		if err := remoteRecords(r).PutSource(
			ctx,
			c.Key,
			model.RemoteSourceState{Source: port.NewRemoteSource(c.Key)},
		); err != nil {
			return err
		}
		return storekit.RecordRepositoryStorage(ctx, change, r, c.Key)
	})
}

func (r repos) Get(ctx context.Context, key string) (repo.Config, error) {
	var out repo.Config
	err := r.s.Do(ctx, func() error {
		var ok bool
		if out, ok = r.t().Get(key); !ok {
			return memtx.NotFound("repository", key)
		}
		return nil
	})
	return out, err
}

func (r repos) EventContext(ctx context.Context, key string) (port.RepoEventContext, error) {
	var out port.RepoEventContext
	err := r.s.Do(ctx, func() error {
		row, ok := r.t().Rows[key]
		if !ok {
			return memtx.NotFound("repository", key)
		}
		out = port.RepoEventContext{Key: row.Key, ProjectKey: row.ProjectKey, PackageType: row.PackageType}
		return nil
	})
	return out, err
}

func (r repos) Update(ctx context.Context, c repo.Config) error {
	return r.s.Tx(ctx, func(ctx context.Context) error {
		if err := r.s.checkCleanupMutation(ctx, c.Key, false); err != nil {
			return err
		}
		if !r.t().Has(c.Key) {
			return memtx.NotFound("repository", c.Key)
		}
		old, _ := r.t().Get(c.Key)
		change, err := storekit.PrepareStorageOwnership(ctx, r.s.storage, artapi.StorageOwnership{Repository: c.Key, PreviousProject: old.ProjectKey, Project: c.ProjectKey})
		if err != nil {
			return err //nolint:wrapcheck // storekit names the accounting boundary
		}
		if port.RemotePolicyChanged(old, c) {
			state, err := remoteRecords(r).Source(ctx, c.Key)
			if err != nil {
				return err
			}
			if port.RemoteConfigChanged(old, c) {
				state.Source.Generation = model.SourceGeneration(rand.Text())
				state.ConnectionFailures = 0
				state.OfflineUntil = time.Time{}
				state.RetryAfterUntil = time.Time{}
			}
			state.PolicyRevision++
			state.Revision++
			if err := remoteRecords(r).PutSource(ctx, c.Key, state); err != nil {
				return err
			}
		}
		r.t().Put(c.Key, c)
		return storekit.RecordRepositoryStorage(ctx, change, r, c.Key)
	})
}

func (r repos) Delete(ctx context.Context, key string) error {
	return r.s.Tx(ctx, func(ctx context.Context) error {
		if err := r.s.checkCleanupMutation(ctx, key, false); err != nil {
			return err
		}
		if !r.t().Has(key) {
			return memtx.NotFound("repository", key)
		}
		previous, _ := r.t().Get(key)
		change, err := storekit.PrepareStorageOwnership(ctx, r.s.storage, artapi.StorageOwnership{Repository: key, PreviousProject: previous.ProjectKey})
		if err != nil {
			return err //nolint:wrapcheck // storekit names the accounting boundary
		}
		if err := r.s.VirtualCopies().DeleteRepo(ctx, key); err != nil {
			return fmt.Errorf("remove virtual copies: %w", err)
		}
		if _, err := r.s.RemoteCache().Invalidate(ctx, key, "", false); err != nil {
			return err //nolint:wrapcheck // the remote cache names the operation
		}
		// Capture the remaining total after raw-cache invalidation, before
		// removing configuration. Retained item rows may still exist here.
		if err := storekit.RecordRepositoryStorage(ctx, change, r, key); err != nil {
			return err //nolint:wrapcheck // storekit names the accounting boundary
		}
		r.t().Del(key)
		cleanupRecords(r).barriers().Del(key)
		cleanupRecords(r).repositoryActivity().Del(key)
		cleanupRecords(r).admissions().DeleteWhere(func(_ string, admission storekit.CleanupAdmissionRecord) bool { return admission.Repository == key })
		gitLFSLocks(r).rows().DeleteWhere(func(_ string, v model.GitLFSLock) bool {
			return v.RepoKey == key
		})
		bowerRegistrations(r).rows().
			DeleteWhere(func(_ string, v model.BowerRegistration) bool {
				return v.RepoKey == key
			})
		npmExternals(r).rows().DeleteWhere(func(_ string, v model.NPMExternal) bool { return v.Virtual == key })
		remoteRecords(r).sources().Del(key)
		remoteRecords(r).entries().
			DeleteWhere(func(_ string, e model.RemoteCacheEntry) bool { return e.Token.Key.RepoKey == key })
		return nil
	})
}

func compareRepos(a, b repo.Config) int { return cmp.Compare(a.Key, b.Key) }

func (r repos) List(ctx context.Context, f port.RepoFilter) ([]repo.Config, error) {
	var out []repo.Config
	err := r.s.Do(ctx, func() error {
		out = r.t().All(func(_ string, c repo.Config) bool {
			return (f.Class == "" || c.Class == f.Class) &&
				(f.PackageType == "" || c.PackageType == f.PackageType) &&
				(f.ProjectKey == "" || c.ProjectKey == f.ProjectKey)
		}, compareRepos)
		return nil
	})
	return out, err
}

// keysWhere returns the sorted keys of repositories matching keep.
func (r repos) keysWhere(ctx context.Context, keep func(repo.Config) bool) ([]string, error) {
	var out []string
	err := r.s.Do(ctx, func() error {
		for _, c := range r.t().All(func(_ string, c repo.Config) bool { return keep(c) }, compareRepos) {
			out = append(out, c.Key)
		}
		return nil
	})
	return out, err
}

func (r repos) Including(ctx context.Context, key string) ([]string, error) {
	return r.keysWhere(ctx, func(c repo.Config) bool {
		return c.Class == repo.Virtual && slices.Contains(c.Repositories, key)
	})
}

func (r repos) UsingKeypair(ctx context.Context, name string) ([]string, error) {
	return r.keysWhere(ctx, func(c repo.Config) bool {
		return name != "" && (c.PrimaryKeyPairRef == name || c.SecondaryKeyPairRef == name ||
			c.Class == repo.Virtual && c.KeyPair == name)
	})
}
