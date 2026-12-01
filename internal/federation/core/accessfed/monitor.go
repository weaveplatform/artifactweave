package accessfed

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
)

// Tracked is one entity as Grid monitoring sees it on this instance's
// access stream (decision 0025, "Topology and monitoring"): an entity held
// here now, or one whose deletion the stream still holds.
type Tracked struct {
	Entity accessapi.IdentityEntity
	Key    string
	// Seq is the entity's latest entry the stream still holds, and Modified
	// that entry's creation. Seq is 0 when the stream holds none: every
	// recipient acknowledged its last change, which was then pruned, or it
	// has not changed since a target's snapshot carried it.
	Seq      int64
	Modified time.Time
}

// trackedPage is how many entries Tracked reads at a time.
const trackedPage = 500

// Tracked lists every entity the access stream reports on: the federable
// entities self holds, and those whose deletion it still holds, each with
// its latest held entry. The list is in apply order of type, then key.
func (s Stream) Tracked(ctx context.Context, self string) ([]Tracked, error) {
	latest := map[string]Tracked{}
	for after := int64(0); ; {
		entries, err := s.Store.Outbox().Read(ctx, self, model.AccessStream, after, trackedPage)
		if err != nil {
			return nil, fmt.Errorf("read the access stream after %d: %w", after, err)
		}
		for _, e := range entries {
			var c accessapi.IdentityChange
			// An entry that cannot be read names no entity; Apply skips it
			// the same way on a target.
			if e.EventType != EventChange || json.Unmarshal(e.Payload, &c) != nil || !c.Entity.Valid() {
				continue
			}
			latest[itemKey(c.Entity, c.Key)] = Tracked{Entity: c.Entity, Key: c.Key, Seq: e.Seq, Modified: e.Created}
		}
		if len(entries) < trackedPage {
			break
		}
		after = entries[len(entries)-1].Seq
	}
	for _, e := range accessapi.IdentityEntities() {
		all, err := s.all(ctx, e)
		if err != nil {
			return nil, err
		}
		for _, c := range all {
			k := itemKey(e, c.Key)
			if _, ok := latest[k]; !ok {
				latest[k] = Tracked{Entity: e, Key: c.Key}
			}
		}
	}
	out := make([]Tracked, 0, len(latest))
	for _, t := range latest {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b Tracked) int {
		return cmp.Or(entityIndex(a.Entity)-entityIndex(b.Entity), strings.Compare(a.Key, b.Key))
	})
	return out, nil
}

// Admits reports whether target t receives the entity of type e and key:
// it selects the type, and its filters pass a group's or a permission's
// name. Monitoring leaves out the targets an entity never reaches.
func Admits(t model.AccessFederationTarget, e accessapi.IdentityEntity, key string) bool {
	return selectorOfTarget(t).admits(e, key)
}
