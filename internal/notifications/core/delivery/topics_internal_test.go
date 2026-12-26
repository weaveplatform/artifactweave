package delivery

import (
	"maps"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
)

// TestUnitEveryTopicDeliversAnAcceptedPair holds topics to the model: a
// topic whose domain and event type no subscription can name would deliver
// events no webhook ever receives, and nothing else would fail.
func TestUnitEveryTopicDeliversAnAcceptedPair(t *testing.T) {
	for _, name := range slices.Sorted(maps.Keys(topics)) {
		tp := topics[name]
		types := model.WebhookEventTypes(tp.domain)
		// A domain without a type list accepts any event name.
		if types != nil && !slices.Contains(types, tp.eventType) {
			t.Errorf("topic %s delivers %s/%s, which the model does not accept", name, tp.domain, tp.eventType)
		}
		if !slices.Contains(model.WebhookDomains(), tp.domain) {
			t.Errorf("topic %s delivers domain %s, which the model does not list", name, tp.domain)
		}
	}
}

// TestUnitIdentityLifecycleTopicsAreInternal: a user's deactivation,
// reactivation and deletion, and a group's change, are module events for
// later consumers and not webhook event types (research 45, SR-47 and
// SR-50; P22 ruling R12), so no topic delivers them and FactsOf passes them
// over.
func TestUnitIdentityLifecycleTopicsAreInternal(t *testing.T) {
	for _, name := range []string{accessapi.UserDeactivated, accessapi.UserReactivated, accessapi.UserDeleted, accessapi.GroupChanged} {
		if _, ok, err := FactsOf(name, []byte(`{"version":1,"outcome":"committed","user":"alice"}`), time.Unix(1, 0)); ok || err != nil {
			t.Errorf("FactsOf(%s) = %v, %v; want no delivery", name, ok, err)
		}
		if slices.Contains(Topics(), name) {
			t.Errorf("Topics lists %s", name)
		}
	}
	// The control: the one user topic that is a webhook event type.
	if !slices.Contains(Topics(), accessapi.UserLocked) {
		t.Errorf("Topics does not list %s", accessapi.UserLocked)
	}
}
