package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// testWebhookPending covers the events a subscription owes (OBS-02 #1767):
// oldest first, owed once per delivery key, removed with the subscription.
func testWebhookPending(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Webhooks()
	storekit.Must(t, ws.Create(ctx, model.WebhookSubscription{Key: "a", Domain: model.DomainArtifact}))
	storekit.Must(t, ws.Create(ctx, model.WebhookSubscription{Key: "b", Domain: model.DomainArtifact}))
	owe := func(key, delivery string) bool {
		return storekit.Get[bool](t)(ws.AddPending(ctx, model.PendingDelivery{
			WebhookKey: key, DeliveryKey: delivery, EventID: "E" + delivery, Created: storekit.At(1),
			Event: []byte(`{"domain":"artifact"}`),
		}))
	}
	_, err := ws.AddPending(ctx, model.PendingDelivery{WebhookKey: "nope", DeliveryKey: "d"})
	storekit.WantErr(t, err, kernel.ErrNotFound)
	if !owe("a", "d1") || !owe("a", "d2") || !owe("b", "d1") {
		t.Fatal("a new event was not owed")
	}
	if owe("a", "d1") {
		t.Fatal("a redelivered event was owed twice")
	}
	first := storekit.Get[model.PendingDelivery](t)(ws.NextPending(ctx, "a"))
	storekit.Same(t, "oldest first", model.PendingDelivery{
		ID: first.ID, WebhookKey: "a", DeliveryKey: "d1", EventID: "Ed1", Created: storekit.At(1),
		Event: []byte(`{"domain":"artifact"}`),
	}, first)
	first.Started, first.Attempts, first.Errors = storekit.At(2), 2, []string{"e1", "e2"}
	first.EventID = "ignored"
	storekit.Must(t, ws.UpdatePending(ctx, first))
	got := storekit.Get[model.PendingDelivery](t)(ws.NextPending(ctx, "a"))
	if got.Attempts != 2 || !got.Started.Equal(storekit.At(2).Truncate(time.Microsecond)) || len(got.Errors) != 2 || got.EventID != "Ed1" {
		t.Fatalf("after update %+v", got)
	}
	storekit.Must(t, ws.DeletePending(ctx, first.ID))
	storekit.WantErr(t, ws.DeletePending(ctx, first.ID), kernel.ErrNotFound)
	storekit.WantErr(t, ws.UpdatePending(ctx, first), kernel.ErrNotFound)
	if next := storekit.Get[model.PendingDelivery](t)(ws.NextPending(ctx, "a")); next.DeliveryKey != "d2" {
		t.Fatalf("next %+v", next)
	}
	storekit.Must(t, ws.Delete(ctx, "a"))
	_, err = ws.NextPending(ctx, "a")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	if next := storekit.Get[model.PendingDelivery](t)(ws.NextPending(ctx, "b")); next.DeliveryKey != "d1" {
		t.Fatalf("another subscription's event %+v", next)
	}
}

// testWebhookRecords covers the troubleshooting record's own columns, the
// project read through its subscription, the oldest-first page after an
// id, and the trim to the newest records.
func testWebhookRecords(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Webhooks()
	storekit.Must(t, ws.Create(ctx, model.WebhookSubscription{Key: "p", ProjectKey: "proj", Domain: model.DomainBuild}))
	rec := model.WebhookDelivery{
		WebhookKey: "p", Domain: model.DomainBuild, EventID: "E", EventType: "uploaded", AttemptedAt: storekit.At(1),
		Status: 500, Errors: []string{"error executing webhook: unexpected HTTP response status"},
		Request: []byte(`{"url":"https://h"}`), Event: []byte(`{"id":"E"}`),
	}
	ids := make([]int64, 0, 4)
	for range 4 {
		ids = append(ids, storekit.Get[model.WebhookDelivery](t)(ws.AddDelivery(ctx, rec)).ID)
	}
	page := storekit.Get[[]model.WebhookDelivery](t)(ws.Deliveries(ctx, port.DeliveryFilter{AfterID: ids[0], Oldest: true, Limit: 2}))
	if len(page) != 2 || page[0].ID != ids[1] || page[1].ID != ids[2] {
		t.Fatalf("page after %d: %+v", ids[0], page)
	}
	want := rec
	want.ID, want.ProjectKey = ids[1], "proj"
	storekit.Same(t, "record", want, page[0])
	if n := storekit.Get[int64](t)(ws.TrimDeliveries(ctx, 10)); n != 0 {
		t.Fatalf("trim of a short store removed %d", n)
	}
	if n := storekit.Get[int64](t)(ws.TrimDeliveries(ctx, 1)); n != 3 {
		t.Fatalf("trim removed %d, want 3", n)
	}
	left := storekit.Get[[]model.WebhookDelivery](t)(ws.Deliveries(ctx, port.DeliveryFilter{}))
	if len(left) != 1 || left[0].ID != ids[3] {
		t.Fatalf("after trim %+v", left)
	}
}
