package delivery

import (
	"maps"
	"slices"
	"testing"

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
