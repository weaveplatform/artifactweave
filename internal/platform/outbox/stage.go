package outbox

import (
	"context"
	"fmt"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Actor is an explicit allowlist for durable module payloads. Credentials,
// token identifiers, scopes, groups and principal internals never enter it.
type Actor struct {
	Name      string `json:"name,omitempty"`
	Anonymous bool   `json:"anonymous,omitempty"`
	System    bool   `json:"system,omitempty"`
	// ViaToken and Realm are webhook userContext.isToken and .realm. The
	// token subject is not stored: it is the instance's issuer and Name. The
	// key avoids "token", which event payload guards treat as secret material.
	ViaToken bool   `json:"via_token,omitempty"`
	Realm    string `json:"realm,omitempty"`
}

// ActorFrom captures only public caller identity. A service's explicit by-name
// is used without request context; unnamed maintenance is identified as system.
func ActorFrom(ctx context.Context, by string) Actor {
	if p, ok := kernel.FromContext(ctx); ok {
		// The internal realm is stored as no realm, which webhooks render as
		// "internal", so a request and an in-process call by the same user
		// record the same fact; a service call's principal carries no realm.
		realm := p.Realm
		if realm == "internal" {
			realm = ""
		}
		return Actor{Name: p.Name, Anonymous: p.Anonymous, ViaToken: p.ViaToken(), Realm: realm}
	}
	if by != "" {
		return Actor{Name: by}
	}
	return Actor{System: true}
}

// Stage snapshots a validated event for append after domain writes finish,
// inside the owning transaction. Append failure still rolls back business
// state. The callback only takes the stream lock; it reads no mutable domain
// state. Unsupported/nontransactional contexts fail instead of emitting early.
func Stage(ctx context.Context, store EventStore, event Event) error {
	if err := ValidateEvent(event); err != nil {
		return fmt.Errorf("stage module event: %w", err)
	}
	event.Payload = slices.Clone(event.Payload)
	if err := tx.BeforeCommit(ctx, func(ctx context.Context) error {
		if _, err := store.AppendEvent(ctx, event); err != nil {
			return fmt.Errorf("append committed module transition: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("register module event finalizer: %w", err)
	}
	return nil
}
