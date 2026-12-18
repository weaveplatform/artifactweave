package port

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
)

// WebhookFilter narrows subscription listings.
type WebhookFilter struct {
	Domain      model.WebhookDomain
	ProjectKey  string
	EnabledOnly bool
}

// DeliveryFilter narrows delivery records to those attempted at or after
// From and before To, and with an ID above AfterID. Zero values are open
// bounds; an empty WebhookKey matches every subscription. Oldest lists
// oldest first, by ID, instead of newest first.
type DeliveryFilter struct {
	WebhookKey string
	From       time.Time
	To         time.Time
	AfterID    int64
	Oldest     bool
	Limit      int
}

// WebhookStore persists event subscriptions and their delivery records.
// Handler secrets are sealed.
type WebhookStore interface {
	// Create stores w; kernel.ErrConflict when the key exists.
	Create(ctx context.Context, w model.WebhookSubscription) error
	// Get returns the subscription, secrets included. Inside a transaction it
	// locks the subscription before reading secrets, so a read/merge/update
	// cannot replace a concurrent rotation with an earlier secret value.
	Get(ctx context.Context, key string) (model.WebhookSubscription, error)
	// Update replaces the subscription.
	Update(ctx context.Context, w model.WebhookSubscription) error
	// Delete removes the subscription, its delivery records and the events
	// it owes.
	Delete(ctx context.Context, key string) error
	// List returns matching subscriptions ordered by key. Inside a transaction
	// it locks parents in that order before reading their secret rows.
	List(ctx context.Context, f WebhookFilter) ([]model.WebhookSubscription, error)
	// AddDelivery records a delivery attempt and returns it with its ID;
	// kernel.ErrNotFound when the subscription does not exist.
	AddDelivery(ctx context.Context, d model.WebhookDelivery) (model.WebhookDelivery, error)
	// Deliveries returns matching records newest first, at most f.Limit
	// (kernel.DefaultLimit when zero).
	Deliveries(ctx context.Context, f DeliveryFilter) ([]model.WebhookDelivery, error)
	// PruneDeliveries removes records attempted before t and returns how
	// many.
	PruneDeliveries(ctx context.Context, before time.Time) (int64, error)
	// TrimDeliveries keeps the newest keep records, by ID, and returns how
	// many it removed.
	TrimDeliveries(ctx context.Context, keep int) (int64, error)
	// AddPending records an event the subscription owes; false when the
	// subscription already owes p.DeliveryKey. kernel.ErrNotFound when the
	// subscription does not exist.
	AddPending(ctx context.Context, p model.PendingDelivery) (bool, error)
	// NextPending returns the subscription's oldest owed event;
	// kernel.ErrNotFound when it owes none.
	NextPending(ctx context.Context, webhookKey string) (model.PendingDelivery, error)
	// UpdatePending stores p's Started, Attempts and Errors;
	// kernel.ErrNotFound when the row is gone.
	UpdatePending(ctx context.Context, p model.PendingDelivery) error
	// DeletePending removes an owed event; kernel.ErrNotFound when it is
	// gone.
	DeletePending(ctx context.Context, id int64) error
}
