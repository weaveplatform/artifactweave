package lifecycle

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Store is the store whose root transactions Middleware surrounds: the
// events are staged into the transaction of the write they describe.
type Store interface {
	tx.Runner
	Instance() instance.InstanceStore
	Events() outbox.EventStore
}

// Stager stages the lifecycle events of every root transaction.
type Stager struct {
	Store Store
	// Now is the events' time; nil is the clock.
	Now func() time.Time
}

var _ tx.Middleware = Stager{}.Middleware

// Middleware is a tx.Middleware. It binds a collector to the root
// transaction, lets the stores report into it while next runs
// (port.UserStatusChanged, port.UserDeleted), and once next has succeeded
// stages one event per user, still inside the transaction: a rolled-back
// transaction stages nothing because next's error returns first, and a
// staging failure fails the transaction, so no deactivation commits without
// its event.
//
// It stages here, not in the services that deactivate and delete, because
// the applier and the sign-in paths write the stores directly: a caller
// that staged for itself would leave the next new caller silent.
func (s Stager) Middleware(ctx context.Context, next func(context.Context) error) error {
	changes := &port.LifecycleChanges{}
	if err := next(port.WithLifecycleChanges(ctx, changes)); err != nil {
		return err
	}
	users := changes.Users()
	if len(users) == 0 {
		return nil
	}
	origin, err := instance.EnsureID(ctx, s.Store)
	if err != nil {
		return fmt.Errorf("lifecycle: resolve event origin: %w", err)
	}
	at := time.Now().UTC()
	if s.Now != nil {
		at = s.Now().UTC()
	}
	for _, u := range users {
		topic := userTopic(u)
		if topic == "" {
			continue
		}
		// AppliedFrom is the entry's, never read from ctx: ctx is the
		// root's, and the applier names its source on a context of its own.
		raw, err := json.Marshal(api.UserLifecycleEvent{
			Version: 1, Outcome: "committed", Actor: outbox.ActorFrom(ctx, ""), User: u.User, AppliedFrom: u.AppliedFrom,
		})
		if err != nil {
			return fmt.Errorf("lifecycle: encode %s for %q: %w", topic, u.User, err)
		}
		if err := outbox.Stage(ctx, s.Store.Events(), outbox.Event{Origin: origin, Topic: topic, Key: u.User, At: at, Payload: raw}); err != nil {
			return fmt.Errorf("lifecycle: stage %s for %q: %w", topic, u.User, err)
		}
	}
	return nil
}

// userTopic is the event a user's net change stages, empty for none. Only
// the disabled status counts: leaving it for enabled is a reactivation and
// entering it from any other status a deactivation. A change between the
// other statuses has no event here; a lock has user.locked, staged where
// the failed sign-in is counted.
func userTopic(u port.UserLifecycle) string {
	switch {
	case u.Deleted:
		return api.UserDeleted
	case u.To == model.UserDisabled:
		return api.UserDeactivated
	case u.From == model.UserDisabled && u.To == model.UserEnabled:
		return api.UserReactivated
	}
	return ""
}
