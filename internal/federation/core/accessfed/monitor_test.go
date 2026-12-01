package accessfed_test

import (
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// tracked is n's report by entity key, with each one's delivery to peer.
func (n *node) tracked(peer string) map[string]outbox.Delivery {
	n.t.Helper()
	all, err := n.kind.Tracked(n.t.Context(), n.id)
	if err != nil {
		n.t.Fatal(err)
	}
	c, _ := n.store.Outbox().Cursor(n.t.Context(), peer, model.AccessStream)
	out := map[string]outbox.Delivery{}
	for _, tr := range all {
		d := outbox.DeliveryAcknowledged
		if tr.Seq > 0 {
			d = c.Of(tr.Seq)
		}
		out[string(tr.Entity)+"/"+tr.Key] = d
	}
	return out
}

// TestUnitAccessStreamTrackedFollowsDelivery reports every entity the
// source holds or still holds a deletion of, with its latest entry, and
// that entry's delivery as the engine records it: queued before the push,
// acknowledged after, failed while the target is down (the batch was
// sent first, so SentSeq covers it), and an entity whose acknowledged
// entries were pruned keeps no sequence.
func TestUnitAccessStreamTrackedFollowsDelivery(t *testing.T) {
	w, src, dst := twoNodes(t)
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()})
	w.settle(t)
	src.write(group("devs"))
	src.write(user("ana", "devs"))
	// An entry of another event type names no entity.
	if _, err := src.store.Outbox().Append(t.Context(), outbox.OutboxEntry{
		Origin: src.id, Stream: model.AccessStream, EventType: "other", Payload: []byte(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	if got := src.tracked(dst.id); got["groups/devs"] != outbox.DeliveryQueued || got["users/ana"] != outbox.DeliveryQueued || len(got) != 2 {
		t.Fatalf("before the push: %v", got)
	}
	w.settle(t)
	if got := src.tracked(dst.id); got["groups/devs"] != outbox.DeliveryAcknowledged || got["users/ana"] != outbox.DeliveryAcknowledged {
		t.Fatalf("after the push: %v", got)
	}

	w.mu.Lock()
	w.down[dst.id] = true
	w.mu.Unlock()
	src.write(del(user("ana")))
	src.run(streamsync.SendKind)
	c, err := src.store.Outbox().Cursor(t.Context(), dst.id, model.AccessStream)
	if err != nil {
		t.Fatal(err)
	}
	if c.SentSeq <= c.AckedSeq || c.LastError == "" {
		t.Fatalf("a failed push: %+v", c)
	}
	if got := src.tracked(dst.id); got["users/ana"] != outbox.DeliveryFailed || got["groups/devs"] != outbox.DeliveryAcknowledged {
		t.Fatalf("target down: %v", got)
	}

	w.mu.Lock()
	w.down[dst.id] = false
	w.mu.Unlock()
	// The failed push used up its attempts; the sweep starts it again.
	if err := src.engine.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if err := src.engine.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	all, err := src.kind.Tracked(t.Context(), src.id)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Entity != accessapi.IdentityGroups || all[0].Seq != 0 || !all[0].Modified.IsZero() {
		t.Errorf("after the prune: %+v", all)
	}
}

func TestUnitAccessFederationAdmits(t *testing.T) {
	target := model.AccessFederationTarget{
		Entities:     []model.FederatedEntity{model.EntityGroups},
		GroupFilters: model.PatternFilter{Include: []string{"dev*"}},
	}
	if !accessfed.Admits(target, accessapi.IdentityGroups, "devs") ||
		accessfed.Admits(target, accessapi.IdentityGroups, "ops") ||
		accessfed.Admits(target, accessapi.IdentityUsers, "ana") {
		t.Error("Admits does not follow the target's selection")
	}
}
