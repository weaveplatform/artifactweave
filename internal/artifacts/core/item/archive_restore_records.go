package item

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func (m archiveRestorer) restoreRecords(ctx context.Context, files []stagedRestoreFile, by string) ([]model.Item, error) {
	at := m.items.now()
	ctx = artifactevents.WithActor(ctx, by)
	inserted := make([]model.Item, 0, len(files))
	for _, f := range files {
		it, err := m.createRestoredItem(ctx, f, by, at)
		if err != nil {
			return nil, err
		}
		inserted = append(inserted, it)
	}
	// Normal item writes acquire item locks before touching hot refs. Sort
	// the latter among ourselves to keep overlapping package restores safe.
	ordered := slices.Clone(files)
	slices.SortStableFunc(ordered, func(a, b stagedRestoreFile) int {
		return strings.Compare(a.record.ColdBlobSHA256, b.record.ColdBlobSHA256)
	})
	for _, f := range ordered {
		if err := f.blob.reference(ctx, m.store.Blobs(), f.record.Item, at); err != nil {
			return nil, err
		}
	}
	for i, f := range files {
		if err := m.indexRestoredItem(ctx, inserted[i], f, by, at); err != nil {
			return nil, err
		}
	}
	return inserted, nil
}

func (m archiveRestorer) createRestoredItem(
	ctx context.Context, f stagedRestoreFile, by string, at time.Time,
) (model.Item, error) {
	it := f.record.Item
	parent, name, _, err := kernel.SplitItemPath(f.target.Path)
	if err != nil {
		return model.Item{}, fmt.Errorf("split restore destination: %w", err)
	}
	if err := m.ensureRestoreParents(ctx, f.target.Repo.Key, parent, by, at); err != nil {
		return model.Item{}, err
	}
	it.ID, it.RepoKey, it.Cached = 0, f.target.Repo.Key, false
	it.Path, it.Name = parent, name
	it.Updated = at
	stored, err := m.store.Items().Create(ctx, it)
	if err != nil {
		return model.Item{}, fmt.Errorf("create restored item %s: %w", f.target.Path, err)
	}
	if err := m.store.Items().SetProperties(ctx, stored.ID, f.record.Properties, at); err != nil {
		return model.Item{}, fmt.Errorf("restore properties of %s: %w", f.target.Path, err)
	}
	if f.record.Stats != (model.ItemStats{}) {
		if err := m.store.Items().PutStats(ctx, stored.ID, f.record.Stats); err != nil {
			return model.Item{}, fmt.Errorf("restore statistics of %s: %w", f.target.Path, err)
		}
	}
	return stored, nil
}

func (m archiveRestorer) ensureRestoreParents(ctx context.Context, repo, parent, by string, at time.Time) error {
	if parent == kernel.RootPath {
		return nil
	}
	items := m.store.Items()
	segments := strings.Split(parent, "/")
	for i := range segments {
		p := strings.Join(segments[:i+1], "/")
		it, err := items.Get(ctx, repo, false, p)
		switch {
		case err == nil && it.Folder:
			continue
		case err == nil:
			return fmt.Errorf("archive restore parent %s is occupied: %w: %w", p, ErrExists, kernel.ErrConflict)
		case !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("check archive restore parent: %w", err)
		}
		// Create, rather than upsert: a racing writer must never be
		// replaced by a folder of an otherwise absent restored file.
		if _, err := items.Create(ctx, model.Item{
			RepoKey: repo, Name: p, Folder: true, Created: at, Modified: at,
			CreatedBy: by, ModifiedBy: by, Updated: at,
		}); err != nil {
			return fmt.Errorf("create archive restore parent: %w", err)
		}
	}
	return nil
}

func (m archiveRestorer) indexRestoredItem(
	ctx context.Context, it model.Item, f stagedRestoreFile, by string, at time.Time,
) error {
	ctx = ownPropertyEvents(ctx, it.ID, by)
	cfg, env := f.target.Repo, f.env
	hooks := m.items.format(cfg.PackageType)
	if err := hooks.Deployed(ctx, env, cfg, it); err != nil {
		return fmt.Errorf("index restored file %s: %w", f.target.Path, err)
	}
	if err := m.items.annotated(ctx, hooks, env, cfg, it, format.Annotation{Set: f.record.Properties, At: at}); err != nil {
		return err
	}
	if err := m.items.emitWritten(ctx, it, by, at); err != nil {
		return err
	}
	if err := m.items.emitPropertyChanges(ctx, it, nil, by, at); err != nil {
		return err
	}
	return m.items.feed(ctx, it, writeOperation(false))
}
