package delivery_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

func TestUnitDeliverySignMatchesOpenSSL(t *testing.T) {
	// echo -n '{"domain":"artifact"}' | openssl sha256 -hmac "secret", the
	// documented receiver check.
	if got := delivery.Sign("secret", []byte(`{"domain":"artifact"}`)); got != "02fad612f8351c9ffd71b593503fd87fcc027937da977282ae081c75ab8204e3" {
		t.Errorf("signature %s", got)
	}
}

func TestUnitDeliveryYAMLWritesNumbers(t *testing.T) {
	root := map[string]any{"data": map[string]any{}}
	f := artifactFacts(t)
	req, err := origin.Build(sub(custom(`{{ yaml .data }}{{ yaml .userContext }}`)), f)
	if err != nil || !strings.Contains(string(req.Body), "size: 3\n") || !strings.Contains(string(req.Body), "isToken: false\n") {
		t.Fatalf("yaml %q, %v", req.Body, err)
	}
	if _, err := delivery.Render(`{{ yaml .data }}`, root); err != nil {
		t.Fatal(err)
	}
	if got, _ := delivery.Render(`{{ json .x }}`, map[string]any{"x": []any{1.5}}); got != "[1.5]" {
		t.Errorf("json %q", got)
	}
	e := producerEvents(t)["distribution"]
	dist, _, _ := delivery.FactsOf(e.topic, e.payload, at)
	w := sub(custom(`{{ yaml .data.edge_node_info_list }}`))
	w.Domain = model.DomainDistribution
	req, err = origin.Build(w, dist)
	if err != nil || !strings.Contains(string(req.Body), "edge_node_name: edge-eu") {
		t.Fatalf("yaml list %q, %v", req.Body, err)
	}
	if _, ok := delivery.Funcs()["yaml"]; !ok {
		t.Error("no yaml function")
	}
}

func TestUnitDeliveryTransportProxies(t *testing.T) {
	r := newReceiver(t, 200)
	tr := &delivery.Transport{Revocation: revocation.Off(), AllowPrivateTargets: true}
	if _, err := tr.Send(t.Context(), delivery.Request{Method: "POST", URL: r.srv.URL, Proxy: "corp"}); !errors.Is(err, delivery.ErrProxy) {
		t.Errorf("no resolver: %v", err)
	}
	tr.Proxies = func(context.Context, string) (*url.URL, *outbound.NTLMProxy, error) {
		return nil, nil, errors.New("unknown")
	}
	if _, err := tr.Send(t.Context(), delivery.Request{Method: "POST", URL: r.srv.URL, Proxy: "corp"}); !errors.Is(err, delivery.ErrProxy) {
		t.Errorf("unknown proxy: %v", err)
	}
	if _, err := tr.Send(t.Context(), delivery.Request{Method: "POST", URL: "http://%zz"}); !errors.Is(err, delivery.ErrContent) {
		t.Errorf("bad URL: %v", err)
	}
	if _, err := (&delivery.Transport{}).Send(t.Context(), delivery.Request{Method: "POST", URL: r.srv.URL}); err == nil {
		t.Error("a transport without a revocation set sent")
	}
	if _, err := tr.Send(t.Context(), delivery.Request{Method: "BAD METHOD", URL: r.srv.URL}); !errors.Is(err, delivery.ErrContent) {
		t.Errorf("bad method: %v", err)
	}
	for i := range 70 {
		// Closed loopback ports refuse at once; each is its own origin, so
		// the client cache fills past its bound.
		u := fmt.Sprintf("http://127.0.0.1:%d/", 40000+i)
		if i >= 60 {
			u = fmt.Sprintf("%s/%d", r.srv.URL, i)
		}
		_, _ = tr.Send(t.Context(), delivery.Request{Method: "GET", URL: u})
	}
	tr.Close()
	if res, err := tr.Send(t.Context(), delivery.Request{Method: "GET", URL: r.srv.URL}); err != nil || res.Status != 200 {
		t.Errorf("after close: %v, %v", res, err)
	}
}

// failingStore fails the named webhook store method.
type failingStore struct {
	port.Store
	fail string
}

type failingWebhooks struct {
	port.WebhookStore
	fail string
}

var errStore = errors.New("store down")

func (s failingStore) Webhooks() port.WebhookStore {
	return failingWebhooks{WebhookStore: s.Store.Webhooks(), fail: s.fail}
}

func (w failingWebhooks) List(ctx context.Context, f port.WebhookFilter) ([]model.WebhookSubscription, error) {
	if w.fail == "list" {
		return nil, errStore
	}
	return w.WebhookStore.List(ctx, f)
}

func (w failingWebhooks) AddPending(ctx context.Context, p model.PendingDelivery) (bool, error) {
	if w.fail == "add" {
		return false, errStore
	}
	return w.WebhookStore.AddPending(ctx, p)
}

func (w failingWebhooks) Get(ctx context.Context, key string) (model.WebhookSubscription, error) {
	if w.fail == "get" {
		return model.WebhookSubscription{}, errStore
	}
	return w.WebhookStore.Get(ctx, key)
}

func (w failingWebhooks) NextPending(ctx context.Context, key string) (model.PendingDelivery, error) {
	if w.fail == "next" {
		return model.PendingDelivery{}, errStore
	}
	return w.WebhookStore.NextPending(ctx, key)
}

func (w failingWebhooks) UpdatePending(ctx context.Context, p model.PendingDelivery) error {
	if w.fail == "update" {
		return errStore
	}
	return w.WebhookStore.UpdatePending(ctx, p)
}

func (w failingWebhooks) DeletePending(ctx context.Context, id int64) error {
	if w.fail == "delete" {
		return errStore
	}
	return w.WebhookStore.DeletePending(ctx, id)
}

func (w failingWebhooks) AddDelivery(ctx context.Context, d model.WebhookDelivery) (model.WebhookDelivery, error) {
	if w.fail == "record" {
		return model.WebhookDelivery{}, errStore
	}
	return w.WebhookStore.AddDelivery(ctx, d)
}

func (w failingWebhooks) TrimDeliveries(ctx context.Context, keep int) (int64, error) {
	if w.fail == "trim" {
		return 0, errStore
	}
	return w.WebhookStore.TrimDeliveries(ctx, keep)
}

type failingRepos struct{}

func (failingRepos) Get(context.Context, string) (repo.Config, error) { return repo.Config{}, errStore }

func TestUnitDeliveryStoreFailures(t *testing.T) {
	for _, fail := range []string{"list", "add", "repos", "queue"} {
		t.Run("consume "+fail, func(t *testing.T) {
			f := newFixture(t)
			f.hook("a", "https://hooks.example/in")
			f.svc.Store = failingStore{Store: f.store, fail: fail}
			switch fail {
			case "repos":
				f.svc.Repositories = failingRepos{}
			case "queue":
				f.svc.Queue = badQueue{}
			}
			e := outbox.Event{Topic: artapi.ArtifactDeployed, At: at, Payload: raw(t, artapi.ArtifactEvent{Item: file("x.jar")})}
			err := f.store.Tx(t.Context(), func(ctx context.Context) error {
				return f.bus.handlers[e.Topic](ctx, events.Delivery{Key: "k", Event: e})
			})
			if err == nil {
				t.Fatal("a store failure was swallowed")
			}
		})
	}
	for _, fail := range []string{"get", "next", "update", "delete", "record", "origin"} {
		t.Run("run "+fail, func(t *testing.T) {
			f := newFixture(t)
			r := newReceiver(t, 404)
			f.hook("a", r.srv.URL+"/in")
			f.deploy("one.jar")
			f.svc.Store = failingStore{Store: f.store, fail: fail}
			if fail == "origin" {
				f.svc.Origin = func(context.Context) (delivery.Origin, error) { return delivery.Origin{}, errStore }
			}
			if err := f.run("a"); !errors.Is(err, errStore) {
				t.Fatalf("run: %v", err)
			}
		})
	}
	f := newFixture(t)
	f.svc.Store = failingStore{Store: f.store, fail: "trim"}
	if err := f.svc.Trim(t.Context()); !errors.Is(err, errStore) {
		t.Errorf("trim: %v", err)
	}
	if err := f.svc.Subscribe(&refusingBus{}); err == nil {
		t.Error("a refused subscription passed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.svc.Run(ctx, work.WorkItem{Key: "a"}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled run: %v", err)
	}
}

type badQueue struct{}

func (badQueue) Enqueue(context.Context, string, string, []byte) error { return errStore }

type refusingBus struct{}

func (refusingBus) Subscribe(string, string, events.Handler) error { return errStore }

func TestUnitDeliveryUnreadablePendingEventIsDropped(t *testing.T) {
	f := newFixture(t)
	f.hook("a", "https://hooks.example/in")
	err := f.store.Tx(t.Context(), func(ctx context.Context) error {
		_, err := f.store.Webhooks().AddPending(ctx, model.PendingDelivery{WebhookKey: "a", DeliveryKey: "k", Event: []byte(`{"domain":`)})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.run("a"); err != nil {
		t.Fatal(err)
	}
	if _, owed := f.pending("a"); owed {
		t.Error("an unreadable owed event was kept")
	}
}
