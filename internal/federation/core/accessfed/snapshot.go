package accessfed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// SnapshotItems lists this instance's identity for a full broadcast
// (decision 0021, Full sync): the selection item first, then every
// federable entity as an upsert, a type at a time in apply order, each
// type in byte order of key. SelectItems then fills the selection and
// keeps what the receiving target selects. The items carry the time the
// snapshot is taken: the target reconciles every one (the snapshot is
// authoritative), and applying an entity it already holds changes nothing.
//
// The access module lists a type in its store's order, so each call reads
// the types it reaches whole and sorts them; identity is small beside
// repository content, and the engine copies the snapshot once.
func (s Stream) SnapshotItems(ctx context.Context, self, stream, after string, limit int) ([]model.SnapshotEntry, error) {
	if stream != model.AccessStream || limit <= 0 {
		return nil, nil
	}
	stamp := outbox.HLC{Wall: s.now().UnixMilli()}
	var out []model.SnapshotEntry
	if after < selectionKey {
		out = append(out, model.SnapshotEntry{Key: selectionKey, Time: stamp, Origin: self, Payload: []byte("{}")})
	}
	for _, e := range accessapi.IdentityEntities() {
		if len(out) >= limit {
			break
		}
		// A type whose every key sorts at or before after was listed.
		if prefix := itemKey(e, ""); after > prefix && !strings.HasPrefix(after, prefix) {
			continue
		}
		all, err := s.all(ctx, e)
		if err != nil {
			return nil, err
		}
		for _, c := range all {
			k := itemKey(e, c.Key)
			if k <= after {
				continue
			}
			b, err := json.Marshal(wireChange{IdentityChange: c})
			if err != nil {
				return nil, fmt.Errorf("encode %s %q: %w", e, c.Key, err)
			}
			out = append(out, model.SnapshotEntry{Key: k, Time: stamp, Origin: self, Payload: b})
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// all is every entity of type e here, in byte order of key.
func (s Stream) all(ctx context.Context, e accessapi.IdentityEntity) ([]accessapi.IdentityChange, error) {
	var (
		out    []accessapi.IdentityChange
		cursor string
	)
	for {
		page, next, err := s.Identity.Snapshot(ctx, e, cursor, kernel.MaxLimit)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", e, err)
		}
		out = append(out, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	slices.SortFunc(out, func(a, b accessapi.IdentityChange) int { return strings.Compare(a.Key, b.Key) })
	return slices.CompactFunc(out, func(a, b accessapi.IdentityChange) bool { return a.Key == b.Key }), nil
}

// AuthoritativeSnapshot makes every full sync of the access stream on a
// target forced: the source wins (decision 0025), so the target takes
// every item of the snapshot and removes what the source no longer holds.
func (Stream) AuthoritativeSnapshot(_ context.Context, stream string) (bool, error) {
	return stream == model.AccessStream, nil
}

// LocalItems lists, for the forced diff, the entities here that came from
// origin and the changes held from it, under their item keys and with no
// time, so no snapshot item matches one and each is reconciled. The
// target's own entities are not listed, so a broadcast never removes them.
func (s Stream) LocalItems(ctx context.Context, origin, stream, after string, limit int) ([]model.SnapshotEntry, error) {
	if stream != model.AccessStream {
		return nil, nil
	}
	var keys []string
	for _, e := range accessapi.IdentityEntities() {
		owned, err := s.Identity.Keys(ctx, origin, e)
		if err != nil {
			return nil, fmt.Errorf("%s from %s: %w", e, origin, err)
		}
		for _, k := range owned {
			keys = append(keys, itemKey(e, k))
		}
	}
	held, err := s.Store.Platform().HeldIdentityChanges(ctx, origin)
	if err != nil {
		return nil, fmt.Errorf("changes held from %s: %w", origin, err)
	}
	for _, h := range held {
		keys = append(keys, itemKey(accessapi.IdentityEntity(h.Entity), h.Key))
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	out := make([]model.SnapshotEntry, 0, limit)
	for _, k := range keys {
		if k <= after {
			continue
		}
		if len(out) == limit {
			break
		}
		out = append(out, model.SnapshotEntry{Key: k, Origin: origin})
	}
	return out, nil
}

// Reconcile applies one snapshot item from origin: the selection is
// recorded as origin's, for Discard; an entity applies as a stream change
// does, overriding when the source says its target was registered with
// force_override.
func (s Stream) Reconcile(ctx context.Context, origin, stream string, en model.SnapshotEntry, _ bool) error {
	if stream != model.AccessStream {
		return nil
	}
	if en.Key == selectionKey {
		var sel selection
		if err := json.Unmarshal(en.Payload, &sel); err != nil {
			s.log().WarnContext(ctx, "access snapshot selection skipped: unreadable", "origin", origin)
			return nil
		}
		src := model.AccessFederationSource{
			Origin: origin, GroupFilters: sel.GroupFilters, PermissionFilters: sel.PermissionFilters,
			ForceOverride: sel.ForceOverride, BroadcastAt: s.now(),
		}
		for _, e := range sel.Entities {
			src.Entities = append(src.Entities, FederatedEntity(e))
		}
		if err := s.Store.Platform().PutAccessSource(ctx, src); err != nil {
			return fmt.Errorf("record access federation source %s: %w", origin, err)
		}
		return nil
	}
	var w wireChange
	if err := json.Unmarshal(en.Payload, &w); err != nil {
		s.log().WarnContext(ctx, "access snapshot item skipped: unreadable payload", "origin", origin, "key", en.Key)
		return nil
	}
	return s.apply(ctx, origin, w.IdentityChange, w.Override)
}

// Discard removes origin's entity that origin's snapshot no longer holds:
// origin deleted it while this instance was not receiving. An entity of a
// type or name origin's selection leaves out is kept, since origin no
// longer sends it rather than having deleted it. A change held for it
// goes either way.
func (s Stream) Discard(ctx context.Context, origin, stream, key string) error {
	e, k, ok := parseItemKey(key)
	if stream != model.AccessStream || !ok {
		return nil
	}
	if err := s.release(ctx, origin, e, k); err != nil {
		return err
	}
	src, err := s.Store.Platform().AccessSource(ctx, origin)
	switch {
	case err == nil:
		if !selectorOf(src.Entities, src.GroupFilters, src.PermissionFilters).admits(e, k) {
			return nil
		}
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("access federation source %s: %w", origin, err)
	}
	err = s.Identity.Apply(ctx, accessapi.IdentityApply{
		Origin: origin, Change: accessapi.IdentityChange{Entity: e, Key: k, Operation: accessapi.IdentityDelete},
	})
	switch {
	case errors.Is(err, kernel.ErrConflict), errors.Is(err, kernel.ErrInvalid):
		// Still in use here, say an environment a project of this
		// instance's names: kept, as the broadcast cannot remove it.
		s.log().WarnContext(ctx, "access federation entity kept: it cannot be removed",
			"origin", origin, "entity", e, "key", k, "error", err)
	case err != nil:
		return fmt.Errorf("remove %s %q from %s: %w", e, k, origin, err)
	}
	return nil
}
