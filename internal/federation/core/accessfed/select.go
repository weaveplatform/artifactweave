package accessfed

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// IdentityEntity is the access module's name of a federated entity type:
// the spec's lowercase wire name.
func IdentityEntity(e model.FederatedEntity) accessapi.IdentityEntity {
	return accessapi.IdentityEntity(strings.ToLower(string(e)))
}

// FederatedEntity is the model's constant for an access module entity type.
func FederatedEntity(e accessapi.IdentityEntity) model.FederatedEntity {
	return model.FederatedEntity(strings.ToUpper(string(e)))
}

// selector is what one target receives: the entity types it selected and
// the group and permission names its filters pass.
type selector struct {
	types         map[accessapi.IdentityEntity]bool
	groups, perms model.PatternFilter
}

func selectorOf(entities []model.FederatedEntity, groups, perms model.PatternFilter) selector {
	s := selector{types: map[accessapi.IdentityEntity]bool{}, groups: groups, perms: perms}
	for _, e := range entities {
		s.types[IdentityEntity(e)] = true
	}
	return s
}

func selectorOfTarget(t model.AccessFederationTarget) selector {
	return selectorOf(t.Entities, t.GroupFilters, t.PermissionFilters)
}

// admits reports whether the target receives the entity of type e and key.
func (s selector) admits(e accessapi.IdentityEntity, key string) bool {
	switch {
	case !s.types[e]:
		return false
	case e == accessapi.IdentityGroups:
		return s.groups.Matches(key)
	case e == accessapi.IdentityPermissions:
		return s.perms.Matches(key)
	}
	return true
}

// receivesGroup reports whether the group name reaches the target.
func (s selector) receivesGroup(name string) bool { return s.admits(accessapi.IdentityGroups, name) }

// narrow drops from c's payload the references to groups the target does
// not receive: a user's memberships and a project's group members. A group
// name reaches a target only with its group, and a reference to a group the
// target never gets would hold the change there for good.
//
// A permission is sent whole (#2052). 7.x says a permission naming a group
// the target does not define "will fail to federate", not that it arrives
// without that grant, so the target applies it when it holds every group it
// names, its own included, and otherwise holds it pending. Narrowed, it
// differed from the target's own permission of that name (every instance
// seeds Anything granting its own readers), so a target held a conflict
// that never cleared, and force_override replaced that permission with one
// that dropped the target's own grants.
func (s selector) narrow(c accessapi.IdentityChange) accessapi.IdentityChange {
	p := c.Payload
	switch {
	case p.User != nil:
		u := *p.User
		u.Groups = slices.DeleteFunc(slices.Clone(u.Groups), func(g string) bool { return !s.receivesGroup(g) })
		if len(u.Groups) == 0 {
			u.Groups = nil
		}
		p.User = &u
	case p.Project != nil:
		proj := *p.Project
		proj.Members = slices.DeleteFunc(slices.Clone(proj.Members), func(m accessapi.FederatedMember) bool {
			return m.Type == "group" && !s.receivesGroup(m.Name)
		})
		if len(proj.Members) == 0 {
			proj.Members = nil
		}
		p.Project = &proj
	}
	c.Payload = p
	return c
}

// selection is a snapshot's first item: what the target the snapshot was
// taken for selects, so the target's reconcile removes only what the
// source still selects and no longer holds (Discard).
type selection struct {
	Entities          []accessapi.IdentityEntity `json:"entities"`
	GroupFilters      model.PatternFilter        `json:"group_filters,omitzero"`
	PermissionFilters model.PatternFilter        `json:"permission_filters,omitzero"`
	ForceOverride     bool                       `json:"force_override,omitempty"`
}

// selectionKey is the selection item's key. It sorts before every entity
// item's key, which starts with a digit, so the target reads it first.
const selectionKey = "!selection"

// SelectEntries gives peer's target each entry it selects, narrowed, and
// every other entry in its withheld form, which keeps the sequence and
// says nothing: neither an unselected type nor a filtered name reaches it.
func (s Stream) SelectEntries(ctx context.Context, stream, peer string, entries []outbox.OutboxEntry) ([]outbox.OutboxEntry, error) {
	t, ok, err := s.target(ctx, peer)
	if err != nil {
		return nil, err
	}
	sel := selectorOfTarget(t)
	out := make([]outbox.OutboxEntry, 0, len(entries))
	for _, en := range entries {
		var c accessapi.IdentityChange
		if !ok || stream != model.AccessStream || en.EventType != EventChange ||
			json.Unmarshal(en.Payload, &c) != nil || !sel.admits(c.Entity, c.Key) {
			out = append(out, streamsync.Withheld(en))
			continue
		}
		b, err := json.Marshal(sel.narrow(c))
		if err != nil {
			return nil, fmt.Errorf("encode %s %q: %w", c.Entity, c.Key, err)
		}
		en.Payload = b
		out = append(out, en)
	}
	return out, nil
}

// SelectItems gives peer's target the snapshot items it selects, narrowed
// and, when it was registered with force_override, marked to override, and
// the selection item filled with its selection.
func (s Stream) SelectItems(ctx context.Context, stream, peer string, items []model.SnapshotEntry) ([]model.SnapshotEntry, error) {
	t, ok, err := s.target(ctx, peer)
	if err != nil || !ok || stream != model.AccessStream {
		return nil, err
	}
	sel := selectorOfTarget(t)
	out := make([]model.SnapshotEntry, 0, len(items))
	for _, en := range items {
		var (
			b   []byte
			err error
		)
		if en.Key == selectionKey {
			declared := selection{GroupFilters: t.GroupFilters, PermissionFilters: t.PermissionFilters, ForceOverride: t.ForceOverride}
			for _, e := range t.Entities {
				declared.Entities = append(declared.Entities, IdentityEntity(e))
			}
			b, err = json.Marshal(declared)
		} else {
			var w wireChange
			if json.Unmarshal(en.Payload, &w) != nil || !sel.admits(w.Entity, w.Key) {
				continue
			}
			b, err = json.Marshal(wireChange{IdentityChange: sel.narrow(w.IdentityChange), Override: t.ForceOverride})
		}
		if err != nil {
			return nil, fmt.Errorf("encode snapshot item %s: %w", en.Key, err)
		}
		en.Payload = b
		out = append(out, en)
	}
	return out, nil
}

// SnapshotTaken ends the pause of peer's target: the snapshot it is taking
// is the full broadcast that brings it back to this instance's state.
func (s Stream) SnapshotTaken(ctx context.Context, stream, peer string) error {
	t, ok, err := s.target(ctx, peer)
	if err != nil || !ok || stream != model.AccessStream {
		return err
	}
	if err := s.Store.Platform().ResumeAccessTarget(ctx, t.Name, s.now()); err != nil {
		return fmt.Errorf("resume access federation target %s: %w", t.Name, err)
	}
	if t.Paused() {
		s.log().InfoContext(ctx, "access federation target resumed by a full broadcast", "target", t.Name, "peer", peer)
	}
	return nil
}

// entityIndex is e's place in accessapi.IdentityEntities, the order a
// target applies the types in.
func entityIndex(e accessapi.IdentityEntity) int {
	return slices.Index(accessapi.IdentityEntities(), e)
}

// itemKey is a snapshot item's key: the type's place in apply order, the
// type and the entity's key, so that byte order of the keys is apply
// order and, within a type, byte order of the entity keys.
func itemKey(e accessapi.IdentityEntity, key string) string {
	return fmt.Sprintf("%d/%s/%s", entityIndex(e), e, key)
}

// parseItemKey splits an itemKey.
func parseItemKey(k string) (accessapi.IdentityEntity, string, bool) {
	parts := strings.SplitN(k, "/", 3)
	if len(parts) != 3 {
		return "", "", false
	}
	e := accessapi.IdentityEntity(parts[1])
	if !e.Valid() || k != itemKey(e, parts[2]) {
		return "", "", false
	}
	return e, parts[2], true
}
