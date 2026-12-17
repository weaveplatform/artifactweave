package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Consumer is the durable event consumer of webhook delivery. Its name is
// part of its stored position: renaming it would start a new consumer at
// the stream's retained head.
const Consumer = "notifications.webhooks"

// Kind is the work kind of one subscription's delivery: one item per
// subscription, keyed by its key, which sends the events it owes one at a
// time, oldest first (owner decision 3).
const Kind = "notifications.webhook-deliver"

// The troubleshooting store's documented bounds: the newest 10,000 records
// are kept, older ones removed every 30 seconds [D].
const (
	MaxRecords = 10000
	TrimEvery  = 30 * time.Second
)

// Subscriber is the event bus (events.Bus).
type Subscriber interface {
	Subscribe(topic, consumer string, handler events.Handler) error
}

// Queue enqueues work inside the caller's transaction (work.Queue).
type Queue interface {
	Enqueue(ctx context.Context, kind, key string, payload []byte) error
}

// Leases fences a delivery's writes to the run that holds its work item
// (work.WorkQueue.GuardLease).
type Leases interface {
	GuardLease(ctx context.Context, kind, key string, gen int64) (time.Time, error)
}

// Repositories reads a repository's class (artifacts/api.Repositories).
type Repositories interface {
	Get(ctx context.Context, key string) (repo.Config, error)
}

// Service turns committed events into owed deliveries and sends them.
type Service struct {
	Store        port.Store
	Queue        Queue
	Leases       Leases
	Repositories Repositories
	Transport    *Transport
	// Origin returns this instance's payload identity.
	Origin func(context.Context) (Origin, error)
	// RetryCount is how many tries an event gets, the first included;
	// zero uses DefaultRetryCount.
	RetryCount int
	// Troubleshooting keeps the records of failed and debug handlings
	// (webhooks.troubleshooting_enabled); off, none is kept.
	Troubleshooting bool
	Now             func() time.Time
	Log             *slog.Logger
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

func (s *Service) retryCount() int {
	if s.RetryCount > 0 {
		return s.RetryCount
	}
	return DefaultRetryCount
}

// Subscribe subscribes the Consumer to every topic a webhook domain is
// delivered from, before the bus freezes its subscriptions.
func (s *Service) Subscribe(bus Subscriber) error {
	names := Topics()
	slices.Sort(names)
	for _, name := range names {
		if err := bus.Subscribe(name, Consumer, s.consume); err != nil {
			return fmt.Errorf("subscribe %s to %s: %w", Consumer, name, err)
		}
	}
	return nil
}

// consume runs inside the event's transaction and reads only the store
// (events.Handler). Each enabled subscription that wants the event owes it
// once: a row keyed by the bus's delivery key, so a redelivery owes
// nothing more and two events never coalesce, and its subscription's
// work item, which the queue merges.
func (s *Service) consume(ctx context.Context, d events.Delivery) error {
	f, ok, err := FactsOf(d.Event.Topic, d.Event.Payload, d.Event.At)
	if err != nil {
		// A committed payload this consumer cannot read never becomes
		// readable: failing would park the whole stream.
		s.log().WarnContext(ctx, "webhook event unreadable; skipped",
			"topic", d.Event.Topic, "origin", d.Event.Origin, "seq", d.Event.Seq, "error", err)
		return nil
	}
	if !ok {
		return nil
	}
	subs, err := s.Store.Webhooks().List(ctx, port.WebhookFilter{Domain: f.Domain, EnabledOnly: true})
	if err != nil {
		return fmt.Errorf("webhook subscriptions of %s: %w", f.Domain, err)
	}
	if len(subs) == 0 {
		return nil
	}
	if f.RepoKey != "" && s.Repositories != nil {
		c, err := s.Repositories.Get(ctx, f.RepoKey)
		switch {
		case err == nil:
			f.RepoClass = string(c.Class)
		case !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("webhook repository %q: %w", f.RepoKey, err)
		}
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("encode webhook event: %w", err)
	}
	id := EventID(d.Event.At, d.Key)
	for _, w := range subs {
		if !Matches(w, f) {
			continue
		}
		p := model.PendingDelivery{WebhookKey: w.Key, DeliveryKey: d.Key, EventID: id, Created: s.now(), Event: raw}
		if _, err := s.Store.Webhooks().AddPending(ctx, p); err != nil {
			return fmt.Errorf("owe webhook %s: %w", w.Key, err)
		}
		if err := s.Queue.Enqueue(ctx, Kind, w.Key, nil); err != nil {
			return fmt.Errorf("queue webhook %s: %w", w.Key, err)
		}
	}
	return nil
}

// errRetry ends a run whose head event waits for its next try. It wraps
// work.ErrUnsettled, so the queue retries after its fixed wait and never
// parks the subscription: the event's own tries decide when it is given up.
var errRetry = fmt.Errorf("webhook receiver will be retried: %w", work.ErrUnsettled)

// Run is the Kind work handler. It sends the subscription's owed events in
// order, one at a time, outside any transaction, and returns once none is
// owed. Before each try it reads the subscription again: a deleted,
// disabled or changed subscription that no longer wants the event drops it
// unsent, and a try uses the current URL, headers and secrets. Each try is
// counted before it is sent, so a restart never sends an event more often
// than its tries allow; a receiver may still see one try twice if the
// server stops between sending and recording it (at least once). Every
// write is fenced by the run's lease, so a run that lost its item cannot
// overwrite the newer run's progress.
func (s *Service) Run(ctx context.Context, item work.WorkItem) error {
	for {
		if err := ctx.Err(); err != nil {
			return err //nolint:wrapcheck // the queue reads a stopping run from its context
		}
		done, err := s.step(ctx, item)
		if err != nil || done {
			return err
		}
	}
}

// step handles one try of the subscription's oldest owed event; done is
// true when it owes none.
func (s *Service) step(ctx context.Context, item work.WorkItem) (bool, error) {
	origin, err := s.Origin(ctx)
	if err != nil {
		return false, fmt.Errorf("webhook origin: %w", err)
	}
	var (
		h    handling
		sub  model.WebhookSubscription
		done bool
	)
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		var err error
		h, sub, done, err = s.prepare(ctx, item, origin)
		return err
	})
	if err != nil || done {
		return done, err //nolint:wrapcheck // prepare's errors are wrapped where they arise
	}
	if h.request.Method == "" {
		// Its content could not be produced: final, like a refusal.
		return false, s.finish(ctx, item, h, sub.Debug, true)
	}
	h.response, err = s.Transport.Send(ctx, h.request)
	if ctx.Err() != nil {
		// A stopping run neither counts nor records an outcome it did not see.
		return false, ctx.Err() //nolint:wrapcheck // as Run
	}
	switch {
	case err == nil && h.response.Status >= 200 && h.response.Status < 300:
		return false, s.finish(ctx, item, h, sub.Debug, false)
	case err != nil:
		h.errors = append(h.errors, errorPrefix+safeText(err))
	default:
		h.errors = append(h.errors, unexpectedStatus)
	}
	if !Retryable(h.response, err) || h.attempts >= s.retryCount() {
		return false, s.finish(ctx, item, h, sub.Debug, true)
	}
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		p := model.PendingDelivery{ID: h.pendingID(), Started: h.started, Attempts: h.attempts, Errors: h.errors}
		if err := s.Store.Webhooks().UpdatePending(ctx, p); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("record webhook try: %w", err)
		}
		return s.guard(ctx, item)
	})
	if err != nil {
		return false, err //nolint:wrapcheck // wrapped inside the transaction
	}
	return false, errRetry
}

// prepare reads the subscription and its oldest owed event, drops events
// it no longer wants, and counts the try it is about to make.
func (s *Service) prepare(ctx context.Context, item work.WorkItem, origin Origin) (handling, model.WebhookSubscription, bool, error) {
	ws := s.Store.Webhooks()
	for {
		sub, err := ws.Get(ctx, item.Key)
		if errors.Is(err, kernel.ErrNotFound) {
			return handling{}, sub, true, nil
		}
		if err != nil {
			return handling{}, sub, false, fmt.Errorf("read webhook %s: %w", item.Key, err)
		}
		p, err := ws.NextPending(ctx, item.Key)
		if errors.Is(err, kernel.ErrNotFound) {
			return handling{}, sub, true, nil
		}
		if err != nil {
			return handling{}, sub, false, fmt.Errorf("next webhook event of %s: %w", item.Key, err)
		}
		var f Facts
		if json.Unmarshal(p.Event, &f) != nil || !Matches(sub, f) {
			if err := ws.DeletePending(ctx, p.ID); err != nil {
				return handling{}, sub, false, fmt.Errorf("drop webhook event: %w", err)
			}
			continue
		}
		h := handling{
			key: sub.Key, eventID: p.EventID, facts: f, origin: origin, started: p.Started,
			attempts: p.Attempts, errors: p.Errors, pending: p.ID,
		}
		if h.started.IsZero() {
			h.started = s.now()
		}
		h.attempts++
		req, err := origin.Build(sub, f)
		if err != nil {
			h.errors = append(h.errors, errorPrefix+err.Error())
		} else {
			h.request = req
		}
		if err := ws.UpdatePending(ctx, model.PendingDelivery{ID: p.ID, Started: h.started, Attempts: h.attempts, Errors: h.errors}); err != nil {
			return handling{}, sub, false, fmt.Errorf("count webhook try: %w", err)
		}
		return h, sub, false, s.guard(ctx, item)
	}
}

// finish ends an event's handling: it is no longer owed, and, with
// troubleshooting on, its record is kept when it failed or the
// subscription is in debug mode [D].
func (s *Service) finish(ctx context.Context, item work.WorkItem, h handling, debug, failed bool) error {
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		ws := s.Store.Webhooks()
		if err := ws.DeletePending(ctx, h.pendingID()); err != nil {
			if errors.Is(err, kernel.ErrNotFound) {
				return nil
			}
			return fmt.Errorf("settle webhook event: %w", err)
		}
		if s.Troubleshooting && (failed || debug) {
			if _, err := ws.AddDelivery(ctx, h.stored(s.now())); err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return fmt.Errorf("record webhook handling: %w", err)
			}
		}
		return s.guard(ctx, item)
	})
	if err != nil {
		return err //nolint:wrapcheck // the transaction returns ours
	}
	return nil
}

// guard fences the transaction to the run that still holds item, read
// last so it follows every subscription and event lock.
func (s *Service) guard(ctx context.Context, item work.WorkItem) error {
	if s.Leases == nil {
		return nil
	}
	until, err := s.Leases.GuardLease(ctx, item.Kind, item.Key, item.Generation)
	if err != nil {
		return fmt.Errorf("guard webhook delivery lease: %w", err)
	}
	if !s.now().Before(until) {
		return fmt.Errorf("webhook delivery lease expired: %w", kernel.ErrConflict)
	}
	return nil
}

// Trim keeps the newest MaxRecords troubleshooting records.
func (s *Service) Trim(ctx context.Context) error {
	if _, err := s.Store.Webhooks().TrimDeliveries(ctx, MaxRecords); err != nil {
		return fmt.Errorf("trim webhook records: %w", err)
	}
	return nil
}

// safeText is an attempt's error as a record states it: outbound's safe
// classification, which never names an address or a credential.
func safeText(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "request timed out"
	case errors.Is(err, ErrProxy):
		return ErrProxy.Error()
	case errors.Is(err, ErrContent):
		return err.Error()
	case errors.Is(err, outbound.ErrSecurity):
		return "target address refused"
	default:
		return "connection failed"
	}
}
