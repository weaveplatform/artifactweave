package notifications

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/webhook"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Store is the notifications catalogue and its shared metadata transaction.
type Store interface{ port.Store }

var errNoStore = errors.New("notifications: Deps.Store is required")

// Deps binds administration over the same unit of work as access and artifacts.
type Deps struct {
	Store        Store
	Access       accessapi.API
	Repositories artifactsapi.Repositories
	// ServiceURL is the configured platform URL used by qualified system scopes
	// and sent as every payload's jpd_origin. It never comes from the
	// receiver URL, Host or forwarded request headers.
	ServiceURL string
	// InstanceID is the instance's jfrt@<id>; empty reads it from Instance
	// when a payload is first built.
	InstanceID string
	Instance   instance.Store
	// Work is the persistent queue table delivery runs over; nil leaves the
	// module able to test a subscription but not to deliver events.
	Work       work.Store
	Delivery   Delivery
	Revocation *revocation.Set
	// Proxies resolves a handler's named proxy; nil refuses every named
	// proxy.
	Proxies delivery.ProxyResolver
	Log     *slog.Logger
}

// Delivery holds the webhooks.* settings; zero values are the Event
// service's documented defaults.
type Delivery struct {
	RetryCount          int
	RetryWait           time.Duration
	Timeout             time.Duration
	AllowPrivateTargets bool
	// TroubleshootingEnabled keeps troubleshooting records; off, none is
	// stored and the troubleshooting read answers none.
	TroubleshootingEnabled bool
}

// Module owns subscription configuration and delivery: a consumer of the
// committed module events, and a private work queue that sends each
// subscription's owed events in order.
type Module struct {
	subscriptions webhook.Administration
	deliver       *delivery.Service
	queue         *work.Queue
	cancel        context.CancelFunc
	loops         sync.WaitGroup
}

// trimKind is the periodic work kind that bounds the troubleshooting store.
const trimKind = "notifications.webhook-trim"

// New constructs administration and delivery without performing I/O.
// Missing runtime access contracts fail closed when used; a missing store
// refuses construction.
func New(d Deps) (*Module, error) {
	if d.Store == nil {
		return nil, errNoStore
	}
	transport := &delivery.Transport{
		Revocation: d.Revocation, Timeout: d.Delivery.Timeout,
		AllowPrivateTargets: d.Delivery.AllowPrivateTargets, Proxies: d.Proxies,
	}
	svc := &delivery.Service{
		Store: d.Store, Repositories: d.Repositories, Transport: transport, Origin: d.origin,
		RetryCount: d.Delivery.RetryCount, Troubleshooting: d.Delivery.TroubleshootingEnabled, Log: d.Log,
	}
	m := &Module{deliver: svc, subscriptions: webhook.Administration{
		Service:         webhook.Service{Store: d.Store},
		Validator:       webhook.Validator{Repositories: d.Repositories},
		Authorize:       d.currentPolicy,
		Tester:          svc,
		Troubleshooting: d.Delivery.TroubleshootingEnabled,
	}}
	if d.Work == nil {
		return m, nil
	}
	wait := d.Delivery.RetryWait
	if wait <= 0 {
		wait = delivery.DefaultRetryWait
	}
	queue, err := work.New(d.Work, work.Options{
		Workers: deliveryWorkers, MaxAttempts: deliveryAttempts, Log: d.Log,
		// The documented wait between tries is fixed, not growing [D].
		Backoff: func(int) time.Duration { return wait },
	})
	if err != nil {
		return nil, fmt.Errorf("webhook delivery queue: %w", err)
	}
	if err := queue.Handle(delivery.Kind, svc.Run); err != nil {
		return nil, fmt.Errorf("webhook delivery worker: %w", err)
	}
	if err := queue.HandleEvery(trimKind, delivery.TrimEvery, func(ctx context.Context, _ work.WorkItem) error {
		return svc.Trim(ctx)
	}); err != nil {
		return nil, fmt.Errorf("webhook record trim: %w", err)
	}
	svc.Queue, svc.Leases, m.queue = queue, d.Work.WorkQueue(), queue
	return m, nil
}

// deliveryWorkers is how many subscriptions one node sends to at once;
// each subscription's own events go one at a time whatever the count.
const deliveryWorkers = 4

// deliveryAttempts bounds runs that fail on the store, not on a receiver:
// a receiver's failures never park a subscription (work.ErrUnsettled).
const deliveryAttempts = 20

func (d Deps) origin(ctx context.Context) (delivery.Origin, error) {
	id := d.InstanceID
	if id == "" {
		if d.Instance == nil {
			return delivery.Origin{}, fmt.Errorf("webhook origin: %w", kernel.ErrStore)
		}
		var err error
		if id, err = instance.EnsureID(ctx, d.Instance); err != nil {
			return delivery.Origin{}, err //nolint:wrapcheck // EnsureID's errors name the identity
		}
	}
	return delivery.Origin{JPDOrigin: d.ServiceURL, InstanceID: id}, nil
}

// Subscribe subscribes delivery to every module event a webhook domain is
// sent from, before the bus freezes its subscriptions. A module without a
// work queue subscribes nothing.
func (m *Module) Subscribe(bus delivery.Subscriber) error {
	if m.queue == nil {
		return nil
	}
	if err := m.deliver.Subscribe(bus); err != nil {
		return fmt.Errorf("notifications: %w", err)
	}
	return nil
}

// Start runs the delivery queue until Close; a module without one starts
// nothing.
func (m *Module) Start(ctx context.Context) {
	if m.queue == nil || m.cancel != nil {
		return
	}
	loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.cancel = cancel
	m.loops.Go(func() { _ = m.queue.Run(loop) })
}

// Close stops the delivery queue and waits for its runs; an event still
// owed stays stored for the next start. Close may be called more than once.
func (m *Module) Close() {
	if m == nil || m.cancel == nil {
		return
	}
	m.cancel()
	m.loops.Wait()
	m.deliver.Transport.Close()
}

// WaitIdle returns once no delivery work is due or running, for tests.
func (m *Module) WaitIdle(ctx context.Context) error {
	if m.queue == nil {
		return nil
	}
	return m.queue.WaitIdle(ctx) //nolint:wrapcheck // the queue's own error
}

// Subscriptions supplies this module's administration to its HTTP adapter at
// the composition root. Delivery consumers use their private service contract.
func (m *Module) Subscriptions() webhook.Administration { return m.subscriptions }

type webhookPolicy struct {
	decider    accessapi.Decider
	serviceURL string
	action     kernel.ScopeActions
}

func (p webhookPolicy) Any() bool { return p.decider.HasWebhookAccess(p.serviceURL, p.action) }
func (p webhookPolicy) Allows(projectKey, domain string) bool {
	return p.decider.ManagesWebhook(projectKey, domain, p.serviceURL, p.action)
}

func (d Deps) currentPolicy(ctx context.Context, action kernel.ScopeActions) (webhook.Policy, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return nil, fmt.Errorf("webhook caller: %w", err)
	}
	if d.Access.Projects == nil || d.Access.Authenticator == nil || d.Access.Authorizer == nil {
		return nil, apierror.ErrNotImplemented
	}
	// Administration enters the store transaction before calling this hook.
	// This guard precedes identity and subscription/secret locks and remains
	// held through the owner's mutation and commit.
	if err := d.Access.Projects.Guard(ctx); err != nil {
		return nil, fmt.Errorf("guard webhook administration: %w", err)
	}
	p, err = d.Access.Authenticator.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, kernel.ErrBadCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("current webhook credential: %w", err)
	}
	decider, err := d.Access.Authorizer.For(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("current webhook permissions: %w", err)
	}
	if decider == nil {
		return nil, kernel.ErrForbidden
	}
	return webhookPolicy{decider: decider, serviceURL: d.ServiceURL, action: action}, nil
}
