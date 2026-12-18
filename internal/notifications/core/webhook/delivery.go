package webhook

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// Tester sends one test delivery (delivery.Service.Test).
type Tester interface {
	Test(ctx context.Context, w model.WebhookSubscription, actor outbox.Actor) error
}

// Test authorizes and validates in as Create would, without storing it,
// then sends its sample event once, after the transaction: a receiver's
// answer is never awaited while a store lock is held. The documented scope
// action is x [D].
func (a Administration) Test(ctx context.Context, in Input) error {
	if a.Tester == nil {
		return fmt.Errorf("webhook test delivery is unavailable: %w", kernel.ErrStore)
	}
	var w model.WebhookSubscription
	err := a.run(ctx, kernel.ScopeExecute, func(ctx context.Context, policy Policy) error {
		project := ""
		if in.ProjectKey != nil {
			project = *in.ProjectKey
		}
		if !policy.Allows(project, string(in.Domain)) {
			return kernel.ErrForbidden
		}
		if err := a.Validator.Validate(ctx, in); err != nil {
			return err
		}
		var err error
		w, err = subscription(in.Key, in, model.WebhookSubscription{}, a.Service.now())
		return err
	})
	if err != nil {
		return err
	}
	if err := a.Tester.Test(ctx, w, outbox.ActorFrom(ctx, "")); err != nil {
		return fmt.Errorf("webhook test delivery: %w", err)
	}
	return nil
}

// SetSecret replaces one named secret of a custom handler, keeping the rest
// of the subscription: the documented secret update [D].
func (a Administration) SetSecret(ctx context.Context, key, name, value string) error {
	return a.run(ctx, kernel.ScopeWrite, func(ctx context.Context, policy Policy) error {
		w, err := a.Service.Store.Webhooks().Get(ctx, key)
		if err != nil {
			return fmt.Errorf("read webhook subscription: %w", err)
		}
		if !policy.Allows(w.ProjectKey, string(w.Domain)) {
			return kernel.ErrForbidden
		}
		if len(w.Handlers) != 1 || w.Handlers[0].Type != model.HandlerCustomWebhook {
			return fmt.Errorf("only a custom webhook has named secrets: %w", kernel.ErrInvalid)
		}
		h := &w.Handlers[0]
		found, size := false, 0
		for i := range h.Secrets {
			if h.Secrets[i].Name == name {
				h.Secrets[i].Value, found = value, true
			}
			size += len(h.Secrets[i].Name) + len(h.Secrets[i].Value)
		}
		if !found {
			return fmt.Errorf("webhook secret %q: %w", name, kernel.ErrNotFound)
		}
		if size > delivery.MaxSecretBytes {
			return fmt.Errorf("webhook secrets exceed %d bytes: %w", delivery.MaxSecretBytes, kernel.ErrInvalid)
		}
		w.Updated = a.Service.now()
		if err := a.Service.Store.Webhooks().Update(ctx, w); err != nil {
			return fmt.Errorf("update webhook secret: %w", err)
		}
		return nil
	})
}

// RecordQuery selects troubleshooting records, oldest first.
type RecordQuery struct {
	Subscription string
	// Target keeps records whose request URL contains it [D] (the
	// documented example target is github.com).
	Target string
	From   time.Time
	To     time.Time
	// AfterID continues after the last record a previous call returned.
	AfterID int64
	// Limit bounds the records returned; 0 returns every match.
	Limit int
}

// recordPage is how many stored records one read scans.
const recordPage = 500

// Records returns the matching records the caller may read, and the id
// the next call continues after. Authority is read again on every call, so
// a live stream stops returning records once the caller loses it.
func (a Administration) Records(ctx context.Context, q RecordQuery) ([]model.WebhookDelivery, int64, error) {
	out := []model.WebhookDelivery{}
	last := q.AfterID
	err := a.run(ctx, kernel.ScopeRead, func(ctx context.Context, policy Policy) error {
		// Records kept while troubleshooting was on are not served once it
		// is off, as nothing would be read from a store that keeps none
		// [I].
		if !a.Troubleshooting {
			return nil
		}
		for {
			page, err := a.Service.Store.Webhooks().Deliveries(ctx, port.DeliveryFilter{
				WebhookKey: q.Subscription, From: q.From, To: q.To, AfterID: last, Oldest: true, Limit: recordPage,
			})
			if err != nil {
				return fmt.Errorf("read webhook records: %w", err)
			}
			for _, d := range page {
				last = d.ID
				if !policy.Allows(d.ProjectKey, string(d.Domain)) ||
					!strings.Contains(delivery.RecordOf(d).Request.URL, q.Target) {
					continue
				}
				out = append(out, d)
				if q.Limit > 0 && len(out) == q.Limit {
					return nil
				}
			}
			if len(page) < recordPage {
				return nil
			}
		}
	})
	if err != nil {
		return nil, q.AfterID, err
	}
	return out, last, nil
}
