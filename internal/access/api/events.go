package api

import (
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// UserLocked is the durable account lock transition, independent of a vendor envelope.
const UserLocked = "user.locked"

// UserLockedEvent contains only public identity and a sanitized actor.
// Passwords, hashes, API keys and token identifiers are never event facts.
// Account is the locked user's public profile as the webhook user payload
// states it; nil when the user could not be read.
type UserLockedEvent struct {
	Version int          `json:"version"`
	Outcome string       `json:"outcome"`
	Actor   outbox.Actor `json:"actor"`
	User    string       `json:"user"`
	Account *EventUser   `json:"account,omitempty"`
}

// EventUser is a user's public profile at the moment of an event.
type EventUser struct {
	Admin                    bool      `json:"admin"`
	DisableUIAccess          bool      `json:"disable_ui_access"`
	Email                    string    `json:"email"`
	Groups                   []string  `json:"groups"`
	InternalPasswordDisabled bool      `json:"internal_password_disabled"`
	LastLoggedIn             time.Time `json:"last_logged_in,omitzero"`
	ProfileUpdatable         bool      `json:"profile_updatable"`
	Realm                    string    `json:"realm"`
	Status                   string    `json:"status"`
}
