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
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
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

// brokenIdentity fails every read of the instance identity.
type brokenIdentity struct{ instance.InstanceStore }

func (brokenIdentity) ID(context.Context) (string, error) {
	return "", errors.New("identity unreadable")
}

type brokenInstance struct{}

func (brokenInstance) Instance() instance.InstanceStore { return brokenIdentity{} }

// The payload identity comes from Deps.InstanceID when it is set, so no
// store is read, and an unreadable identity fails the test delivery
// before any request rather than sending a payload without a source.
func TestUnitNotificationsDeliveryOrigin(t *testing.T) {
	sample := model.WebhookSubscription{
		Domain: model.DomainUser, EventTypes: []string{"locked"},
		Handlers: []model.WebhookHandler{{Type: model.HandlerWebhook, URL: "http://127.0.0.1:1/hook"}},
	}
	for name, c := range map[string]struct {
		deps    notifications.Deps
		refused bool
	}{
		"configured id":       {notifications.Deps{InstanceID: "jfrt@configured", Instance: brokenInstance{}}, true},
		"unreadable identity": {notifications.Deps{Instance: brokenInstance{}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c.deps.Store, c.deps.Revocation = inmem.New(), revocation.Off()
			m, err := notifications.New(c.deps)
			if err != nil {
				t.Fatal(err)
			}
			err = m.Subscriptions().Tester.Test(t.Context(), sample, outbox.Actor{System: true})
			var failure *delivery.TestFailure
			if refused := errors.As(err, &failure) && failure.Reason == "target address refused"; err == nil || refused != c.refused {
				t.Fatalf("test delivery: %v", err)
			}
		})
	}
}

// A zero retry wait is the documented 10 seconds, so the queue is built,
// and a configured troubleshooting switch reaches administration.
func TestUnitNotificationsDefaultsTheRetryWait(t *testing.T) {
	st := inmem.New()
	m, err := notifications.New(notifications.Deps{
		Store: st, Work: st, Instance: st, Revocation: revocation.Off(),
		Delivery: notifications.Delivery{TroubleshootingEnabled: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Subscriptions().Troubleshooting {
		t.Error("the troubleshooting switch did not reach administration")
	}
	bus := &topics{}
	if err := m.Subscribe(bus); err != nil || len(bus.names) == 0 {
		t.Fatalf("a module with a queue subscribed %v, %v", bus.names, err)
	}
	if off, _ := notifications.New(notifications.Deps{Store: st}); off.Subscriptions().Troubleshooting {
		t.Error("troubleshooting is on by default")
	}
}

// A run that fails before any receiver is tried, here on a payload identity
// that cannot be built, is retried after webhooks.retry_wait as configured:
// the wait is fixed, not the queue's growing default.
func TestUnitNotificationsRetriesAFailedRunAfterTheConfiguredWait(t *testing.T) {
	const wait = 7 * time.Minute
	st := inmem.New()
	m, err := notifications.New(notifications.Deps{
		Store: st, Work: st, Revocation: revocation.Off(), Delivery: notifications.Delivery{RetryWait: wait},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The queue keeps microseconds: a finer start would make a retry recorded in
	// the same microsecond look shorter than the wait.
	before := time.Now().Truncate(time.Microsecond)
	if err := st.WorkQueue().Enqueue(t.Context(), delivery.Kind, "hook", nil, before); err != nil {
		t.Fatal(err)
	}
	m.Start(t.Context())
	defer m.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		item, err := st.WorkQueue().Get(ctx, delivery.Kind, "hook")
		if err != nil {
			t.Fatal(err)
		}
		if item.Attempts > 0 && item.LastError != "" {
			if until := item.NotBefore.Sub(before); until < wait || until > wait+time.Minute {
				t.Fatalf("retry in %v after %q; want the configured %v", until, item.LastError, wait)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the failed run was never recorded: %+v", item)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
