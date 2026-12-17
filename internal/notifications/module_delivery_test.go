package notifications_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

type topics struct {
	names []string
	err   error
}

func (b *topics) Subscribe(topic, consumer string, _ events.Handler) error {
	if consumer != delivery.Consumer {
		return errors.New("wrong consumer")
	}
	b.names = append(b.names, topic)
	return b.err
}

func TestUnitNotificationsDeliveryLifecycle(t *testing.T) {
	st := inmem.New()
	m, err := notifications.New(notifications.Deps{
		Store: st, Instance: st, Work: st, Revocation: revocation.Off(), ServiceURL: "https://aw.example",
		Delivery: notifications.Delivery{RetryWait: time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	bus := &topics{}
	if err := m.Subscribe(bus); err != nil || len(bus.names) != len(delivery.Topics()) {
		t.Fatalf("subscribed %v, %v", bus.names, err)
	}
	if err := m.Subscribe(&topics{err: errors.New("frozen")}); err == nil {
		t.Fatal("a refused subscription passed")
	}
	m.Start(t.Context())
	m.Start(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := m.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	m.Close()
	m.Close()

	// The test delivery reads the instance id from the store: it fails on
	// the private receiver address, not on a missing origin.
	err = m.Subscriptions().Tester.Test(t.Context(), model.WebhookSubscription{
		Domain: model.DomainUser, EventTypes: []string{"locked"},
		Handlers: []model.WebhookHandler{{Type: model.HandlerWebhook, URL: "http://127.0.0.1:1/hook"}},
	}, outbox.Actor{System: true})
	var failure *delivery.TestFailure
	if !errors.As(err, &failure) || failure.Reason != "target address refused" {
		t.Fatalf("test delivery: %v", err)
	}
}

func TestUnitNotificationsWithoutAQueueDeliversNothing(t *testing.T) {
	m, err := notifications.New(notifications.Deps{Store: inmem.New()})
	if err != nil {
		t.Fatal(err)
	}
	bus := &topics{}
	if err := m.Subscribe(bus); err != nil || len(bus.names) != 0 {
		t.Fatalf("subscribed %v, %v", bus.names, err)
	}
	m.Start(t.Context())
	if err := m.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.Close()
	var nilModule *notifications.Module
	nilModule.Close()
	err = m.Subscriptions().Tester.Test(t.Context(), model.WebhookSubscription{
		Handlers: []model.WebhookHandler{{Type: model.HandlerWebhook, URL: "https://h.example"}},
	}, outbox.Actor{})
	if !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a module without an instance store built an origin: %v", err)
	}
}
