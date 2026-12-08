package item

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// GatesAnnotate reports whether a property edit in repoKey that sets keys
// (set) or removes them (remove) could run a BEFORE_PROPERTY_CREATE or
// BEFORE_PROPERTY_DELETE worker, from the gate's in-memory index alone. A
// caller lists the items an edit reaches, and reads their properties, only
// when it does, so an edit no worker selects costs no store query. The
// exemptions are asks's: a server write, a bundle's, a federated member's
// and a settled caller's ask nothing.
func (s *Service) GatesAnnotate(ctx context.Context, repoKey string, set, remove bool) bool {
	return set && s.asks(ctx, artapi.ActionBeforePropertyCreate, repoKey, "") ||
		remove && s.asks(ctx, artapi.ActionBeforePropertyDelete, repoKey, "")
}

// GateAnnotate runs the property before-actions for an edit of it, an item
// of c, before the edit's transaction (baseline rule 13): each key of set
// runs BEFORE_PROPERTY_CREATE, whether it is new or replaced, and each key
// of remove that it holds runs BEFORE_PROPERTY_DELETE; removing a key it
// lacks removes nothing and runs no worker [I]. Keys run in byte order,
// creates first. The first STOP refuses with 403 and asks nothing more;
// WARN messages go to ctx's warning carrier. Only a property edit API asks
// (the storage and metadata APIs, AQL properties.update): changes that are
// part of another action (a deploy's matrix parameters, a copy's
// properties, a restore, a format's own annotations) are that action's to
// gate [I].
func (s *Service) GateAnnotate(
	ctx context.Context, c repo.Config, it model.Item, set model.Properties, remove []string,
) error {
	full := it.FullPath()
	if len(set) > 0 && s.asks(ctx, artapi.ActionBeforePropertyCreate, c.Key, full) {
		for _, key := range slices.Sorted(maps.Keys(set)) {
			values := append([]string{}, set[key]...)
			if err := s.gateProperty(ctx, artapi.ActionBeforePropertyCreate, c, it, key, values); err != nil {
				return err
			}
		}
	}
	if len(remove) == 0 || it.ID == 0 || !s.asks(ctx, artapi.ActionBeforePropertyDelete, c.Key, full) {
		return nil
	}
	held, err := s.Store.Items().Properties(ctx, it.ID)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("item: properties of %s: %w", full, err)
	}
	keys := slices.Clone(remove)
	slices.Sort(keys)
	for _, key := range slices.Compact(keys) {
		if _, ok := held[key]; !ok {
			continue
		}
		if err := s.gateProperty(ctx, artapi.ActionBeforePropertyDelete, c, it, key, nil); err != nil {
			return err
		}
	}
	return nil
}

// gateProperty asks action about key on it: a create sends values, the
// values the edit sets.
func (s *Service) gateProperty(
	ctx context.Context, action string, c repo.Config, it model.Item, key string, values []string,
) error {
	full := it.FullPath()
	_, err := s.before(ctx, action, c, full, func(p kernel.Principal) any {
		size := it.Size
		if it.Folder {
			size = 0
		}
		repoPath := artapi.NewGateRepoPath(c.Key, full, it.Folder)
		name := it.Name
		if full == "" {
			name = ""
		}
		payload := artapi.PropertyPayload{
			Metadata: artapi.UploadMetadata{
				RepoPath:          repoPath,
				ContentLength:     size,
				LastModified:      epochMillis(it.Modified),
				ServletContextURL: artapi.GateClientFrom(ctx).ServletContextURL,
				RepoType:          artapi.GateRepoType(c.Class),
			},
			UserContext: artapi.NewGateUserContext(p),
			ItemInfo: artapi.GateItemInfo{
				RepoPath: repoPath, Name: name,
				Created: epochMillis(it.Created), LastModified: epochMillis(it.Modified),
			},
			Name:  key,
			Class: c.Class,
		}
		if action == artapi.ActionBeforePropertyDelete {
			return payload
		}
		return artapi.PropertyCreatePayload{PropertyPayload: payload, Values: values}
	})
	return err
}

// epochMillis is t in epoch milliseconds; 0 for the zero time, such as a
// repository root's that has no record yet.
func epochMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
