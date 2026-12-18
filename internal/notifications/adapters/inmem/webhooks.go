package inmem

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// Webhooks returns the webhook store: subscriptions, their handlers'
// secrets and the delivery records (decision 0011). Nothing here outlives
// the process, so secrets are kept as given, not sealed as the SQL store
// seals them.
func (s *Store) Webhooks() port.WebhookStore { return webhookStore{s} }

type webhookStore struct{ s *Store }

func (w webhookStore) hooks() *memtx.Table[string, model.WebhookSubscription] {
	return memtx.TableOf[string, model.WebhookSubscription](w.s.Store, "webhooks")
}

func (w webhookStore) deliveries() *memtx.Table[int64, model.WebhookDelivery] {
	return memtx.TableOf[int64, model.WebhookDelivery](w.s.Store, "webhook_deliveries")
}

func (w webhookStore) pending() *memtx.Table[int64, model.PendingDelivery] {
	return memtx.TableOf[int64, model.PendingDelivery](w.s.Store, "webhook_pending")
}

func (w webhookStore) Create(ctx context.Context, v model.WebhookSubscription) error {
	return w.s.Do(ctx, func() error {
		if w.hooks().Has(v.Key) {
			return memtx.Conflict("webhook", v.Key)
		}
		w.hooks().Put(v.Key, v)
		return nil
	})
}

func (w webhookStore) Get(ctx context.Context, key string) (model.WebhookSubscription, error) {
	var out model.WebhookSubscription
	err := w.s.Do(ctx, func() error {
		var ok bool
		if out, ok = w.hooks().Get(key); !ok {
			return memtx.NotFound("webhook", key)
		}
		return nil
	})
	return out, err
}

func (w webhookStore) Update(ctx context.Context, v model.WebhookSubscription) error {
	return w.s.Do(ctx, func() error {
		if !w.hooks().Has(v.Key) {
			return memtx.NotFound("webhook", v.Key)
		}
		w.hooks().Put(v.Key, v)
		return nil
	})
}

func (w webhookStore) Delete(ctx context.Context, key string) error {
	return w.s.Do(ctx, func() error {
		if !w.hooks().Del(key) {
			return memtx.NotFound("webhook", key)
		}
		w.deliveries().
			DeleteWhere(func(_ int64, d model.WebhookDelivery) bool { return d.WebhookKey == key })
		w.pending().
			DeleteWhere(func(_ int64, p model.PendingDelivery) bool { return p.WebhookKey == key })
		return nil
	})
}

func (w webhookStore) List(
	ctx context.Context,
	f port.WebhookFilter,
) ([]model.WebhookSubscription, error) {
	var out []model.WebhookSubscription
	err := w.s.Do(ctx, func() error {
		out = w.hooks().All(func(_ string, v model.WebhookSubscription) bool {
			return (f.Domain == "" || v.Domain == f.Domain) &&
				(f.ProjectKey == "" || v.ProjectKey == f.ProjectKey) &&
				(!f.EnabledOnly || v.Enabled)
		}, func(a, b model.WebhookSubscription) int { return strings.Compare(a.Key, b.Key) })
		return nil
	})
	return out, err
}

func (w webhookStore) AddDelivery(
	ctx context.Context,
	d model.WebhookDelivery,
) (model.WebhookDelivery, error) {
	var out model.WebhookDelivery
	err := w.s.Do(ctx, func() error {
		if !w.hooks().Has(d.WebhookKey) {
			return memtx.NotFound("webhook", d.WebhookKey)
		}
		d.ID = w.s.NextID("webhook_deliveries")
		d.ProjectKey = ""
		w.deliveries().Put(d.ID, d)
		out, _ = w.deliveries().Get(d.ID)
		return nil
	})
	return out, err
}

// attemptKey sorts deliveries the way the SQL stores do, with an unset time
// as 0.
func attemptKey(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMicro()
}

func (w webhookStore) Deliveries(
	ctx context.Context,
	f port.DeliveryFilter,
) ([]model.WebhookDelivery, error) {
	var out []model.WebhookDelivery
	err := w.s.Do(ctx, func() error {
		order := func(a, b model.WebhookDelivery) int {
			if c := cmp.Compare(attemptKey(b.AttemptedAt), attemptKey(a.AttemptedAt)); c != 0 {
				return c
			}
			return cmp.Compare(b.ID, a.ID)
		}
		if f.Oldest {
			order = func(a, b model.WebhookDelivery) int { return cmp.Compare(a.ID, b.ID) }
		}
		out = w.deliveries().First(func(_ int64, d model.WebhookDelivery) bool {
			// Bounds compare at stored precision, as the SQL stores do.
			at := d.AttemptedAt
			return (f.WebhookKey == "" || d.WebhookKey == f.WebhookKey) &&
				(f.From.IsZero() || (!at.IsZero() && at.UnixMicro() >= f.From.UnixMicro())) &&
				(f.To.IsZero() || (!at.IsZero() && at.UnixMicro() < f.To.UnixMicro())) &&
				d.ID > f.AfterID
		}, order, deliveryLimit(f.Limit))
		for i := range out {
			// The SQL stores read the project with the record from its
			// subscription, which outlives none of its records.
			hook, _ := w.hooks().Get(out[i].WebhookKey)
			out[i].ProjectKey = hook.ProjectKey
		}
		return nil
	})
	return out, err
}

// deliveryLimit applies the default limit to a delivery listing.
func deliveryLimit(limit int) int {
	if limit <= 0 {
		return kernel.DefaultLimit
	}
	return min(limit, kernel.MaxLimit)
}

func (w webhookStore) PruneDeliveries(ctx context.Context, before time.Time) (int64, error) {
	var n int64
	err := w.s.Do(ctx, func() error {
		n = w.deliveries().DeleteWhere(func(_ int64, d model.WebhookDelivery) bool {
			return !d.AttemptedAt.IsZero() && d.AttemptedAt.UnixMicro() < before.UnixMicro()
		})
		return nil
	})
	return n, err
}

func (w webhookStore) TrimDeliveries(ctx context.Context, keep int) (int64, error) {
	var n int64
	err := w.s.Do(ctx, func() error {
		ids := w.deliveries().Sorted(nil, func(a, b model.WebhookDelivery) int { return cmp.Compare(b.ID, a.ID) })
		if len(ids) <= keep {
			return nil
		}
		cut := ids[keep].ID
		n = w.deliveries().DeleteWhere(func(id int64, _ model.WebhookDelivery) bool { return id <= cut })
		return nil
	})
	return n, err
}

func (w webhookStore) AddPending(ctx context.Context, p model.PendingDelivery) (bool, error) {
	var added bool
	err := w.s.Do(ctx, func() error {
		if !w.hooks().Has(p.WebhookKey) {
			return memtx.NotFound("webhook", p.WebhookKey)
		}
		dup := w.pending().First(func(_ int64, o model.PendingDelivery) bool {
			return o.WebhookKey == p.WebhookKey && o.DeliveryKey == p.DeliveryKey
		}, nil, 1)
		if len(dup) > 0 {
			return nil
		}
		p.ID = w.s.NextID("webhook_pending")
		w.pending().Put(p.ID, p)
		added = true
		return nil
	})
	return added, err
}

func (w webhookStore) NextPending(ctx context.Context, webhookKey string) (model.PendingDelivery, error) {
	var out model.PendingDelivery
	err := w.s.Do(ctx, func() error {
		first := w.pending().First(func(_ int64, p model.PendingDelivery) bool { return p.WebhookKey == webhookKey },
			func(a, b model.PendingDelivery) int { return cmp.Compare(a.ID, b.ID) }, 1)
		if len(first) == 0 {
			return memtx.NotFound("pending delivery", webhookKey)
		}
		out = first[0]
		return nil
	})
	return out, err
}

func (w webhookStore) UpdatePending(ctx context.Context, p model.PendingDelivery) error {
	return w.s.Do(ctx, func() error {
		old, ok := w.pending().Get(p.ID)
		if !ok {
			return memtx.NotFound("pending delivery", strconv.FormatInt(p.ID, 10))
		}
		old.Started, old.Attempts, old.Errors = p.Started, p.Attempts, slices.Clone(p.Errors)
		w.pending().Put(p.ID, old)
		return nil
	})
}

func (w webhookStore) DeletePending(ctx context.Context, id int64) error {
	return w.s.Do(ctx, func() error {
		if !w.pending().Del(id) {
			return memtx.NotFound("pending delivery", strconv.FormatInt(id, 10))
		}
		return nil
	})
}
