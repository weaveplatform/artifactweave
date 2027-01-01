package bundlev2

import (
	"context"
	"errors"
	"fmt"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// PurgeKind is the periodic work item that purges deleted versions older
// than the retention.
const PurgeKind = "releases.purge-deleted-bundles-v2"

// PurgeInterval is how often the purge runs.
const PurgeInterval = time.Hour

// purgeBatch is how many deleted versions one read of a purge takes.
const purgeBatch = 100

// Purger forgets the deleted versions that were kept for longer than the
// retention and releases the content each held, after which a restore of
// one answers that nothing is there to restore.
type Purger struct {
	Store port.Store
	Items artifactsapi.BundleItems
	// Policies gives the retention: the trash can's, in days, whether or
	// not the trash can is on (decision 81).
	Policies artifactsapi.StoragePolicies
	// Now is the clock a deletion's age is read from; nil means time.Now.
	Now func() time.Time
}

// Run is one pass: every deleted version deleted a retention or longer ago
// is removed, each in a transaction of its own, so a pass that is
// interrupted has purged whole entries and the next one takes the rest. A
// retention of zero purges everything there is.
func (p Purger) Run(ctx context.Context) error {
	policy, err := p.Policies.Current(ctx)
	if err != nil {
		return fmt.Errorf("read the retention of deleted release bundles: %w", err)
	}
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	cutoff := now.Add(-time.Duration(policy.TrashRetentionDays) * 24 * time.Hour)
	// An entry that is skipped stays in the store, so the next read would
	// return it again: the pass ends when a read brings nothing it has not
	// seen.
	seen := map[model.VersionKey]bool{}
	for {
		due, err := p.Store.DeletedVersions().Before(ctx, cutoff, purgeBatch+len(seen))
		if err != nil {
			return fmt.Errorf("list the deleted release bundles to purge: %w", err)
		}
		fresh := 0
		for _, d := range due {
			k := d.Version.Key
			if seen[k] {
				continue
			}
			fresh++
			purged, err := p.purge(ctx, k, cutoff)
			if err != nil {
				return err
			}
			if !purged {
				seen[k] = true
			}
		}
		if fresh == 0 {
			return nil
		}
	}
}

// purge removes the deleted version of k and releases its holds, unless it
// is no longer there, was replaced by a newer deletion, or is being
// restored: a version that a restore made is STARTED until its files are
// back, and reads them through these holds.
func (p Purger) purge(ctx context.Context, k model.VersionKey, cutoff time.Time) (bool, error) {
	purged := false
	err := p.Store.Tx(ctx, func(ctx context.Context) error {
		purged = false
		live, err := p.Store.Versions().GetForUpdate(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return fmt.Errorf("read release bundle %s: %w", k, err)
		case live.Status == model.VersionStarted:
			return nil
		}
		d, err := p.Store.DeletedVersions().Get(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("read the deleted release bundle %s: %w", k, err)
		case d.DeletedAt.After(model.Millis(cutoff)):
			return nil
		}
		if err := release(ctx, p.Items, d); err != nil {
			return err
		}
		if err := p.Store.DeletedVersions().Remove(ctx, k); err != nil {
			return fmt.Errorf("forget the deleted release bundle %s: %w", k, err)
		}
		purged = true
		return nil
	})
	return purged, err //nolint:wrapcheck // the callback names its failures
}

// ForgetRepository removes what the module keeps of the storing repository
// key, which is being deleted or made anew, inside the transaction in ctx:
// the holds of its deleted versions are released, so their content can be
// collected, and its deleted versions, its versions and their files and
// promotions are forgotten. The items of the repository are the artifacts
// module's to remove. Without this a repository made again under the key
// would show the old versions with no file behind them, and the held
// content would never be freed. items may be nil, when nothing was held.
func ForgetRepository(ctx context.Context, store port.Store, items artifactsapi.BundleItems, key string) error {
	for offset := 0; items != nil; {
		page, total, err := store.DeletedVersions().List(ctx, key, "", false, port.Window{Offset: offset, Limit: purgeBatch})
		if err != nil {
			return fmt.Errorf("list the deleted release bundles of %s: %w", key, err)
		}
		for _, d := range page {
			if err := release(ctx, items, d); err != nil {
				return err
			}
		}
		offset += len(page)
		if len(page) == 0 || offset >= total {
			break
		}
	}
	if err := store.DeletedVersions().ForgetRepository(ctx, key); err != nil {
		return fmt.Errorf("forget the deleted release bundles of %s: %w", key, err)
	}
	if err := store.Versions().ForgetRepository(ctx, key); err != nil {
		return fmt.Errorf("forget the release bundles of %s: %w", key, err)
	}
	return nil
}

// FollowProject gives the versions of the storing repository key the
// project the repository has now, inside the transaction in ctx that
// changed it: their events go to that project, as the rights on them are
// already judged by it. A deleted version takes the project when it is
// restored. A repository that is not there changes nothing.
func FollowProject(ctx context.Context, store port.Store, repositories RepositoryReader, key string) error {
	c, err := repositories.Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("storing repository %s: %w", key, err)
	}
	if err := store.Versions().SetProject(ctx, key, c.ProjectKey); err != nil {
		return fmt.Errorf("project of the release bundles of %s: %w", key, err)
	}
	return nil
}

// inProject returns v in the project its storing repository has now. A
// transaction that records a version asks it, since the repository may
// have moved after the request read it, and the move changed only the
// versions that were recorded by then.
func (s Service) inProject(ctx context.Context, v model.Version) (model.Version, error) {
	if s.Repositories == nil {
		return v, nil
	}
	c, err := s.Repositories.Get(ctx, v.Key.Repository)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return v, nil
	case err != nil:
		return v, fmt.Errorf("storing repository %s: %w", v.Key.Repository, err)
	}
	v.ProjectKey = c.ProjectKey
	return v, nil
}
