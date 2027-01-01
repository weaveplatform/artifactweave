package item

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Restore recreates a trashed item at t.Path with its recorded content,
// times and properties, creating missing parent folders, and runs the
// format's hooks as a deploy does. Call it inside a transaction that also
// removes the trash entry: a trashed file still holds its blob reference,
// which the restored item takes over, so no reference is taken here. A file
// it replaces releases its own reference, as an overwrite by deploy does; a
// folder already at the path keeps its content and gains the recorded
// properties. A folder in the way of a file, or a file in the way of a
// folder, is ErrConflict. Every restored item also carries
// PropTrashOriginalRepository and PropTrashRestoredTime. It runs inside
// its caller's transaction, so it asks no worker: the caller runs
// GateCreate for each item before that transaction opens (HOOK-03).
func (s *Service) Restore(
	ctx context.Context,
	t Target,
	rec model.TrashRecord,
	by string,
) (model.Item, error) {
	if err := s.EdgeGate(ctx, t.Repo, t.Cached); err != nil {
		return model.Item{}, err
	}
	if err := s.EvidenceGate(ctx, t.Repo, t.Cached, t.Path); err != nil {
		return model.Item{}, err
	}
	var restored model.Item
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		ctx = artifactevents.WithActor(ctx, by)
		if _, err := s.invalidateCache(ctx, t, by); err != nil {
			return err
		}
		var err error
		restored, err = s.restoreRecord(ctx, t, rec, by)
		return err
	})
	return restored, err //nolint:wrapcheck // transaction owns errors
}

// RestoreRoot gives the root of c the properties props, which the root of a
// deleted repository had, inside the transaction that restores the
// repository's content. A property the root has keeps its values: the
// repository was configured since, and what it was given then is newer. The
// trash can's own trash.* properties are left out. It sets nothing on any
// item below the root (RTDEV-84660).
func (s *Service) RestoreRoot(ctx context.Context, c repo.Config, props model.Properties, by string) error {
	if err := s.EdgeGate(ctx, c, false); err != nil {
		return err
	}
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the transaction returns ours
		ctx = artifactevents.WithActor(ctx, by)
		root, err := s.EnsureRoot(ctx, Target{Repo: c}, by)
		if err != nil {
			return err
		}
		has, err := s.Store.Items().Properties(ctx, root.ID)
		if err != nil {
			return fmt.Errorf("item: properties of the root of %s: %w", c.Key, err)
		}
		set := maps.Clone(props)
		maps.DeleteFunc(set, func(k string, _ []string) bool {
			_, owned := has[k]
			return owned || strings.HasPrefix(k, "trash.")
		})
		if len(set) == 0 {
			return nil
		}
		return s.annotate(ctx, c, root, set, nil, false)
	})
}

func (s *Service) restoreRecord(
	ctx context.Context,
	t Target,
	rec model.TrashRecord,
	by string,
) (model.Item, error) {
	full := strings.Trim(t.Path, "/")
	if full == "" {
		return model.Item{}, fmt.Errorf("%w: restore needs a path", kernel.ErrInvalidItemPath)
	}
	now := s.now()
	rec.Properties = restoredProperties(rec, now)
	if err := s.ensureFolders(ctx, t, path.Dir(full), by, now); err != nil {
		return model.Item{}, err
	}
	items := s.Store.Items()
	old, err := items.Get(ctx, t.Repo.Key, t.Cached, full)
	exists := err == nil
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return model.Item{}, fmt.Errorf("item: get %s: %w", full, err)
	}
	if exists && old.Folder != rec.Item.Folder {
		return model.Item{}, fmt.Errorf("%w: %s is in the way", ErrConflict, full)
	}
	if exists && old.Folder {
		// A folder recreated since the delete keeps its content and its own
		// properties; the recorded ones, and the restore's own, are added.
		if err := s.annotate(ctx, t.Repo, old, rec.Properties, nil, false); err != nil {
			return model.Item{}, err
		}
		return old, nil
	}
	if exists {
		// A restore over a promoted file replaces it as a deploy does.
		if err := s.protectWrite(ctx, t, full); err != nil {
			return model.Item{}, err
		}
	}
	it := rec.Item
	it.ID, it.RepoKey, it.Cached, it.Path, it.Name = 0, t.Repo.Key, t.Cached, "", full
	stored, err := items.Put(ctx, it)
	if err != nil {
		return model.Item{}, fmt.Errorf("item: put %s: %w", full, err)
	}
	before, err := s.propertySnapshot(ctx, stored)
	if err != nil {
		return model.Item{}, err
	}
	if exists && old.Actual.SHA256 != "" {
		if _, err := s.Store.Blobs().Unref(ctx, old.Actual.SHA256, 1); err != nil {
			return model.Item{}, fmt.Errorf("item: release replaced blob: %w", err)
		}
	}
	if err := items.SetProperties(ctx, stored.ID, rec.Properties, now); err != nil {
		return model.Item{}, fmt.Errorf("item: properties of %s: %w", full, err)
	}
	ctx = ownPropertyEvents(ctx, stored.ID, by)
	hooks, env := s.format(t.Repo.PackageType), s.env()
	if !stored.Folder {
		if err := hooks.Deployed(ctx, env, t.Repo, stored); err != nil {
			return model.Item{}, err //nolint:wrapcheck // the format's own error
		}
	}
	if err := s.annotated(ctx, hooks, env, t.Repo, stored,
		format.Annotation{Set: rec.Properties, At: now}); err != nil {
		return model.Item{}, err
	}
	if !stored.Folder {
		if err := s.emitWritten(ctx, stored, by, now); err != nil {
			return model.Item{}, err
		}
	}
	if err := s.emitPropertyChanges(ctx, stored, before, by, now); err != nil {
		return model.Item{}, err
	}
	if err := s.feed(ctx, stored, writeOperation(exists)); err != nil {
		return model.Item{}, err
	}
	return stored, nil
}

// The properties a restore sets on every item it brings back. 7.x lists both
// on restored items (RTFACT-29810); their values are 6.20's: the key of the
// repository the item was deleted from, and the restore's time in Unix
// milliseconds (TrashService, TrashInterceptor.afterMove).
const (
	PropTrashOriginalRepository = "trash.originalRepository"
	PropTrashRestoredTime       = "trash.restoredTime"
)

// restoredProperties is rec's properties with the restore's own two. It is
// a copy: rec's map belongs to the trash entry the caller holds.
func restoredProperties(rec model.TrashRecord, at time.Time) model.Properties {
	props := make(model.Properties, len(rec.Properties)+2)
	maps.Copy(props, rec.Properties)
	// A restored item deleted and restored again keeps one restore time, the
	// latest, rather than gathering one value per restore.
	props[PropTrashOriginalRepository] = []string{rec.Item.RepoKey}
	props[PropTrashRestoredTime] = []string{strconv.FormatInt(at.UnixMilli(), 10)}
	return props
}
